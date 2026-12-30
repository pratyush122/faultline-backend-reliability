package api

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/sha512"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"
)

// Role defines RBAC privilege tiers for human users authenticated via OIDC or static API token.
type Role int

const (
	RoleNone Role = iota
	RoleViewer
	RoleOperator
	RoleAdmin
)

func (r Role) String() string {
	switch r {
	case RoleViewer:
		return "viewer"
	case RoleOperator:
		return "operator"
	case RoleAdmin:
		return "admin"
	default:
		return "none"
	}
}

// Principal represents the authenticated caller attached to a request context.
type Principal struct {
	Subject    string `json:"subject"`
	Email      string `json:"email,omitempty"`
	Role       Role   `json:"-"`
	RoleName   string `json:"role"`
	AuthMethod string `json:"auth_method"` // "api_token" or "oidc"
}

type principalContextKey struct{}

func principalFromContext(ctx context.Context) Principal {
	if p, ok := ctx.Value(principalContextKey{}).(Principal); ok {
		return p
	}
	return Principal{Subject: "anonymous", Role: RoleNone, RoleName: "none", AuthMethod: "none"}
}

func withPrincipal(r *http.Request, p Principal) *http.Request {
	p.RoleName = p.Role.String()
	return r.WithContext(context.WithValue(r.Context(), principalContextKey{}, p))
}

// OIDCConfig configures OIDC JWT verification (RS256/RS384/RS512/ES256/ES384) and role mapping.
// Symmetric algorithms (HS*) and alg=none are strictly rejected.
type OIDCConfig struct {
	Issuer        string
	Audience      string
	JWKSURL       string
	RoleClaim     string
	AdminRoles    []string
	OperatorRoles []string
	ViewerRoles   []string
	HTTPClient    *http.Client
	NowFunc       func() time.Time
}

type jwkDoc struct {
	Keys []jwkKey `json:"keys"`
}

type jwkKey struct {
	Kty string `json:"kty"`
	Kid string `json:"kid"`
	Use string `json:"use"`
	Alg string `json:"alg"`
	N   string `json:"n"`
	E   string `json:"e"`
	Crv string `json:"crv"`
	X   string `json:"x"`
	Y   string `json:"y"`
}

type jwkEntry struct {
	key crypto.PublicKey
	alg string
}

type jwksFlight struct {
	done chan struct{}
	err  error
}

// OIDCVerifier validates OIDC bearer JWTs against a cached, HTTPS-enforced JWKS endpoint.
type OIDCVerifier struct {
	issuer        string
	audience      string
	jwksURL       string
	roleClaim     string
	adminRoles    map[string]struct{}
	operatorRoles map[string]struct{}
	viewerRoles   map[string]struct{}
	hc            *http.Client
	now           func() time.Time

	mu            sync.Mutex
	keys          map[string]jwkEntry
	fetchedAt     time.Time
	lastRefresh   time.Time
	cacheTTL      time.Duration
	refreshFlight *jwksFlight
}

// NewOIDCVerifier validates configuration fail-closed and constructs a JWKS-backed verifier.
func NewOIDCVerifier(cfg OIDCConfig) (*OIDCVerifier, error) {
	issuer := strings.TrimRight(strings.TrimSpace(cfg.Issuer), "/")
	if issuer == "" {
		return nil, errors.New("OIDC issuer is required")
	}
	if err := validateOIDCURL(issuer, "issuer"); err != nil {
		return nil, err
	}
	aud := strings.TrimSpace(cfg.Audience)
	if aud == "" {
		return nil, errors.New("OIDC audience is required (fail-closed)")
	}
	jwksURL := strings.TrimSpace(cfg.JWKSURL)
	if jwksURL != "" {
		if err := validateOIDCURL(jwksURL, "jwks_url"); err != nil {
			return nil, err
		}
	}
	hc := cfg.HTTPClient
	if hc == nil {
		hc = &http.Client{
			Timeout:       10 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		}
	}
	nowFn := cfg.NowFunc
	if nowFn == nil {
		nowFn = time.Now
	}
	roleClaim := strings.TrimSpace(cfg.RoleClaim)
	if roleClaim == "" {
		roleClaim = "roles"
	}
	return &OIDCVerifier{
		issuer:        issuer,
		audience:      aud,
		jwksURL:       jwksURL,
		roleClaim:     roleClaim,
		adminRoles:    toRoleSet(cfg.AdminRoles),
		operatorRoles: toRoleSet(cfg.OperatorRoles),
		viewerRoles:   toRoleSet(cfg.ViewerRoles),
		hc:            hc,
		now:           nowFn,
		keys:          make(map[string]jwkEntry),
		cacheTTL:      15 * time.Minute,
	}, nil
}

func validateOIDCURL(raw, label string) error {
	u, err := url.Parse(raw)
	if err != nil || u.Host == "" || u.User != nil {
		return fmt.Errorf("invalid OIDC %s URL", label)
	}
	if u.Scheme == "https" {
		return nil
	}
	host := u.Hostname()
	if u.Scheme == "http" && (host == "127.0.0.1" || host == "localhost" || host == "::1") {
		return nil
	}
	return fmt.Errorf("OIDC %s must use https:// (or loopback http:// for testing)", label)
}

// Verify validates a compact JWS bearer token and returns the mapped Principal.
func (v *OIDCVerifier) Verify(ctx context.Context, rawToken string) (Principal, error) {
	parts := strings.Split(strings.TrimSpace(rawToken), ".")
	if len(parts) != 3 {
		return Principal{}, errors.New("malformed JWT structure")
	}
	headerBytes, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return Principal{}, errors.New("invalid JWT header encoding")
	}
	var hdr struct {
		Alg string `json:"alg"`
		Kid string `json:"kid"`
	}
	if err := json.Unmarshal(headerBytes, &hdr); err != nil {
		return Principal{}, errors.New("invalid JWT header JSON")
	}
	switch hdr.Alg {
	case "RS256", "RS384", "RS512", "ES256", "ES384":
	default:
		return Principal{}, fmt.Errorf("unsupported or forbidden JWT alg %q", hdr.Alg)
	}

	pubKey, err := v.lookupKey(ctx, hdr.Kid, hdr.Alg)
	if err != nil {
		return Principal{}, err
	}
	sig, err := base64.RawURLEncoding.DecodeString(parts[2])
	if err != nil {
		return Principal{}, errors.New("invalid JWT signature encoding")
	}
	if err := verifyJWSSignature(hdr.Alg, pubKey, []byte(parts[0]+"."+parts[1]), sig); err != nil {
		return Principal{}, err
	}

	payloadBytes, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return Principal{}, errors.New("invalid JWT payload encoding")
	}
	var claims map[string]any
	if err := json.Unmarshal(payloadBytes, &claims); err != nil {
		return Principal{}, errors.New("invalid JWT claims JSON")
	}

	iss, _ := claims["iss"].(string)
	if strings.TrimRight(iss, "/") != v.issuer {
		return Principal{}, errors.New("JWT issuer mismatch")
	}
	if !audienceMatches(claims["aud"], v.audience) {
		return Principal{}, errors.New("JWT audience mismatch")
	}
	now := v.now().Unix()
	const skew int64 = 60
	exp, ok := numericClaim(claims["exp"])
	if !ok || now > exp+skew {
		return Principal{}, errors.New("JWT expired or missing exp")
	}
	if nbf, ok := numericClaim(claims["nbf"]); ok && now+skew < nbf {
		return Principal{}, errors.New("JWT not yet valid")
	}
	sub, _ := claims["sub"].(string)
	sub = strings.TrimSpace(sub)
	if sub == "" {
		return Principal{}, errors.New("JWT missing sub claim")
	}
	email, _ := claims["email"].(string)
	role := v.resolveRole(claims)
	if role == RoleNone {
		return Principal{}, errors.New("JWT carries no authorized Faultline role")
	}
	return Principal{
		Subject:    sub,
		Email:      strings.TrimSpace(email),
		Role:       role,
		RoleName:   role.String(),
		AuthMethod: "oidc",
	}, nil
}

func (v *OIDCVerifier) lookupKey(ctx context.Context, kid, alg string) (crypto.PublicKey, error) {
	now := v.now()
	v.mu.Lock()
	stale := now.Sub(v.fetchedAt) >= v.cacheTTL || len(v.keys) == 0
	entry, found := v.keys[kid]
	if !found && kid == "" && len(v.keys) == 1 {
		for _, only := range v.keys {
			entry = only
			found = true
		}
	}
	canRefresh := v.lastRefresh.IsZero() || now.Sub(v.lastRefresh) >= 30*time.Second
	v.mu.Unlock()

	if !stale && found {
		if entry.alg != "" && entry.alg != alg {
			return nil, fmt.Errorf("JWK alg %q does not match JWT alg %q", entry.alg, alg)
		}
		return entry.key, nil
	}
	if !stale && !found && !canRefresh {
		return nil, errors.New("signing key not found in JWKS cache")
	}
	if stale && !canRefresh {
		return nil, errors.New("JWKS refresh throttled after recent attempt")
	}
	if err := v.refreshJWKS(ctx, now); err != nil {
		if found && !stale {
			if entry.alg != "" && entry.alg != alg {
				return nil, fmt.Errorf("JWK alg %q does not match JWT alg %q", entry.alg, alg)
			}
			return entry.key, nil
		}
		return nil, err
	}
	v.mu.Lock()
	defer v.mu.Unlock()
	if e, ok := v.keys[kid]; ok {
		if e.alg != "" && e.alg != alg {
			return nil, fmt.Errorf("JWK alg %q does not match JWT alg %q", e.alg, alg)
		}
		return e.key, nil
	}
	if kid == "" && len(v.keys) == 1 {
		for _, only := range v.keys {
			if only.alg != "" && only.alg != alg {
				return nil, fmt.Errorf("JWK alg %q does not match JWT alg %q", only.alg, alg)
			}
			return only.key, nil
		}
	}
	return nil, errors.New("signing key not found in JWKS")
}

func (v *OIDCVerifier) refreshJWKS(ctx context.Context, now time.Time) error {
	v.mu.Lock()
	if fl := v.refreshFlight; fl != nil {
		v.mu.Unlock()
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-fl.done:
			return fl.err
		}
	}
	if !v.lastRefresh.IsZero() && now.Sub(v.lastRefresh) < 30*time.Second {
		v.mu.Unlock()
		return errors.New("JWKS refresh throttled after recent attempt")
	}
	target := v.jwksURL
	fl := &jwksFlight{done: make(chan struct{})}
	v.refreshFlight = fl
	v.mu.Unlock()

	fetchCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	go func() {
		defer cancel()
		parsed, discoveredTarget, err := v.fetchJWKS(fetchCtx, target)
		refreshNow := v.now()

		v.mu.Lock()
		v.lastRefresh = refreshNow
		if err == nil {
			v.keys = parsed
			v.fetchedAt = refreshNow
			v.jwksURL = discoveredTarget
		}
		fl.err = err
		v.refreshFlight = nil
		close(fl.done)
		v.mu.Unlock()
	}()

	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-fl.done:
		return fl.err
	}
}

func (v *OIDCVerifier) fetchJWKS(ctx context.Context, target string) (map[string]jwkEntry, string, error) {
	if target == "" {
		discovered, err := v.discoverJWKSURL(ctx)
		if err != nil {
			return nil, "", err
		}
		target = discovered
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target, nil)
	if err != nil {
		return nil, "", err
	}
	resp, err := v.hc.Do(req)
	if err != nil {
		return nil, "", fmt.Errorf("fetch JWKS failed: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return nil, "", fmt.Errorf("JWKS endpoint returned status %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return nil, "", err
	}
	var doc jwkDoc
	if err := json.Unmarshal(data, &doc); err != nil {
		return nil, "", fmt.Errorf("parse JWKS JSON: %w", err)
	}
	parsed := make(map[string]jwkEntry, len(doc.Keys))
	for _, k := range doc.Keys {
		if k.Use != "" && k.Use != "sig" {
			continue
		}
		if pk, err := parseJWKPublicKey(k); err == nil {
			parsed[k.Kid] = jwkEntry{key: pk, alg: strings.TrimSpace(k.Alg)}
		}
	}
	if len(parsed) == 0 {
		return nil, "", errors.New("JWKS contained no usable signing keys")
	}
	return parsed, target, nil
}

func (v *OIDCVerifier) discoverJWKSURL(ctx context.Context) (string, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, v.issuer+"/.well-known/openid-configuration", nil)
	if err != nil {
		return "", err
	}
	resp, err := v.hc.Do(req)
	if err != nil {
		return "", fmt.Errorf("OIDC discovery failed: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", fmt.Errorf("OIDC discovery returned status %d", resp.StatusCode)
	}
	data, err := io.ReadAll(io.LimitReader(resp.Body, 256<<10))
	if err != nil {
		return "", err
	}
	var meta struct {
		Issuer  string `json:"issuer"`
		JWKSURI string `json:"jwks_uri"`
	}
	if err := json.Unmarshal(data, &meta); err != nil {
		return "", fmt.Errorf("parse OIDC discovery metadata: %w", err)
	}
	if strings.TrimRight(meta.Issuer, "/") != v.issuer {
		return "", errors.New("OIDC discovery issuer mismatch")
	}
	if err := validateOIDCURL(meta.JWKSURI, "jwks_uri"); err != nil {
		return "", err
	}
	return meta.JWKSURI, nil
}

func parseJWKPublicKey(k jwkKey) (crypto.PublicKey, error) {
	switch k.Kty {
	case "RSA":
		nBytes, err := base64.RawURLEncoding.DecodeString(k.N)
		if err != nil {
			return nil, err
		}
		eBytes, err := base64.RawURLEncoding.DecodeString(k.E)
		if err != nil || len(eBytes) == 0 || len(eBytes) > 4 {
			return nil, errors.New("invalid RSA exponent")
		}
		e := 0
		for _, b := range eBytes {
			e = (e << 8) | int(b)
		}
		pub := &rsa.PublicKey{N: new(big.Int).SetBytes(nBytes), E: e}
		if pub.N.BitLen() < 2048 || pub.E < 3 {
			return nil, errors.New("weak RSA public key")
		}
		return pub, nil
	case "EC":
		var curve elliptic.Curve
		switch k.Crv {
		case "P-256":
			curve = elliptic.P256()
		case "P-384":
			curve = elliptic.P384()
		default:
			return nil, errors.New("unsupported EC curve")
		}
		xBytes, err := base64.RawURLEncoding.DecodeString(k.X)
		if err != nil {
			return nil, err
		}
		yBytes, err := base64.RawURLEncoding.DecodeString(k.Y)
		if err != nil {
			return nil, err
		}
		x := new(big.Int).SetBytes(xBytes)
		y := new(big.Int).SetBytes(yBytes)
		if !curve.IsOnCurve(x, y) {
			return nil, errors.New("EC point not on curve")
		}
		return &ecdsa.PublicKey{Curve: curve, X: x, Y: y}, nil
	default:
		return nil, errors.New("unsupported JWK kty")
	}
}

func verifyJWSSignature(alg string, key crypto.PublicKey, input, sig []byte) error {
	switch alg {
	case "RS256", "RS384", "RS512":
		pub, ok := key.(*rsa.PublicKey)
		if !ok {
			return errors.New("key type mismatch for RSA algorithm")
		}
		hashAlgo, digest := hashForAlg(alg, input)
		return rsa.VerifyPKCS1v15(pub, hashAlgo, digest, sig)
	case "ES256", "ES384":
		pub, ok := key.(*ecdsa.PublicKey)
		if !ok {
			return errors.New("key type mismatch for ECDSA algorithm")
		}
		wantCurve := elliptic.P256()
		coordLen := 32
		if alg == "ES384" {
			wantCurve = elliptic.P384()
			coordLen = 48
		}
		if pub.Curve != wantCurve {
			return errors.New("EC curve mismatch for algorithm")
		}
		if len(sig) != 2*coordLen {
			return errors.New("invalid ECDSA signature length")
		}
		_, digest := hashForAlg(alg, input)
		r := new(big.Int).SetBytes(sig[:coordLen])
		s := new(big.Int).SetBytes(sig[coordLen:])
		if !ecdsa.Verify(pub, digest, r, s) {
			return errors.New("invalid ECDSA signature")
		}
		return nil
	default:
		return errors.New("unsupported algorithm")
	}
}

func hashForAlg(alg string, input []byte) (crypto.Hash, []byte) {
	switch alg {
	case "RS384", "ES384":
		h := sha512.Sum384(input)
		return crypto.SHA384, h[:]
	case "RS512":
		h := sha512.Sum512(input)
		return crypto.SHA512, h[:]
	default:
		h := sha256.Sum256(input)
		return crypto.SHA256, h[:]
	}
}

func (v *OIDCVerifier) resolveRole(claims map[string]any) Role {
	// Fail closed if no role-mapping lists are configured.
	if len(v.adminRoles) == 0 && len(v.operatorRoles) == 0 && len(v.viewerRoles) == 0 {
		return RoleNone
	}
	found := extractClaimStrings(claims[v.roleClaim])
	best := RoleNone
	for _, r := range found {
		low := strings.ToLower(strings.TrimSpace(r))
		if _, ok := v.adminRoles[low]; ok {
			return RoleAdmin
		}
		if _, ok := v.operatorRoles[low]; ok && best < RoleOperator {
			best = RoleOperator
		}
		if _, ok := v.viewerRoles[low]; ok && best < RoleViewer {
			best = RoleViewer
		}
	}
	return best
}

func extractClaimStrings(raw any) []string {
	switch t := raw.(type) {
	case string:
		return strings.FieldsFunc(t, func(r rune) bool { return r == ',' || r == ' ' })
	case []any:
		out := make([]string, 0, len(t))
		for _, item := range t {
			if s, ok := item.(string); ok {
				out = append(out, s)
			}
		}
		return out
	default:
		return nil
	}
}

func audienceMatches(raw any, want string) bool {
	switch t := raw.(type) {
	case string:
		return t == want
	case []any:
		for _, item := range t {
			if s, ok := item.(string); ok && s == want {
				return true
			}
		}
	}
	return false
}

func numericClaim(raw any) (int64, bool) {
	switch t := raw.(type) {
	case float64:
		return int64(t), true
	case json.Number:
		v, err := t.Int64()
		return v, err == nil
	default:
		return 0, false
	}
}

func toRoleSet(items []string) map[string]struct{} {
	if len(items) == 0 {
		return nil
	}
	out := make(map[string]struct{}, len(items))
	for _, it := range items {
		if v := strings.ToLower(strings.TrimSpace(it)); v != "" {
			out[v] = struct{}{}
		}
	}
	return out
}
