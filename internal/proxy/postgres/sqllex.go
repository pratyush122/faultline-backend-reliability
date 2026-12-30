package postgres

import "strings"

// StmtKind classifies a PostgreSQL SQL statement without relying on naive substring matching.
type StmtKind string

const (
	StmtBegin    StmtKind = "BEGIN"
	StmtCommit   StmtKind = "COMMIT"
	StmtRollback StmtKind = "ROLLBACK"
	StmtWrite    StmtKind = "WRITE"
	StmtRead     StmtKind = "READ"
	StmtOther    StmtKind = "OTHER"
)

// StmtInfo carries the classified statement kind plus whether AND CHAIN keeps a transaction open.
type StmtInfo struct {
	Kind  StmtKind
	Chain bool
}

// ClassifySQL returns only the StmtKind sequence for non-empty statements in sql.
func ClassifySQL(sql string) []StmtKind {
	detailed := ClassifySQLDetailed(sql)
	if len(detailed) == 0 {
		return nil
	}
	out := make([]StmtKind, len(detailed))
	for i, info := range detailed {
		out[i] = info.Kind
	}
	return out
}

// ClassifySQLDetailed lexes sql according to PostgreSQL lexical rules (single quotes, E-strings,
// double-quoted identifiers, dollar-quoted strings, line comments, nested block comments,
// semicolon separators, parenthesized WITH CTE DML detection, and ROLLBACK [WORK|TRANSACTION] TO)
// and returns the classified info for each non-empty statement.
func ClassifySQLDetailed(sql string) []StmtInfo {
	n := len(sql)
	var out []StmtInfo
	var tokens []string
	parenDepth := 0
	beginAtomicDepth := 0
	atomicCaseDepth := 0
	withHasDML := false
	pendingCTEOpen := false
	cteBodyStart := false
	inWithMain := false
	afterCTEClose := false
	hasChain := false
	prevToken := ""

	flush := func() {
		if len(tokens) > 0 {
			kind := classifyTokens(tokens)
			if kind == StmtRead && tokens[0] == "WITH" && withHasDML {
				kind = StmtWrite
			}
			chain := (kind == StmtCommit || kind == StmtRollback) && hasChain
			out = append(out, StmtInfo{Kind: kind, Chain: chain})
			tokens = tokens[:0]
		}
		parenDepth = 0
		beginAtomicDepth = 0
		atomicCaseDepth = 0
		withHasDML = false
		pendingCTEOpen = false
		cteBodyStart = false
		inWithMain = false
		afterCTEClose = false
		hasChain = false
		prevToken = ""
	}

	i := 0
	for i < n {
		c := sql[i]

		// PostgreSQL scan.l whitespace bytes only.
		if c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\f' {
			i++
			continue
		}

		// Statement separator (suppressed inside BEGIN ATOMIC ... END; bodies)
		if c == ';' {
			if beginAtomicDepth == 0 {
				flush()
			}
			i++
			continue
		}

		if c == '(' {
			parenDepth++
			if pendingCTEOpen {
				pendingCTEOpen = false
				cteBodyStart = true
			}
			afterCTEClose = false
			prevToken = "("
			i++
			continue
		}
		if c == ')' {
			if parenDepth > 0 {
				parenDepth--
				if parenDepth == 0 && len(tokens) > 0 && tokens[0] == "WITH" && !inWithMain {
					afterCTEClose = true
				}
			}
			cteBodyStart = false
			prevToken = ")"
			i++
			continue
		}

		// Line comment: -- ...\n
		if c == '-' && i+1 < n && sql[i+1] == '-' {
			i += 2
			for i < n && sql[i] != '\n' {
				i++
			}
			continue
		}

		// Nested block comment: /* ... /* ... */ ... */
		if c == '/' && i+1 < n && sql[i+1] == '*' {
			i += 2
			depth := 1
			for i < n && depth > 0 {
				if sql[i] == '/' && i+1 < n && sql[i+1] == '*' {
					depth++
					i += 2
					continue
				}
				if sql[i] == '*' && i+1 < n && sql[i+1] == '/' {
					depth--
					i += 2
					continue
				}
				i++
			}
			continue
		}

		// E'...' or e'...' escape string literal (standalone prefix).
		if (c == 'E' || c == 'e') && i+1 < n && sql[i+1] == '\'' {
			if len(tokens) < 4 {
				tokens = append(tokens, "<str>")
			}
			i += 2
			for i < n {
				if sql[i] == '\\' && i+1 < n {
					i += 2
					continue
				}
				if sql[i] == '\'' {
					if i+1 < n && sql[i+1] == '\'' {
						i += 2
						continue
					}
					i++
					break
				}
				i++
			}
			prevToken = "<str>"
			continue
		}

		// Standard single-quoted string literal '...' with '' escape.
		if c == '\'' {
			if len(tokens) < 4 {
				tokens = append(tokens, "<str>")
			}
			i++
			for i < n {
				if sql[i] == '\'' {
					if i+1 < n && sql[i+1] == '\'' {
						i += 2
						continue
					}
					i++
					break
				}
				i++
			}
			prevToken = "<str>"
			continue
		}

		// Double-quoted identifier "..." with "" escape.
		if c == '"' {
			start := i
			i++
			for i < n {
				if sql[i] == '"' {
					if i+1 < n && sql[i+1] == '"' {
						i += 2
						continue
					}
					i++
					break
				}
				i++
			}
			if len(tokens) < 4 {
				tokens = append(tokens, "\"id\":"+sql[start:i])
			}
			prevToken = "<id>"
			continue
		}

		// Dollar-quoted string $$...$$ or $tag$...$tag$.
		if c == '$' {
			if tag, ok := matchDollarTag(sql[i:]); ok {
				if len(tokens) < 4 {
					tokens = append(tokens, "<str>")
				}
				i += len(tag)
				endIdx := strings.Index(sql[i:], tag)
				if endIdx < 0 {
					i = n
				} else {
					i += endIdx + len(tag)
				}
				prevToken = "<str>"
				continue
			}
		}

		// Word / identifier / keyword.
		if isWordStart(c) {
			start := i
			i++
			for i < n && isWordPart(sql[i]) {
				i++
			}
			upper := strings.ToUpper(sql[start:i])
			if len(tokens) < 4 {
				tokens = append(tokens, upper)
			}
			if len(tokens) > 0 && tokens[0] == "WITH" {
				if parenDepth == 0 && !inWithMain {
					if upper == "AS" {
						pendingCTEOpen = true
						afterCTEClose = false
					} else if pendingCTEOpen && (upper == "NOT" || upper == "MATERIALIZED") {
						// Keep pendingCTEOpen active for AS [NOT] MATERIALIZED (...).
					} else {
						pendingCTEOpen = false
						if afterCTEClose {
							if isDMLKeyword(upper) {
								withHasDML = true
							}
							inWithMain = true
							afterCTEClose = false
						}
					}
				} else if parenDepth >= 1 && cteBodyStart {
					if isDMLKeyword(upper) {
						withHasDML = true
					}
					cteBodyStart = false
				}
			}
			if prevToken == "BEGIN" && upper == "ATOMIC" {
				beginAtomicDepth++
			} else if beginAtomicDepth > 0 {
				if upper == "CASE" && prevToken != "END" {
					atomicCaseDepth++
				} else if upper == "END" {
					next := peekNextWord(sql[i:])
					if next == "IF" || next == "LOOP" {
						// END IF / END LOOP closes a nested control block, not BEGIN ATOMIC.
					} else if atomicCaseDepth > 0 {
						atomicCaseDepth--
					} else {
						beginAtomicDepth--
					}
				}
			}
			if prevToken == "AND" && upper == "CHAIN" && parenDepth == 0 && beginAtomicDepth == 0 {
				hasChain = true
			}
			prevToken = upper
			continue
		}

		if c == ',' && parenDepth == 0 {
			afterCTEClose = false
		}
		prevToken = ""
		i++
	}
	flush()
	return out
}

func isDMLKeyword(upper string) bool {
	switch upper {
	case "INSERT", "UPDATE", "DELETE", "MERGE":
		return true
	default:
		return false
	}
}

func peekNextWord(s string) string {
	n := len(s)
	i := 0
	for i < n {
		c := s[i]
		if c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\f' {
			i++
			continue
		}
		if c == '-' && i+1 < n && s[i+1] == '-' {
			i += 2
			for i < n && s[i] != '\n' {
				i++
			}
			continue
		}
		if c == '/' && i+1 < n && s[i+1] == '*' {
			i += 2
			depth := 1
			for i < n && depth > 0 {
				if s[i] == '/' && i+1 < n && s[i+1] == '*' {
					depth++
					i += 2
					continue
				}
				if s[i] == '*' && i+1 < n && s[i+1] == '/' {
					depth--
					i += 2
					continue
				}
				i++
			}
			continue
		}
		if isWordStart(c) {
			start := i
			i++
			for i < n && isWordPart(s[i]) {
				i++
			}
			return strings.ToUpper(s[start:i])
		}
		return ""
	}
	return ""
}

func isWordStart(c byte) bool {
	return (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || c == '_' || c >= 0x80
}

func isWordPart(c byte) bool {
	return isWordStart(c) || (c >= '0' && c <= '9') || c == '$'
}

func matchDollarTag(s string) (string, bool) {
	if len(s) < 2 || s[0] != '$' {
		return "", false
	}
	if s[1] == '$' {
		return "$$", true
	}
	if !isWordStart(s[1]) {
		return "", false
	}
	for i := 2; i < len(s); i++ {
		if s[i] == '$' {
			return s[:i+1], true
		}
		c := s[i]
		if !isWordStart(c) && !(c >= '0' && c <= '9') {
			return "", false
		}
	}
	return "", false
}

func classifyTokens(tokens []string) StmtKind {
	first := tokens[0]
	second := ""
	third := ""
	if len(tokens) > 1 {
		second = tokens[1]
	}
	if len(tokens) > 2 {
		third = tokens[2]
	}
	switch first {
	case "BEGIN":
		return StmtBegin
	case "START":
		if second == "TRANSACTION" {
			return StmtBegin
		}
		return StmtOther
	case "COMMIT", "END":
		return StmtCommit
	case "ABORT":
		return StmtRollback
	case "ROLLBACK":
		// ROLLBACK [WORK|TRANSACTION] TO [SAVEPOINT] keeps the outer transaction open.
		if second == "TO" || ((second == "WORK" || second == "TRANSACTION") && third == "TO") {
			return StmtOther
		}
		return StmtRollback
	case "SAVEPOINT", "RELEASE", "PREPARE":
		return StmtOther
	case "INSERT", "UPDATE", "DELETE", "MERGE", "TRUNCATE", "CREATE", "ALTER", "DROP":
		return StmtWrite
	case "SELECT", "WITH", "VALUES", "SHOW", "EXPLAIN", "TABLE":
		return StmtRead
	default:
		return StmtOther
	}
}

// ClassifyCommandTag maps a PostgreSQL CommandComplete tag to StmtKind when available.
func ClassifyCommandTag(tag string) StmtKind {
	fields := strings.Fields(strings.ToUpper(strings.TrimSpace(tag)))
	if len(fields) == 0 {
		return StmtOther
	}
	switch fields[0] {
	case "BEGIN", "START":
		return StmtBegin
	case "COMMIT":
		return StmtCommit
	case "ROLLBACK", "ABORT":
		return StmtRollback
	case "INSERT", "UPDATE", "DELETE", "MERGE", "TRUNCATE", "CREATE", "ALTER", "DROP":
		return StmtWrite
	case "SELECT", "SHOW", "EXPLAIN", "VALUES":
		return StmtRead
	default:
		return StmtOther
	}
}
