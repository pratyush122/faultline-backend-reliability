package invariants

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/pratyush122/faultline-backend-reliability/internal/domain"
)

const MaxInvariantSQLLen = 4096

var (
	// ErrUnapprovedInvariant is returned whenever execution is attempted before human approval.
	ErrUnapprovedInvariant = errors.New("invariant must be explicitly approved before execution")

	sqlIdentRe = regexp.MustCompile(`^[a-zA-Z_][a-zA-Z0-9_]{0,62}$`)

	// Forbidden SQL keywords/functions scanned only outside string literals and comments.
	forbiddenReadOnlyTokens = map[string]struct{}{
		"insert":               {},
		"update":               {},
		"delete":               {},
		"merge":                {},
		"drop":                 {},
		"alter":                {},
		"create":               {},
		"truncate":             {},
		"grant":                {},
		"revoke":               {},
		"copy":                 {},
		"call":                 {},
		"do":                   {},
		"set":                  {},
		"reset":                {},
		"vacuum":               {},
		"analyze":              {},
		"lock":                 {},
		"reindex":              {},
		"cluster":              {},
		"comment":              {},
		"into":                 {},
		"listen":               {},
		"notify":               {},
		"unlisten":             {},
		"discard":              {},
		"prepare":              {},
		"execute":              {},
		"deallocate":           {},
		"pg_sleep":             {},
		"pg_read_file":         {},
		"pg_read_binary_file":  {},
		"pg_write_file":        {},
		"pg_ls_dir":            {},
		"pg_stat_file":         {},
		"pg_terminate_backend": {},
		"pg_cancel_backend":    {},
		"dblink":               {},
		"dblink_exec":          {},
		"lo_import":            {},
		"lo_export":            {},
		"lo_unlink":            {},
		"nextval":              {},
		"setval":               {},
		"currval":              {},
		"lastval":              {},
	}
)

// CustomInvariantSpec defines a user- or suggestion-originated read-only SQL invariant.
type CustomInvariantSpec struct {
	Name             string `json:"name"`
	QuerySQL         string `json:"query_sql"`
	ExpectedOperator string `json:"expected_operator"` // "eq_zero" or "gt_zero"
	Status           string `json:"status"`            // Must equal "approved" before execution
}

// ValidateReadOnlyInvariantSQL enforces strict single-statement read-only SELECT/WITH checks
// with zero DDL, DML, locking clauses, file/network exfiltration functions, or sequence mutation.
func ValidateReadOnlyInvariantSQL(sql string) error {
	if len(sql) > MaxInvariantSQLLen {
		return fmt.Errorf("invariant SQL exceeds %d bytes", MaxInvariantSQLLen)
	}
	if err := ValidateSingleStatement(sql); err != nil {
		return err
	}
	tokens := scanSQLWords(sql)
	if len(tokens) == 0 {
		return errors.New("invariant SQL contains no executable statement")
	}
	first := strings.ToLower(tokens[0])
	if first != "select" && first != "with" {
		return fmt.Errorf("invariant SQL must start with SELECT or WITH (got %q)", tokens[0])
	}
	for i, raw := range tokens {
		tok := strings.ToLower(raw)
		if _, banned := forbiddenReadOnlyTokens[tok]; banned {
			return fmt.Errorf("forbidden keyword or function %q in read-only invariant SQL", raw)
		}
		if tok == "for" && i+1 < len(tokens) {
			next := strings.ToLower(tokens[i+1])
			if next == "update" || next == "share" || next == "no" {
				return errors.New("row-locking FOR UPDATE/SHARE clauses are forbidden in invariant SQL")
			}
		}
	}
	return nil
}

// scanSQLWords returns bare word tokens outside quotes and SQL comments.
func scanSQLWords(sql string) []string {
	var out []string
	inQuote := false
	inEscapeQuote := false
	inDoubleQuote := false
	inLineComment := false
	blockDepth := 0
	dollarTag := ""

	var cur strings.Builder
	flush := func() {
		if cur.Len() > 0 {
			out = append(out, cur.String())
			cur.Reset()
		}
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
					i++
					continue
				}
				inDoubleQuote = false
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
		if ch == '$' {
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
		if (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || (ch >= '0' && ch <= '9') || ch == '_' {
			cur.WriteByte(ch)
			continue
		}
		flush()
	}
	flush()
	return out
}

// EvaluateCustomSQLScalar evaluates an approved read-only SQL scalar invariant against a DB URL.
// It refuses unapproved SQL, re-validates read-only safety, executes inside a REPEATABLE READ
// READ ONLY transaction with a 5s timeout, and never treats errors as PASS.
func EvaluateCustomSQLScalar(ctx context.Context, dbURL string, spec CustomInvariantSpec) domain.InvariantResult {
	start := time.Now()
	res := domain.InvariantResult{
		Name:    spec.Name,
		Verdict: domain.VerdictError,
	}
	if spec.Status != "approved" {
		res.Message = ErrUnapprovedInvariant.Error()
		res.DurationMS = time.Since(start).Milliseconds()
		return res
	}
	if err := ValidateReadOnlyInvariantSQL(spec.QuerySQL); err != nil {
		res.Message = err.Error()
		res.DurationMS = time.Since(start).Milliseconds()
		return res
	}
	op := strings.TrimSpace(spec.ExpectedOperator)
	if op != "eq_zero" && op != "gt_zero" {
		res.Message = fmt.Sprintf("unsupported expected_operator %q", op)
		res.DurationMS = time.Since(start).Milliseconds()
		return res
	}

	pool, err := OpenReadOnlyPool(ctx, dbURL)
	if err != nil {
		res.Message = err.Error()
		res.DurationMS = time.Since(start).Milliseconds()
		return res
	}
	defer pool.Close()

	tx, err := pool.BeginTx(ctx, pgx.TxOptions{
		IsoLevel:   pgx.RepeatableRead,
		AccessMode: pgx.ReadOnly,
	})
	if err != nil {
		res.Message = fmt.Sprintf("begin read-only tx: %v", err)
		res.DurationMS = time.Since(start).Milliseconds()
		return res
	}
	defer func() { _ = tx.Rollback(ctx) }()

	var count int64
	if err := tx.QueryRow(ctx, spec.QuerySQL).Scan(&count); err != nil {
		res.Message = fmt.Sprintf("query execution failed: %v", err)
		res.DurationMS = time.Since(start).Milliseconds()
		return res
	}

	sum := sha256.Sum256([]byte(spec.QuerySQL))
	res.Actual = fmt.Sprintf("%d", count)
	res.Evidence = map[string]any{
		"scalar_value": count,
		"query_sha256": hex.EncodeToString(sum[:]),
	}
	res.DurationMS = time.Since(start).Milliseconds()

	switch op {
	case "eq_zero":
		res.Expected = "0 violations"
		if count == 0 {
			res.Verdict = domain.VerdictPass
			res.Message = "0 invariant violations detected"
		} else {
			res.Verdict = domain.VerdictFail
			res.Message = fmt.Sprintf("%d invariant violation(s) detected", count)
		}
	case "gt_zero":
		res.Expected = "> 0"
		if count > 0 {
			res.Verdict = domain.VerdictPass
			res.Message = fmt.Sprintf("condition satisfied (count=%d)", count)
		} else {
			res.Verdict = domain.VerdictFail
			res.Message = "expected count > 0, got 0"
		}
	}
	return res
}

func safeQuoteIdent(ident string) (string, bool) {
	if !sqlIdentRe.MatchString(ident) {
		return "", false
	}
	return `"` + ident + `"`, true
}
