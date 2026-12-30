package queue

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/url"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/pratyush122/faultline-backend-reliability/internal/config"
	"github.com/pratyush122/faultline-backend-reliability/internal/domain"
	"github.com/pratyush122/faultline-backend-reliability/internal/telemetry"
)

var nameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{1,62}$`)

func normalizePagination(limit, offset int) (int, int) {
	if limit <= 0 {
		limit = DefaultPageLimit
	}
	if limit > MaxPageLimit {
		limit = MaxPageLimit
	}
	if offset < 0 {
		offset = 0
	}
	return limit, offset
}

func isUniqueViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23505"
}

func isForeignKeyViolation(err error) bool {
	var pgErr *pgconn.PgError
	return errors.As(err, &pgErr) && pgErr.Code == "23503"
}

func isJSONNull(raw json.RawMessage) bool {
	return bytes.Equal(bytes.TrimSpace(raw), []byte("null"))
}

// ValidateNoConfigSecrets rejects plaintext credentials inside scenario configs (headers, nested body maps/slices, path queries).
func ValidateNoConfigSecrets(cfg *config.Config) error {
	return rejectSensitiveConfigSecrets(cfg)
}

func rejectSensitiveConfigSecrets(cfg *config.Config) error {
	if cfg == nil {
		return nil
	}
	if p := cfg.Scenario.Request.Path; p != "" {
		if u, err := url.Parse(p); err == nil {
			for k, vals := range u.Query() {
				if telemetry.IsSensitiveKey(k) {
					for _, v := range vals {
						if strings.TrimSpace(v) != "" && v != telemetry.RedactedValue {
							return fmt.Errorf("%w: sensitive query parameter %q must not contain a literal secret", ErrInvalidInput, k)
						}
					}
				}
			}
		}
		if telemetry.RedactDSN(p) != p {
			return fmt.Errorf("%w: request.path must not contain embedded credentials or bearer tokens", ErrInvalidInput)
		}
	}
	for k, v := range cfg.Scenario.Request.Headers {
		if telemetry.IsSensitiveKey(k) && strings.TrimSpace(v) != "" && v != telemetry.RedactedValue {
			return fmt.Errorf("%w: sensitive header %q must not contain a literal secret", ErrInvalidInput, k)
		}
		if telemetry.RedactDSN(v) != v {
			return fmt.Errorf("%w: header %q must not contain embedded credentials or bearer tokens", ErrInvalidInput, k)
		}
	}
	return scanSensitiveAny(cfg.Scenario.Request.Body, "")
}

func scanSensitiveAny(v any, key string) error {
	if key != "" && telemetry.IsSensitiveKey(key) {
		switch t := v.(type) {
		case nil:
		case string:
			if strings.TrimSpace(t) != "" && t != telemetry.RedactedValue {
				return fmt.Errorf("%w: sensitive field %q must not contain a literal secret", ErrInvalidInput, key)
			}
		case bool, float64, int, int64, json.Number:
			return fmt.Errorf("%w: sensitive field %q must not contain a literal secret", ErrInvalidInput, key)
		}
	}
	switch t := v.(type) {
	case string:
		if telemetry.RedactDSN(t) != t {
			return fmt.Errorf("%w: field %q must not contain embedded credentials or bearer tokens", ErrInvalidInput, key)
		}
	case map[string]any:
		for k, val := range t {
			if err := scanSensitiveAny(val, k); err != nil {
				return err
			}
		}
	case []any:
		for _, item := range t {
			if err := scanSensitiveAny(item, key); err != nil {
				return err
			}
		}
	}
	return nil
}

func validateProjectRepoAndConfig(repoURL string, cfg json.RawMessage) error {
	if trimmed := strings.TrimSpace(repoURL); trimmed != "" {
		u, err := url.Parse(trimmed)
		if err != nil {
			return fmt.Errorf("%w: invalid repository_url", ErrInvalidInput)
		}
		if u.User != nil {
			return fmt.Errorf("%w: repository_url must not contain embedded credentials", ErrInvalidInput)
		}
	}
	var obj map[string]any
	if err := json.Unmarshal(cfg, &obj); err != nil || obj == nil {
		return fmt.Errorf("%w: project config must be a JSON object", ErrInvalidInput)
	}
	return scanSensitiveAny(obj, "")
}

// CreateProject persists a new project with a validated slug name.
func (s *Store) CreateProject(ctx context.Context, name, repoURL, defaultBranch string, cfg json.RawMessage) (*Project, error) {
	name = strings.TrimSpace(name)
	if !nameRe.MatchString(name) {
		return nil, fmt.Errorf("%w: project name must match ^[a-z0-9][a-z0-9-]{1,62}$", ErrInvalidInput)
	}
	defaultBranch = strings.TrimSpace(defaultBranch)
	if defaultBranch == "" {
		defaultBranch = "main"
	}
	if len(defaultBranch) > 255 {
		return nil, fmt.Errorf("%w: default_branch exceeds 255 characters", ErrInvalidInput)
	}
	if len(cfg) == 0 || isJSONNull(cfg) {
		cfg = json.RawMessage(`{}`)
	}
	if !json.Valid(cfg) {
		return nil, fmt.Errorf("%w: project config must be valid JSON", ErrInvalidInput)
	}
	if err := validateProjectRepoAndConfig(repoURL, cfg); err != nil {
		return nil, err
	}
	id, err := NewUUID()
	if err != nil {
		return nil, err
	}
	var p Project
	err = s.pool.QueryRow(ctx, `
		INSERT INTO projects (id, name, repository_url, default_branch, config)
		VALUES ($1::uuid, $2, $3, $4, $5::jsonb)
		RETURNING id, name, repository_url, default_branch, config, created_at, updated_at
	`, id, name, strings.TrimSpace(repoURL), defaultBranch, string(cfg)).Scan(
		&p.ID, &p.Name, &p.RepositoryURL, &p.DefaultBranch, &p.Config, &p.CreatedAt, &p.UpdatedAt,
	)
	if err != nil {
		if isUniqueViolation(err) {
			return nil, fmt.Errorf("%w: project %q already exists", ErrConflict, name)
		}
		return nil, err
	}
	return &p, nil
}

func (s *Store) ListProjects(ctx context.Context, limit, offset int) ([]Project, error) {
	limit, offset = normalizePagination(limit, offset)
	rows, err := s.pool.Query(ctx, `
		SELECT id, name, repository_url, default_branch, config, created_at, updated_at
		FROM projects
		ORDER BY created_at DESC, id DESC
		LIMIT $1 OFFSET $2
	`, limit, offset)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]Project, 0)
	for rows.Next() {
		var p Project
		if err := rows.Scan(&p.ID, &p.Name, &p.RepositoryURL, &p.DefaultBranch, &p.Config, &p.CreatedAt, &p.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

func (s *Store) GetProject(ctx context.Context, id string) (*Project, error) {
	uid, err := NormalizeUUID(id)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidInput, err)
	}
	var p Project
	err = s.pool.QueryRow(ctx, `
		SELECT id, name, repository_url, default_branch, config, created_at, updated_at
		FROM projects WHERE id = $1::uuid
	`, uid).Scan(&p.ID, &p.Name, &p.RepositoryURL, &p.DefaultBranch, &p.Config, &p.CreatedAt, &p.UpdatedAt)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	return &p, nil
}

func (s *Store) UpdateProject(ctx context.Context, id string, repoURL, defaultBranch *string, cfg json.RawMessage) (*Project, error) {
	uid, err := NormalizeUUID(id)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidInput, err)
	}
	if len(cfg) > 0 && (isJSONNull(cfg) || !json.Valid(cfg)) {
		return nil, fmt.Errorf("%w: project config must be a non-null valid JSON value", ErrInvalidInput)
	}
	var rURL, branch any
	if repoURL != nil {
		if err := validateProjectRepoAndConfig(*repoURL, json.RawMessage(`{}`)); err != nil {
			return nil, err
		}
		rURL = strings.TrimSpace(*repoURL)
	}
	if defaultBranch != nil {
		b := strings.TrimSpace(*defaultBranch)
		if b == "" || len(b) > 255 {
			return nil, fmt.Errorf("%w: default_branch must be 1..255 characters", ErrInvalidInput)
		}
		branch = b
	}
	var cfgArg any
	if len(cfg) > 0 {
		if err := validateProjectRepoAndConfig("", cfg); err != nil {
			return nil, err
		}
		cfgArg = string(cfg)
	}
	var p Project
	err = s.pool.QueryRow(ctx, `
		UPDATE projects
		SET repository_url = COALESCE($2, repository_url),
		    default_branch = COALESCE($3, default_branch),
		    config = COALESCE($4::jsonb, config),
		    updated_at = now()
		WHERE id = $1::uuid
		RETURNING id, name, repository_url, default_branch, config, created_at, updated_at
	`, uid, rURL, branch, cfgArg).Scan(&p.ID, &p.Name, &p.RepositoryURL, &p.DefaultBranch, &p.Config, &p.CreatedAt, &p.UpdatedAt)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	return &p, nil
}

func (s *Store) DeleteProject(ctx context.Context, id string) error {
	uid, err := NormalizeUUID(id)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidInput, err)
	}
	tag, err := s.pool.Exec(ctx, `DELETE FROM projects WHERE id = $1::uuid`, uid)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Store) CreateScenario(ctx context.Context, projectID string, cfg config.Config) (*Scenario, error) {
	pid, err := NormalizeUUID(projectID)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidInput, err)
	}
	if err := config.Validate(&cfg); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidInput, err)
	}
	if err := rejectSensitiveConfigSecrets(&cfg); err != nil {
		return nil, err
	}
	cfgJSON, err := json.Marshal(cfg)
	if err != nil {
		return nil, err
	}
	id, err := NewUUID()
	if err != nil {
		return nil, err
	}
	var sc Scenario
	err = s.pool.QueryRow(ctx, `
		INSERT INTO scenarios (id, project_id, name, type, config)
		VALUES ($1::uuid, $2::uuid, $3, $4, $5::jsonb)
		RETURNING id, project_id, name, type, config, created_at, updated_at
	`, id, pid, cfg.Scenario.Name, cfg.Scenario.Type, string(cfgJSON)).Scan(
		&sc.ID, &sc.ProjectID, &sc.Name, &sc.Type, &sc.Config, &sc.CreatedAt, &sc.UpdatedAt,
	)
	if err != nil {
		if isUniqueViolation(err) {
			return nil, fmt.Errorf("%w: scenario %q already exists in project", ErrConflict, cfg.Scenario.Name)
		}
		if isForeignKeyViolation(err) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	return &sc, nil
}

func (s *Store) ListScenarios(ctx context.Context, projectID string, limit, offset int) ([]Scenario, error) {
	pid, err := NormalizeUUID(projectID)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidInput, err)
	}
	limit, offset = normalizePagination(limit, offset)
	rows, err := s.pool.Query(ctx, `
		SELECT id, project_id, name, type, config, created_at, updated_at
		FROM scenarios
		WHERE project_id = $1::uuid
		ORDER BY created_at DESC, id DESC
		LIMIT $2 OFFSET $3
	`, pid, limit, offset)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]Scenario, 0)
	for rows.Next() {
		var sc Scenario
		if err := rows.Scan(&sc.ID, &sc.ProjectID, &sc.Name, &sc.Type, &sc.Config, &sc.CreatedAt, &sc.UpdatedAt); err != nil {
			return nil, err
		}
		out = append(out, sc)
	}
	return out, rows.Err()
}

func (s *Store) GetScenario(ctx context.Context, id string) (*Scenario, error) {
	uid, err := NormalizeUUID(id)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidInput, err)
	}
	var sc Scenario
	err = s.pool.QueryRow(ctx, `
		SELECT id, project_id, name, type, config, created_at, updated_at
		FROM scenarios WHERE id = $1::uuid
	`, uid).Scan(&sc.ID, &sc.ProjectID, &sc.Name, &sc.Type, &sc.Config, &sc.CreatedAt, &sc.UpdatedAt)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	return &sc, nil
}

func (s *Store) UpdateScenario(ctx context.Context, id string, cfg config.Config) (*Scenario, error) {
	uid, err := NormalizeUUID(id)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidInput, err)
	}
	if err := config.Validate(&cfg); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidInput, err)
	}
	if err := rejectSensitiveConfigSecrets(&cfg); err != nil {
		return nil, err
	}
	cfgJSON, err := json.Marshal(cfg)
	if err != nil {
		return nil, err
	}
	var sc Scenario
	err = s.pool.QueryRow(ctx, `
		UPDATE scenarios
		SET name = $2, type = $3, config = $4::jsonb, updated_at = now()
		WHERE id = $1::uuid
		RETURNING id, project_id, name, type, config, created_at, updated_at
	`, uid, cfg.Scenario.Name, cfg.Scenario.Type, string(cfgJSON)).Scan(
		&sc.ID, &sc.ProjectID, &sc.Name, &sc.Type, &sc.Config, &sc.CreatedAt, &sc.UpdatedAt,
	)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrNotFound
		}
		if isUniqueViolation(err) {
			return nil, fmt.Errorf("%w: scenario name %q already exists in project", ErrConflict, cfg.Scenario.Name)
		}
		return nil, err
	}
	return &sc, nil
}

func (s *Store) DeleteScenario(ctx context.Context, id string) error {
	uid, err := NormalizeUUID(id)
	if err != nil {
		return fmt.Errorf("%w: %v", ErrInvalidInput, err)
	}
	tag, err := s.pool.Exec(ctx, `DELETE FROM scenarios WHERE id = $1::uuid`, uid)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		return ErrNotFound
	}
	return nil
}

// CreateRun atomically creates a test_run + durable queued job, enforcing idempotency_key
// uniqueness per project and rejecting payload mismatches (incl. scenario_id, priority, max_attempts) with ErrConflict.
func (s *Store) CreateRun(ctx context.Context, p CreateRunParams) (run *TestRun, job *Job, replayed bool, err error) {
	pid, err := NormalizeUUID(p.ProjectID)
	if err != nil {
		return nil, nil, false, fmt.Errorf("%w: %v", ErrInvalidInput, err)
	}
	if err := config.Validate(&p.Config); err != nil {
		return nil, nil, false, fmt.Errorf("%w: %v", ErrInvalidInput, err)
	}
	if err := rejectSensitiveConfigSecrets(&p.Config); err != nil {
		return nil, nil, false, err
	}
	var scenarioIDArg any
	var normScenarioID string
	if p.ScenarioID != nil && *p.ScenarioID != "" {
		sid, err := NormalizeUUID(*p.ScenarioID)
		if err != nil {
			return nil, nil, false, fmt.Errorf("%w: scenario_id: %v", ErrInvalidInput, err)
		}
		normScenarioID = sid
		scenarioIDArg = sid
	}
	idemKey := strings.TrimSpace(p.IdempotencyKey)
	if len(idemKey) > 128 {
		return nil, nil, false, fmt.Errorf("%w: idempotency_key exceeds 128 characters", ErrInvalidInput)
	}
	var idemArg any
	if idemKey != "" {
		idemArg = idemKey
	}
	commitSHA := strings.TrimSpace(p.CommitSHA)
	if len(commitSHA) > 64 {
		return nil, nil, false, fmt.Errorf("%w: commit_sha exceeds 64 characters", ErrInvalidInput)
	}
	if p.Priority < -100 || p.Priority > 100 {
		return nil, nil, false, fmt.Errorf("%w: priority must be in [-100, 100]", ErrInvalidInput)
	}
	maxAttempts := p.MaxAttempts
	if maxAttempts == 0 {
		maxAttempts = DefaultMaxAttempts
	}
	if maxAttempts < 1 || maxAttempts > 10 {
		return nil, nil, false, fmt.Errorf("%w: max_attempts must be in [1, 10]", ErrInvalidInput)
	}

	var seed int64
	if p.Seed != nil {
		seed = *p.Seed
	} else if p.Config.Scenario.Seed != nil {
		seed = *p.Config.Scenario.Seed
	}

	cfgJSON, err := json.Marshal(p.Config)
	if err != nil {
		return nil, nil, false, err
	}
	fp := runFingerprint(pid, normScenarioID, p.Config.Scenario.Name, commitSHA, seed, p.Priority, maxAttempts, cfgJSON)

	runID, err := NewUUID()
	if err != nil {
		return nil, nil, false, err
	}
	jobID, err := NewUUID()
	if err != nil {
		return nil, nil, false, err
	}

	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, nil, false, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var r TestRun
	err = tx.QueryRow(ctx, `
		INSERT INTO test_runs (id, project_id, scenario_id, commit_sha, scenario_name, scenario_type, idempotency_key, request_fingerprint, config, status, seed)
		VALUES ($1::uuid, $2::uuid, $3::uuid, $4, $5, $6, $7, $8, $9::jsonb, 'queued', $10)
		ON CONFLICT (project_id, idempotency_key) WHERE idempotency_key IS NOT NULL DO NOTHING
		RETURNING id, project_id, scenario_id::text, commit_sha, scenario_name, scenario_type, idempotency_key,
		          config, status, verdict, exit_code, seed, infra_error, cancel_requested, result,
		          started_at, finished_at, created_at
	`, runID, pid, scenarioIDArg, commitSHA, p.Config.Scenario.Name, p.Config.Scenario.Type, idemArg, fp, string(cfgJSON), seed).Scan(
		&r.ID, &r.ProjectID, &r.ScenarioID, &r.CommitSHA, &r.ScenarioName, &r.ScenarioType, &r.IdempotencyKey,
		&r.Config, &r.Status, &r.Verdict, &r.ExitCode, &r.Seed, &r.InfraError, &r.CancelRequested, &r.Result,
		&r.StartedAt, &r.FinishedAt, &r.CreatedAt,
	)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) && idemKey != "" {
			var existingFP string
			err = tx.QueryRow(ctx, `
				SELECT id, project_id, scenario_id::text, commit_sha, scenario_name, scenario_type, idempotency_key,
				       request_fingerprint, config, status, verdict, exit_code, seed, infra_error, cancel_requested, result,
				       started_at, finished_at, created_at
				FROM test_runs
				WHERE project_id = $1::uuid AND idempotency_key = $2
			`, pid, idemKey).Scan(
				&r.ID, &r.ProjectID, &r.ScenarioID, &r.CommitSHA, &r.ScenarioName, &r.ScenarioType, &r.IdempotencyKey,
				&existingFP, &r.Config, &r.Status, &r.Verdict, &r.ExitCode, &r.Seed, &r.InfraError, &r.CancelRequested, &r.Result,
				&r.StartedAt, &r.FinishedAt, &r.CreatedAt,
			)
			if err != nil {
				return nil, nil, false, err
			}
			if existingFP != fp {
				return nil, nil, false, fmt.Errorf("%w: idempotency_key reused with different run payload", ErrConflict)
			}
			return &r, nil, true, nil
		}
		if isForeignKeyViolation(err) {
			return nil, nil, false, ErrNotFound
		}
		return nil, nil, false, err
	}

	var j Job
	err = tx.QueryRow(ctx, `
		INSERT INTO jobs (id, run_id, status, priority, max_attempts)
		VALUES ($1::uuid, $2::uuid, 'queued', $3, $4)
		RETURNING id, run_id, status, priority, attempts, max_attempts, lease_owner, lease_token::text,
		          fence_token, lease_expires_at, available_at, last_error, created_at, updated_at
	`, jobID, r.ID, p.Priority, maxAttempts).Scan(
		&j.ID, &j.RunID, &j.Status, &j.Priority, &j.Attempts, &j.MaxAttempts, &j.LeaseOwner, &j.LeaseToken,
		&j.FenceToken, &j.LeaseExpiresAt, &j.AvailableAt, &j.LastError, &j.CreatedAt, &j.UpdatedAt,
	)
	if err != nil {
		return nil, nil, false, err
	}

	if err := tx.Commit(ctx); err != nil {
		return nil, nil, false, err
	}
	// Emit LISTEN/NOTIFY strictly after commit so failures never abort the tx.
	_, _ = s.pool.Exec(ctx, `SELECT pg_notify($1, $2)`, NotifyChannel, j.ID)
	return &r, &j, false, nil
}

// CreateReplayRun enqueues a fresh run using the frozen config and seed of an existing run.
func (s *Store) CreateReplayRun(ctx context.Context, runID, idempotencyKey string) (*TestRun, *Job, bool, error) {
	orig, err := s.GetRun(ctx, runID)
	if err != nil {
		return nil, nil, false, err
	}
	var cfg config.Config
	if err := json.Unmarshal(orig.Config, &cfg); err != nil {
		return nil, nil, false, fmt.Errorf("decode original run config: %w", err)
	}
	seed := orig.Seed
	return s.CreateRun(ctx, CreateRunParams{
		ProjectID:      orig.ProjectID,
		ScenarioID:     orig.ScenarioID,
		CommitSHA:      orig.CommitSHA,
		IdempotencyKey: idempotencyKey,
		Seed:           &seed,
		Config:         cfg,
	})
}

func (s *Store) GetRun(ctx context.Context, id string) (*TestRun, error) {
	uid, err := NormalizeUUID(id)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidInput, err)
	}
	var r TestRun
	err = s.pool.QueryRow(ctx, `
		SELECT id, project_id, scenario_id::text, commit_sha, scenario_name, scenario_type, idempotency_key,
		       config, status, verdict, exit_code, seed, infra_error, cancel_requested, result,
		       started_at, finished_at, created_at
		FROM test_runs WHERE id = $1::uuid
	`, uid).Scan(
		&r.ID, &r.ProjectID, &r.ScenarioID, &r.CommitSHA, &r.ScenarioName, &r.ScenarioType, &r.IdempotencyKey,
		&r.Config, &r.Status, &r.Verdict, &r.ExitCode, &r.Seed, &r.InfraError, &r.CancelRequested, &r.Result,
		&r.StartedAt, &r.FinishedAt, &r.CreatedAt,
	)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	return &r, nil
}

func (s *Store) runExists(ctx context.Context, uid string) error {
	var exists bool
	if err := s.pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM test_runs WHERE id = $1::uuid)`, uid).Scan(&exists); err != nil {
		return err
	}
	if !exists {
		return ErrNotFound
	}
	return nil
}

func (s *Store) ListRuns(ctx context.Context, f RunFilter) ([]TestRun, error) {
	limit, offset := normalizePagination(f.Limit, f.Offset)
	var projArg, statusArg, verdictArg any
	if f.ProjectID != "" {
		pid, err := NormalizeUUID(f.ProjectID)
		if err != nil {
			return nil, fmt.Errorf("%w: project_id: %v", ErrInvalidInput, err)
		}
		projArg = pid
	}
	if f.Status != "" {
		statusArg = f.Status
	}
	if f.Verdict != "" {
		verdictArg = f.Verdict
	}

	rows, err := s.pool.Query(ctx, `
		SELECT id, project_id, scenario_id::text, commit_sha, scenario_name, scenario_type, idempotency_key,
		       config, status, verdict, exit_code, seed, infra_error, cancel_requested,
		       CASE WHEN result IS NULL THEN NULL ELSE result - 'events' - 'requests' END,
		       started_at, finished_at, created_at
		FROM test_runs
		WHERE ($1::uuid IS NULL OR project_id = $1::uuid)
		  AND ($2::text IS NULL OR status = $2::text)
		  AND ($3::text IS NULL OR verdict = $3::text)
		ORDER BY created_at DESC, id DESC
		LIMIT $4 OFFSET $5
	`, projArg, statusArg, verdictArg, limit, offset)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]TestRun, 0)
	for rows.Next() {
		var r TestRun
		if err := rows.Scan(
			&r.ID, &r.ProjectID, &r.ScenarioID, &r.CommitSHA, &r.ScenarioName, &r.ScenarioType, &r.IdempotencyKey,
			&r.Config, &r.Status, &r.Verdict, &r.ExitCode, &r.Seed, &r.InfraError, &r.CancelRequested,
			&r.Result,
			&r.StartedAt, &r.FinishedAt, &r.CreatedAt,
		); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

// GetRunRequests fetches only result->'requests' JSONB for a run without loading the full report.
func (s *Store) GetRunRequests(ctx context.Context, id string) (json.RawMessage, error) {
	uid, err := NormalizeUUID(id)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidInput, err)
	}
	var raw json.RawMessage
	err = s.pool.QueryRow(ctx, `SELECT result->'requests' FROM test_runs WHERE id = $1::uuid`, uid).Scan(&raw)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	if len(raw) == 0 || isJSONNull(raw) {
		return json.RawMessage(`[]`), nil
	}
	return raw, nil
}

// CancelRun marks active runs cancel_requested=true (leaving terminal runs untouched)
// and immediately cancels queued/retry_wait jobs. Lock order: test_runs before jobs.
func (s *Store) CancelRun(ctx context.Context, id string) (*TestRun, error) {
	uid, err := NormalizeUUID(id)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidInput, err)
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var status string
	err = tx.QueryRow(ctx, `SELECT status FROM test_runs WHERE id = $1::uuid FOR UPDATE`, uid).Scan(&status)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}

	if status == RunQueued || status == RunRunning {
		if _, err := tx.Exec(ctx, `UPDATE test_runs SET cancel_requested = TRUE WHERE id = $1::uuid`, uid); err != nil {
			return nil, err
		}
		tag, err := tx.Exec(ctx, `
			UPDATE jobs
			SET status = 'cancelled',
			    fence_token = fence_token + 1,
			    last_error = 'cancelled by user request',
			    updated_at = now()
			WHERE run_id = $1::uuid AND status IN ('queued', 'retry_wait')
		`, uid)
		if err != nil {
			return nil, err
		}
		if tag.RowsAffected() > 0 && status == RunQueued {
			if _, err := tx.Exec(ctx, `
				UPDATE test_runs
				SET status = 'cancelled', finished_at = now()
				WHERE id = $1::uuid
			`, uid); err != nil {
				return nil, err
			}
		}
	}

	var r TestRun
	err = tx.QueryRow(ctx, `
		SELECT id, project_id, scenario_id::text, commit_sha, scenario_name, scenario_type, idempotency_key,
		       config, status, verdict, exit_code, seed, infra_error, cancel_requested, result,
		       started_at, finished_at, created_at
		FROM test_runs WHERE id = $1::uuid
	`, uid).Scan(
		&r.ID, &r.ProjectID, &r.ScenarioID, &r.CommitSHA, &r.ScenarioName, &r.ScenarioType, &r.IdempotencyKey,
		&r.Config, &r.Status, &r.Verdict, &r.ExitCode, &r.Seed, &r.InfraError, &r.CancelRequested, &r.Result,
		&r.StartedAt, &r.FinishedAt, &r.CreatedAt,
	)
	if err != nil {
		return nil, err
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return &r, nil
}

func (s *Store) ListRunEvents(ctx context.Context, runID string, f EventFilter) ([]domain.Event, error) {
	uid, err := NormalizeUUID(runID)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidInput, err)
	}
	if f.AfterSeq > math.MaxInt64 {
		return nil, fmt.Errorf("%w: after_seq exceeds int64 max", ErrInvalidInput)
	}
	if err := s.runExists(ctx, uid); err != nil {
		return nil, err
	}
	limit, _ := normalizePagination(f.Limit, 0)
	var compArg, corrArg any
	if f.Component != "" {
		compArg = f.Component
	}
	if f.CorrelationID != "" {
		corrArg = f.CorrelationID
	}
	rows, err := s.pool.Query(ctx, `
		SELECT run_id, sequence_number, component, event_type, correlation_id, offset_ns, occurred_at, COALESCE(parent_event_id, 0), payload
		FROM run_events
		WHERE run_id = $1::uuid
		  AND sequence_number > $2
		  AND ($3::text IS NULL OR component = $3::text)
		  AND ($4::text IS NULL OR correlation_id = $4::text)
		ORDER BY sequence_number ASC
		LIMIT $5
	`, uid, int64(f.AfterSeq), compArg, corrArg, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]domain.Event, 0)
	for rows.Next() {
		var ev domain.Event
		var seq, parent int64
		var payload []byte
		if err := rows.Scan(&ev.RunID, &seq, &ev.Component, &ev.Type, &ev.CorrelationID, &ev.OffsetNS, &ev.OccurredAt, &parent, &payload); err != nil {
			return nil, err
		}
		ev.Sequence = uint64(seq)
		if parent > 0 {
			ev.ParentEventID = uint64(parent)
		}
		if len(payload) > 0 {
			ev.Payload = payload
		}
		out = append(out, ev)
	}
	return out, rows.Err()
}

func (s *Store) ListRunInvariants(ctx context.Context, runID string) ([]domain.InvariantResult, error) {
	uid, err := NormalizeUUID(runID)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidInput, err)
	}
	if err := s.runExists(ctx, uid); err != nil {
		return nil, err
	}
	rows, err := s.pool.Query(ctx, `
		SELECT name, verdict, expected, actual, message, evidence, duration_ms
		FROM invariant_results
		WHERE run_id = $1::uuid
		ORDER BY id ASC
	`, uid)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]domain.InvariantResult, 0)
	for rows.Next() {
		var inv domain.InvariantResult
		var verdict string
		var evRaw []byte
		if err := rows.Scan(&inv.Name, &verdict, &inv.Expected, &inv.Actual, &inv.Message, &evRaw, &inv.DurationMS); err != nil {
			return nil, err
		}
		inv.Verdict = domain.Verdict(verdict)
		if len(evRaw) > 0 {
			_ = json.Unmarshal(evRaw, &inv.Evidence)
		}
		out = append(out, inv)
	}
	return out, rows.Err()
}

func (s *Store) ListRunArtifacts(ctx context.Context, runID string) ([]ArtifactRecord, error) {
	uid, err := NormalizeUUID(runID)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidInput, err)
	}
	if err := s.runExists(ctx, uid); err != nil {
		return nil, err
	}
	rows, err := s.pool.Query(ctx, `
		SELECT id, run_id, kind, filename, content_type, size_bytes, sha256, storage_path, created_at
		FROM artifacts
		WHERE run_id = $1::uuid
		ORDER BY filename ASC
	`, uid)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]ArtifactRecord, 0)
	for rows.Next() {
		var a ArtifactRecord
		if err := rows.Scan(&a.ID, &a.RunID, &a.Kind, &a.Filename, &a.ContentType, &a.SizeBytes, &a.SHA256, &a.StoragePath, &a.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

func (s *Store) GetRunArtifact(ctx context.Context, runID, filename string) (*ArtifactRecord, error) {
	uid, err := NormalizeUUID(runID)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidInput, err)
	}
	var a ArtifactRecord
	err = s.pool.QueryRow(ctx, `
		SELECT id, run_id, kind, filename, content_type, size_bytes, sha256, storage_path, created_at
		FROM artifacts
		WHERE run_id = $1::uuid AND filename = $2
	`, uid, filename).Scan(&a.ID, &a.RunID, &a.Kind, &a.Filename, &a.ContentType, &a.SizeBytes, &a.SHA256, &a.StoragePath, &a.CreatedAt)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	return &a, nil
}

func (s *Store) RegisterWorker(ctx context.Context, id, version string, caps json.RawMessage) (*Worker, error) {
	id = strings.TrimSpace(id)
	if id == "" || len(id) > 128 {
		return nil, fmt.Errorf("%w: worker id must be 1..128 characters", ErrInvalidInput)
	}
	if len(caps) == 0 || isJSONNull(caps) {
		caps = json.RawMessage(`{}`)
	}
	if !json.Valid(caps) {
		return nil, fmt.Errorf("%w: capabilities must be valid JSON", ErrInvalidInput)
	}
	var w Worker
	err := s.pool.QueryRow(ctx, `
		INSERT INTO workers (id, status, last_heartbeat, version, capabilities)
		VALUES ($1, 'ONLINE', now(), $2, $3::jsonb)
		ON CONFLICT (id) DO UPDATE
		SET status = 'ONLINE',
		    current_job_id = NULL,
		    last_heartbeat = now(),
		    version = EXCLUDED.version,
		    capabilities = EXCLUDED.capabilities
		RETURNING id, status, last_heartbeat, current_job_id::text, completed_jobs, failed_jobs, version, capabilities, created_at
	`, id, strings.TrimSpace(version), string(caps)).Scan(
		&w.ID, &w.Status, &w.LastHeartbeat, &w.CurrentJobID, &w.CompletedJobs, &w.FailedJobs, &w.Version, &w.Capabilities, &w.CreatedAt,
	)
	if err != nil {
		return nil, err
	}
	return &w, nil
}

func (s *Store) HeartbeatWorker(ctx context.Context, id, status string) (*Worker, error) {
	id = strings.TrimSpace(id)
	if id == "" {
		return nil, fmt.Errorf("%w: worker id is required", ErrInvalidInput)
	}
	if status != "" {
		switch status {
		case WorkerOnline, WorkerBusy, WorkerDraining, WorkerOffline, WorkerUnhealthy:
		default:
			return nil, fmt.Errorf("%w: invalid worker status %q", ErrInvalidInput, status)
		}
	}
	var statusArg any
	if status != "" {
		statusArg = status
	}
	var w Worker
	err := s.pool.QueryRow(ctx, `
		UPDATE workers
		SET status = COALESCE($2::text, status),
		    current_job_id = CASE WHEN $2::text IN ('ONLINE', 'OFFLINE') THEN NULL ELSE current_job_id END,
		    last_heartbeat = now()
		WHERE id = $1
		RETURNING id, status, last_heartbeat, current_job_id::text, completed_jobs, failed_jobs, version, capabilities, created_at
	`, id, statusArg).Scan(
		&w.ID, &w.Status, &w.LastHeartbeat, &w.CurrentJobID, &w.CompletedJobs, &w.FailedJobs, &w.Version, &w.Capabilities, &w.CreatedAt,
	)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	return &w, nil
}

func (s *Store) ListWorkers(ctx context.Context) ([]Worker, error) {
	rows, err := s.pool.Query(ctx, `
		SELECT id, status, last_heartbeat, current_job_id::text, completed_jobs, failed_jobs, version, capabilities, created_at
		FROM workers
		ORDER BY last_heartbeat DESC
	`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]Worker, 0)
	for rows.Next() {
		var w Worker
		if err := rows.Scan(&w.ID, &w.Status, &w.LastHeartbeat, &w.CurrentJobID, &w.CompletedJobs, &w.FailedJobs, &w.Version, &w.Capabilities, &w.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, w)
	}
	return out, rows.Err()
}

func (s *Store) GetWorker(ctx context.Context, id string) (*Worker, error) {
	var w Worker
	err := s.pool.QueryRow(ctx, `
		SELECT id, status, last_heartbeat, current_job_id::text, completed_jobs, failed_jobs, version, capabilities, created_at
		FROM workers WHERE id = $1
	`, strings.TrimSpace(id)).Scan(
		&w.ID, &w.Status, &w.LastHeartbeat, &w.CurrentJobID, &w.CompletedJobs, &w.FailedJobs, &w.Version, &w.Capabilities, &w.CreatedAt,
	)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	return &w, nil
}

func (s *Store) MarkStaleWorkersOffline(ctx context.Context, staleAfter time.Duration) (int64, error) {
	if staleAfter <= 0 {
		staleAfter = 60 * time.Second
	}
	tag, err := s.pool.Exec(ctx, `
		UPDATE workers
		SET status = 'OFFLINE', current_job_id = NULL
		WHERE status IN ('ONLINE', 'BUSY', 'DRAINING', 'UNHEALTHY')
		  AND last_heartbeat < now() - $1::interval
	`, msInterval(staleAfter))
	if err != nil {
		return 0, err
	}
	return tag.RowsAffected(), nil
}

func runFingerprint(projectID, scenarioID, scenarioName, commitSHA string, seed int64, priority, maxAttempts int, cfgJSON []byte) string {
	h := sha256.New()
	_, _ = h.Write([]byte(projectID))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write([]byte(scenarioID))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write([]byte(scenarioName))
	_, _ = h.Write([]byte{0})
	_, _ = h.Write([]byte(commitSHA))
	_, _ = h.Write([]byte{0})
	_, _ = fmt.Fprintf(h, "%d:%d:%d", seed, priority, maxAttempts)
	_, _ = h.Write([]byte{0})
	_, _ = h.Write(cfgJSON)
	return hex.EncodeToString(h.Sum(nil))
}
