package github

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	// DefaultTokenRefreshMargin rotates installation tokens 5 minutes before expiry.
	DefaultTokenRefreshMargin = 5 * time.Minute
	maxPrivateKeyBytes        = 64 << 10 // 64 KiB
	maxJWTDuration            = 9 * time.Minute
)

// AppAuthConfig configures GitHub App RS256 JWT minting and automatic installation token rotation.
type AppAuthConfig struct {
	AppID         int64
	PrivateKeyPEM []byte
	BaseURL       string
	RefreshMargin time.Duration
	HTTPClient    *http.Client
	NowFunc       func() time.Time
}

type cachedInstallationToken struct {
	token     string
	expiresAt time.Time
}

// AppTokenSource mints short-lived RS256 GitHub App JWTs and caches/rotates installation access tokens.
type AppTokenSource struct {
	appID         int64
	privateKey    *rsa.PrivateKey
	apiBase       string
	refreshMargin time.Duration
	hc            *http.Client
	now           func() time.Time

	mu       sync.Mutex
	tokens   map[int64]cachedInstallationToken
	inflight map[int64]*tokenFlight
}

type tokenFlight struct {
	done  chan struct{}
	token string
	err   error
}

// NewAppTokenSource validates the App ID, RSA private key (>=2048-bit), and API base URL.
func NewAppTokenSource(cfg AppAuthConfig) (*AppTokenSource, error) {
	if cfg.AppID <= 0 {
		return nil, errors.New("GitHub App ID must be a positive integer")
	}
	key, err := parseRSAPrivateKeyPEM(cfg.PrivateKeyPEM)
	if err != nil {
		return nil, fmt.Errorf("parse GitHub App private key: %w", err)
	}
	apiBase, err := validatedAPIBase(cfg.BaseURL)
	if err != nil {
		return nil, err
	}
	margin := cfg.RefreshMargin
	if margin <= 0 {
		margin = DefaultTokenRefreshMargin
	}
	hc := cfg.HTTPClient
	if hc == nil {
		hc = &http.Client{
			Timeout:       15 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		}
	}
	nowFn := cfg.NowFunc
	if nowFn == nil {
		nowFn = time.Now
	}
	return &AppTokenSource{
		appID:         cfg.AppID,
		privateKey:    key,
		apiBase:       apiBase,
		refreshMargin: margin,
		hc:            hc,
		now:           nowFn,
		tokens:        make(map[int64]cachedInstallationToken),
		inflight:      make(map[int64]*tokenFlight),
	}, nil
}

// LoadAppAuthFromEnv reads GITHUB_APP_ID, GITHUB_APP_PRIVATE_KEY (or _PATH), and GITHUB_APP_INSTALLATION_ID.
func LoadAppAuthFromEnv(baseURL string) (*AppTokenSource, int64, bool, error) {
	rawID := strings.TrimSpace(os.Getenv("GITHUB_APP_ID"))
	rawInst := strings.TrimSpace(os.Getenv("GITHUB_APP_INSTALLATION_ID"))
	if rawID == "" {
		return nil, 0, false, nil
	}
	appID, err := strconv.ParseInt(rawID, 10, 64)
	if err != nil || appID <= 0 {
		return nil, 0, true, errors.New("GITHUB_APP_ID must be a positive integer")
	}
	instID, err := strconv.ParseInt(rawInst, 10, 64)
	if err != nil || instID <= 0 {
		return nil, 0, true, errors.New("GITHUB_APP_INSTALLATION_ID must be a positive integer")
	}
	keyPEM := []byte(os.Getenv("GITHUB_APP_PRIVATE_KEY"))
	if len(keyPEM) == 0 {
		keyPath := strings.TrimSpace(os.Getenv("GITHUB_APP_PRIVATE_KEY_PATH"))
		if keyPath == "" {
			return nil, 0, true, errors.New("GITHUB_APP_PRIVATE_KEY or GITHUB_APP_PRIVATE_KEY_PATH is required")
		}
		fi, err := os.Lstat(keyPath)
		if err != nil {
			return nil, 0, true, fmt.Errorf("stat private key file: %w", err)
		}
		if fi.Mode()&os.ModeSymlink != 0 || !fi.Mode().IsRegular() {
			return nil, 0, true, errors.New("private key path must be a regular non-symlink file")
		}
		if fi.Size() > maxPrivateKeyBytes {
			return nil, 0, true, errors.New("private key file exceeds 64 KiB limit")
		}
		keyPEM, err = os.ReadFile(keyPath)
		if err != nil {
			return nil, 0, true, fmt.Errorf("read private key file: %w", err)
		}
	}
	src, err := NewAppTokenSource(AppAuthConfig{
		AppID:         appID,
		PrivateKeyPEM: keyPEM,
		BaseURL:       baseURL,
	})
	if err != nil {
		return nil, 0, true, err
	}
	return src, instID, true, nil
}

// MintAppJWT signs a short-lived RS256 GitHub App JWT (iat backdated 60s, exp +9m).
func (s *AppTokenSource) MintAppJWT(now time.Time) (string, error) {
	headerJSON := `{"alg":"RS256","typ":"JWT"}`
	payload := struct {
		IssuedAt  int64  `json:"iat"`
		ExpiresAt int64  `json:"exp"`
		Issuer    string `json:"iss"`
	}{
		IssuedAt:  now.Add(-60 * time.Second).Unix(),
		ExpiresAt: now.Add(maxJWTDuration).Unix(),
		Issuer:    strconv.FormatInt(s.appID, 10),
	}
	payloadBytes, err := json.Marshal(payload)
	if err != nil {
		return "", err
	}
	hEnc := base64.RawURLEncoding.EncodeToString([]byte(headerJSON))
	pEnc := base64.RawURLEncoding.EncodeToString(payloadBytes)
	signingInput := hEnc + "." + pEnc

	digest := sha256.Sum256([]byte(signingInput))
	sig, err := rsa.SignPKCS1v15(rand.Reader, s.privateKey, crypto.SHA256, digest[:])
	if err != nil {
		return "", fmt.Errorf("sign app JWT: %w", err)
	}
	return signingInput + "." + base64.RawURLEncoding.EncodeToString(sig), nil
}

// InstallationToken returns a cached installation access token or rotates it automatically
// when within RefreshMargin of expiry. Concurrent callers share a single exchange request.
func (s *AppTokenSource) InstallationToken(ctx context.Context, installationID int64) (string, error) {
	if installationID <= 0 {
		return "", errors.New("installation ID must be positive")
	}
	now := s.now()

	s.mu.Lock()
	if cached, ok := s.tokens[installationID]; ok && now.Add(s.refreshMargin).Before(cached.expiresAt) {
		tok := cached.token
		s.mu.Unlock()
		return tok, nil
	}
	if flight, ok := s.inflight[installationID]; ok {
		s.mu.Unlock()
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-flight.done:
			return flight.token, flight.err
		}
	}
	flight := &tokenFlight{done: make(chan struct{})}
	s.inflight[installationID] = flight
	s.mu.Unlock()

	exchangeCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	go func() {
		defer cancel()
		tok, exp, err := s.exchangeInstallationToken(exchangeCtx, installationID, now)

		s.mu.Lock()
		delete(s.inflight, installationID)
		if err == nil {
			s.tokens[installationID] = cachedInstallationToken{token: tok, expiresAt: exp}
		}
		flight.token = tok
		flight.err = err
		close(flight.done)
		s.mu.Unlock()
	}()

	select {
	case <-ctx.Done():
		return "", ctx.Err()
	case <-flight.done:
		return flight.token, flight.err
	}
}

// Invalidate drops a cached token (e.g., after an upstream 401) so the next call rotates immediately.
func (s *AppTokenSource) Invalidate(installationID int64) {
	s.mu.Lock()
	delete(s.tokens, installationID)
	s.mu.Unlock()
}

func (s *AppTokenSource) exchangeInstallationToken(ctx context.Context, installationID int64, now time.Time) (string, time.Time, error) {
	jwtStr, err := s.MintAppJWT(now)
	if err != nil {
		return "", time.Time{}, err
	}
	endpoint := fmt.Sprintf("%s/app/installations/%d/access_tokens", s.apiBase, installationID)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, nil)
	if err != nil {
		return "", time.Time{}, err
	}
	req.Header.Set("Authorization", "Bearer "+jwtStr)
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("X-GitHub-Api-Version", "2022-11-28")

	resp, err := s.hc.Do(req)
	if err != nil {
		return "", time.Time{}, fmt.Errorf("request installation token: %w", err)
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 256<<10))
	if err != nil {
		return "", time.Time{}, err
	}
	if resp.StatusCode != http.StatusCreated {
		return "", time.Time{}, fmt.Errorf("installation token exchange failed with status %d", resp.StatusCode)
	}

	var parsed struct {
		Token     string    `json:"token"`
		ExpiresAt time.Time `json:"expires_at"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return "", time.Time{}, fmt.Errorf("parse installation token response: %w", err)
	}
	if strings.TrimSpace(parsed.Token) == "" || parsed.ExpiresAt.IsZero() {
		return "", time.Time{}, errors.New("installation token response missing token or expires_at")
	}
	return parsed.Token, parsed.ExpiresAt, nil
}

func parseRSAPrivateKeyPEM(pemBytes []byte) (*rsa.PrivateKey, error) {
	block, _ := pem.Decode(pemBytes)
	if block == nil {
		return nil, errors.New("invalid PEM block")
	}
	var key *rsa.PrivateKey
	if k, err := x509.ParsePKCS1PrivateKey(block.Bytes); err == nil {
		key = k
	} else if anyKey, err := x509.ParsePKCS8PrivateKey(block.Bytes); err == nil {
		rsaKey, ok := anyKey.(*rsa.PrivateKey)
		if !ok {
			return nil, errors.New("PKCS#8 key is not RSA")
		}
		key = rsaKey
	} else {
		return nil, errors.New("PEM must contain a PKCS#1 or PKCS#8 RSA private key")
	}
	if key.N.BitLen() < 2048 {
		return nil, errors.New("RSA private key must be at least 2048 bits")
	}
	return key, nil
}
