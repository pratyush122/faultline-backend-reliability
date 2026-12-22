package postgres

import (
	"strings"
	"unicode"
)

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

// ClassifySQL lexes sql according to PostgreSQL lexical rules (single quotes, E-strings,
// double-quoted identifiers, dollar-quoted strings, line comments, nested block comments,
// and semicolon separators) and returns the classified kinds of non-empty statements.
func ClassifySQL(sql string) []StmtKind {
	n := len(sql)
	var out []StmtKind
	var tokens []string
	prevWord := false

	flush := func() {
		if len(tokens) > 0 {
			out = append(out, classifyTokens(tokens))
			tokens = tokens[:0]
		}
		prevWord = false
	}

	i := 0
	for i < n {
		c := sql[i]

		// Whitespace
		if unicode.IsSpace(rune(c)) {
			prevWord = false
			i++
			continue
		}

		// Statement separator
		if c == ';' {
			flush()
			i++
			continue
		}

		// Line comment: -- ...\n
		if c == '-' && i+1 < n && sql[i+1] == '-' {
			prevWord = false
			i += 2
			for i < n && sql[i] != '\n' {
				i++
			}
			continue
		}

		// Nested block comment: /* ... /* ... */ ... */
		if c == '/' && i+1 < n && sql[i+1] == '*' {
			prevWord = false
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

		// E'...' or e'...' escape string literal (when E is standalone prefix)
		if (c == 'E' || c == 'e') && !prevWord && i+1 < n && sql[i+1] == '\'' {
			if len(tokens) < 3 {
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
			prevWord = false
			continue
		}

		// Standard single-quoted string literal '...' with '' escape
		if c == '\'' {
			if len(tokens) < 3 {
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
			prevWord = false
			continue
		}

		// Double-quoted identifier "..." with "" escape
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
			if len(tokens) < 3 {
				// Prefix sentinel prevents quoted identifiers like "COMMIT" matching keywords.
				tokens = append(tokens, "\"id\":"+sql[start:i])
			}
			prevWord = false
			continue
		}

		// Dollar-quoted string $$...$$ or $tag$...$tag$
		if c == '$' {
			if tag, ok := matchDollarTag(sql[i:]); ok {
				if len(tokens) < 3 {
					tokens = append(tokens, "<str>")
				}
				i += len(tag)
				endIdx := strings.Index(sql[i:], tag)
				if endIdx < 0 {
					i = n
				} else {
					i += endIdx + len(tag)
				}
				prevWord = false
				continue
			}
		}

		// Word / identifier / keyword
		if isWordStart(c) {
			start := i
			i++
			for i < n && isWordPart(sql[i]) {
				i++
			}
			// Check whether E/e immediately precedes a single quote (escape string literal).
			word := sql[start:i]
			if len(word) == 1 && (word == "E" || word == "e") && i < n && sql[i] == '\'' {
				if len(tokens) < 3 {
					tokens = append(tokens, "<str>")
				}
				i++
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
				prevWord = false
				continue
			}
			if len(tokens) < 3 {
				tokens = append(tokens, strings.ToUpper(word))
			}
			prevWord = true
			continue
		}

		prevWord = false
		i++
	}
	flush()
	return out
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
	if len(tokens) > 1 {
		second = tokens[1]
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
	case "ROLLBACK":
		// ROLLBACK TO [SAVEPOINT] rolls back only to a savepoint, keeping the transaction open.
		if second == "TO" {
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
	case "ROLLBACK":
		return StmtRollback
	case "INSERT", "UPDATE", "DELETE", "MERGE", "TRUNCATE", "CREATE", "ALTER", "DROP":
		return StmtWrite
	case "SELECT", "SHOW", "EXPLAIN", "VALUES":
		return StmtRead
	default:
		return StmtOther
	}
}
