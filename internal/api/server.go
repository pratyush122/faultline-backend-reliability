package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/pratyush122/faultline-backend-reliability/internal/artifacts"
	"github.com/pratyush122/faultline-backend-reliability/internal/queue"
	"github.com/pratyush122/faultline-backend-reliability/internal/telemetry"
)

const MaxRequestBodyBytes = 1 << 20 // 1 MiB

type requestIDContextKey struct{}

var requestIDRe = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)

type ServerConfig struct {
	Store               *queue.Store
	Artifacts           *artifacts.Store
	APIToken            string
	WorkerToken         string
	GitHubWebhookSecret string
	CORSOrigins         []string
	RateLimitRPS        float64
	RateLimitBurst      int
	Version             string
	Logger              *slog.Logger
}

type Server struct {
	cfg     ServerConfig
	mux     *http.ServeMux
	handler http.Handler
	logger  *slog.Logger
	origins map[string]struct{}
	limiter *rateLimiter

	metricsMu   sync.Mutex
	apiRequests map[string]uint64
	runsCreated uint64
}

func NewServer(cfg ServerConfig) (*Server, error) {
	if cfg.Store == nil {
		return nil, errors.New("queue store is required")
	}
	cfg.APIToken = strings.TrimSpace(cfg.APIToken)
	cfg.WorkerToken = strings.TrimSpace(cfg.WorkerToken)
	if cfg.APIToken == "" {
		return nil, errors.New("API token is required (fail-closed)")
	}
	if cfg.WorkerToken == "" {
		return nil, errors.New("worker token is required (fail-closed)")
	}
	if cfg.APIToken == cfg.WorkerToken {
		return nil, errors.New("API token and worker token must be distinct")
	}
	logger := cfg.Logger
	if logger == nil {
		logger = slog.Default()
	}
	origins := make(map[string]struct{}, len(cfg.CORSOrigins))
	for _, o := range cfg.CORSOrigins {
		if trimmed := strings.TrimSpace(o); trimmed != "" {
			origins[trimmed] = struct{}{}
		}
	}

	s := &Server{
		cfg:         cfg,
		mux:         http.NewServeMux(),
		logger:      logger,
		origins:     origins,
		limiter:     newRateLimiter(cfg.RateLimitRPS, cfg.RateLimitBurst),
		apiRequests: make(map[string]uint64),
	}
	s.registerRoutes()
	s.handler = s.wrapMiddleware(s.mux)
	return s, nil
}

func (s *Server) Handler() http.Handler { return s.handler }

func (s *Server) registerRoutes() {
	// Public probes and low-cardinality operational metrics.
	s.mux.HandleFunc("GET /health/live", s.handleHealthLive)
	s.mux.HandleFunc("GET /health/ready", s.handleHealthReady)
	s.mux.HandleFunc("GET /metrics", s.handleMetrics)

	// Projects
	s.mux.HandleFunc("POST /api/v1/projects", s.requireAPIToken(s.handleCreateProject))
	s.mux.HandleFunc("GET /api/v1/projects", s.requireAPIToken(s.handleListProjects))
	s.mux.HandleFunc("GET /api/v1/projects/{id}", s.requireAPIToken(s.handleGetProject))
	s.mux.HandleFunc("PATCH /api/v1/projects/{id}", s.requireAPIToken(s.handleUpdateProject))
	s.mux.HandleFunc("DELETE /api/v1/projects/{id}", s.requireAPIToken(s.handleDeleteProject))

	// Scenarios
	s.mux.HandleFunc("POST /api/v1/projects/{id}/scenarios", s.requireAPIToken(s.handleCreateScenario))
	s.mux.HandleFunc("GET /api/v1/projects/{id}/scenarios", s.requireAPIToken(s.handleListScenarios))
	s.mux.HandleFunc("GET /api/v1/scenarios/{id}", s.requireAPIToken(s.handleGetScenario))
	s.mux.HandleFunc("PUT /api/v1/scenarios/{id}", s.requireAPIToken(s.handleUpdateScenario))
	s.mux.HandleFunc("DELETE /api/v1/scenarios/{id}", s.requireAPIToken(s.handleDeleteScenario))
	s.mux.HandleFunc("POST /api/v1/scenarios/validate", s.requireAPIToken(s.handleValidateScenario))

	// Runs
	s.mux.HandleFunc("POST /api/v1/projects/{id}/runs", s.requireAPIToken(s.handleCreateRun))
	s.mux.HandleFunc("GET /api/v1/runs", s.requireAPIToken(s.handleListRuns))
	s.mux.HandleFunc("GET /api/v1/runs/{id}", s.requireAPIToken(s.handleGetRun))
	s.mux.HandleFunc("POST /api/v1/runs/{id}/cancel", s.requireAPIToken(s.handleCancelRun))
	s.mux.HandleFunc("POST /api/v1/runs/{id}/replay", s.requireAPIToken(s.handleReplayRun))

	// Run evidence
	s.mux.HandleFunc("GET /api/v1/runs/{id}/events", s.requireAPIToken(s.handleListRunEvents))
	s.mux.HandleFunc("GET /api/v1/runs/{id}/requests", s.requireAPIToken(s.handleListRunRequests))
	s.mux.HandleFunc("GET /api/v1/runs/{id}/invariants", s.requireAPIToken(s.handleListRunInvariants))
	s.mux.HandleFunc("GET /api/v1/runs/{id}/artifacts", s.requireAPIToken(s.handleListRunArtifacts))
	s.mux.HandleFunc("GET /api/v1/runs/{id}/artifacts/{filename}", s.requireAPIToken(s.handleDownloadRunArtifact))
	s.mux.HandleFunc("GET /api/v1/runs/{id}/report", s.requireAPIToken(s.handleGetRunReport))

	// GitHub App / PR webhook integration (HMAC-SHA256 authenticated; never uses API_TOKEN)
	s.mux.HandleFunc("POST /webhooks/github", s.handleGitHubWebhook)
	s.mux.HandleFunc("POST /api/v1/github/installations", s.requireAPIToken(s.handleUpsertGitHubInstallation))
	s.mux.HandleFunc("GET /api/v1/github/installations", s.requireAPIToken(s.handleListGitHubInstallations))
	s.mux.HandleFunc("POST /api/v1/github/installations/{id}/sync", s.requireAPIToken(s.handleSyncGitHubInstallation))

	// Audit trail (read-only via API token)
	s.mux.HandleFunc("GET /api/v1/audit-logs", s.requireAPIToken(s.handleListAuditLogs))

	// Workers (read via API token; internal register/heartbeat strictly require WorkerToken)
	s.mux.HandleFunc("GET /api/v1/workers", s.requireAPIToken(s.handleListWorkers))
	s.mux.HandleFunc("GET /api/v1/workers/{id}", s.requireAPIToken(s.handleGetWorker))
	s.mux.HandleFunc("POST /api/v1/workers/register", s.requireWorkerToken(s.handleRegisterWorker))
	s.mux.HandleFunc("POST /api/v1/workers/{id}/heartbeat", s.requireWorkerToken(s.handleWorkerHeartbeat))
}

type statusRecorder struct {
	http.ResponseWriter
	status      int
	wroteHeader bool
}

func (sr *statusRecorder) WriteHeader(code int) {
	if !sr.wroteHeader {
		sr.status = code
		sr.wroteHeader = true
	}
	sr.ResponseWriter.WriteHeader(code)
}

func (sr *statusRecorder) Write(p []byte) (int, error) {
	if !sr.wroteHeader {
		sr.status = http.StatusOK
		sr.wroteHeader = true
	}
	return sr.ResponseWriter.Write(p)
}

func metricMethod(m string) string {
	switch m {
	case http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete, http.MethodOptions, http.MethodHead:
		return m
	default:
		return "OTHER"
	}
}

func (s *Server) wrapMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		reqID := strings.TrimSpace(r.Header.Get("X-Request-Id"))
		if !requestIDRe.MatchString(reqID) {
			if id, err := queue.NewUUID(); err == nil {
				reqID = id
			} else {
				reqID = "req-unknown"
			}
		}
		w.Header().Set("X-Request-Id", reqID)
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Cache-Control", "no-store")
		r = r.WithContext(context.WithValue(r.Context(), requestIDContextKey{}, reqID))

		if len(s.origins) > 0 {
			w.Header().Add("Vary", "Origin")
			if origin := r.Header.Get("Origin"); origin != "" {
				if _, ok := s.origins[origin]; ok {
					w.Header().Set("Access-Control-Allow-Origin", origin)
					w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type, Idempotency-Key, X-Request-Id")
					w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, PATCH, DELETE, OPTIONS")
					if r.Method == http.MethodOptions {
						w.WriteHeader(http.StatusNoContent)
						return
					}
				}
			}
		}

		if s.limiter != nil && r.URL.Path != "/health/live" && r.URL.Path != "/health/ready" {
			if !s.limiter.allow(clientIP(r)) {
				w.Header().Set("Retry-After", s.limiter.retryAfterHeader())
				s.writeError(w, r, http.StatusTooManyRequests, "rate_limited", "too many requests")
				return
			}
		}

		sr := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		defer func() {
			if rec := recover(); rec != nil {
				s.logger.Error("http handler panic", "request_id", reqID, "method", metricMethod(r.Method), "path", telemetry.SanitizePath(r.URL.Path))
				if !sr.wroteHeader {
					s.writeError(sr, r, http.StatusInternalServerError, "internal_error", "internal server error")
				}
			}
			statusClass := fmt.Sprintf("%dxx", sr.status/100)
			key := metricMethod(r.Method) + "|" + statusClass
			s.metricsMu.Lock()
			s.apiRequests[key]++
			s.metricsMu.Unlock()
			s.logger.Info("api request",
				"request_id", reqID,
				"method", metricMethod(r.Method),
				"path", telemetry.SanitizePath(r.URL.Path),
				"status", sr.status,
				"duration_ms", time.Since(start).Milliseconds(),
			)
		}()

		next.ServeHTTP(sr, r)
	})
}

func (s *Server) writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func (s *Server) writeError(w http.ResponseWriter, r *http.Request, status int, code, msg string) {
	reqID := w.Header().Get("X-Request-Id")
	s.writeJSON(w, status, map[string]any{
		"error": map[string]string{
			"code":       code,
			"message":    telemetry.RedactDSN(msg),
			"request_id": reqID,
		},
	})
}

func (s *Server) writeStoreError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, queue.ErrNotFound):
		s.writeError(w, r, http.StatusNotFound, "not_found", err.Error())
	case errors.Is(err, queue.ErrConflict):
		s.writeError(w, r, http.StatusConflict, "conflict", err.Error())
	case errors.Is(err, queue.ErrInvalidInput), errors.Is(err, queue.ErrInvalidUUID):
		s.writeError(w, r, http.StatusBadRequest, "invalid_input", err.Error())
	default:
		s.logger.Error("control-plane store error", "request_id", w.Header().Get("X-Request-Id"), "error", telemetry.SafeError(err))
		s.writeError(w, r, http.StatusInternalServerError, "internal_error", "internal server error")
	}
}

func (s *Server) decodeJSONOrRespond(w http.ResponseWriter, r *http.Request, dst any) bool {
	r.Body = http.MaxBytesReader(w, r.Body, MaxRequestBodyBytes)
	data, err := io.ReadAll(r.Body)
	if err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			s.writeError(w, r, http.StatusRequestEntityTooLarge, "body_too_large", fmt.Sprintf("request body exceeds %d bytes", MaxRequestBodyBytes))
			return false
		}
		s.writeError(w, r, http.StatusBadRequest, "invalid_json", err.Error())
		return false
	}
	if len(bytes.TrimSpace(data)) == 0 {
		s.writeError(w, r, http.StatusBadRequest, "invalid_json", "request body is empty")
		return false
	}
	dec := json.NewDecoder(bytes.NewReader(data))
	dec.DisallowUnknownFields()
	if err := dec.Decode(dst); err != nil {
		s.writeError(w, r, http.StatusBadRequest, "invalid_json", err.Error())
		return false
	}
	var extra any
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		s.writeError(w, r, http.StatusBadRequest, "invalid_json", "trailing data after JSON object")
		return false
	}
	return true
}

func (s *Server) audit(r *http.Request, actor, action, targetType, targetID string, meta map[string]any) {
	ctx := context.Background()
	reqID := ""
	if r != nil {
		ctx = context.WithoutCancel(r.Context())
		if v, ok := ctx.Value(requestIDContextKey{}).(string); ok {
			reqID = v
		}
	}
	auditCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	if err := s.cfg.Store.RecordAudit(auditCtx, actor, action, targetType, targetID, reqID, meta); err != nil {
		s.logger.Warn("audit log write failed", "action", action, "target_type", targetType, "error", telemetry.SafeError(err))
	}
}

func parseLimitOffset(r *http.Request) (int, int) {
	q := r.URL.Query()
	limit, _ := strconv.Atoi(q.Get("limit"))
	offset, _ := strconv.Atoi(q.Get("offset"))
	return limit, offset
}
