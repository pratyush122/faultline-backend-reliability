package github

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func generateTestRSAPEM(t *testing.T) (*rsa.PrivateKey, []byte) {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	der := x509.MarshalPKCS1PrivateKey(key)
	pemBytes := pem.EncodeToMemory(&pem.Block{Type: "RSA PRIVATE KEY", Bytes: der})
	return key, pemBytes
}

func TestAppTokenSourceCachesRotatesAndDeduplicates(t *testing.T) {
	priv, pemBytes := generateTestRSAPEM(t)
	var calls atomic.Int32
	nowMu := sync.Mutex{}
	curTime := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/app/installations/42/access_tokens" {
			t.Errorf("unexpected request: %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusNotFound)
			return
		}
		auth := r.Header.Get("Authorization")
		if !strings.HasPrefix(auth, "Bearer ") {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		jwtStr := strings.TrimPrefix(auth, "Bearer ")
		parts := strings.Split(jwtStr, ".")
		if len(parts) != 3 {
			t.Errorf("expected 3 JWT segments, got %d", len(parts))
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		sig, err := base64.RawURLEncoding.DecodeString(parts[2])
		if err != nil {
			t.Errorf("bad signature b64: %v", err)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
		if err := rsa.VerifyPKCS1v15(&priv.PublicKey, 5 /* crypto.SHA256 */, digest[:], sig); err != nil {
			t.Errorf("JWT signature verify failed: %v", err)
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		n := calls.Add(1)
		time.Sleep(15 * time.Millisecond)
		nowMu.Lock()
		exp := curTime.Add(1 * time.Hour)
		nowMu.Unlock()
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"token":      "ghs_test_token_" + string(rune('0'+n)),
			"expires_at": exp.Format(time.RFC3339),
		})
	}))
	defer srv.Close()

	src, err := NewAppTokenSource(AppAuthConfig{
		AppID:         12345,
		PrivateKeyPEM: pemBytes,
		BaseURL:       srv.URL,
		RefreshMargin: 5 * time.Minute,
		NowFunc: func() time.Time {
			nowMu.Lock()
			defer nowMu.Unlock()
			return curTime
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	// Concurrent cold requests must share one token exchange.
	var wg sync.WaitGroup
	results := make([]string, 5)
	for i := 0; i < 5; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			tok, err := src.InstallationToken(context.Background(), 42)
			if err != nil {
				t.Errorf("call %d failed: %v", idx, err)
			}
			results[idx] = tok
		}(i)
	}
	wg.Wait()
	if got := calls.Load(); got != 1 {
		t.Fatalf("expected 1 coalesced exchange call, got %d", got)
	}
	for _, tok := range results {
		if tok != results[0] {
			t.Fatalf("expected identical cached token, got %q vs %q", tok, results[0])
		}
	}

	// Advance inside the 5-minute refresh window -> must auto-rotate.
	nowMu.Lock()
	curTime = curTime.Add(56 * time.Minute)
	nowMu.Unlock()

	tok2, err := src.InstallationToken(context.Background(), 42)
	if err != nil {
		t.Fatal(err)
	}
	if tok2 == results[0] || calls.Load() != 2 {
		t.Fatalf("expected automatic rotation (calls=%d, tok2=%q)", calls.Load(), tok2)
	}

	// Explicit invalidation forces rotation on next request.
	src.Invalidate(42)
	tok3, err := src.InstallationToken(context.Background(), 42)
	if err != nil {
		t.Fatal(err)
	}
	if tok3 == tok2 || calls.Load() != 3 {
		t.Fatalf("expected invalidation rotation (calls=%d, tok3=%q)", calls.Load(), tok3)
	}
}

func TestAppTokenSourceFirstCallerCancelDoesNotPoisonWaiter(t *testing.T) {
	_, pemBytes := generateTestRSAPEM(t)
	started := make(chan struct{})
	release := make(chan struct{})
	var calls atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		close(started)
		<-release
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"token":      "ghs_shared_flight_token",
			"expires_at": time.Now().UTC().Add(time.Hour).Format(time.RFC3339),
		})
	}))
	defer srv.Close()

	src, err := NewAppTokenSource(AppAuthConfig{
		AppID:         12345,
		PrivateKeyPEM: pemBytes,
		BaseURL:       srv.URL,
	})
	if err != nil {
		t.Fatal(err)
	}

	ctx1, cancel1 := context.WithCancel(context.Background())
	err1Ch := make(chan error, 1)
	go func() {
		_, err := src.InstallationToken(ctx1, 99)
		err1Ch <- err
	}()
	<-started

	tok2Ch := make(chan string, 1)
	err2Ch := make(chan error, 1)
	go func() {
		tok, err := src.InstallationToken(context.Background(), 99)
		tok2Ch <- tok
		err2Ch <- err
	}()
	time.Sleep(15 * time.Millisecond)

	cancel1()
	if err := <-err1Ch; err == nil {
		t.Fatal("expected cancelled first caller to return context error")
	}
	close(release)
	if err := <-err2Ch; err != nil {
		t.Fatalf("second waiter poisoned by first caller cancel: %v", err)
	}
	if tok := <-tok2Ch; tok != "ghs_shared_flight_token" {
		t.Fatalf("unexpected token: %q", tok)
	}
	if got := calls.Load(); got != 1 {
		t.Fatalf("expected single shared exchange, got %d", got)
	}
}
