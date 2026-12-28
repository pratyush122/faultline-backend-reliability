package api

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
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
