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

func (s *Server) requireAPIToken(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if !tokenMatches(bearerToken(r), s.cfg.APIToken) {
			s.writeError(w, r, http.StatusUnauthorized, "unauthorized", "valid API bearer token required")
			return
		}
		next(w, r)
	}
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
