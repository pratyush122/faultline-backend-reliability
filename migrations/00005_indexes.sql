-- +goose Up
DROP INDEX IF EXISTS idx_events_run_seq;

CREATE INDEX IF NOT EXISTS idx_runs_created
    ON test_runs (created_at DESC, id DESC);

-- +goose Down
DROP INDEX IF EXISTS idx_runs_created;

CREATE INDEX IF NOT EXISTS idx_events_run_seq
    ON run_events (run_id, sequence_number ASC);
