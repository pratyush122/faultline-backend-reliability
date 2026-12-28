-- +goose Up
CREATE TABLE invariant_definitions (
    id UUID PRIMARY KEY,
    project_id UUID NOT NULL REFERENCES projects(id) ON DELETE CASCADE,
    name TEXT NOT NULL CHECK (length(name) BETWEEN 2 AND 128),
    description TEXT NOT NULL DEFAULT '' CHECK (length(description) <= 1024),
    category TEXT NOT NULL CHECK (category IN ('order', 'payment', 'inventory', 'financial', 'integrity', 'custom')),
    query_sql TEXT NOT NULL CHECK (length(query_sql) BETWEEN 1 AND 4096),
    expected_operator TEXT NOT NULL DEFAULT 'eq_zero' CHECK (expected_operator IN ('eq_zero', 'gt_zero')),
    source TEXT NOT NULL CHECK (source IN ('schema_heuristic', 'llm_suggested', 'manual')),
    status TEXT NOT NULL DEFAULT 'pending_review' CHECK (status IN ('pending_review', 'approved', 'rejected')),
    rationale TEXT NOT NULL DEFAULT '' CHECK (length(rationale) <= 1024),
    schema_fingerprint TEXT NOT NULL DEFAULT '' CHECK (length(schema_fingerprint) <= 64),
    created_by TEXT NOT NULL DEFAULT '' CHECK (length(created_by) <= 255),
    reviewed_by TEXT CHECK (reviewed_by IS NULL OR length(reviewed_by) BETWEEN 1 AND 255),
    review_note TEXT NOT NULL DEFAULT '' CHECK (length(review_note) <= 512),
    reviewed_at TIMESTAMPTZ,
    approved_at TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    UNIQUE (project_id, name),
    CONSTRAINT chk_invariant_approved_has_reviewer
        CHECK (status <> 'approved' OR (reviewed_by IS NOT NULL AND approved_at IS NOT NULL))
);

CREATE INDEX idx_invariant_defs_project_status
    ON invariant_definitions (project_id, status, created_at DESC);

-- +goose Down
DROP TABLE IF EXISTS invariant_definitions;
