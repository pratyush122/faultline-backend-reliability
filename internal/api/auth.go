package api

import (
	"crypto/subtle"
	"net/http"
	"strings"
)

func bearerToken(r *http.Request) string {
	auth := r.Header.Get("Authorization")
	if auth == "" {
		return ""
	}
	const prefix = "Bearer "
	if len(auth) <= len(prefix) || !strings.EqualFold(auth[:len(prefix)], prefix) {
		return ""
	}
	return strings.TrimSpace(auth[len(prefix):])
}

func tokenMatches(provided, expected string) bool {
	if provided == "" || expected == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(provided), []byte(expected)) == 1
}

func (s *Server) authenticateRequest(r *http.Request) (Principal, int, string) {
	tok := bearerToken(r)
	if tok == "" {
		return Principal{}, http.StatusUnauthorized, "valid bearer token required"
	}
	if tokenMatches(tok, s.cfg.APIToken) {
		return Principal{
			Subject:    "api-token",
			Role:       RoleAdmin,
			RoleName:   RoleAdmin.String(),
			AuthMethod: "api_token",
		}, http.StatusOK, ""
	}
	if s.cfg.OIDC != nil {
		p, err := s.cfg.OIDC.Verify(r.Context(), tok)
		if err == nil {
			return p, http.StatusOK, ""
		}
		return Principal{}, http.StatusUnauthorized, "invalid or unauthorized OIDC bearer token"
	}
	return Principal{}, http.StatusUnauthorized, "valid API bearer token required"
}

func (s *Server) requireRole(minRole Role, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		p, status, msg := s.authenticateRequest(r)
		if status != http.StatusOK {
			s.writeError(w, r, status, "unauthorized", msg)
			return
		}
		if p.Role < minRole {
			s.writeError(w, r, http.StatusForbidden, "forbidden", "insufficient role privileges for this operation")
			return
		}
		next(w, withPrincipal(r, p))
	}
}

func (s *Server) requireAPIToken(next http.HandlerFunc) http.HandlerFunc {
	return s.requireRole(RoleViewer, next)
}

func (s *Server) handleAuthMe(w http.ResponseWriter, r *http.Request) {
	s.writeJSON(w, http.StatusOK, principalFromContext(r.Context()))
}

func (s *Server) requireWorkerToken(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !tokenMatches(bearerToken(r), s.cfg.WorkerToken) {
			s.writeError(w, r, http.StatusUnauthorized, "unauthorized", "valid internal worker bearer token required")
			return
		}
		next(w, r)
	}
}
