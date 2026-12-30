package queue

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"math/rand/v2"
	"path/filepath"
	"regexp"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/pratyush122/faultline-backend-reliability/internal/config"
	"github.com/pratyush122/faultline-backend-reliability/internal/domain"
	"github.com/pratyush122/faultline-backend-reliability/internal/telemetry"
)

const (
	maxStoredErrorBytes = 2048
	maxRetryBackoff     = 60 * time.Second
)

var bearerValueRe = regexp.MustCompile(`(?i)(bearer\s+)[A-Za-z0-9._\-+/=]+`)

// Store implements Faultline's durable PostgreSQL metadata repository and fenced job queue.
type Store struct {
	pool *pgxpool.Pool
}

// NewStore wraps an existing pgxpool connected strictly to the control-plane database.
func NewStore(pool *pgxpool.Pool) *Store {
	return &Store{pool: pool}
}

// Pool returns the underlying pool (used for LISTEN/NOTIFY connections and readiness pings).
func (s *Store) Pool() *pgxpool.Pool { return s.pool }

// Ping verifies database connectivity.
func (s *Store) Ping(ctx context.Context) error {
	return s.pool.Ping(ctx)
}

func msInterval(d time.Duration) string {
	ms := d.Milliseconds()
	if ms < 1 {
		ms = 1
	}
	return fmt.Sprintf("%d milliseconds", ms)
}

func redactErrorText(s string) string {
	return bearerValueRe.ReplaceAllString(telemetry.RedactDSN(s), "${1}"+telemetry.RedactedValue)
}

// RetryBackoff computes bounded exponential backoff with jitter in [0.5x, 1.5x).
func RetryBackoff(attempt int, base time.Duration, randFloat func() float64) time.Duration {
	if attempt < 1 {
		attempt = 1
	}
	if base <= 0 {
		base = time.Second
	}
	if randFloat == nil {
		randFloat = rand.Float64
	}
	exp := float64(base) * math.Pow(2, float64(attempt-1))
	if exp > float64(maxRetryBackoff) {
		exp = float64(maxRetryBackoff)
	}
	jitter := 0.5 + randFloat()
	d := time.Duration(exp * jitter)
	if d > maxRetryBackoff {
		d = maxRetryBackoff
	}
	if d < 10*time.Millisecond {
		d = 10 * time.Millisecond
	}
	return d
}

// ClaimNext atomically claims the highest-priority claimable job using FOR UPDATE SKIP LOCKED,
// incrementing both attempts and the monotonic BIGINT fence_token and issuing a fresh lease UUID.
// Returns (nil, nil) when no job is currently eligible.
func (s *Store) ClaimNext(ctx context.Context, workerID string, leaseDur time.Duration) (*ClaimedJob, error) {
	if workerID == "" {
		return nil, fmt.Errorf("%w: worker_id is required", ErrInvalidInput)
	}
	if leaseDur <= 0 {
		leaseDur = DefaultLeaseDur
	}
	leaseToken, err := NewUUID()
	if err != nil {
		return nil, fmt.Errorf("generate lease token: %w", err)
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	const claimSQL = `
		WITH candidate AS (
			SELECT j.id
			FROM jobs j
			WHERE j.status IN ('queued', 'retry_wait')
			  AND j.available_at <= now()
			  AND j.attempts < j.max_attempts
			ORDER BY j.priority DESC, j.created_at ASC
			FOR UPDATE SKIP LOCKED
			LIMIT 1
		)
		UPDATE jobs j
		SET status = 'leased',
		    lease_owner = $1,
		    lease_token = $2::uuid,
		    fence_token = j.fence_token + 1,
		    lease_expires_at = now() + $3::interval,
		    attempts = j.attempts + 1,
		    updated_at = now()
		FROM candidate c
		WHERE j.id = c.id
		RETURNING j.id, j.run_id, j.status, j.priority, j.attempts, j.max_attempts,
		          j.lease_owner, j.lease_token::text, j.fence_token, j.lease_expires_at,
		          j.available_at, j.last_error, j.created_at, j.updated_at
	`
	var j Job
	err = tx.QueryRow(ctx, claimSQL, workerID, leaseToken, msInterval(leaseDur)).Scan(
		&j.ID, &j.RunID, &j.Status, &j.Priority, &j.Attempts, &j.MaxAttempts,
		&j.LeaseOwner, &j.LeaseToken, &j.FenceToken, &j.LeaseExpiresAt,
		&j.AvailableAt, &j.LastError, &j.CreatedAt, &j.UpdatedAt,
	)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, nil
		}
		return nil, err
	}

	var (
		projectID, scenarioName, commitSHA string
		seed                               int64
		cancelRequested                    bool
		cfgRaw                             []byte
	)
	err = tx.QueryRow(ctx, `
		SELECT project_id, scenario_name, commit_sha, seed, cancel_requested, config
		FROM test_runs WHERE id = $1
	`, j.RunID).Scan(&projectID, &scenarioName, &commitSHA, &seed, &cancelRequested, &cfgRaw)
	if err != nil {
		return nil, err
	}

	var cfg config.Config
	if err := json.Unmarshal(cfgRaw, &cfg); err != nil {
		return nil, fmt.Errorf("decode frozen run config: %w", err)
	}

	if _, err := tx.Exec(ctx, `
		UPDATE workers
		SET status = 'BUSY', current_job_id = $2::uuid, last_heartbeat = now()
		WHERE id = $1
	`, workerID, j.ID); err != nil {
		return nil, err
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return &ClaimedJob{
		Job:             j,
		RunID:           j.RunID,
		ProjectID:       projectID,
		ScenarioName:    scenarioName,
		CommitSHA:       commitSHA,
		Seed:            seed,
		CancelRequested: cancelRequested,
		Config:          cfg,
	}, nil
}

// StartJob transitions a leased job to running strictly under its (lease_owner, lease_token, fence_token) fence.
// Lock order: test_runs before jobs (matches CancelRun/FailJob/ReapExpiredLeases).
func (s *Store) StartJob(ctx context.Context, j Job, leaseDur time.Duration) error {
	if j.LeaseOwner == nil || j.LeaseToken == nil {
		return ErrLeaseLost
	}
	if leaseDur <= 0 {
		leaseDur = DefaultLeaseDur
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var runStatus string
	var cancelRequested bool
	if err := tx.QueryRow(ctx, `SELECT status, cancel_requested FROM test_runs WHERE id = $1::uuid FOR UPDATE`, j.RunID).Scan(&runStatus, &cancelRequested); err != nil {
		return err
	}
	if cancelRequested || runStatus == RunCancelled {
		tag, err := tx.Exec(ctx, `
			UPDATE jobs
			SET status = 'cancelled',
			    lease_owner = NULL,
			    lease_token = NULL,
			    lease_expires_at = NULL,
			    fence_token = fence_token + 1,
			    last_error = 'cancelled before start',
			    updated_at = now()
			WHERE id = $1::uuid
			  AND status = 'leased'
			  AND lease_owner = $2
			  AND lease_token = $3::uuid
			  AND fence_token = $4
		`, j.ID, *j.LeaseOwner, *j.LeaseToken, j.FenceToken)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return ErrLeaseLost
		}
		if runStatus == RunQueued || runStatus == RunRunning {
			if _, err := tx.Exec(ctx, `UPDATE test_runs SET status = 'cancelled', finished_at = COALESCE(finished_at, now()) WHERE id = $1::uuid`, j.RunID); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `
			UPDATE workers
			SET status = CASE WHEN status = 'BUSY' THEN 'ONLINE' ELSE status END,
			    current_job_id = NULL,
			    last_heartbeat = now()
			WHERE id = $1 AND current_job_id = $2::uuid
		`, *j.LeaseOwner, j.ID); err != nil {
			return err
		}
		if err := tx.Commit(ctx); err != nil {
			return err
		}
		return ErrLeaseLost
	}

	tag, err := tx.Exec(ctx, `
		UPDATE jobs
		SET status = 'running',
		    lease_expires_at = now() + $5::interval,
		    updated_at = now()
		WHERE id = $1::uuid
		  AND status = 'leased'
		  AND lease_owner = $2
		  AND lease_token = $3::uuid
		  AND fence_token = $4
	`, j.ID, *j.LeaseOwner, *j.LeaseToken, j.FenceToken, msInterval(leaseDur))
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return ErrLeaseLost
	}

	if runStatus == RunQueued || runStatus == RunRunning {
		if _, err := tx.Exec(ctx, `
			UPDATE test_runs
			SET status = 'running',
			    started_at = COALESCE(started_at, now())
			WHERE id = $1::uuid
		`, j.RunID); err != nil {
			return err
		}
	}
	return tx.Commit(ctx)
}

// RenewLease extends a job's lease strictly under its fence and returns whether cancellation was requested.
func (s *Store) RenewLease(ctx context.Context, j Job, leaseDur time.Duration) (bool, error) {
	if j.LeaseOwner == nil || j.LeaseToken == nil {
		return false, ErrLeaseLost
	}
	if leaseDur <= 0 {
		leaseDur = DefaultLeaseDur
	}
	var cancelRequested bool
	err := s.pool.QueryRow(ctx, `
		UPDATE jobs j
		SET lease_expires_at = now() + $5::interval,
		    updated_at = now()
		FROM test_runs r
		WHERE j.id = $1::uuid
		  AND r.id = j.run_id
		  AND j.status IN ('leased', 'running')
		  AND j.lease_owner = $2
		  AND j.lease_token = $3::uuid
		  AND j.fence_token = $4
		RETURNING r.cancel_requested
	`, j.ID, *j.LeaseOwner, *j.LeaseToken, j.FenceToken, msInterval(leaseDur)).Scan(&cancelRequested)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return false, ErrLeaseLost
		}
		return false, err
	}
	if _, err := s.pool.Exec(ctx, `
		UPDATE workers
		SET status = CASE WHEN status = 'DRAINING' THEN 'DRAINING' ELSE 'BUSY' END,
		    current_job_id = $2::uuid,
		    last_heartbeat = now()
		WHERE id = $1
	`, *j.LeaseOwner, j.ID); err != nil {
		return cancelRequested, nil
	}
	return cancelRequested, nil
}

// CompleteJob atomically persists a finished run report and marks the job succeeded strictly under its fence.
// Lock order: test_runs before jobs.
// Note: an application invariant FAIL finishes with jobs.status = 'succeeded', test_runs.status = 'completed',
// and test_runs.verdict = 'FAIL'.
func (s *Store) CompleteJob(ctx context.Context, j Job, payload ReportPayload) error {
	if j.LeaseOwner == nil || j.LeaseToken == nil {
		return ErrLeaseLost
	}
	if payload.Report == nil {
		return fmt.Errorf("%w: report is required", ErrInvalidInput)
	}
	seenSeq := make(map[uint64]struct{}, len(payload.Report.Events))
	for _, ev := range payload.Report.Events {
		if ev.Sequence < 1 {
			return fmt.Errorf("%w: event sequence must be >= 1", ErrInvalidInput)
		}
		if _, dup := seenSeq[ev.Sequence]; dup {
			return fmt.Errorf("%w: duplicate event sequence %d", ErrInvalidInput, ev.Sequence)
		}
		seenSeq[ev.Sequence] = struct{}{}
	}
	for _, a := range payload.Artifacts {
		if len(a.SHA256) != 64 {
			return fmt.Errorf("%w: artifact sha256 must be 64 hex chars", ErrInvalidInput)
		}
	}

	sanitized := sanitizeReportForStorage(payload.Report)
	reportJSON, err := json.Marshal(sanitized)
	if err != nil {
		return fmt.Errorf("marshal sanitized report: %w", err)
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	// Lock test_runs before jobs to prevent lock-order deadlocks with CancelRun.
	var runIDLock string
	var cancelRequested bool
	var runStatus string
	if err := tx.QueryRow(ctx, `SELECT id::text, status, cancel_requested FROM test_runs WHERE id = $1::uuid FOR UPDATE`, j.RunID).Scan(&runIDLock, &runStatus, &cancelRequested); err != nil {
		return err
	}
	if cancelRequested || runStatus == RunCancelled {
		tag, err := tx.Exec(ctx, `
			UPDATE jobs
			SET status = 'cancelled',
			    lease_expires_at = NULL,
			    last_error = 'cancelled before completion',
			    updated_at = now()
			WHERE id = $1::uuid
			  AND status IN ('leased', 'running')
			  AND lease_owner = $2
			  AND lease_token = $3::uuid
			  AND fence_token = $4
		`, j.ID, *j.LeaseOwner, *j.LeaseToken, j.FenceToken)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return ErrLeaseLost
		}
		if _, err := tx.Exec(ctx, `
			UPDATE test_runs
			SET status = 'cancelled',
			    finished_at = COALESCE(finished_at, now())
			WHERE id = $1::uuid AND status IN ('queued', 'running')
		`, j.RunID); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE workers SET status = 'ONLINE', current_job_id = NULL, last_heartbeat = now() WHERE id = $1 AND current_job_id = $2::uuid`, *j.LeaseOwner, j.ID); err != nil {
			return err
		}
		if err := tx.Commit(ctx); err != nil {
			return err
		}
		return ErrLeaseLost
	}

	tag, err := tx.Exec(ctx, `
		UPDATE jobs
		SET status = 'succeeded',
		    lease_expires_at = NULL,
		    updated_at = now()
		WHERE id = $1::uuid
		  AND status IN ('leased', 'running')
		  AND lease_owner = $2
		  AND lease_token = $3::uuid
		  AND fence_token = $4
	`, j.ID, *j.LeaseOwner, *j.LeaseToken, j.FenceToken)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return ErrLeaseLost
	}

	verdict := string(sanitized.Verdict)
	if verdict == "" {
		verdict = string(domain.VerdictInconclusive)
	}
	exitCode := sanitized.ExitCode
	if _, err := tx.Exec(ctx, `
		UPDATE test_runs
		SET status = 'completed',
		    verdict = $2,
		    exit_code = $3,
		    seed = $4,
		    infra_error = $5,
		    result = $6::jsonb,
		    finished_at = now()
		WHERE id = $1::uuid
	`, j.RunID, verdict, exitCode, sanitized.Seed, sanitized.InfraError, string(reportJSON)); err != nil {
		return err
	}

	// Replace any partial rows from a previously reaped attempt inside this fenced tx.
	if _, err := tx.Exec(ctx, `DELETE FROM run_events WHERE run_id = $1::uuid`, j.RunID); err != nil {
		return err
	}
	for _, ev := range sanitized.Events {
		var parent any
		if ev.ParentEventID > 0 {
			parent = int64(ev.ParentEventID)
		}
		var payloadJSON any
		if len(ev.Payload) > 0 {
			payloadJSON = string(ev.Payload)
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO run_events (run_id, sequence_number, component, event_type, correlation_id, offset_ns, occurred_at, parent_event_id, payload)
			VALUES ($1::uuid, $2, $3, $4, $5, $6, $7, $8, $9::jsonb)
		`, j.RunID, int64(ev.Sequence), ev.Component, ev.Type, ev.CorrelationID, ev.OffsetNS, ev.OccurredAt, parent, payloadJSON); err != nil {
			return err
		}
	}

	if _, err := tx.Exec(ctx, `DELETE FROM invariant_results WHERE run_id = $1::uuid`, j.RunID); err != nil {
		return err
	}
	for _, inv := range sanitized.Invariants {
		var evJSON any
		if inv.Evidence != nil {
			b, mErr := json.Marshal(inv.Evidence)
			if mErr != nil {
				return fmt.Errorf("marshal invariant %q evidence: %w", inv.Name, mErr)
			}
			evJSON = string(b)
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO invariant_results (run_id, name, verdict, expected, actual, message, evidence, duration_ms)
			VALUES ($1::uuid, $2, $3, $4, $5, $6, $7::jsonb, $8)
		`, j.RunID, inv.Name, string(inv.Verdict), inv.Expected, inv.Actual, inv.Message, evJSON, max(int64(0), inv.DurationMS)); err != nil {
			return err
		}
	}

	if _, err := tx.Exec(ctx, `DELETE FROM artifacts WHERE run_id = $1::uuid`, j.RunID); err != nil {
		return err
	}
	for _, a := range payload.Artifacts {
		aid, err := NewUUID()
		if err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO artifacts (id, run_id, kind, filename, content_type, size_bytes, sha256, storage_path)
			VALUES ($1::uuid, $2::uuid, $3, $4, $5, $6, $7, $8)
		`, aid, j.RunID, a.Kind, a.Filename, a.ContentType, a.SizeBytes, a.SHA256, a.StoragePath); err != nil {
			return err
		}
	}

	if _, err := tx.Exec(ctx, `
		UPDATE workers
		SET completed_jobs = completed_jobs + 1,
		    current_job_id = NULL,
		    status = CASE WHEN status = 'BUSY' THEN 'ONLINE' ELSE status END,
		    last_heartbeat = now()
		WHERE id = $1
	`, *j.LeaseOwner); err != nil {
		return err
	}

	return tx.Commit(ctx)
}

// RequeueOnShutdown releases an active job during graceful worker SIGTERM without consuming
// an attempt or incrementing workers.failed_jobs. If cancel_requested is set, cancels cleanly.
func (s *Store) RequeueOnShutdown(ctx context.Context, j Job, reason string) error {
	if j.LeaseOwner == nil || j.LeaseToken == nil {
		return ErrLeaseLost
	}
	safeErr := truncate(redactErrorText(reason), maxStoredErrorBytes)

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var dbCancel bool
	if err := tx.QueryRow(ctx, `SELECT cancel_requested FROM test_runs WHERE id = $1::uuid FOR UPDATE`, j.RunID).Scan(&dbCancel); err != nil {
		return err
	}

	var shouldNotify bool
	if dbCancel {
		tag, err := tx.Exec(ctx, `
			UPDATE jobs
			SET status = 'cancelled', lease_owner = NULL, lease_token = NULL,
			    lease_expires_at = NULL, fence_token = fence_token + 1,
			    last_error = $5, updated_at = now()
			WHERE id = $1::uuid AND status IN ('leased', 'running')
			  AND lease_owner = $2 AND lease_token = $3::uuid AND fence_token = $4
		`, j.ID, *j.LeaseOwner, *j.LeaseToken, j.FenceToken, safeErr)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return ErrLeaseLost
		}
		if _, err := tx.Exec(ctx, `
			UPDATE test_runs SET status = 'cancelled', infra_error = $2, finished_at = now()
			WHERE id = $1::uuid
		`, j.RunID, safeErr); err != nil {
			return err
		}
	} else {
		tag, err := tx.Exec(ctx, `
			UPDATE jobs
			SET status = 'queued',
			    attempts = GREATEST(0, attempts - 1),
			    lease_owner = NULL,
			    lease_token = NULL,
			    lease_expires_at = NULL,
			    fence_token = fence_token + 1,
			    available_at = now(),
			    last_error = $5,
			    updated_at = now()
			WHERE id = $1::uuid AND status IN ('leased', 'running')
			  AND lease_owner = $2 AND lease_token = $3::uuid AND fence_token = $4
		`, j.ID, *j.LeaseOwner, *j.LeaseToken, j.FenceToken, safeErr)
		if err != nil {
			return err
		}
		if tag.RowsAffected() != 1 {
			return ErrLeaseLost
		}
		if _, err := tx.Exec(ctx, `UPDATE test_runs SET status = 'queued' WHERE id = $1::uuid`, j.RunID); err != nil {
			return err
		}
		shouldNotify = true
	}

	if _, err := tx.Exec(ctx, `
		UPDATE workers
		SET current_job_id = NULL,
		    status = CASE WHEN status = 'BUSY' THEN 'DRAINING' ELSE status END,
		    last_heartbeat = now()
		WHERE id = $1
	`, *j.LeaseOwner); err != nil {
		return err
	}

	if err := tx.Commit(ctx); err != nil {
		return err
	}
	if shouldNotify {
		_, _ = s.pool.Exec(ctx, `SELECT pg_notify($1, $2)`, NotifyChannel, j.ID)
	}
	return nil
}

// FailJob records an infrastructure failure or cancellation strictly under the job's fence.
// Lock order: test_runs before jobs. Does not increment failed_jobs on user cancellation.
func (s *Store) FailJob(ctx context.Context, j Job, errMsg string, terminal, cancelRequested bool, baseBackoff time.Duration) error {
	if j.LeaseOwner == nil || j.LeaseToken == nil {
		return ErrLeaseLost
	}
	safeErr := truncate(redactErrorText(errMsg), maxStoredErrorBytes)

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var dbCancel bool
	if err := tx.QueryRow(ctx, `SELECT cancel_requested FROM test_runs WHERE id = $1::uuid FOR UPDATE`, j.RunID).Scan(&dbCancel); err != nil {
		return err
	}

	var attempts, maxAttempts int
	err = tx.QueryRow(ctx, `
		SELECT attempts, max_attempts
		FROM jobs
		WHERE id = $1::uuid
		  AND status IN ('leased', 'running')
		  AND lease_owner = $2
		  AND lease_token = $3::uuid
		  AND fence_token = $4
		FOR UPDATE
	`, j.ID, *j.LeaseOwner, *j.LeaseToken, j.FenceToken).Scan(&attempts, &maxAttempts)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrLeaseLost
		}
		return err
	}

	cancelled := cancelRequested || dbCancel
	shouldNotify := false
	switch {
	case cancelled:
		if _, err := tx.Exec(ctx, `
			UPDATE jobs
			SET status = 'cancelled',
			    lease_owner = NULL, lease_token = NULL, lease_expires_at = NULL,
			    fence_token = fence_token + 1, last_error = $2, updated_at = now()
			WHERE id = $1::uuid
		`, j.ID, safeErr); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			UPDATE test_runs
			SET status = 'cancelled', infra_error = $2, finished_at = now()
			WHERE id = $1::uuid
		`, j.RunID, safeErr); err != nil {
			return err
		}
	case !terminal && attempts < maxAttempts:
		delay := RetryBackoff(attempts, baseBackoff, nil)
		if _, err := tx.Exec(ctx, `
			UPDATE jobs
			SET status = 'retry_wait',
			    lease_owner = NULL, lease_token = NULL, lease_expires_at = NULL,
			    fence_token = fence_token + 1,
			    available_at = now() + $2::interval,
			    last_error = $3, updated_at = now()
			WHERE id = $1::uuid
		`, j.ID, msInterval(delay), safeErr); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE test_runs SET status = 'queued' WHERE id = $1::uuid`, j.RunID); err != nil {
			return err
		}
		shouldNotify = true
	default:
		if _, err := tx.Exec(ctx, `
			UPDATE jobs
			SET status = 'failed',
			    lease_owner = NULL, lease_token = NULL, lease_expires_at = NULL,
			    fence_token = fence_token + 1, last_error = $2, updated_at = now()
			WHERE id = $1::uuid
		`, j.ID, safeErr); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			UPDATE test_runs
			SET status = 'failed', verdict = 'ERROR', exit_code = $2,
			    infra_error = $3, finished_at = now()
			WHERE id = $1::uuid
		`, j.RunID, domain.ExitInfraError, safeErr); err != nil {
			return err
		}
	}

	failInc := 1
	if cancelled {
		failInc = 0
	}
	if _, err := tx.Exec(ctx, `
		UPDATE workers
		SET failed_jobs = failed_jobs + $2,
		    current_job_id = NULL,
		    status = CASE WHEN status = 'BUSY' THEN 'ONLINE' ELSE status END,
		    last_heartbeat = now()
		WHERE id = $1
	`, *j.LeaseOwner, failInc); err != nil {
		return err
	}

	if err := tx.Commit(ctx); err != nil {
		return err
	}
	if shouldNotify {
		_, _ = s.pool.Exec(ctx, `SELECT pg_notify($1, $2)`, NotifyChannel, j.ID)
	}
	return nil
}

// ReapExpiredLeases recovers expired jobs using per-job transactions locking test_runs BEFORE jobs
// (matching CancelRun/StartJob/CompleteJob/FailJob) and bumping fence_token immediately on expiry.
func (s *Store) ReapExpiredLeases(ctx context.Context, baseBackoff time.Duration) (int, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id, run_id
		FROM jobs
		WHERE status IN ('leased', 'running')
		  AND lease_expires_at < now()
		ORDER BY lease_expires_at ASC
		LIMIT 100
	`)
	if err != nil {
		return 0, err
	}
	type candidate struct {
		jobID string
		runID string
	}
	var cands []candidate
	for rows.Next() {
		var c candidate
		if err := rows.Scan(&c.jobID, &c.runID); err != nil {
			rows.Close()
			return 0, err
		}
		cands = append(cands, c)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}

	reaped := 0
	for _, c := range cands {
		didReap, notify, err := s.reapOneExpired(ctx, c.jobID, c.runID, baseBackoff)
		if err != nil {
			return reaped, err
		}
		if didReap {
			reaped++
		}
		if notify {
			_, _ = s.pool.Exec(ctx, `SELECT pg_notify($1, $2)`, NotifyChannel, c.jobID)
		}
	}
	return reaped, nil
}

func (s *Store) reapOneExpired(ctx context.Context, jobID, runID string, baseBackoff time.Duration) (didReap, shouldNotify bool, err error) {
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return false, false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var cancelRequested bool
	if err := tx.QueryRow(ctx, `SELECT cancel_requested FROM test_runs WHERE id = $1::uuid FOR UPDATE`, runID).Scan(&cancelRequested); err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return false, false, nil
		}
		return false, false, err
	}

	var attempts, maxAttempts int
	var leaseOwner *string
	err = tx.QueryRow(ctx, `
		SELECT attempts, max_attempts, lease_owner
		FROM jobs
		WHERE id = $1::uuid
		  AND status IN ('leased', 'running')
		  AND lease_expires_at < now()
		FOR UPDATE SKIP LOCKED
	`, jobID).Scan(&attempts, &maxAttempts, &leaseOwner)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return false, false, nil
		}
		return false, false, err
	}

	switch {
	case cancelRequested:
		if _, err := tx.Exec(ctx, `
			UPDATE jobs
			SET status = 'cancelled', lease_owner = NULL, lease_token = NULL,
			    lease_expires_at = NULL, fence_token = fence_token + 1,
			    last_error = 'cancelled after lease expiry', updated_at = now()
			WHERE id = $1::uuid
		`, jobID); err != nil {
			return false, false, err
		}
		if _, err := tx.Exec(ctx, `
			UPDATE test_runs SET status = 'cancelled', finished_at = now() WHERE id = $1::uuid
		`, runID); err != nil {
			return false, false, err
		}
	case attempts < maxAttempts:
		delay := RetryBackoff(attempts, baseBackoff, nil)
		if _, err := tx.Exec(ctx, `
			UPDATE jobs
			SET status = 'retry_wait', lease_owner = NULL, lease_token = NULL,
			    lease_expires_at = NULL, fence_token = fence_token + 1,
			    available_at = now() + $2::interval,
			    last_error = 'lease expired; requeued by reaper', updated_at = now()
			WHERE id = $1::uuid
		`, jobID, msInterval(delay)); err != nil {
			return false, false, err
		}
		if _, err := tx.Exec(ctx, `UPDATE test_runs SET status = 'queued' WHERE id = $1::uuid`, runID); err != nil {
			return false, false, err
		}
		shouldNotify = true
	default:
		if _, err := tx.Exec(ctx, `
			UPDATE jobs
			SET status = 'failed', lease_owner = NULL, lease_token = NULL,
			    lease_expires_at = NULL, fence_token = fence_token + 1,
			    last_error = 'job exceeded max_attempts after lease expiry', updated_at = now()
			WHERE id = $1::uuid
		`, jobID); err != nil {
			return false, false, err
		}
		if _, err := tx.Exec(ctx, `
			UPDATE test_runs
			SET status = 'failed', verdict = 'ERROR', exit_code = $2,
			    infra_error = 'job exceeded max_attempts after lease expiry', finished_at = now()
			WHERE id = $1::uuid
		`, runID, domain.ExitInfraError); err != nil {
			return false, false, err
		}
	}

	if leaseOwner != nil {
		if _, err := tx.Exec(ctx, `
			UPDATE workers SET current_job_id = NULL WHERE id = $1 AND current_job_id = $2::uuid
		`, *leaseOwner, jobID); err != nil {
			return false, false, err
		}
	}

	if err := tx.Commit(ctx); err != nil {
		return false, false, err
	}
	return true, shouldNotify, nil
}

// QueueStats returns low-cardinality job counts grouped by status.
func (s *Store) QueueStats(ctx context.Context) (QueueStats, error) {
	rows, err := s.pool.Query(ctx, `SELECT status, COUNT(*) FROM jobs GROUP BY status`)
	if err != nil {
		return QueueStats{}, err
	}
	defer rows.Close()
	var st QueueStats
	for rows.Next() {
		var status string
		var cnt int64
		if err := rows.Scan(&status, &cnt); err != nil {
			return QueueStats{}, err
		}
		switch status {
		case JobQueued:
			st.Queued = cnt
		case JobRetryWait:
			st.RetryWait = cnt
		case JobLeased:
			st.Leased = cnt
		case JobRunning:
			st.Running = cnt
		case JobSucceeded:
			st.Succeeded = cnt
		case JobFailed:
			st.Failed = cnt
		case JobCancelled:
			st.Cancelled = cnt
		}
	}
	return st, rows.Err()
}

func sanitizeReportForStorage(rep *domain.RunReport) domain.RunReport {
	cp := *rep
	cp.InfraError = redactErrorText(rep.InfraError)
	if len(rep.Artifacts) > 0 {
		stripped := make([]string, 0, len(rep.Artifacts))
		for _, a := range rep.Artifacts {
			if base := filepath.Base(a); base != "" && base != "." && base != "/" {
				stripped = append(stripped, base)
			}
		}
		cp.Artifacts = stripped
	}
	if rep.Requests != nil {
		reqs := make([]domain.RequestRecord, len(rep.Requests))
		for i, r := range rep.Requests {
			rc := r
			rc.CorrelationID = redactErrorText(r.CorrelationID)
			rc.Path = telemetry.SanitizePath(r.Path)
			rc.IdempotencyKey = redactErrorText(r.IdempotencyKey)
			rc.Headers = telemetry.RedactHeaders(r.Headers)
			rc.Error = redactErrorText(r.Error)
			reqs[i] = rc
		}
		cp.Requests = reqs
	}
	if rep.Invariants != nil {
		invs := make([]domain.InvariantResult, len(rep.Invariants))
		for i, inv := range rep.Invariants {
			ic := inv
			ic.Expected = redactErrorText(inv.Expected)
			ic.Actual = redactErrorText(inv.Actual)
			ic.Message = redactErrorText(inv.Message)
			if inv.Evidence != nil {
				if red, ok := telemetry.RedactAny(inv.Evidence).(map[string]any); ok {
					ic.Evidence = red
				}
			}
			invs[i] = ic
		}
		cp.Invariants = invs
	}
	if rep.Events != nil {
		evs := make([]domain.Event, len(rep.Events))
		for i, ev := range rep.Events {
			ec := ev
			ec.CorrelationID = redactErrorText(ev.CorrelationID)
			if len(ev.Payload) > 0 {
				var decoded any
				dec := json.NewDecoder(bytes.NewReader(ev.Payload))
				dec.UseNumber()
				if err := dec.Decode(&decoded); err == nil {
					if b, err := json.Marshal(telemetry.RedactAny(decoded)); err == nil {
						ec.Payload = b
					}
				} else {
					ec.Payload = nil
				}
			}
			evs[i] = ec
		}
		cp.Events = evs
	}
	return cp
}

func truncate(s string, maxBytes int) string {
	if maxBytes <= 0 {
		return ""
	}
	if len(s) <= maxBytes {
		return s
	}
	end := maxBytes
	for end > 0 && !utf8.RuneStart(s[end]) {
		end--
	}
	return s[:end]
}
