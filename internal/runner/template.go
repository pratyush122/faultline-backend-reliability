package runner

import (
	"strconv"
	"strings"
)

// RenderTemplate substitutes {{run_id}} and {{request_index}} placeholders inside strings.
func RenderTemplate(raw, runID string, requestIndex int) string {
	out := strings.ReplaceAll(raw, "{{run_id}}", runID)
	out = strings.ReplaceAll(out, "{{request_index}}", strconv.Itoa(requestIndex))
	return out
}

// RenderHeaders applies template substitution across HTTP request headers.
func RenderHeaders(headers map[string]string, runID string, requestIndex int) map[string]string {
	if headers == nil {
		return nil
	}
	out := make(map[string]string, len(headers))
	for k, v := range headers {
		out[k] = RenderTemplate(v, runID, requestIndex)
	}
	return out
}
