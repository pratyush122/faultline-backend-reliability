package queue

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/pratyush122/faultline-backend-reliability/internal/invariants"
)

// InvariantDefinition represents a custom or schema-suggested read-only SQL invariant.
type InvariantDefinition struct {
	ID                string     `json:"id"`
	ProjectID         string     `json:"project_id"`
	Name              string     `json:"name"`
	Description       string     `json:"description"`
	Category          string     `json:"category"`
	QuerySQL          string     `json:"query_sql"`
	ExpectedOperator  string     `json:"expected_operator"`
	Source            string     `json:"source"`
	Status            string     `json:"status"`
	Rationale         string     `json:"rationale"`
	SchemaFingerprint string     `json:"schema_fingerprint"`
	CreatedBy         string     `json:"created_by"`
	ReviewedBy        *string    `json:"reviewed_by,omitempty"`
	ReviewNote        string     `json:"review_note"`
	ReviewedAt        *time.Time `json:"reviewed_at,omitempty"`
	ApprovedAt        *time.Time `json:"approved_at,omitempty"`
	CreatedAt         time.Time  `json:"created_at"`
	UpdatedAt         time.Time  `json:"updated_at"`
}

// CreateInvariantParams contains fields for inserting a pending invariant definition.
type CreateInvariantParams struct {
	ProjectID         string
	Name              string
	Description       string
	Category          string
	QuerySQL          string
	ExpectedOperator  string
	Source            string
	Rationale         string
	SchemaFingerprint string
	CreatedBy         string
}

func validateInvariantCategory(cat string) (string, error) {
	c := strings.ToLower(strings.TrimSpace(cat))
	switch c {
	case "order", "payment", "inventory", "financial", "integrity", "custom":
		return c, nil
	default:
		return "", fmt.Errorf("%w: unsupported invariant category %q", ErrInvalidInput, cat)
	}
}

func validateInvariantSource(src string) (string, error) {
	s := strings.ToLower(strings.TrimSpace(src))
	switch s {
	case "schema_heuristic", "llm_suggested", "manual":
		return s, nil
	default:
		return "", fmt.Errorf("%w: unsupported invariant source %q", ErrInvalidInput, src)
	}
}

func validateInvariantOperator(op string) (string, error) {
	o := strings.ToLower(strings.TrimSpace(op))
	if o == "" {
		o = "eq_zero"
	}
	if o != "eq_zero" && o != "gt_zero" {
		return "", fmt.Errorf("%w: expected_operator must be eq_zero or gt_zero", ErrInvalidInput)
	}
	return o, nil
}

// CreateInvariantDefinition always stores new definitions in status="pending_review".
func (s *Store) CreateInvariantDefinition(ctx context.Context, p CreateInvariantParams) (*InvariantDefinition, error) {
	pid, err := NormalizeUUID(p.ProjectID)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidInput, err)
	}
	name := strings.TrimSpace(p.Name)
	if len(name) < 2 || len(name) > 128 {
		return nil, fmt.Errorf("%w: invariant name must be 2..128 characters", ErrInvalidInput)
	}
	cat, err := validateInvariantCategory(p.Category)
	if err != nil {
		return nil, err
	}
	src, err := validateInvariantSource(p.Source)
	if err != nil {
		return nil, err
	}
	op, err := validateInvariantOperator(p.ExpectedOperator)
	if err != nil {
		return nil, err
	}
	if err := invariants.ValidateReadOnlyInvariantSQL(p.QuerySQL); err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidInput, err)
	}
	id, err := NewUUID()
	if err != nil {
		return nil, err
	}

	var def InvariantDefinition
	err = s.pool.QueryRow(ctx, `
		INSERT INTO invariant_definitions (
			id, project_id, name, description, category, query_sql, expected_operator,
			source, status, rationale, schema_fingerprint, created_by
		)
		VALUES ($1::uuid, $2::uuid, $3, $4, $5, $6, $7, $8, 'pending_review', $9, $10, $11)
		RETURNING id, project_id, name, description, category, query_sql, expected_operator,
		          source, status, rationale, schema_fingerprint, created_by, reviewed_by,
		          review_note, reviewed_at, approved_at, created_at, updated_at
	`, id, pid, name, truncateRunes(strings.TrimSpace(p.Description), 1024), cat, strings.TrimSpace(p.QuerySQL),
		op, src, truncateRunes(strings.TrimSpace(p.Rationale), 1024), truncateRunes(p.SchemaFingerprint, 64),
		truncateRunes(strings.TrimSpace(p.CreatedBy), 255),
	).Scan(
		&def.ID, &def.ProjectID, &def.Name, &def.Description, &def.Category, &def.QuerySQL, &def.ExpectedOperator,
		&def.Source, &def.Status, &def.Rationale, &def.SchemaFingerprint, &def.CreatedBy, &def.ReviewedBy,
		&def.ReviewNote, &def.ReviewedAt, &def.ApprovedAt, &def.CreatedAt, &def.UpdatedAt,
	)
	if err != nil {
		if isUniqueViolation(err) {
			return nil, fmt.Errorf("%w: invariant %q already exists in project", ErrConflict, name)
		}
		return nil, err
	}
	return &def, nil
}

// UpsertSuggestedInvariants inserts new pending_review suggestions while preserving already
// reviewed/approved definitions untouched so human approvals are never silently overwritten.
func (s *Store) UpsertSuggestedInvariants(ctx context.Context, projectID, createdBy string, items []invariants.SuggestedInvariant) ([]InvariantDefinition, error) {
	pid, err := NormalizeUUID(projectID)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidInput, err)
	}
	// Verify project exists cleanly.
	if _, err := s.GetProject(ctx, pid); err != nil {
		return nil, err
	}

	const maxSuggestedInvariants = 200
	capHint := len(items)
	if capHint > maxSuggestedInvariants {
		capHint = maxSuggestedInvariants
	}
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		return nil, err
	}
	defer func() { _ = tx.Rollback(ctx) }()

	out := make([]InvariantDefinition, 0, capHint)
	for _, it := range items {
		if len(out) >= maxSuggestedInvariants {
			break
		}
		name := truncateRunes(strings.TrimSpace(it.Name), 128)
		if utf8.RuneCountInString(name) < 2 {
			continue
		}
		if err := invariants.ValidateReadOnlyInvariantSQL(it.QuerySQL); err != nil {
			continue
		}
		cat, err := validateInvariantCategory(it.Category)
		if err != nil {
			cat = "custom"
		}
		src, err := validateInvariantSource(it.Source)
		if err != nil {
			src = "schema_heuristic"
		}
		op, err := validateInvariantOperator(it.ExpectedOperator)
		if err != nil {
			op = "eq_zero"
		}
		id, err := NewUUID()
		if err != nil {
			return nil, err
		}
		var def InvariantDefinition
		err = tx.QueryRow(ctx, `
			INSERT INTO invariant_definitions (
				id, project_id, name, description, category, query_sql, expected_operator,
				source, status, rationale, schema_fingerprint, created_by
			)
			VALUES ($1::uuid, $2::uuid, $3, $4, $5, $6, $7, $8, 'pending_review', $9, $10, $11)
			ON CONFLICT (project_id, name) DO UPDATE
			SET updated_at = invariant_definitions.updated_at
			RETURNING id, project_id, name, description, category, query_sql, expected_operator,
			          source, status, rationale, schema_fingerprint, created_by, reviewed_by,
			          review_note, reviewed_at, approved_at, created_at, updated_at
		`, id, pid, name, truncateRunes(strings.TrimSpace(it.Description), 1024),
			cat, strings.TrimSpace(it.QuerySQL), op, src, truncateRunes(strings.TrimSpace(it.Rationale), 1024),
			truncateRunes(it.SchemaFingerprint, 64), truncateRunes(strings.TrimSpace(createdBy), 255),
		).Scan(
			&def.ID, &def.ProjectID, &def.Name, &def.Description, &def.Category, &def.QuerySQL, &def.ExpectedOperator,
			&def.Source, &def.Status, &def.Rationale, &def.SchemaFingerprint, &def.CreatedBy, &def.ReviewedBy,
			&def.ReviewNote, &def.ReviewedAt, &def.ApprovedAt, &def.CreatedAt, &def.UpdatedAt,
		)
		if err != nil {
			return nil, err
		}
		out = append(out, def)
	}
	if err := tx.Commit(ctx); err != nil {
		return nil, err
	}
	return out, nil
}

// ListInvariantDefinitions returns project invariants optionally filtered by status.
func (s *Store) ListInvariantDefinitions(ctx context.Context, projectID, status string) ([]InvariantDefinition, error) {
	pid, err := NormalizeUUID(projectID)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidInput, err)
	}
	status = strings.ToLower(strings.TrimSpace(status))
	if status != "" && status != "pending_review" && status != "approved" && status != "rejected" {
		return nil, fmt.Errorf("%w: unsupported status filter %q", ErrInvalidInput, status)
	}

	var rows pgx.Rows
	if status == "" {
		rows, err = s.pool.Query(ctx, `
			SELECT id, project_id, name, description, category, query_sql, expected_operator,
			       source, status, rationale, schema_fingerprint, created_by, reviewed_by,
			       review_note, reviewed_at, approved_at, created_at, updated_at
			FROM invariant_definitions
			WHERE project_id = $1::uuid
			ORDER BY created_at DESC, id DESC
		`, pid)
	} else {
		rows, err = s.pool.Query(ctx, `
			SELECT id, project_id, name, description, category, query_sql, expected_operator,
			       source, status, rationale, schema_fingerprint, created_by, reviewed_by,
			       review_note, reviewed_at, approved_at, created_at, updated_at
			FROM invariant_definitions
			WHERE project_id = $1::uuid AND status = $2
			ORDER BY created_at DESC, id DESC
		`, pid, status)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	out := []InvariantDefinition{}
	for rows.Next() {
		var d InvariantDefinition
		if err := rows.Scan(
			&d.ID, &d.ProjectID, &d.Name, &d.Description, &d.Category, &d.QuerySQL, &d.ExpectedOperator,
			&d.Source, &d.Status, &d.Rationale, &d.SchemaFingerprint, &d.CreatedBy, &d.ReviewedBy,
			&d.ReviewNote, &d.ReviewedAt, &d.ApprovedAt, &d.CreatedAt, &d.UpdatedAt,
		); err != nil {
			return nil, err
		}
		out = append(out, d)
	}
	return out, rows.Err()
}

// GetInvariantDefinition retrieves one invariant definition by ID.
func (s *Store) GetInvariantDefinition(ctx context.Context, id string) (*InvariantDefinition, error) {
	uid, err := NormalizeUUID(id)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidInput, err)
	}
	var d InvariantDefinition
	err = s.pool.QueryRow(ctx, `
		SELECT id, project_id, name, description, category, query_sql, expected_operator,
		       source, status, rationale, schema_fingerprint, created_by, reviewed_by,
		       review_note, reviewed_at, approved_at, created_at, updated_at
		FROM invariant_definitions
		WHERE id = $1::uuid
	`, uid).Scan(
		&d.ID, &d.ProjectID, &d.Name, &d.Description, &d.Category, &d.QuerySQL, &d.ExpectedOperator,
		&d.Source, &d.Status, &d.Rationale, &d.SchemaFingerprint, &d.CreatedBy, &d.ReviewedBy,
		&d.ReviewNote, &d.ReviewedAt, &d.ApprovedAt, &d.CreatedAt, &d.UpdatedAt,
	)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	return &d, nil
}

// ReviewInvariantDefinition records an explicit human approve or reject decision.
func (s *Store) ReviewInvariantDefinition(ctx context.Context, id string, approve bool, reviewedBy, note string) (*InvariantDefinition, error) {
	uid, err := NormalizeUUID(id)
	if err != nil {
		return nil, fmt.Errorf("%w: %v", ErrInvalidInput, err)
	}
	reviewer := truncateRunes(strings.TrimSpace(reviewedBy), 255)
	if reviewer == "" {
		return nil, fmt.Errorf("%w: reviewer identity is required", ErrInvalidInput)
	}
	status := "rejected"
	if approve {
		// Re-validate read-only SQL right at approval time too.
		existing, err := s.GetInvariantDefinition(ctx, uid)
		if err != nil {
			return nil, err
		}
		if err := invariants.ValidateReadOnlyInvariantSQL(existing.QuerySQL); err != nil {
			return nil, fmt.Errorf("%w: cannot approve unsafe SQL: %v", ErrInvalidInput, err)
		}
		status = "approved"
	}

	var d InvariantDefinition
	err = s.pool.QueryRow(ctx, `
		UPDATE invariant_definitions
		SET status = $2,
		    reviewed_by = $3,
		    review_note = $4,
		    reviewed_at = now(),
		    approved_at = CASE WHEN $2 = 'approved' THEN now() ELSE NULL END,
		    updated_at = now()
		WHERE id = $1::uuid
		RETURNING id, project_id, name, description, category, query_sql, expected_operator,
		          source, status, rationale, schema_fingerprint, created_by, reviewed_by,
		          review_note, reviewed_at, approved_at, created_at, updated_at
	`, uid, status, reviewer, truncateRunes(strings.TrimSpace(note), 512)).Scan(
		&d.ID, &d.ProjectID, &d.Name, &d.Description, &d.Category, &d.QuerySQL, &d.ExpectedOperator,
		&d.Source, &d.Status, &d.Rationale, &d.SchemaFingerprint, &d.CreatedBy, &d.ReviewedBy,
		&d.ReviewNote, &d.ReviewedAt, &d.ApprovedAt, &d.CreatedAt, &d.UpdatedAt,
	)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	return &d, nil
}
