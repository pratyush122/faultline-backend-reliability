-- +goose Up
CREATE TABLE audit_logs (
    id BIGSERIAL PRIMARY KEY,
    actor TEXT NOT NULL CHECK (length(actor) BETWEEN 1 AND 128),
    action TEXT NOT NULL CHECK (length(action) BETWEEN 1 AND 64),
    target_type TEXT NOT NULL DEFAULT '',
    target_id TEXT NOT NULL DEFAULT '',
    request_id TEXT NOT NULL DEFAULT '' CHECK (length(request_id) <= 64),
    metadata JSONB NOT NULL DEFAULT '{}'::jsonb,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX idx_audit_logs_created
    ON audit_logs (created_at DESC, id DESC);

CREATE INDEX idx_audit_logs_target
    ON audit_logs (target_type, target_id)
    WHERE target_id <> '';

-- +goose Down
DROP TABLE IF EXISTS audit_logs;
