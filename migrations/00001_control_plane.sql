-- +goose Up
CREATE TABLE projects (
    id UUID PRIMARY KEY,
    name TEXT NOT NULL UNIQUE CHECK (length(name) BETWEEN 2 AND 63),
    repository_url TEXT NOT NULL DEFAULT '',
    default_branch TEXT NOT NULL DEFAULT 'main' CHECK (length(default_branch) BETWEEN 1 AND 255),
    config JSONB NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE scenarios (
    id UUID PRIMARY KEY,
    project_id UUID NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    name TEXT NOT NULL CHECK (length(name) BETWEEN 2 AND 63),
    type TEXT NOT NULL CHECK (type IN ('smoke', 'crash', 'duplicate', 'deploy')),
    config JSONB NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (project_id, name),
    UNIQUE (id, project_id)
);

CREATE TABLE test_runs (
    id UUID PRIMARY KEY,
    project_id UUID NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    scenario_id UUID,
    CONSTRAINT fk_runs_scenario_project
        FOREIGN KEY (scenario_id, project_id)
        REFERENCES scenarios(id, project_id)
        ON DELETE SET NULL (scenario_id),
    commit_sha TEXT NOT NULL DEFAULT '',
    scenario_name TEXT NOT NULL,
    scenario_type TEXT NOT NULL CHECK (scenario_type IN ('smoke', 'crash', 'duplicate', 'deploy')),
    idempotency_key TEXT CHECK (idempotency_key IS NULL OR length(idempotency_key) BETWEEN 1 AND 128),
    request_fingerprint TEXT NOT NULL DEFAULT '',
    config JSONB NOT NULL,
    status TEXT NOT NULL DEFAULT 'queued' CHECK (status IN ('queued', 'running', 'completed', 'failed', 'cancelled')),
    verdict TEXT CHECK (verdict IS NULL OR verdict IN ('PASS', 'FAIL', 'INCONCLUSIVE', 'ERROR', 'SKIPPED')),
    exit_code INTEGER,
    seed BIGINT NOT NULL DEFAULT 0,
    infra_error TEXT NOT NULL DEFAULT '',
    cancel_requested BOOLEAN NOT NULL DEFAULT FALSE,
    result JSONB,
    started_at TIMESTAMPTZ,
    finished_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE UNIQUE INDEX idx_runs_project_idempotency
    ON test_runs (project_id, idempotency_key)
    WHERE idempotency_key IS NOT NULL;

CREATE INDEX idx_runs_project_created
    ON test_runs (project_id, created_at DESC);

CREATE INDEX idx_runs_status_created
    ON test_runs (status, created_at DESC);

CREATE TABLE jobs (
    id UUID PRIMARY KEY,
    run_id UUID NOT NULL REFERENCES test_runs(id) ON DELETE CASCADE,
    status TEXT NOT NULL DEFAULT 'queued' CHECK (status IN ('queued', 'leased', 'running', 'retry_wait', 'succeeded', 'failed', 'cancelled')),
    priority INTEGER NOT NULL DEFAULT 0 CHECK (priority BETWEEN -100 AND 100),
    attempts INTEGER NOT NULL DEFAULT 0 CHECK (attempts >= 0),
    max_attempts INTEGER NOT NULL DEFAULT 3 CHECK (max_attempts BETWEEN 1 AND 10),
    lease_owner TEXT,
    lease_token UUID,
    fence_token BIGINT NOT NULL DEFAULT 0 CHECK (fence_token >= 0),
    lease_expires_at TIMESTAMPTZ,
    available_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    last_error TEXT NOT NULL DEFAULT '',
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX idx_jobs_claimable
    ON jobs (priority DESC, created_at ASC)
    WHERE status IN ('queued', 'retry_wait');

CREATE INDEX idx_jobs_active_lease
    ON jobs (lease_expires_at ASC)
    WHERE status IN ('leased', 'running');

CREATE INDEX idx_jobs_run_id
    ON jobs (run_id);

CREATE TABLE workers (
    id TEXT PRIMARY KEY CHECK (length(id) BETWEEN 1 AND 128),
    status TEXT NOT NULL CHECK (status IN ('ONLINE', 'BUSY', 'DRAINING', 'OFFLINE', 'UNHEALTHY')),
    last_heartbeat TIMESTAMPTZ NOT NULL DEFAULT now(),
    current_job_id UUID,
    completed_jobs BIGINT NOT NULL DEFAULT 0 CHECK (completed_jobs >= 0),
    failed_jobs BIGINT NOT NULL DEFAULT 0 CHECK (failed_jobs >= 0),
    version TEXT NOT NULL DEFAULT '',
    capabilities JSONB NOT NULL DEFAULT '{}'::jsonb,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX idx_workers_heartbeat
    ON workers (last_heartbeat DESC);

CREATE TABLE run_events (
    id BIGSERIAL PRIMARY KEY,
    run_id UUID NOT NULL REFERENCES test_runs(id) ON DELETE CASCADE,
    sequence_number BIGINT NOT NULL CHECK (sequence_number >= 1),
    component TEXT NOT NULL,
    event_type TEXT NOT NULL,
    correlation_id TEXT NOT NULL DEFAULT '',
    offset_ns BIGINT NOT NULL DEFAULT 0,
    occurred_at TIMESTAMPTZ NOT NULL,
    parent_event_id BIGINT,
    payload JSONB,
    UNIQUE (run_id, sequence_number)
);

CREATE INDEX idx_events_run_seq
    ON run_events (run_id, sequence_number ASC);

CREATE INDEX idx_events_run_corr
    ON run_events (run_id, correlation_id)
    WHERE correlation_id <> '';

CREATE TABLE invariant_results (
    id BIGSERIAL PRIMARY KEY,
    run_id UUID NOT NULL REFERENCES test_runs(id) ON DELETE CASCADE,
    name TEXT NOT NULL,
    verdict TEXT NOT NULL CHECK (verdict IN ('PASS', 'FAIL', 'INCONCLUSIVE', 'ERROR', 'SKIPPED')),
    expected TEXT NOT NULL DEFAULT '',
    actual TEXT NOT NULL DEFAULT '',
    message TEXT NOT NULL DEFAULT '',
    evidence JSONB,
    duration_ms BIGINT NOT NULL DEFAULT 0 CHECK (duration_ms >= 0)
);

CREATE INDEX idx_invariants_run_id
    ON invariant_results (run_id);

CREATE TABLE artifacts (
    id UUID PRIMARY KEY,
    run_id UUID NOT NULL REFERENCES test_runs(id) ON DELETE CASCADE,
    kind TEXT NOT NULL CHECK (kind IN ('report_json', 'events_jsonl', 'report_html', 'replay_yaml')),
    filename TEXT NOT NULL,
    content_type TEXT NOT NULL,
    size_bytes BIGINT NOT NULL CHECK (size_bytes >= 0),
    sha256 TEXT NOT NULL CHECK (length(sha256) = 64),
    storage_path TEXT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (run_id, filename)
);

-- +goose Down
DROP TABLE IF EXISTS artifacts;
DROP TABLE IF EXISTS invariant_results;
DROP TABLE IF EXISTS run_events;
DROP TABLE IF EXISTS workers;
DROP TABLE IF EXISTS jobs;
DROP TABLE IF EXISTS test_runs;
DROP TABLE IF EXISTS scenarios;
DROP TABLE IF EXISTS projects;
