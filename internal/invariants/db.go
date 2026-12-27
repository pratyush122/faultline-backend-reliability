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

// ValidateSingleStatement rejects empty queries and multi-statement SQL strings,
// ignoring semicolons inside single-quoted literals, E'...' escape strings,
// double-quoted identifiers, dollar-quoted blocks, and nested SQL comments.
func ValidateSingleStatement(sql string) error {
	trimmed := strings.TrimSpace(sql)
	if trimmed == "" {
		return errors.New("SQL query is empty")
	}
	trimmed = strings.TrimSuffix(trimmed, ";")
	inQuote := false
	inEscapeQuote := false
	inDoubleQuote := false
	inLineComment := false
	blockCommentDepth := 0
	dollarTag := ""

	for i := 0; i < len(trimmed); i++ {
		ch := trimmed[i]
		if inLineComment {
			if ch == '\n' {
				inLineComment = false
			}
			continue
		}
		if blockCommentDepth > 0 {
			if ch == '/' && i+1 < len(trimmed) && trimmed[i+1] == '*' {
				blockCommentDepth++
				i++
				continue
			}
			if ch == '*' && i+1 < len(trimmed) && trimmed[i+1] == '/' {
				blockCommentDepth--
				i++
			}
			continue
		}
		if dollarTag != "" {
			if strings.HasPrefix(trimmed[i:], dollarTag) {
				i += len(dollarTag) - 1
				dollarTag = ""
			}
			continue
		}
		if inEscapeQuote {
			if ch == '\\' && i+1 < len(trimmed) {
				i++
				continue
			}
			if ch == '\'' {
				if i+1 < len(trimmed) && trimmed[i+1] == '\'' {
					i++
					continue
				}
				inEscapeQuote = false
			}
			continue
		}
		if inQuote {
			if ch == '\'' {
				if i+1 < len(trimmed) && trimmed[i+1] == '\'' {
					i++
					continue
				}
				inQuote = false
			}
			continue
		}
		if inDoubleQuote {
			if ch == '"' {
				if i+1 < len(trimmed) && trimmed[i+1] == '"' {
					i++
					continue
				}
				inDoubleQuote = false
			}
			continue
		}

		if ch == '-' && i+1 < len(trimmed) && trimmed[i+1] == '-' {
			inLineComment = true
			i++
			continue
		}
		if ch == '/' && i+1 < len(trimmed) && trimmed[i+1] == '*' {
			blockCommentDepth = 1
			i++
			continue
		}
		if (ch == 'E' || ch == 'e') && i+1 < len(trimmed) && trimmed[i+1] == '\'' && (i == 0 || !isWordPart(trimmed[i-1])) {
			inEscapeQuote = true
			i++
			continue
		}
		if ch == '\'' {
			inQuote = true
			continue
		}
		if ch == '"' {
			inDoubleQuote = true
			continue
		}
		if ch == '$' {
			end := strings.IndexByte(trimmed[i+1:], '$')
			if end >= 0 {
				tag := trimmed[i : i+end+2]
				if isDollarTag(tag) {
					dollarTag = tag
					i += len(tag) - 1
					continue
				}
			}
		}
		if ch == ';' {
			return errors.New("multi-statement invariant queries are forbidden")
		}
	}
	return nil
}

func isWordPart(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || (b >= '0' && b <= '9') || b == '_' || b == '$'
}

func isDollarTag(tag string) bool {
	if len(tag) < 2 || tag[0] != '$' || tag[len(tag)-1] != '$' {
		return false
	}
	inner := tag[1 : len(tag)-1]
	for i := 0; i < len(inner); i++ {
		c := inner[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || c == '_' || (i > 0 && c >= '0' && c <= '9') {
			continue
		}
		return false
	}
	return true
}
