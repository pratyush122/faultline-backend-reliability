package telemetry

import (
	"fmt"
	"net/url"
	"strings"
)

const RedactedValue = "[REDACTED]"

var sensitiveKeys = map[string]struct{}{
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

// IsSensitiveKey reports whether a header or object key should be redacted.
func IsSensitiveKey(key string) bool {
	norm := strings.ToLower(strings.TrimSpace(key))
	if _, ok := sensitiveKeys[norm]; ok {
		return true
	}
	for _, marker := range []string{"password", "secret", "token", "api_key", "api-key", "authorization", "cookie", "card_number"} {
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

// RedactValue recursively redacts sensitive keys and DSN passwords inside maps and slices.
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
	case []any:
		out := make([]any, len(t))
		for i, item := range t {
			out[i] = RedactAny(item)
		}
		return out
	case string:
		return RedactDSN(t)
	default:
		return v
	}
}

// RedactDSN masks userinfo passwords inside URL/DSN strings such as postgres://user:pass@host/db.
func RedactDSN(s string) string {
	trimmed := strings.TrimSpace(s)
	if !strings.Contains(trimmed, "://") || !strings.Contains(trimmed, "@") {
		return s
	}
	u, err := url.Parse(trimmed)
	if err != nil || u.User == nil {
		return s
	}
	if _, hasPass := u.User.Password(); !hasPass {
		return s
	}
	u.User = url.UserPassword(u.User.Username(), RedactedValue)
	// url.URL percent-encodes brackets; keep marker readable.
	return strings.ReplaceAll(u.String(), "%5BREDACTED%5D", RedactedValue)
}

// SafeError returns an error message with embedded DSN passwords redacted.
func SafeError(err error) string {
	if err == nil {
		return ""
	}
	return fmt.Sprintf("%s", RedactDSN(err.Error()))
}
