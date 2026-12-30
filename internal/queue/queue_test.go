package queue

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/pratyush122/faultline-backend-reliability/internal/domain"
)

func TestUUIDAndValidation(t *testing.T) {
	id, err := NewUUID()
	if err != nil {
		t.Fatal(err)
	}
	if !IsValidUUID(id) {
		t.Fatalf("generated UUID %q failed IsValidUUID", id)
	}
	if _, err := NormalizeUUID("NOT-A-UUID"); err == nil {
		t.Fatal("expected error for malformed UUID")
	}
	got, err := NormalizeUUID("  " + id + " ")
	if err != nil || got != id {
		t.Fatalf("NormalizeUUID failed: got=%q err=%v", got, err)
	}
}

func TestRetryBackoffBoundedWithJitter(t *testing.T) {
	d1 := RetryBackoff(1, time.Second, func() float64 { return 0.5 })
	if d1 != time.Second {
		t.Fatalf("attempt 1 midpoint backoff=%s, want 1s", d1)
	}
	dLow := RetryBackoff(1, time.Second, func() float64 { return 0.0 })
	if dLow != 500*time.Millisecond {
		t.Fatalf("attempt 1 low jitter=%s, want 500ms", dLow)
	}
	dCap := RetryBackoff(20, time.Second, func() float64 { return 1.0 })
	if dCap > maxRetryBackoff {
		t.Fatalf("capped backoff=%s exceeded %s", dCap, maxRetryBackoff)
	}
}

func TestRunFingerprintDeterministicAndSensitive(t *testing.T) {
	f1 := runFingerprint("p1", "sid1", "s1", "abc", 42, 0, 3, []byte(`{"a":1}`))
	f2 := runFingerprint("p1", "sid1", "s1", "abc", 42, 0, 3, []byte(`{"a":1}`))
	f3 := runFingerprint("p1", "sid1", "s1", "abc", 43, 0, 3, []byte(`{"a":1}`))
	f4 := runFingerprint("p1", "sid2", "s1", "abc", 42, 0, 3, []byte(`{"a":1}`))
	f5 := runFingerprint("p1", "sid1", "s1", "abc", 42, 5, 3, []byte(`{"a":1}`))
	f6 := runFingerprint("p1", "sid1", "s1", "abc", 42, 0, 5, []byte(`{"a":1}`))
	if f1 != f2 {
		t.Fatal("expected identical fingerprints")
	}
	for name, other := range map[string]string{"seed": f3, "scenario_id": f4, "priority": f5, "max_attempts": f6} {
		if f1 == other {
			t.Fatalf("expected different fingerprint when %s changes", name)
		}
	}
}

func TestRedactErrorTextScrubsBearerAndDSN(t *testing.T) {
	got := redactErrorText("failed Bearer eyJhbGciOiJIUzI1NiJ9.abc postgres://u:supersecret@db/app")
	if got == "" || got == "failed Bearer eyJhbGciOiJIUzI1NiJ9.abc postgres://u:supersecret@db/app" {
		t.Fatalf("expected redaction, got %q", got)
	}
	if len(got) > 0 && (contains(got, "eyJhbGci") || contains(got, "supersecret")) {
		t.Fatalf("secret leaked in redacted error: %q", got)
	}
}

func TestValidateProjectRepoAndConfig(t *testing.T) {
	if err := validateProjectRepoAndConfig("https://github.com/pratyush122/repo", json.RawMessage(`{"env":"demo"}`)); err != nil {
		t.Fatalf("expected valid project repo/config, got %v", err)
	}
	if err := validateProjectRepoAndConfig("https://user:token@github.com/org/repo", json.RawMessage(`{}`)); err == nil {
		t.Fatal("expected credentialed repository_url to be rejected")
	}
	if err := validateProjectRepoAndConfig("", json.RawMessage(`["not-an-object"]`)); err == nil {
		t.Fatal("expected non-object config JSON to be rejected")
	}
	if err := validateProjectRepoAndConfig("", json.RawMessage(`{"api_key":"secret123"}`)); err == nil {
		t.Fatal("expected secret field in config to be rejected")
	}
}

func contains(s, sub string) bool {
	return len(sub) > 0 && len(s) >= len(sub) && indexOf(s, sub) >= 0
}

func TestTruncateUTF8RuneSafe(t *testing.T) {
	in := strings.Repeat("a", 2047) + "ééé"
	got := truncate(in, 2048)
	if !utf8.ValidString(got) {
		t.Fatalf("truncate produced invalid UTF-8: len=%d", len(got))
	}
	if len(got) != 2047 {
		t.Fatalf("expected truncate to stop before 2-byte rune, got len=%d", len(got))
	}
}

func TestSanitizeReportPreservesLargeIntegerPrecision(t *testing.T) {
	rep := &domain.RunReport{
		Events: []domain.Event{{
			Sequence: 1,
			Payload:  json.RawMessage(`{"order_id":9007199254740993,"authorization":"Bearer sec"}`),
		}},
	}
	sanitized := sanitizeReportForStorage(rep)
	got := string(sanitized.Events[0].Payload)
	if !strings.Contains(got, "9007199254740993") {
		t.Fatalf("large integer precision lost in event payload: %s", got)
	}
	if strings.Contains(got, "sec") {
		t.Fatalf("secret leaked in event payload: %s", got)
	}
}

func indexOf(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}
