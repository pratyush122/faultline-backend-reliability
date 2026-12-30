package queue

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/pratyush122/faultline-backend-reliability/internal/config"
	gh "github.com/pratyush122/faultline-backend-reliability/internal/github"
	"github.com/pratyush122/faultline-backend-reliability/internal/runner"
)

// GitHubInstallation links a GitHub repository to a Faultline project and optional default scenario.
type GitHubInstallation struct {
	ID           int64     `json:"id"`
	AccountLogin string    `json:"account_login"`
	Repository   string    `json:"repository"`
	ProjectID    string    `json:"project_id"`
	ScenarioID   *string   `json:"scenario_id,omitempty"`
	Status       string    `json:"status"`
	CreatedAt    time.Time `json:"created_at"`
	UpdatedAt    time.Time `json:"updated_at"`
}

// UpsertGitHubInstallationParams configures creation/update of a GitHub installation mapping.
type UpsertGitHubInstallationParams struct {
	ID           int64
	AccountLogin string
	Repository   string
	ProjectID    string
	ScenarioID   *string
	Status       string
}

// WebhookResult reports how a verified GitHub webhook delivery was handled.
type WebhookResult struct {
	DeliveryID    string `json:"delivery_id"`
	Status        string `json:"status"`
	Duplicate     bool   `json:"duplicate"`
	RunCreated    bool   `json:"run_created"`
	CancelledRuns int    `json:"cancelled_runs"`
	RunID         string `json:"run_id,omitempty"`
	JobID         string `json:"job_id,omitempty"`
}

// UpsertGitHubInstallation validates and persists a repository -> project/scenario link.
func (s *Store) UpsertGitHubInstallation(ctx context.Context, p UpsertGitHubInstallationParams) (*GitHubInstallation, error) {
	if p.ID <= 0 {
		return nil, fmt.Errorf("%w: installation id must be positive", ErrInvalidInput)
	}
	login := strings.TrimSpace(p.AccountLogin)
	if login == "" || len(login) > 100 {
		return nil, fmt.Errorf("%w: account_login must be 1..100 characters", ErrInvalidInput)
	}
	repo, err := gh.NormalizeRepo(p.Repository)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidInput, err)
	}
	pid, err := NormalizeUUID(p.ProjectID)
	if err != nil {
		return nil, fmt.Errorf("%w: project_id: %v", ErrInvalidInput, err)
	}
	var scenarioArg any
	if p.ScenarioID != nil && strings.TrimSpace(*p.ScenarioID) != "" {
		sid, err := NormalizeUUID(*p.ScenarioID)
		if err != nil {
			return nil, fmt.Errorf("%w: scenario_id: %v", ErrInvalidInput, err)
		}
		sc, err := s.GetScenario(ctx, sid)
		if err != nil {
			return nil, err
		}
		if sc.ProjectID != pid {
			return nil, fmt.Errorf("%w: scenario does not belong to project", ErrNotFound)
		}
		scenarioArg = sid
	}
	status := strings.TrimSpace(strings.ToLower(p.Status))
	if status == "" {
		status = "active"
	}
	if status != "active" && status != "suspended" {
		return nil, fmt.Errorf("%w: status must be active or suspended", ErrInvalidInput)
	}

	var inst GitHubInstallation
	err = s.pool.QueryRow(ctx, `
		INSERT INTO github_installations (id, account_login, repository, project_id, scenario_id, status)
		VALUES ($1, $2, $3, $4::uuid, $5::uuid, $6)
		ON CONFLICT (id) DO UPDATE SET
			account_login = EXCLUDED.account_login,
			repository = EXCLUDED.repository,
			project_id = EXCLUDED.project_id,
			scenario_id = EXCLUDED.scenario_id,
			status = EXCLUDED.status,
			updated_at = now()
		RETURNING id, account_login, repository, project_id, scenario_id::text, status, created_at, updated_at
	`, p.ID, login, repo, pid, scenarioArg, status).Scan(
		&inst.ID, &inst.AccountLogin, &inst.Repository, &inst.ProjectID, &inst.ScenarioID, &inst.Status, &inst.CreatedAt, &inst.UpdatedAt,
	)
	if err != nil {
		if isForeignKeyViolation(err) {
			return nil, ErrNotFound
		}
		if isUniqueViolation(err) {
			return nil, fmt.Errorf("%w: repository %q is already mapped to another installation", ErrConflict, repo)
		}
		return nil, err
	}
	return &inst, nil
}

// ListGitHubInstallations returns all configured GitHub repository links.
func (s *Store) ListGitHubInstallations(ctx context.Context) ([]GitHubInstallation, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id, account_login, repository, project_id, scenario_id::text, status, created_at, updated_at
		FROM github_installations
		ORDER BY id ASC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]GitHubInstallation, 0)
	for rows.Next() {
		var inst GitHubInstallation
		if err := rows.Scan(&inst.ID, &inst.AccountLogin, &inst.Repository, &inst.ProjectID, &inst.ScenarioID, &inst.Status, &inst.CreatedAt, &inst.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, inst)
	}
	return out, rows.Err()
}

// SyncGitHubInstallation refreshes an installation's updated_at timestamp.
func (s *Store) SyncGitHubInstallation(ctx context.Context, id int64) (*GitHubInstallation, error) {
	if id <= 0 {
		return nil, fmt.Errorf("%w: installation id must be positive", ErrInvalidInput)
	}
	var inst GitHubInstallation
	err := s.pool.QueryRow(ctx, `
		UPDATE github_installations
		SET updated_at = now()
		WHERE id = $1
		RETURNING id, account_login, repository, project_id, scenario_id::text, status, created_at, updated_at
	`, id).Scan(
		&inst.ID, &inst.AccountLogin, &inst.Repository, &inst.ProjectID, &inst.ScenarioID, &inst.Status, &inst.CreatedAt, &inst.UpdatedAt,
	)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	return &inst, nil
}

// ProcessGitHubWebhook atomically deduplicates a delivery ID, serializes concurrent PR events
// per (repository, pr_number), cancels obsolete PR runs, and enqueues a new immutable-SHA run
// when applicable. Forks are ignored by default.
func (s *Store) ProcessGitHubWebhook(ctx context.Context, deliveryID, payloadSHA string, ev *gh.ParsedEvent) (*WebhookResult, error) {
	did, err := gh.ValidateDeliveryID(deliveryID)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidInput, err)
	}
	if ev == nil {
		return nil, fmt.Errorf("%w: parsed event is required", ErrInvalidInput)
	}
	if len(payloadSHA) != 64 {
		return nil, fmt.Errorf("%w: payloadSHA must be 64 hex chars", ErrInvalidInput)
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var prNumArg any
	if ev.PRNumber > 0 {
		prNumArg = ev.PRNumber
	}

	var insertedID string
	err = tx.QueryRow(ctx, `
		INSERT INTO webhook_deliveries (delivery_id, event_type, action, repository, pr_number, commit_sha, payload_sha256, status)
		VALUES ($1, $2, $3, $4, $5, $6, $7, 'received')
		ON CONFLICT (delivery_id) DO NOTHING
		RETURNING delivery_id
	`, did, ev.EventType, ev.Action, ev.Repository, prNumArg, ev.CommitSHA, payloadSHA).Scan(&insertedID)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return &WebhookResult{DeliveryID: did, Status: "duplicate", Duplicate: true}, nil
		}
		return nil, err
	}

	res := &WebhookResult{DeliveryID: did, Status: "ignored"}

	if ev.Ignored {
		if _, err := tx.Exec(ctx, `UPDATE webhook_deliveries SET status = 'ignored' WHERE delivery_id = $1`, did); err != nil {
			return nil, err
		}
		return res, tx.Commit(ctx)
	}

	if ev.EventType == "ping" {
		res.Status = "processed"
		if _, err := tx.Exec(ctx, `UPDATE webhook_deliveries SET status = 'processed' WHERE delivery_id = $1`, did); err != nil {
			return nil, err
		}
		return res, tx.Commit(ctx)
	}

	// Serialize concurrent pull_request events for the same (repo, pr_number) so
	// synchronize + closed cannot race under READ COMMITTED.
	if ev.Repository != "" && ev.PRNumber > 0 {
		lockKey := ev.Repository + ":" + strconv.Itoa(ev.PRNumber)
		if _, err := tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1, 0))`, lockKey); err != nil {
			return nil, err
		}
	}

	// pull_request event handling.
	if ev.Action == "closed" {
		cancelled, err := cancelPRRunsTx(ctx, tx, ev.Repository, ev.PRNumber, "")
		if err != nil {
			return nil, err
		}
		res.CancelledRuns = cancelled
		res.Status = "processed"
		if _, err := tx.Exec(ctx, `UPDATE webhook_deliveries SET status = 'processed' WHERE delivery_id = $1`, did); err != nil {
			return nil, err
		}
		return res, tx.Commit(ctx)
	}

	// Refuse auto-triggering runs from untrusted fork PRs.
	if ev.IsFork {
		if _, err := tx.Exec(ctx, `UPDATE webhook_deliveries SET status = 'ignored' WHERE delivery_id = $1`, did); err != nil {
			return nil, err
		}
		return res, tx.Commit(ctx)
	}

	var inst GitHubInstallation
	err = tx.QueryRow(ctx, `
		SELECT id, account_login, repository, project_id, scenario_id::text, status
		FROM github_installations
		WHERE repository = $1 AND status = 'active'
	`, ev.Repository).Scan(&inst.ID, &inst.AccountLogin, &inst.Repository, &inst.ProjectID, &inst.ScenarioID, &inst.Status)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			if _, uErr := tx.Exec(ctx, `UPDATE webhook_deliveries SET status = 'ignored' WHERE delivery_id = $1`, did); uErr != nil {
				return nil, uErr
			}
			return res, tx.Commit(ctx)
		}
		return nil, err
	}
	if inst.ScenarioID == nil || *inst.ScenarioID == "" {
		if _, uErr := tx.Exec(ctx, `UPDATE webhook_deliveries SET status = 'ignored' WHERE delivery_id = $1`, did); uErr != nil {
			return nil, uErr
		}
		return res, tx.Commit(ctx)
	}

	var scCfgRaw json.RawMessage
	err = tx.QueryRow(ctx, `
		SELECT config FROM scenarios WHERE id = $1::uuid AND project_id = $2::uuid
	`, *inst.ScenarioID, inst.ProjectID).Scan(&scCfgRaw)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			if _, uErr := tx.Exec(ctx, `UPDATE webhook_deliveries SET status = 'ignored' WHERE delivery_id = $1`, did); uErr != nil {
				return nil, uErr
			}
			return res, tx.Commit(ctx)
		}
		return nil, err
	}
	var cfg config.Config
	if err := json.Unmarshal(scCfgRaw, &cfg); err != nil {
		return nil, fmt.Errorf("decode installation scenario config: %w", err)
	}
	if err := config.Validate(&cfg); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidInput, err)
	}
	if err := runner.ValidateExecutionSupport(&cfg); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidInput, err)
	}
	if err := rejectSensitiveConfigSecrets(&cfg); err != nil {
		return nil, err
	}

	// Cancel obsolete runs for previous SHAs on this PR before queueing the new SHA.
	cancelled, err := cancelPRRunsTx(ctx, tx, ev.Repository, ev.PRNumber, ev.CommitSHA)
	if err != nil {
		return nil, err
	}
	res.CancelledRuns = cancelled

	repoSum := sha256.Sum256([]byte(ev.Repository))
	repoTag := hex.EncodeToString(repoSum[:])[:12]
	// Max length: 6 + 12 + 1 + 10 + 1 + 40 + 1 + 36 = 107 <= 128 chars.
	idemKey := fmt.Sprintf("gh-pr-%s-%d-%s-%s", repoTag, ev.PRNumber, ev.CommitSHA, *inst.ScenarioID)
	var seed int64
	if cfg.Scenario.Seed != nil {
		seed = *cfg.Scenario.Seed
	}
	cfgJSON, err := json.Marshal(cfg)
	if err != nil {
		return nil, err
	}
	fp := runFingerprint(inst.ProjectID, *inst.ScenarioID, cfg.Scenario.Name, ev.CommitSHA, seed, 0, DefaultMaxAttempts, cfgJSON)

	newRunID, err := NewUUID()
	if err != nil {
		return nil, err
	}
	newJobID, err := NewUUID()
	if err != nil {
		return nil, err
	}

	var runID string
	var notifyJobID string
	err = tx.QueryRow(ctx, `
		INSERT INTO test_runs (id, project_id, scenario_id, commit_sha, scenario_name, scenario_type, idempotency_key, request_fingerprint, config, status, seed)
		VALUES ($1::uuid, $2::uuid, $3::uuid, $4, $5, $6, $7, $8, $9::jsonb, 'queued', $10)
		ON CONFLICT (project_id, idempotency_key) WHERE idempotency_key IS NOT NULL DO NOTHING
		RETURNING id
	`, newRunID, inst.ProjectID, *inst.ScenarioID, ev.CommitSHA, cfg.Scenario.Name, cfg.Scenario.Type, idemKey, fp, string(cfgJSON), seed).Scan(&runID)
	if err != nil {
		if !errors.Is(err, pgx.ErrNoRows) {
			return nil, err
		}
		var existingFP string
		if err := tx.QueryRow(ctx, `
			SELECT id, request_fingerprint FROM test_runs WHERE project_id = $1::uuid AND idempotency_key = $2
		`, inst.ProjectID, idemKey).Scan(&runID, &existingFP); err != nil {
			return nil, err
		}
		if existingFP != fp {
			return nil, fmt.Errorf("%w: webhook idempotency key reused with different scenario config", ErrConflict)
		}
	} else {
		if _, err := tx.Exec(ctx, `
			INSERT INTO jobs (id, run_id, status, priority, max_attempts)
			VALUES ($1::uuid, $2::uuid, 'queued', 0, $3)
		`, newJobID, runID, DefaultMaxAttempts); err != nil {
			return nil, err
		}
		if _, err := tx.Exec(ctx, `
			INSERT INTO github_pr_runs (run_id, repository, pr_number, commit_sha)
			VALUES ($1::uuid, $2, $3, $4)
			ON CONFLICT (run_id) DO NOTHING
		`, runID, ev.Repository, ev.PRNumber, ev.CommitSHA); err != nil {
			return nil, err
		}
		notifyJobID = newJobID
	}

	if _, err := tx.Exec(ctx, `
		UPDATE webhook_deliveries SET status = 'processed', run_id = $2::uuid WHERE delivery_id = $1
	`, did, runID); err != nil {
		return nil, err
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	if notifyJobID != "" {
		_, _ = s.pool.Exec(ctx, `SELECT pg_notify($1, $2)`, NotifyChannel, notifyJobID)
		res.JobID = notifyJobID
		res.RunCreated = true
	}
	res.RunID = runID
	res.Status = "processed"
	return res, nil
}

// cancelPRRunsTx locks matching test_runs in ID order before updating jobs, preserving Phase 9 lock ordering.
func cancelPRRunsTx(ctx context.Context, tx pgx.Tx, repo string, prNumber int, keepSHA string) (int, error) {
	rows, err := tx.Query(ctx, `
		SELECT r.id, r.status
		FROM github_pr_runs p
		JOIN test_runs r ON r.id = p.run_id
		WHERE p.repository = $1
		  AND p.pr_number = $2
		  AND ($3 = '' OR p.commit_sha <> $3)
		  AND r.status IN ('queued', 'running')
		ORDER BY r.id
		FOR UPDATE OF r
	`, repo, prNumber, keepSHA)
	if err != nil {
		return 0, err
	}
	type target struct {
		id     string
		status string
	}
	var targets []target
	for rows.Next() {
		var t target
		if err := rows.Scan(&t.id, &t.status); err != nil {
			rows.Close()
			return 0, err
		}
		targets = append(targets, t)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return 0, err
	}

	for _, t := range targets {
		if _, err := tx.Exec(ctx, `UPDATE test_runs SET cancel_requested = TRUE WHERE id = $1::uuid`, t.id); err != nil {
			return 0, err
		}
		tag, err := tx.Exec(ctx, `
			UPDATE jobs
			SET status = 'cancelled',
			    fence_token = fence_token + 1,
			    last_error = 'superseded by pull request update',
			    updated_at = now()
			WHERE run_id = $1::uuid AND status IN ('queued', 'retry_wait')
		`, t.id)
		if err != nil {
			return 0, err
		}
		if tag.RowsAffected() > 0 && t.status == RunQueued {
			if _, err := tx.Exec(ctx, `
				UPDATE test_runs SET status = 'cancelled', finished_at = now() WHERE id = $1::uuid
			`, t.id); err != nil {
				return 0, err
			}
		}
	}
	return len(targets), nil
}
