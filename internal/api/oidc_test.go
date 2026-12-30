package api

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pratyush122/faultline-backend-reliability/internal/queue"
)

func signTestRS256JWT(t *testing.T, key *rsa.PrivateKey, alg, kid string, claims map[string]any) string {
	t.Helper()
	h, _ := json.Marshal(map[string]string{"alg": alg, "typ": "JWT", "kid": kid})
	p, _ := json.Marshal(claims)
	input := base64.RawURLEncoding.EncodeToString(h) + "." + base64.RawURLEncoding.EncodeToString(p)
	digest := sha256.Sum256([]byte(input))
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, digest[:])
	if err != nil {
		t.Fatal(err)
	}
	return input + "." + base64.RawURLEncoding.EncodeToString(sig)
}

func TestOIDCVerifierRS256DiscoveryAndRejectsAlgNone(t *testing.T) {
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/.well-known/openid-configuration":
			_ = json.NewEncoder(w).Encode(map[string]string{
				"issuer":   srv.URL,
				"jwks_uri": srv.URL + "/jwks",
			})
		case "/jwks":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"keys": []map[string]any{{
					"kty": "RSA",
					"kid": "k1",
					"use": "sig",
					"alg": "RS256",
					"n":   base64.RawURLEncoding.EncodeToString(key.N.Bytes()),
					"e":   base64.RawURLEncoding.EncodeToString(big.NewInt(int64(key.E)).Bytes()),
				}},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	now := time.Date(2026, 12, 28, 10, 0, 0, 0, time.UTC)
	v, err := NewOIDCVerifier(OIDCConfig{
		Issuer:        srv.URL,
		Audience:      "faultline-api",
		AdminRoles:    []string{"platform-admin"},
		OperatorRoles: []string{"sre"},
		ViewerRoles:   []string{"readonly"},
		NowFunc:       func() time.Time { return now },
	})
	if err != nil {
		t.Fatal(err)
	}

	tok := signTestRS256JWT(t, key, "RS256", "k1", map[string]any{
		"iss":   srv.URL,
		"aud":   []string{"faultline-api"},
		"sub":   "user-123",
		"email": "pratyush@example.com",
		"roles": []string{"sre"},
		"exp":   now.Add(10 * time.Minute).Unix(),
	})
	principal, err := v.Verify(context.Background(), tok)
	if err != nil {
		t.Fatalf("expected valid OIDC JWT, got %v", err)
	}
	if principal.Subject != "user-123" || principal.Role != RoleOperator || principal.AuthMethod != "oidc" {
		t.Fatalf("unexpected principal: %+v", principal)
	}

	// Must reject alg=none and HS256 confusion.
	noneTok := signTestRS256JWT(t, key, "none", "k1", map[string]any{"iss": srv.URL, "aud": "faultline-api", "sub": "evil", "exp": now.Add(time.Hour).Unix()})
	if _, err := v.Verify(context.Background(), noneTok); err == nil {
		t.Fatal("expected alg=none JWT to be rejected")
	}
	hsTok := signTestRS256JWT(t, key, "HS256", "k1", map[string]any{"iss": srv.URL, "aud": "faultline-api", "sub": "evil", "exp": now.Add(time.Hour).Unix()})
	if _, err := v.Verify(context.Background(), hsTok); err == nil {
		t.Fatal("expected HS256 JWT to be rejected")
	}
	// Must reject expired token.
	expTok := signTestRS256JWT(t, key, "RS256", "k1", map[string]any{"iss": srv.URL, "aud": "faultline-api", "sub": "u", "roles": []string{"sre"}, "exp": now.Add(-5 * time.Minute).Unix()})
	if _, err := v.Verify(context.Background(), expTok); err == nil {
		t.Fatal("expected expired JWT to be rejected")
	}
}

func signTestRSJWTAlg(t *testing.T, key *rsa.PrivateKey, alg, kid string, h crypto.Hash, digest []byte, claims map[string]any) string {
	t.Helper()
	hdrMap := map[string]string{"alg": alg, "typ": "JWT"}
	if kid != "" {
		hdrMap["kid"] = kid
	}
	hdr, _ := json.Marshal(hdrMap)
	p, _ := json.Marshal(claims)
	input := base64.RawURLEncoding.EncodeToString(hdr) + "." + base64.RawURLEncoding.EncodeToString(p)
	var sum []byte
	switch alg {
	case "RS512":
		s := sha512.Sum512([]byte(input))
		sum = s[:]
	default:
		s := sha256.Sum256([]byte(input))
		sum = s[:]
	}
	_ = digest
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, h, sum)
	if err != nil {
		t.Fatal(err)
	}
	return input + "." + base64.RawURLEncoding.EncodeToString(sig)
}

func signTestECJWT(t *testing.T, key *ecdsa.PrivateKey, alg, kid string, coordLen int, claims map[string]any) string {
	t.Helper()
	hdrMap := map[string]string{"alg": alg, "typ": "JWT"}
	if kid != "" {
		hdrMap["kid"] = kid
	}
	hdr, _ := json.Marshal(hdrMap)
	p, _ := json.Marshal(claims)
	input := base64.RawURLEncoding.EncodeToString(hdr) + "." + base64.RawURLEncoding.EncodeToString(p)
	var sum []byte
	if alg == "ES384" {
		s := sha512.Sum384([]byte(input))
		sum = s[:]
	} else {
		s := sha256.Sum256([]byte(input))
		sum = s[:]
	}
	r, s, err := ecdsa.Sign(rand.Reader, key, sum)
	if err != nil {
		t.Fatal(err)
	}
	sig := make([]byte, 2*coordLen)
	r.FillBytes(sig[:coordLen])
	s.FillBytes(sig[coordLen:])
	return input + "." + base64.RawURLEncoding.EncodeToString(sig)
}

func TestOIDCSingleflightRaceAlgCurveWarmFallbackAndFailClosedRoles(t *testing.T) {
	rsaKey, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	ecKey, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	var jwksCalls atomic.Int32
	var discCalls atomic.Int32
	var failMode atomic.Bool
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/.well-known/openid-configuration":
			discCalls.Add(1)
			time.Sleep(15 * time.Millisecond)
			_ = json.NewEncoder(w).Encode(map[string]string{
				"issuer":   srv.URL,
				"jwks_uri": srv.URL + "/jwks",
			})
		case "/jwks":
			jwksCalls.Add(1)
			if failMode.Load() {
				w.WriteHeader(http.StatusServiceUnavailable)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"keys": []map[string]any{
					{
						"kty": "RSA",
						"kid": "rsa-1",
						"use": "sig",
						"alg": "RS256",
						"n":   base64.RawURLEncoding.EncodeToString(rsaKey.N.Bytes()),
						"e":   base64.RawURLEncoding.EncodeToString(big.NewInt(int64(rsaKey.E)).Bytes()),
					},
					{
						"kty": "EC",
						"kid": "ec-256",
						"use": "sig",
						"crv": "P-256",
						"x":   base64.RawURLEncoding.EncodeToString(ecKey.X.Bytes()),
						"y":   base64.RawURLEncoding.EncodeToString(ecKey.Y.Bytes()),
					},
				},
			})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer srv.Close()

	now := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	var mu sync.Mutex
	v, err := NewOIDCVerifier(OIDCConfig{
		Issuer:        srv.URL,
		Audience:      "faultline-api",
		AdminRoles:    []string{"admin"},
		OperatorRoles: []string{"ops"},
		ViewerRoles:   []string{"view"},
		NowFunc: func() time.Time {
			mu.Lock()
			defer mu.Unlock()
			return now
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	claims := map[string]any{
		"iss":   srv.URL,
		"aud":   "faultline-api",
		"sub":   "user-1",
		"roles": []string{"ops"},
		"exp":   now.Add(10 * time.Minute).Unix(),
	}
	validRSA := signTestRSJWTAlg(t, rsaKey, "RS256", "rsa-1", crypto.SHA256, nil, claims)

	// Concurrent cold-start requests must coalesce into a single discovery + JWKS fetch (race-free).
	var wg sync.WaitGroup
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := v.Verify(context.Background(), validRSA); err != nil {
				t.Errorf("concurrent verify failed: %v", err)
			}
		}()
	}
	wg.Wait()
	if discCalls.Load() != 1 || jwksCalls.Load() != 1 {
		t.Fatalf("expected 1 coalesced discovery+JWKS fetch, got disc=%d jwks=%d", discCalls.Load(), jwksCalls.Load())
	}

	// JWK alg=RS256 must reject JWT signed with RS512.
	rs512Tok := signTestRSJWTAlg(t, rsaKey, "RS512", "rsa-1", crypto.SHA512, nil, claims)
	if _, err := v.Verify(context.Background(), rs512Tok); err == nil {
		t.Fatal("expected JWK alg mismatch RS256 vs RS512 to be rejected")
	}

	// P-256 EC key must reject ES384 even when JWK omits alg.
	es384Tok := signTestECJWT(t, ecKey, "ES384", "ec-256", 48, claims)
	if _, err := v.Verify(context.Background(), es384Tok); err == nil {
		t.Fatal("expected EC curve mismatch P-256 vs ES384 to be rejected")
	}
	es256Tok := signTestECJWT(t, ecKey, "ES256", "ec-256", 32, claims)
	if _, err := v.Verify(context.Background(), es256Tok); err != nil {
		t.Fatalf("expected valid ES256 on P-256, got %v", err)
	}

	// Failure cooldown: after a failed refresh, retries within 30s must not hammer JWKS endpoint.
	failMode.Store(true)
	mu.Lock()
	now = now.Add(20 * time.Minute) // past cacheTTL
	mu.Unlock()
	if _, err := v.Verify(context.Background(), validRSA); err == nil {
		t.Fatal("expected error when JWKS returns 503")
	}
	afterFail := jwksCalls.Load()
	if _, err := v.Verify(context.Background(), validRSA); err == nil {
		t.Fatal("expected cooldown error during 30s window")
	}
	if jwksCalls.Load() != afterFail {
		t.Fatalf("expected failure cooldown to block extra JWKS fetch (%d -> %d)", afterFail, jwksCalls.Load())
	}

	// Warm-cache fallback when kid=="" and len(v.keys)==1.
	singleSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"keys": []map[string]any{{
				"kty": "RSA",
				"kid": "only-key",
				"use": "sig",
				"alg": "RS256",
				"n":   base64.RawURLEncoding.EncodeToString(rsaKey.N.Bytes()),
				"e":   base64.RawURLEncoding.EncodeToString(big.NewInt(int64(rsaKey.E)).Bytes()),
			}},
		})
	}))
	defer singleSrv.Close()
	vSingle, err := NewOIDCVerifier(OIDCConfig{
		Issuer:     singleSrv.URL,
		Audience:   "faultline-api",
		JWKSURL:    singleSrv.URL + "/jwks",
		AdminRoles: []string{"admin"},
		NowFunc:    func() time.Time { return now },
	})
	if err != nil {
		t.Fatal(err)
	}
	adminClaims := map[string]any{
		"iss":   singleSrv.URL,
		"aud":   "faultline-api",
		"sub":   "admin-1",
		"roles": []string{"admin"},
		"exp":   now.Add(10 * time.Minute).Unix(),
	}
	noKidTok := signTestRSJWTAlg(t, rsaKey, "RS256", "", crypto.SHA256, nil, adminClaims)
	// Prime warm cache first, then verify empty-kid token hits warm cache.
	if _, err := vSingle.Verify(context.Background(), signTestRSJWTAlg(t, rsaKey, "RS256", "only-key", crypto.SHA256, nil, adminClaims)); err != nil {
		t.Fatal(err)
	}
	if p, err := vSingle.Verify(context.Background(), noKidTok); err != nil || p.Role != RoleAdmin {
		t.Fatalf("expected warm-cache empty-kid fallback to succeed, got %+v err=%v", p, err)
	}

	// Empty role lists must fail closed to RoleNone.
	vNoRoles, err := NewOIDCVerifier(OIDCConfig{
		Issuer:   singleSrv.URL,
		Audience: "faultline-api",
		JWKSURL:  singleSrv.URL + "/jwks",
		NowFunc:  func() time.Time { return now },
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := vNoRoles.Verify(context.Background(), noKidTok); err == nil {
		t.Fatal("expected empty role lists to fail closed")
	}

	// Verify operator cannot approve invariants or invoke DSN-mode suggest/execute, and control DB DSN is rejected for admin.
	t.Setenv("FAULTLINE_ALLOW_CUSTOM_SQL_DSN", "true")
	srvAPI, err := NewServer(ServerConfig{
		Store:        queue.NewStore(nil),
		APIToken:     "admin-api-tok",
		WorkerToken:  "wrk-tok",
		ControlDBURL: "postgres://faultline:secret@localhost:5432/faultline_cp",
		OIDC:         v,
		Version:      "test",
	})
	if err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	now = time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	mu.Unlock()
	failMode.Store(false)
	vOps, err := NewOIDCVerifier(OIDCConfig{
		Issuer:        singleSrv.URL,
		Audience:      "faultline-api",
		JWKSURL:       singleSrv.URL + "/jwks",
		OperatorRoles: []string{"ops"},
		NowFunc:       func() time.Time { return now },
	})
	if err != nil {
		t.Fatal(err)
	}
	opsSrv, err := NewServer(ServerConfig{
		Store:        queue.NewStore(nil),
		APIToken:     "admin-api-tok",
		WorkerToken:  "wrk-tok",
		ControlDBURL: "postgres://faultline:secret@localhost:5432/faultline_cp",
		OIDC:         vOps,
		Version:      "test",
	})
	if err != nil {
		t.Fatal(err)
	}
	opsTok := signTestRSJWTAlg(t, rsaKey, "RS256", "only-key", crypto.SHA256, nil, map[string]any{
		"iss":   singleSrv.URL,
		"aud":   "faultline-api",
		"sub":   "ops-user",
		"roles": []string{"ops"},
		"exp":   now.Add(10 * time.Minute).Unix(),
	})
	for _, tc := range []struct{ path, body string }{
		{"/api/v1/invariants/11111111-2222-3333-4444-555555555555/approve", `{}`},
		{"/api/v1/invariants/11111111-2222-3333-4444-555555555555/reject", `{}`},
		{"/api/v1/projects/11111111-2222-3333-4444-555555555555/invariants/suggest", `{"database_url":"postgres://u:p@demo:5432/app"}`},
		{"/api/v1/invariants/11111111-2222-3333-4444-555555555555/execute", `{"database_url":"postgres://u:p@demo:5432/app"}`},
	} {
		req := httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(tc.body))
		req.Header.Set("Authorization", "Bearer "+opsTok)
		rec := httptest.NewRecorder()
		opsSrv.Handler().ServeHTTP(rec, req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("operator POST %s got %d, want 403 (%s)", tc.path, rec.Code, rec.Body.String())
		}
	}
	// Admin targeting control-plane DB via loopback alias (127.0.0.1 vs localhost) must get 403.
	ctrlReq := httptest.NewRequest(http.MethodPost, "/api/v1/invariants/11111111-2222-3333-4444-555555555555/execute",
		strings.NewReader(`{"database_url":"postgres://other:pw@127.0.0.1:5432/faultline_cp"}`))
	ctrlReq.Header.Set("Authorization", "Bearer admin-api-tok")
	ctrlRec := httptest.NewRecorder()
	srvAPI.Handler().ServeHTTP(ctrlRec, ctrlReq)
	if ctrlRec.Code != http.StatusForbidden || !strings.Contains(ctrlRec.Body.String(), "control_db_forbidden") {
		t.Fatalf("expected 403 control_db_forbidden, got %d %s", ctrlRec.Code, ctrlRec.Body.String())
	}
}
