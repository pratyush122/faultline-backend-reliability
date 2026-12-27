package api

import (
	"bytes"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/pratyush122/faultline-backend-reliability/internal/queue"
)

func signWebhook(secret string, body []byte) string {
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	return "sha256=" + hex.EncodeToString(mac.Sum(nil))
}

func TestGitHubWebhookFailClosedAuth(t *testing.T) {
	// Unconfigured secret -> 503 fail-closed.
	disabledSrv, err := NewServer(ServerConfig{
		Store:       queue.NewStore(nil),
		APIToken:    "api-tok",
		WorkerToken: "wrk-tok",
		Version:     "test",
	})
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	req := httptest.NewRequest(http.MethodPost, "/webhooks/github", bytes.NewBufferString(`{}`))
	disabledSrv.Handler().ServeHTTP(rec, req)
	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("expected 503 when webhook secret unset, got %d", rec.Code)
	}

	// Configured secret -> invalid/missing signature returns 401; bad delivery header returns 400.
	secret := "super-secret-wh"
	srv, err := NewServer(ServerConfig{
		Store:               queue.NewStore(nil),
		APIToken:            "api-tok",
		WorkerToken:         "wrk-tok",
		GitHubWebhookSecret: secret,
		Version:             "test",
	})
	if err != nil {
		t.Fatal(err)
	}
	h := srv.Handler()

	body := []byte(`{"zen":"test"}`)
	badSigRec := httptest.NewRecorder()
	badSigReq := httptest.NewRequest(http.MethodPost, "/webhooks/github", bytes.NewReader(body))
	badSigReq.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(make([]byte, 32)))
	h.ServeHTTP(badSigRec, badSigReq)
	if badSigRec.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 for bad signature, got %d", badSigRec.Code)
	}

	badDelivRec := httptest.NewRecorder()
	badDelivReq := httptest.NewRequest(http.MethodPost, "/webhooks/github", bytes.NewReader(body))
	badDelivReq.Header.Set("X-Hub-Signature-256", signWebhook(secret, body))
	badDelivReq.Header.Set("X-GitHub-Delivery", "../evil")
	badDelivReq.Header.Set("X-GitHub-Event", "ping")
	h.ServeHTTP(badDelivRec, badDelivReq)
	if badDelivRec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid delivery header, got %d", badDelivRec.Code)
	}

	// Oversized webhook body (>1 MiB) -> 413.
	bigBody := bytes.Repeat([]byte("a"), MaxRequestBodyBytes+10)
	bigRec := httptest.NewRecorder()
	bigReq := httptest.NewRequest(http.MethodPost, "/webhooks/github", bytes.NewReader(bigBody))
	h.ServeHTTP(bigRec, bigReq)
	if bigRec.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("expected 413 for oversized webhook body, got %d", bigRec.Code)
	}

	// Installation routes strictly require API token (worker token rejected).
	for _, tc := range []struct{ method, path string }{
		{http.MethodGet, "/api/v1/github/installations"},
		{http.MethodPost, "/api/v1/github/installations"},
		{http.MethodPost, "/api/v1/github/installations/1/sync"},
	} {
		r := httptest.NewRequest(tc.method, tc.path, bytes.NewBufferString(`{}`))
		r.Header.Set("Authorization", "Bearer wrk-tok")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != http.StatusUnauthorized {
			t.Fatalf("%s %s with worker token -> %d, want 401", tc.method, tc.path, w.Code)
		}
	}
}
