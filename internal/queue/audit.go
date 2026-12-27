package queue

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

// AuditLogEntry records a secret-free control-plane state mutation.
type AuditLogEntry struct {
	ID         int64           `json:"id"`
	Actor      string          `json:"actor"`
	Action     string          `json:"action"`
	TargetType string          `json:"target_type"`
	TargetID   string          `json:"target_id"`
	RequestID  string          `json:"request_id"`
	Metadata   json.RawMessage `json:"metadata"`
	CreatedAt  time.Time       `json:"created_at"`
}

func truncateRunes(s string, max int) string {
	r := []rune(s)
	if len(r) <= max {
		return s
	}
	return string(r[:max])
}

// RecordAudit appends an audit log entry. Callers must never pass plaintext secrets in Metadata.
func (s *Store) RecordAudit(ctx context.Context, actor, action, targetType, targetID, requestID string, metadata map[string]any) error {
	if s.pool == nil {
		return errors.New("audit store unavailable")
	}
	actor = strings.TrimSpace(actor)
	if actor == "" {
		actor = "api"
	}
	actor = truncateRunes(actor, 128)
	action = strings.TrimSpace(action)
	if action == "" {
		return fmt.Errorf("%w: audit action is required", ErrInvalidInput)
	}
	action = truncateRunes(action, 64)
	requestID = truncateRunes(strings.TrimSpace(requestID), 64)

	metaJSON := []byte(`{}`)
	if len(metadata) > 0 {
		b, err := json.Marshal(metadata)
		if err != nil {
			return fmt.Errorf("marshal audit metadata: %w", err)
		}
		metaJSON = b
	}
	_, err := s.pool.Exec(ctx, `
		INSERT INTO audit_logs (actor, action, target_type, target_id, request_id, metadata)
		VALUES ($1, $2, $3, $4, $5, $6::jsonb)
	`, actor, action, targetType, targetID, requestID, string(metaJSON))
	return err
}

// ListAuditLogs returns recent audit log rows newest-first.
func (s *Store) ListAuditLogs(ctx context.Context, limit, offset int) ([]AuditLogEntry, error) {
	if s.pool == nil {
		return nil, errors.New("audit store unavailable")
	}
	limit, offset = normalizePagination(limit, offset)
	rows, err := s.pool.Query(ctx, `
		SELECT id, actor, action, target_type, target_id, request_id, metadata, created_at
		FROM audit_logs
		ORDER BY created_at DESC, id DESC
		LIMIT $1 OFFSET $2
	`, limit, offset)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make([]AuditLogEntry, 0)
	for rows.Next() {
		var e AuditLogEntry
		if err := rows.Scan(&e.ID, &e.Actor, &e.Action, &e.TargetType, &e.TargetID, &e.RequestID, &e.Metadata, &e.CreatedAt); err != nil {
			return nil, err
		}
		out = append(out, e)
	}
	return out, rows.Err()
}
