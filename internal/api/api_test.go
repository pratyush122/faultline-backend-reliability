package api

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/pratyush122/faultline-backend-reliability/internal/queue"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

func TestNewServerFailClosedAuthConfig(t *testing.T) {
	store := queue.NewStore(nil)
	if _, err := NewServer(ServerConfig{Store: nil, APIToken: "a", WorkerToken: "b"}); err == nil {
		t.Fatal("expected error for nil store")
	}
	if _, err := NewServer(ServerConfig{Store: store, APIToken: "", WorkerToken: "b"}); err == nil {
		t.Fatal("expected error for empty API token")
	}
	if _, err := NewServer(ServerConfig{Store: store, APIToken: "a", WorkerToken: ""}); err == nil {
		t.Fatal("expected error for empty worker token")
	}
	if _, err := NewServer(ServerConfig{Store: store, APIToken: "same", WorkerToken: "same"}); err == nil {
		t.Fatal("expected error when API and worker tokens are equal")
	}
	if _, err := NewServer(ServerConfig{Store: store, APIToken: "same", WorkerToken: " same "}); err == nil {
		t.Fatal("expected error when trimmed API and worker tokens are equal")
	}
}

func TestAuthSeparationHealthAndHeaders(t *testing.T) {
	srv, err := NewServer(ServerConfig{
		Store:       queue.NewStore(nil),
		APIToken:    "api-secret-token",
		WorkerToken: "worker-secret-token",
		CORSOrigins: []string{"http://localhost:5173"},
		Version:     "test",
	})
	if err != nil {
		t.Fatal(err)
	}
	h := srv.Handler()

	// Public /health/live works without token and sets X-Request-Id & nosniff.
	req := httptest.NewRequest(http.MethodGet, "/health/live", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("health/live=%d, want 200", rec.Code)
	}
	if rec.Header().Get("X-Request-Id") == "" || rec.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("missing security headers: %v", rec.Header())
	}

	// API endpoint rejects missing token and worker token.
	for _, tok := range []string{"", "Bearer wrong", "Bearer worker-secret-token"} {
		r := httptest.NewRequest(http.MethodGet, "/api/v1/projects", nil)
		if tok != "" {
			r.Header.Set("Authorization", tok)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != http.StatusUnauthorized {
			t.Fatalf("GET /api/v1/projects with %q -> %d, want 401", tok, w.Code)
		}
	}

	// Worker registration endpoint rejects API token.
	r := httptest.NewRequest(http.MethodPost, "/api/v1/workers/register", bytes.NewBufferString(`{"id":"w1"}`))
	r.Header.Set("Authorization", "Bearer api-secret-token")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("POST /api/v1/workers/register with API token -> %d, want 401", w.Code)
	}

	// CORS allowlist permits configured origin only.
	opt := httptest.NewRequest(http.MethodOptions, "/api/v1/projects", nil)
	opt.Header.Set("Origin", "http://localhost:5173")
	ow := httptest.NewRecorder()
	h.ServeHTTP(ow, opt)
	if ow.Code != http.StatusNoContent || ow.Header().Get("Access-Control-Allow-Origin") != "http://localhost:5173" {
		t.Fatalf("expected CORS allow for configured origin, got code=%d headers=%v", ow.Code, ow.Header())
	}
	evil := httptest.NewRequest(http.MethodGet, "/health/live", nil)
	evil.Header.Set("Origin", "https://evil.example")
	ew := httptest.NewRecorder()
	h.ServeHTTP(ew, evil)
	if ew.Header().Get("Access-Control-Allow-Origin") != "" || ew.Header().Get("Vary") != "Origin" {
		t.Fatalf("expected Vary: Origin without ACAO for unapproved origin: %v", ew.Header())
	}

	// Unsanitized X-Request-Id is replaced by a fresh UUID.
	xr := httptest.NewRequest(http.MethodGet, "/health/live", nil)
	xr.Header.Set("X-Request-Id", "bad\nheader/val")
	xw := httptest.NewRecorder()
	h.ServeHTTP(xw, xr)
	if got := xw.Header().Get("X-Request-Id"); strings.ContainsAny(got, "\n/") || got == "" {
		t.Fatalf("unexpected sanitized request id: %q", got)
	}

	// Strict JSON rejects unknown fields and oversized body (413).
	bad := httptest.NewRequest(http.MethodPost, "/api/v1/scenarios/validate", bytes.NewBufferString(`{"extra":1}`))
	bad.Header.Set("Authorization", "Bearer api-secret-token")
	bw := httptest.NewRecorder()
	h.ServeHTTP(bw, bad)
	if bw.Code != http.StatusBadRequest || !strings.Contains(bw.Body.String(), "invalid_json") {
		t.Fatalf("expected 400 invalid_json for unknown field, got %d %s", bw.Code, bw.Body.String())
	}

	huge := httptest.NewRequest(http.MethodPost, "/api/v1/scenarios/validate", bytes.NewReader(bytes.Repeat([]byte("a"), MaxRequestBodyBytes+10)))
	huge.Header.Set("Authorization", "Bearer api-secret-token")
	hw := httptest.NewRecorder()
	h.ServeHTTP(hw, huge)
	if hw.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("expected 413 for oversized body, got %d %s", hw.Code, hw.Body.String())
	}

	// Both scenario_id and config together rejected with 400.
	both := httptest.NewRequest(http.MethodPost, "/api/v1/projects/11111111-2222-3333-4444-555555555555/runs", bytes.NewBufferString(`{"scenario_id":"11111111-2222-3333-4444-555555555556","config":{}}`))
	both.Header.Set("Authorization", "Bearer api-secret-token")
	bothW := httptest.NewRecorder()
	h.ServeHTTP(bothW, both)
	if bothW.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 when both scenario_id and config provided, got %d %s", bothW.Code, bothW.Body.String())
	}

	// Unknown HTTP methods fold into OTHER in metrics cardinality allowlist.
	if got := metricMethod("WEIRDMETHOD"); got != "OTHER" {
		t.Fatalf("expected OTHER for non-standard HTTP method, got %q", got)
	}
}

func TestServerRecordsHTTPStatusOnOTelSpan(t *testing.T) {
	exp := tracetest.NewInMemoryExporter()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exp))
	prevTP := otel.GetTracerProvider()
	otel.SetTracerProvider(tp)
	defer func() {
		_ = tp.Shutdown(context.Background())
		otel.SetTracerProvider(prevTP)
	}()

	srv, err := NewServer(ServerConfig{
		Store:       queue.NewStore(nil),
		APIToken:    "api-secret-token",
		WorkerToken: "worker-secret-token",
		Version:     "test",
	})
	if err != nil {
		t.Fatal(err)
	}
	// Trigger a 503 on unconfigured webhook secret (no DB needed).
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/webhooks/github", bytes.NewBufferString(`{}`))
	srv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503, got %d", rec.Code)
	}
	spans := exp.GetSpans()
	if len(spans) != 1 {
		t.Fatalf("expected 1 span, got %d", len(spans))
	}
	var gotStatus int64
	for _, a := range spans[0].Attributes {
		if a.Key == attribute.Key("http.response.status_code") {
			gotStatus = a.Value.AsInt64()
		}
	}
	if gotStatus != http.StatusServiceUnavailable {
		t.Fatalf("span http.response.status_code=%d, want 503", gotStatus)
	}
	if spans[0].Status.Code != codes.Error {
		t.Fatalf("expected span error status on 503, got %v", spans[0].Status)
	}
}
