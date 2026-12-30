package telemetry

import (
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strings"
)

const RedactedValue = "[REDACTED]"

var (
	dsnURLPattern     = regexp.MustCompile(`([a-zA-Z][a-zA-Z0-9+.-]*://[^\s:@/]*:)([^\s/?#,;"'<>]+)(@)`)
	keywordPassRe     = regexp.MustCompile(`(?i)(\bpassword\s*=\s*)(?:'[^']*'|"[^"]*"|[^\s]+)`)
	queryParamRe      = regexp.MustCompile(`([?&])([^=&\s#]+)=([^&\s#]*)`)
	standaloneTokenRe = regexp.MustCompile(`\b(?:ghp|gho|ghu|ghs|ghr)_[A-Za-z0-9_]{6,}|\bgithub_pat_[A-Za-z0-9_]{6,}|\bsk-[A-Za-z0-9_-]{6,}`)
	authTokenSchemeRe = regexp.MustCompile(`(?i)(\bauthorization\s*[:=]\s*token\s+)[A-Za-z0-9._~+/=-]+`)
	sensitiveExactSet = map[string]struct{}{
		"authorization":       {},
		"proxy-authorization": {},
		"cookie":              {},
		"set-cookie":          {},
		"x-api-key":           {},
		"api-key":             {},
		"api_key":             {},
		"apikey":              {},
		"password":            {},
		"passwd":              {},
		"secret":              {},
		"token":               {},
		"access_token":        {},
		"refresh_token":       {},
		"github_token":        {},
		"client_secret":       {},
		"private_key":         {},
		"card_number":         {},
		"cvv":                 {},
		"cvc":                 {},
		"pan":                 {},
	}
	sensitiveSubstrings = []string{
		"password",
		"passwd",
		"secret",
		"token",
		"api_key",
		"api-key",
		"authorization",
		"cookie",
		"card_number",
		"card-number",
		"cvv",
		"cvc",
		"private_key",
		"private-key",
		"client_secret",
		"client-secret",
		"signature",
	}
	bearerValueRe = regexp.MustCompile(`(?i)\b((?:bearer|basic)\s+)[A-Za-z0-9._~+/=-]+|\b(token\s+)(?:[A-Za-z0-9._~+/=-]*[0-9_][A-Za-z0-9._~+/=-]*|[A-Za-z0-9._~+/=-]{16,})`)
)

// IsSensitiveKey reports whether a header or object key should be redacted.
func IsSensitiveKey(key string) bool {
	norm := strings.ToLower(strings.TrimSpace(key))
	if _, ok := sensitiveExactSet[norm]; ok {
		return true
	}
	for _, marker := range sensitiveSubstrings {
		if strings.Contains(norm, marker) {
			return true
		}
	}
	return false
}

// RedactHeaders returns a copy of HTTP headers with sensitive values replaced.
func RedactHeaders(headers map[string]string) map[string]string {
	if headers == nil {
		return nil
	}
	out := make(map[string]string, len(headers))
	for k, v := range headers {
		if IsSensitiveKey(k) {
			out[k] = RedactedValue
			continue
		}
		out[k] = RedactDSN(v)
	}
	return out
}

// RedactAny recursively redacts sensitive keys and DSN passwords inside maps and slices.
func RedactAny(v any) any {
	switch t := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, val := range t {
			if IsSensitiveKey(k) {
				out[k] = RedactedValue
				continue
			}
			out[k] = RedactAny(val)
		}
		return out
	case map[string]string:
		out := make(map[string]any, len(t))
		for k, val := range t {
			if IsSensitiveKey(k) {
				out[k] = RedactedValue
				continue
			}
			out[k] = RedactDSN(val)
		}
		return out
	case map[string][]string:
		return redactStringSliceMap(t)
	case http.Header:
		return redactStringSliceMap(t)
	case map[any]any:
		out := make(map[string]any, len(t))
		for k, val := range t {
			ks := fmt.Sprint(k)
			if IsSensitiveKey(ks) {
				out[ks] = RedactedValue
				continue
			}
			out[ks] = RedactAny(val)
		}
		return out
	case []any:
		out := make([]any, len(t))
		for i, item := range t {
			out[i] = RedactAny(item)
		}
		return out
	case []string:
		out := make([]any, len(t))
		for i, item := range t {
			out[i] = RedactDSN(item)
		}
		return out
	case url.Values:
		out := make(map[string]any, len(t))
		for k, vals := range t {
			if IsSensitiveKey(k) {
				out[k] = RedactedValue
				continue
			}
			cp := make([]string, len(vals))
			for i, s := range vals {
				cp[i] = RedactDSN(s)
			}
			out[k] = cp
		}
		return out
	case string:
		return RedactDSN(t)
	default:
		return v
	}
}

// RedactDSN masks userinfo passwords in URL/DSN substrings, libpq password=... tokens,
// Bearer/Basic/token authorization values, and standalone provider tokens anywhere in text.
func RedactDSN(s string) string {
	out := dsnURLPattern.ReplaceAllString(s, "${1}"+RedactedValue+"${3}")
	out = keywordPassRe.ReplaceAllString(out, "${1}"+RedactedValue)
	out = authTokenSchemeRe.ReplaceAllString(out, "${1}"+RedactedValue)
	out = bearerValueRe.ReplaceAllString(out, "${1}${2}"+RedactedValue)
	out = standaloneTokenRe.ReplaceAllString(out, RedactedValue)
	return out
}

func redactStringSliceMap(m map[string][]string) map[string]any {
	out := make(map[string]any, len(m))
	for k, vals := range m {
		if IsSensitiveKey(k) {
			out[k] = RedactedValue
			continue
		}
		cp := make([]string, len(vals))
		for i, s := range vals {
			cp[i] = RedactDSN(s)
		}
		out[k] = cp
	}
	return out
}

// SanitizePath redacts sensitive query parameter values and embedded DSN passwords in URL paths.
func SanitizePath(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		redacted := queryParamRe.ReplaceAllStringFunc(raw, func(match string) string {
			m := queryParamRe.FindStringSubmatch(match)
			if len(m) != 4 {
				return match
			}
			key := m[2]
			if unesc, uErr := url.QueryUnescape(key); uErr == nil {
				key = unesc
			}
			if IsSensitiveKey(key) {
				return m[1] + m[2] + "=" + RedactedValue
			}
			val := m[3]
			if unesc, uErr := url.QueryUnescape(val); uErr == nil && RedactDSN(unesc) != unesc {
				return m[1] + m[2] + "=" + url.QueryEscape(RedactDSN(unesc))
			}
			return m[1] + m[2] + "=" + RedactDSN(val)
		})
		return RedactDSN(redacted)
	}
	if u.RawQuery == "" {
		return RedactDSN(raw)
	}
	q := u.Query()
	for k, vals := range q {
		if IsSensitiveKey(k) {
			q.Set(k, RedactedValue)
			continue
		}
		for i, v := range vals {
			vals[i] = RedactDSN(v)
		}
		q[k] = vals
	}
	u.RawQuery = q.Encode()
	return RedactDSN(u.String())
}

// SafeError returns an error message with embedded DSN passwords redacted.
func SafeError(err error) string {
	if err == nil {
		return ""
	}
	return fmt.Sprintf("%s", RedactDSN(err.Error()))
}
