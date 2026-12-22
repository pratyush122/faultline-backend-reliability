package telemetry

import (
	"bytes"
	"log/slog"
	"strings"
	"testing"
)

func TestRedactHeaders(t *testing.T) {
	in := map[string]string{
		"Authorization":   "Bearer secret-jwt",
		"Cookie":          "session=abc",
		"X-API-Key":       "sk_test_123",
		"Idempotency-Key": "checkout-1",
		"X-DB-URL":        "postgres://admin:supersecret@db:5432/app",
	}

	got := RedactHeaders(in)
	if got["Authorization"] != RedactedValue {
		t.Fatalf("Authorization not redacted: %q", got["Authorization"])
	}
	if got["Cookie"] != RedactedValue {
		t.Fatalf("Cookie not redacted: %q", got["Cookie"])
	}
	if got["X-API-Key"] != RedactedValue {
		t.Fatalf("X-API-Key not redacted: %q", got["X-API-Key"])
	}
	if got["Idempotency-Key"] != "checkout-1" {
		t.Fatalf("Idempotency-Key unexpectedly modified: %q", got["Idempotency-Key"])
	}
	if strings.Contains(got["X-DB-URL"], "supersecret") {
		t.Fatalf("DSN password leaked: %q", got["X-DB-URL"])
	}
}

func TestRedactAnyNested(t *testing.T) {
	in := map[string]any{
		"customer_id": "cust-1",
		"nested": map[string]any{
			"password":    "pw123",
			"card_number": "4111111111111111",
			"dsn":         "postgres://user:pass123@localhost:5432/test",
		},
		"items": []any{
			map[string]any{"access_token": "tok_xyz", "qty": 1},
		},
	}

	got := RedactAny(in).(map[string]any)
	nested := got["nested"].(map[string]any)
	if nested["password"] != RedactedValue || nested["card_number"] != RedactedValue {
		t.Fatalf("nested secrets not redacted: %#v", nested)
	}
	if strings.Contains(nested["dsn"].(string), "pass123") {
		t.Fatalf("nested DSN password leaked: %v", nested["dsn"])
	}
	item := got["items"].([]any)[0].(map[string]any)
	if item["access_token"] != RedactedValue {
		t.Fatalf("slice secret not redacted: %#v", item)
	}
}

func TestLoggerRedactsAttributes(t *testing.T) {
	var buf bytes.Buffer
	log := NewLogger(&buf, "json", slog.LevelInfo)
	log.Info("connecting",
		slog.String("component", "runner"),
		slog.String("password", "hunter2"),
		slog.String("database_url", "postgres://app:mysecret@pg:5432/orders"),
	)
	out := buf.String()
	if strings.Contains(out, "hunter2") || strings.Contains(out, "mysecret") {
		t.Fatalf("secret leaked in log output: %s", out)
	}
	if !strings.Contains(out, RedactedValue) {
		t.Fatalf("expected redaction marker in log output: %s", out)
	}
}

func TestRedactDSNInsideProseAndKeywordFormat(t *testing.T) {
	in := `dial failed: postgres://app:topsecret99@db:5432/orders?sslmode=disable (timeout)`
	got := RedactDSN(in)
	if strings.Contains(got, "topsecret99") {
		t.Fatalf("wrapped DSN password leaked: %q", got)
	}
	if !strings.Contains(got, RedactedValue) {
		t.Fatalf("expected redaction marker in %q", got)
	}

	kw := `host=db user=app password=my_kw_pass dbname=orders`
	gotKW := RedactDSN(kw)
	if strings.Contains(gotKW, "my_kw_pass") {
		t.Fatalf("keyword DSN password leaked: %q", gotKW)
	}
}

func TestRedactAnyStringMapAndHyphenatedKeys(t *testing.T) {
	got := RedactAny(map[string]string{
		"X-Card-Number":   "4111-1111",
		"X-Hub-Signature": "sha256=abc",
		"OK":              "yes",
	}).(map[string]any)
	if got["X-Card-Number"] != RedactedValue || got["X-Hub-Signature"] != RedactedValue {
		t.Fatalf("sensitive string-map keys not redacted: %#v", got)
	}
	if got["OK"] != "yes" {
		t.Fatalf("safe key modified: %#v", got)
	}
}

func TestSanitizePathRedactsSensitiveQueryParams(t *testing.T) {
	in := "/checkout?token=secret123&dsn=postgres%3A%2F%2Fu%3Apw99%40db%2Fapp&item=book"
	got := SanitizePath(in)
	if strings.Contains(got, "secret123") || strings.Contains(got, "pw99") {
		t.Fatalf("sensitive query value leaked: %q", got)
	}
	if !strings.Contains(got, "item=book") {
		t.Fatalf("safe query parameter lost: %q", got)
	}
	if plain := SanitizePath("/checkout"); plain != "/checkout" {
		t.Fatalf("plain path modified: %q", plain)
	}
}
