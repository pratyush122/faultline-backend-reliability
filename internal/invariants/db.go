package invariants

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// OpenReadOnlyPool opens a small read-only PostgreSQL pool with bounded statement_timeout.
func OpenReadOnlyPool(ctx context.Context, dsn string) (*pgxpool.Pool, error) {
	if strings.TrimSpace(dsn) == "" {
		return nil, errors.New("database DSN is empty")
	}
	cfg, err := pgxpool.ParseConfig(dsn)
	if err != nil {
		return nil, fmt.Errorf("parse database DSN: %w", err)
	}
	cfg.MaxConns = 2
	cfg.MinConns = 0
	cfg.ConnConfig.ConnectTimeout = 5 * time.Second
	if cfg.ConnConfig.RuntimeParams == nil {
		cfg.ConnConfig.RuntimeParams = map[string]string{}
	}
	cfg.ConnConfig.RuntimeParams["default_transaction_read_only"] = "on"
	cfg.ConnConfig.RuntimeParams["statement_timeout"] = "5000"

	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		return nil, fmt.Errorf("open read-only pool: %w", err)
	}
	return pool, nil
}

// ValidateSingleStatement rejects empty queries and obvious multi-statement SQL strings.
func ValidateSingleStatement(sql string) error {
	trimmed := strings.TrimSpace(sql)
	if trimmed == "" {
		return errors.New("SQL query is empty")
	}
	// Strip single trailing semicolon and reject any remaining semicolons outside single quotes.
	trimmed = strings.TrimSuffix(trimmed, ";")
	inQuote := false
	for i := 0; i < len(trimmed); i++ {
		ch := trimmed[i]
		if ch == '\'' {
			if i+1 < len(trimmed) && trimmed[i+1] == '\'' {
				i++
				continue
			}
			inQuote = !inQuote
		}
		if ch == ';' && !inQuote {
			return errors.New("multi-statement invariant queries are forbidden")
		}
	}
	return nil
}
