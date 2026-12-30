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
	_, hasSemicolon := scanSQL(trimmed, false, true)
	if hasSemicolon {
		return errors.New("multi-statement invariant queries are forbidden")
	}
	return nil
}

// scanSQL lexes PostgreSQL SQL outside quotes and comments. When emitWords is true,
// it collects bare word tokens and unquoted lowercase double-quoted identifier contents.
// When stopOnSemicolon is true, scanning stops immediately on an unquoted semicolon.
func scanSQL(sql string, emitWords, stopOnSemicolon bool) ([]string, bool) {
	var out []string
	inQuote := false
	inEscapeQuote := false
	inDoubleQuote := false
	inLineComment := false
	blockDepth := 0
	dollarTag := ""

	var cur strings.Builder
	var dqBuf strings.Builder
	flush := func() {
		if emitWords && cur.Len() > 0 {
			out = append(out, cur.String())
		}
		cur.Reset()
	}
	flushDQ := func() {
		if emitWords && dqBuf.Len() > 0 {
			out = append(out, strings.ToLower(dqBuf.String()))
		}
		dqBuf.Reset()
	}

	for i := 0; i < len(sql); i++ {
		ch := sql[i]
		if inLineComment {
			if ch == '\n' {
				inLineComment = false
			}
			continue
		}
		if blockDepth > 0 {
			if ch == '/' && i+1 < len(sql) && sql[i+1] == '*' {
				blockDepth++
				i++
				continue
			}
			if ch == '*' && i+1 < len(sql) && sql[i+1] == '/' {
				blockDepth--
				i++
			}
			continue
		}
		if dollarTag != "" {
			if strings.HasPrefix(sql[i:], dollarTag) {
				i += len(dollarTag) - 1
				dollarTag = ""
			}
			continue
		}
		if inEscapeQuote {
			if ch == '\\' && i+1 < len(sql) {
				i++
				continue
			}
			if ch == '\'' {
				if i+1 < len(sql) && sql[i+1] == '\'' {
					i++
					continue
				}
				inEscapeQuote = false
			}
			continue
		}
		if inQuote {
			if ch == '\'' {
				if i+1 < len(sql) && sql[i+1] == '\'' {
					i++
					continue
				}
				inQuote = false
			}
			continue
		}
		if inDoubleQuote {
			if ch == '"' {
				if i+1 < len(sql) && sql[i+1] == '"' {
					if emitWords {
						dqBuf.WriteByte('"')
					}
					i++
					continue
				}
				flushDQ()
				inDoubleQuote = false
				continue
			}
			if emitWords {
				dqBuf.WriteByte(ch)
			}
			continue
		}

		if ch == '-' && i+1 < len(sql) && sql[i+1] == '-' {
			flush()
			inLineComment = true
			i++
			continue
		}
		if ch == '/' && i+1 < len(sql) && sql[i+1] == '*' {
			flush()
			blockDepth = 1
			i++
			continue
		}
		if (ch == 'E' || ch == 'e') && i+1 < len(sql) && sql[i+1] == '\'' && (i == 0 || !isWordPart(sql[i-1])) {
			flush()
			inEscapeQuote = true
			i++
			continue
		}
		if ch == '\'' {
			flush()
			inQuote = true
			continue
		}
		if ch == '"' {
			flush()
			inDoubleQuote = true
			continue
		}
		if ch == '$' && (i == 0 || !isWordPart(sql[i-1])) {
			end := strings.IndexByte(sql[i+1:], '$')
			if end >= 0 {
				tag := sql[i : i+end+2]
				if isDollarTag(tag) {
					flush()
					dollarTag = tag
					i += len(tag) - 1
					continue
				}
			}
		}
		if ch == ';' {
			flush()
			if stopOnSemicolon {
				return out, true
			}
			continue
		}
		if emitWords {
			if (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || (ch >= '0' && ch <= '9') || ch == '_' {
				cur.WriteByte(ch)
				continue
			}
			flush()
		}
	}
	flush()
	if inDoubleQuote {
		flushDQ()
	}
	return out, false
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
