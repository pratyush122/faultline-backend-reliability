-- +goose Up
CREATE TABLE github_installations (
    id BIGINT PRIMARY KEY CHECK (id > 0),
    account_login TEXT NOT NULL CHECK (length(account_login) BETWEEN 1 AND 100),
    repository TEXT NOT NULL UNIQUE CHECK (length(repository) BETWEEN 3 AND 201),
    project_id UUID NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    scenario_id UUID,
    CONSTRAINT fk_gh_inst_scenario_project
        FOREIGN KEY (scenario_id, project_id)
        REFERENCES scenarios(id, project_id)
        ON DELETE SET NULL (scenario_id),
    status TEXT NOT NULL DEFAULT 'active' CHECK (status IN ('active', 'suspended')),
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE TABLE webhook_deliveries (
    delivery_id TEXT PRIMARY KEY CHECK (length(delivery_id) BETWEEN 1 AND 128),
    event_type TEXT NOT NULL CHECK (length(event_type) BETWEEN 1 AND 64),
    action TEXT NOT NULL DEFAULT '',
    repository TEXT NOT NULL DEFAULT '',
    pr_number INTEGER CHECK (pr_number IS NULL OR pr_number > 0),
    commit_sha TEXT NOT NULL DEFAULT '',
    payload_sha256 TEXT NOT NULL CHECK (length(payload_sha256) = 64),
    status TEXT NOT NULL DEFAULT 'received' CHECK (status IN ('received', 'processed', 'ignored', 'failed')),
    run_id UUID REFERENCES test_runs(id) ON DELETE SET NULL,
    received_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX idx_webhook_deliveries_received
    ON webhook_deliveries (received_at DESC);

CREATE TABLE github_pr_runs (
    run_id UUID PRIMARY KEY REFERENCES test_runs(id) ON DELETE CASCADE,
    repository TEXT NOT NULL CHECK (length(repository) BETWEEN 3 AND 201),
    pr_number INTEGER NOT NULL CHECK (pr_number > 0),
    commit_sha TEXT NOT NULL CHECK (length(commit_sha) = 40),
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX idx_github_pr_runs_repo_pr
    ON github_pr_runs (repository, pr_number);

-- +goose Down
DROP TABLE IF EXISTS github_pr_runs;
DROP TABLE IF EXISTS webhook_deliveries;
DROP TABLE IF EXISTS github_installations;
