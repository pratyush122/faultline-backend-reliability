package github

import (
	"strings"
	"testing"

	"github.com/pratyush122/faultline-backend-reliability/internal/domain"
)

func FuzzParseWebhookEvent(f *testing.F) {
	f.Add("pull_request", []byte(`{"action":"opened","number":1,"repository":{"full_name":"a/b"},"pull_request":{"head":{"sha":"0123456789abcdef0123456789abcdef01234567","repo":{"fork":false,"full_name":"a/b"}}}}`))
	f.Add("ping", []byte(`{"repository":{"full_name":"a/b"}}`))
	f.Add("pull_request", []byte(`{}`))
	f.Fuzz(func(_ *testing.T, eventType string, raw []byte) {
		_, _ = ParseWebhookEvent(eventType, raw)
	})
}

func FuzzRenderMarkdownReport(f *testing.F) {
	f.Add("crash-after-payment", "FAIL", "one_charge_per_checkout", "2 charges "+CommentMarker+" <script>")
	f.Add("s|t\\u\n", "BOGUS`|", "inv[a](b)", "Bearer secret123\u202E")
	f.Fuzz(func(t *testing.T, scenario, verdict, invName, actual string) {
		md := RenderMarkdownReport([]*domain.RunReport{
			{
				Scenario: scenario,
				AppImage: "faultline/checkout:test",
				Verdict:  domain.Verdict(verdict),
				Invariants: []domain.InvariantResult{
					{Name: invName, Verdict: domain.Verdict(verdict), Actual: actual},
				},
			},
		}, PRMetadata{Repository: "pratyush122/faultline", PRNumber: 1, CommitSHA: "0123456789abcdef0123456789abcdef01234567"})
		if got := strings.Count(md, CommentMarker); got != 1 {
			t.Fatalf("CommentMarker invariant violated: count=%d", got)
		}
	})
}
