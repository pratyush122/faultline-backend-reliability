package api

import (
	"fmt"
	"math"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/pratyush122/faultline-backend-reliability/internal/queue"
)

func TestRateLimiterTokenBucketAndBounds(t *testing.T) {
	if newRateLimiter(math.NaN(), 5) != nil || newRateLimiter(math.Inf(1), 5) != nil || newRateLimiter(-1, 5) != nil {
		t.Fatal("expected NaN/Inf/negative RPS to fail closed to disabled limiter")
	}
	if rlHuge := newRateLimiter(1e30, 0); rlHuge == nil || rlHuge.burst != maxRateLimitBurst {
		t.Fatalf("expected huge RPS burst capped at %d, got %+v", maxRateLimitBurst, rlHuge)
	}
	now := time.Unix(1000, 0)
	rl := newRateLimiter(2, 2)
	rl.nowFn = func() time.Time { return now }

	if !rl.allow("10.0.0.1") || !rl.allow("10.0.0.1") {
		t.Fatal("expected initial burst of 2 allowed")
	}
	if rl.allow("10.0.0.1") {
		t.Fatal("expected 3rd immediate request denied")
	}
	// Separate client IP has its own bucket.
	if !rl.allow("10.0.0.2") {
		t.Fatal("expected separate client allowed")
	}
	// Advance 1s -> 2 tokens refilled.
	now = now.Add(time.Second)
	if !rl.allow("10.0.0.1") {
		t.Fatal("expected request allowed after refill")
	}

	// Ensure map stays strictly bounded under IP-flood attack.
	for i := 0; i < maxRateLimitClients+200; i++ {
		_ = rl.allow(fmt.Sprintf("198.51.100.%d", i))
	}
	if len(rl.clients) > maxRateLimitClients {
		t.Fatalf("rate limiter exceeded max clients: %d > %d", len(rl.clients), maxRateLimitClients)
	}
}

func TestServerRateLimitAndExemptProbes(t *testing.T) {
	srv, err := NewServer(ServerConfig{
		Store:          queue.NewStore(nil),
		APIToken:       "api-tok",
		WorkerToken:    "wrk-tok",
		RateLimitRPS:   1,
		RateLimitBurst: 1,
		Version:        "test",
	})
	if err != nil {
		t.Fatal(err)
	}
	h := srv.Handler()

	// Health probe must stay exempt even when client hits rate limit.
	r1 := httptest.NewRequest(http.MethodGet, "/api/v1/projects", nil)
	r1.RemoteAddr = "127.0.0.1:40000"
	w1 := httptest.NewRecorder()
	h.ServeHTTP(w1, r1)
	if w1.Code != http.StatusUnauthorized {
		t.Fatalf("expected 401 on first request, got %d", w1.Code)
	}
	if w1.Header().Get("Referrer-Policy") != "no-referrer" || w1.Header().Get("Cache-Control") != "no-store" {
		t.Fatalf("missing hardened security headers: %v", w1.Header())
	}

	r2 := httptest.NewRequest(http.MethodGet, "/api/v1/projects", nil)
	r2.RemoteAddr = "127.0.0.1:40001"
	w2 := httptest.NewRecorder()
	h.ServeHTTP(w2, r2)
	if w2.Code != http.StatusTooManyRequests || w2.Header().Get("Retry-After") != "1" {
		t.Fatalf("expected 429 with Retry-After, got code=%d headers=%v", w2.Code, w2.Header())
	}

	probe := httptest.NewRequest(http.MethodGet, "/health/live", nil)
	probe.RemoteAddr = "127.0.0.1:40002"
	wp := httptest.NewRecorder()
	h.ServeHTTP(wp, probe)
	if wp.Code != http.StatusOK {
		t.Fatalf("expected /health/live exempt (200), got %d", wp.Code)
	}
}
