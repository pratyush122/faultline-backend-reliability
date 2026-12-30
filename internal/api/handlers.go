package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/pratyush122/faultline-backend-reliability/internal/artifacts"
	"github.com/pratyush122/faultline-backend-reliability/internal/config"
	"github.com/pratyush122/faultline-backend-reliability/internal/queue"
	"github.com/pratyush122/faultline-backend-reliability/internal/runner"
	"github.com/pratyush122/faultline-backend-reliability/internal/telemetry"
)

func (s *Server) handleHealthLive(w http.ResponseWriter, _ *http.Request) {
	s.writeJSON(w, http.StatusOK, map[string]string{"status": "ok", "version": s.cfg.Version})
}

func (s *Server) handleHealthReady(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()
	if err := s.cfg.Store.Ping(ctx); err != nil {
		s.logger.Error("readiness ping failed", "error", telemetry.SafeError(err))
		s.writeError(w, r, http.StatusServiceUnavailable, "db_unavailable", "database unavailable")
		return
	}
	stats, err := s.cfg.Store.QueueStats(ctx)
	if err != nil {
		s.logger.Error("readiness queue stats failed", "error", telemetry.SafeError(err))
		s.writeError(w, r, http.StatusServiceUnavailable, "db_unavailable", "database unavailable")
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"status": "ready", "queue": stats})
}

func (s *Server) handleMetrics(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()

	var b strings.Builder
	b.WriteString("# HELP faultline_api_requests_total Total API HTTP requests by method and status class.\n")
	b.WriteString("# TYPE faultline_api_requests_total counter\n")
	s.metricsMu.Lock()
	keys := make([]string, 0, len(s.apiRequests))
	for k := range s.apiRequests {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		parts := strings.SplitN(k, "|", 2)
		fmt.Fprintf(&b, "faultline_api_requests_total{method=%q,status_class=%q} %d\n", parts[0], parts[1], s.apiRequests[k])
	}
	created := s.runsCreated
	s.metricsMu.Unlock()

	fmt.Fprintf(&b, "# HELP faultline_runs_created_total Total test runs accepted by this API instance.\n# TYPE faultline_runs_created_total counter\nfaultline_runs_created_total %d\n", created)

	if stats, err := s.cachedQueueStats(ctx); err == nil {
		b.WriteString("# HELP faultline_job_queue_depth Current job counts grouped by queue status.\n")
		b.WriteString("# TYPE faultline_job_queue_depth gauge\n")
		fmt.Fprintf(&b, "faultline_job_queue_depth{status=\"queued\"} %d\n", stats.Queued)
		fmt.Fprintf(&b, "faultline_job_queue_depth{status=\"retry_wait\"} %d\n", stats.RetryWait)
		fmt.Fprintf(&b, "faultline_job_queue_depth{status=\"leased\"} %d\n", stats.Leased)
		fmt.Fprintf(&b, "faultline_job_queue_depth{status=\"running\"} %d\n", stats.Running)
		fmt.Fprintf(&b, "faultline_job_queue_depth{status=\"succeeded\"} %d\n", stats.Succeeded)
		fmt.Fprintf(&b, "faultline_job_queue_depth{status=\"failed\"} %d\n", stats.Failed)
		fmt.Fprintf(&b, "faultline_job_queue_depth{status=\"cancelled\"} %d\n", stats.Cancelled)
	}
	w.Header().Set("Content-Type", "text/plain; version=0.0.4; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = io.WriteString(w, b.String())
}

func (s *Server) cachedQueueStats(ctx context.Context) (queue.QueueStats, error) {
	now := time.Now()
	s.statsCacheMu.Lock()
	if s.statsCacheOK && now.Sub(s.statsCacheAt) < 5*time.Second {
		st := s.cachedStats
		s.statsCacheMu.Unlock()
		return st, nil
	}
	s.statsCacheMu.Unlock()

	st, err := s.cfg.Store.QueueStats(ctx)
	if err != nil {
		return queue.QueueStats{}, err
	}
	s.statsCacheMu.Lock()
	s.cachedStats = st
	s.statsCacheAt = now
	s.statsCacheOK = true
	s.statsCacheMu.Unlock()
	return st, nil
}

// --- Projects ---

func (s *Server) handleCreateProject(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Name          string          `json:"name"`
		RepositoryURL string          `json:"repository_url"`
		DefaultBranch string          `json:"default_branch"`
		Config        json.RawMessage `json:"config"`
	}
	if !s.decodeJSONOrRespond(w, r, &body) {
		return
	}
	proj, err := s.cfg.Store.CreateProject(r.Context(), body.Name, body.RepositoryURL, body.DefaultBranch, body.Config)
	if err != nil {
		s.writeStoreError(w, r, err)
		return
	}
	s.audit(r, principalFromContext(r.Context()).Subject, "project.create", "project", proj.ID, map[string]any{"name": proj.Name})
	s.writeJSON(w, http.StatusCreated, proj)
}

func (s *Server) handleListProjects(w http.ResponseWriter, r *http.Request) {
	limit, offset := parseLimitOffset(r)
	list, err := s.cfg.Store.ListProjects(r.Context(), limit, offset)
	if err != nil {
		s.writeStoreError(w, r, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"projects": list})
}

func (s *Server) handleGetProject(w http.ResponseWriter, r *http.Request) {
	proj, err := s.cfg.Store.GetProject(r.Context(), r.PathValue("id"))
	if err != nil {
		s.writeStoreError(w, r, err)
		return
	}
	s.writeJSON(w, http.StatusOK, proj)
}

func (s *Server) handleUpdateProject(w http.ResponseWriter, r *http.Request) {
	var body struct {
		RepositoryURL *string         `json:"repository_url"`
		DefaultBranch *string         `json:"default_branch"`
		Config        json.RawMessage `json:"config"`
	}
	if !s.decodeJSONOrRespond(w, r, &body) {
		return
	}
	proj, err := s.cfg.Store.UpdateProject(r.Context(), r.PathValue("id"), body.RepositoryURL, body.DefaultBranch, body.Config)
	if err != nil {
		s.writeStoreError(w, r, err)
		return
	}
	s.audit(r, principalFromContext(r.Context()).Subject, "project.update", "project", proj.ID, map[string]any{"default_branch": proj.DefaultBranch})
	s.writeJSON(w, http.StatusOK, proj)
}

func (s *Server) handleDeleteProject(w http.ResponseWriter, r *http.Request) {
	if err := s.cfg.Store.DeleteProject(r.Context(), r.PathValue("id")); err != nil {
		s.writeStoreError(w, r, err)
		return
	}
	s.audit(r, principalFromContext(r.Context()).Subject, "project.delete", "project", r.PathValue("id"), nil)
	w.WriteHeader(http.StatusNoContent)
}

// --- Scenarios ---

func (s *Server) handleCreateScenario(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Config *config.Config `json:"config"`
	}
	if !s.decodeJSONOrRespond(w, r, &body) {
		return
	}
	if body.Config == nil {
		s.writeError(w, r, http.StatusBadRequest, "invalid_input", "config is required")
		return
	}
	if err := config.Validate(body.Config); err != nil {
		s.writeError(w, r, http.StatusBadRequest, "invalid_config", err.Error())
		return
	}
	if err := runner.ValidateExecutionSupport(body.Config); err != nil {
		s.writeError(w, r, http.StatusBadRequest, "unsupported_config", err.Error())
		return
	}
	sc, err := s.cfg.Store.CreateScenario(r.Context(), r.PathValue("id"), *body.Config)
	if err != nil {
		s.writeStoreError(w, r, err)
		return
	}
	s.audit(r, principalFromContext(r.Context()).Subject, "scenario.create", "scenario", sc.ID, map[string]any{"project_id": sc.ProjectID, "name": sc.Name})
	s.writeJSON(w, http.StatusCreated, sc)
}

func (s *Server) handleListScenarios(w http.ResponseWriter, r *http.Request) {
	limit, offset := parseLimitOffset(r)
	list, err := s.cfg.Store.ListScenarios(r.Context(), r.PathValue("id"), limit, offset)
	if err != nil {
		s.writeStoreError(w, r, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"scenarios": list})
}

func (s *Server) handleGetScenario(w http.ResponseWriter, r *http.Request) {
	sc, err := s.cfg.Store.GetScenario(r.Context(), r.PathValue("id"))
	if err != nil {
		s.writeStoreError(w, r, err)
		return
	}
	s.writeJSON(w, http.StatusOK, sc)
}

func (s *Server) handleUpdateScenario(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Config *config.Config `json:"config"`
	}
	if !s.decodeJSONOrRespond(w, r, &body) {
		return
	}
	if body.Config == nil {
		s.writeError(w, r, http.StatusBadRequest, "invalid_input", "config is required")
		return
	}
	if err := config.Validate(body.Config); err != nil {
		s.writeError(w, r, http.StatusBadRequest, "invalid_config", err.Error())
		return
	}
	if err := runner.ValidateExecutionSupport(body.Config); err != nil {
		s.writeError(w, r, http.StatusBadRequest, "unsupported_config", err.Error())
		return
	}
	sc, err := s.cfg.Store.UpdateScenario(r.Context(), r.PathValue("id"), *body.Config)
	if err != nil {
		s.writeStoreError(w, r, err)
		return
	}
	s.audit(r, principalFromContext(r.Context()).Subject, "scenario.update", "scenario", sc.ID, map[string]any{"project_id": sc.ProjectID, "name": sc.Name})
	s.writeJSON(w, http.StatusOK, sc)
}

func (s *Server) handleDeleteScenario(w http.ResponseWriter, r *http.Request) {
	if err := s.cfg.Store.DeleteScenario(r.Context(), r.PathValue("id")); err != nil {
		s.writeStoreError(w, r, err)
		return
	}
	s.audit(r, principalFromContext(r.Context()).Subject, "scenario.delete", "scenario", r.PathValue("id"), nil)
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleValidateScenario(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Config *config.Config `json:"config"`
	}
	if !s.decodeJSONOrRespond(w, r, &body) {
		return
	}
	if body.Config == nil {
		s.writeError(w, r, http.StatusBadRequest, "invalid_input", "config is required")
		return
	}
	if err := config.Validate(body.Config); err != nil {
		s.writeJSON(w, http.StatusOK, map[string]any{"valid": false, "error": err.Error()})
		return
	}
	if err := runner.ValidateExecutionSupport(body.Config); err != nil {
		s.writeJSON(w, http.StatusOK, map[string]any{"valid": false, "error": err.Error()})
		return
	}
	if err := queue.ValidateNoConfigSecrets(body.Config); err != nil {
		s.writeJSON(w, http.StatusOK, map[string]any{"valid": false, "error": err.Error()})
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"valid": true})
}

// --- Runs ---

func (s *Server) handleCreateRun(w http.ResponseWriter, r *http.Request) {
	projectID, err := queue.NormalizeUUID(r.PathValue("id"))
	if err != nil {
		s.writeError(w, r, http.StatusBadRequest, "invalid_input", err.Error())
		return
	}

	var body struct {
		ScenarioID     *string        `json:"scenario_id"`
		Config         *config.Config `json:"config"`
		CommitSHA      string         `json:"commit_sha"`
		IdempotencyKey string         `json:"idempotency_key"`
		Seed           *int64         `json:"seed"`
		Priority       int            `json:"priority"`
		MaxAttempts    int            `json:"max_attempts"`
	}
	if !s.decodeJSONOrRespond(w, r, &body) {
		return
	}

	hasScenario := body.ScenarioID != nil && strings.TrimSpace(*body.ScenarioID) != ""
	hasConfig := body.Config != nil
	if hasScenario && hasConfig {
		s.writeError(w, r, http.StatusBadRequest, "invalid_input", "specify either scenario_id or config, not both")
		return
	}
	if !hasScenario && !hasConfig {
		s.writeError(w, r, http.StatusBadRequest, "invalid_input", "either config or scenario_id is required")
		return
	}

	hdrKey := strings.TrimSpace(r.Header.Get("Idempotency-Key"))
	bodyKey := strings.TrimSpace(body.IdempotencyKey)
	if hdrKey != "" && bodyKey != "" && hdrKey != bodyKey {
		s.writeError(w, r, http.StatusBadRequest, "invalid_input", "conflicting Idempotency-Key header and body field")
		return
	}
	idemKey := hdrKey
	if idemKey == "" {
		idemKey = bodyKey
	}

	var resolvedCfg config.Config
	if hasConfig {
		resolvedCfg = *body.Config
	} else {
		sc, err := s.cfg.Store.GetScenario(r.Context(), *body.ScenarioID)
		if err != nil {
			s.writeStoreError(w, r, err)
			return
		}
		if sc.ProjectID != projectID {
			s.writeError(w, r, http.StatusNotFound, "not_found", "scenario not found in project")
			return
		}
		if err := json.Unmarshal(sc.Config, &resolvedCfg); err != nil {
			s.logger.Error("corrupt scenario config JSON", "scenario_id", *body.ScenarioID, "error", telemetry.SafeError(err))
			s.writeError(w, r, http.StatusInternalServerError, "corrupt_scenario", "stored scenario configuration is invalid")
			return
		}
	}

	if err := config.Validate(&resolvedCfg); err != nil {
		s.writeError(w, r, http.StatusBadRequest, "invalid_config", err.Error())
		return
	}
	if err := runner.ValidateExecutionSupport(&resolvedCfg); err != nil {
		s.writeError(w, r, http.StatusBadRequest, "unsupported_config", err.Error())
		return
	}

	run, job, replayed, err := s.cfg.Store.CreateRun(r.Context(), queue.CreateRunParams{
		ProjectID:      projectID,
		ScenarioID:     body.ScenarioID,
		CommitSHA:      body.CommitSHA,
		IdempotencyKey: idemKey,
		Seed:           body.Seed,
		Priority:       body.Priority,
		MaxAttempts:    body.MaxAttempts,
		Config:         resolvedCfg,
	})
	if err != nil {
		s.writeStoreError(w, r, err)
		return
	}
	if !replayed {
		s.metricsMu.Lock()
		s.runsCreated++
		s.metricsMu.Unlock()
		s.audit(r, principalFromContext(r.Context()).Subject, "run.create", "run", run.ID, map[string]any{"project_id": projectID, "scenario": run.ScenarioName})
		s.writeJSON(w, http.StatusAccepted, map[string]any{"run": run, "job": job, "replayed": false})
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"run": run, "replayed": true})
}

func (s *Server) handleListRuns(w http.ResponseWriter, r *http.Request) {
	limit, offset := parseLimitOffset(r)
	q := r.URL.Query()
	list, err := s.cfg.Store.ListRuns(r.Context(), queue.RunFilter{
		ProjectID: q.Get("project_id"),
		Status:    q.Get("status"),
		Verdict:   q.Get("verdict"),
		Limit:     limit,
		Offset:    offset,
	})
	if err != nil {
		s.writeStoreError(w, r, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"runs": list})
}

func (s *Server) handleGetRun(w http.ResponseWriter, r *http.Request) {
	run, err := s.cfg.Store.GetRun(r.Context(), r.PathValue("id"))
	if err != nil {
		s.writeStoreError(w, r, err)
		return
	}
	s.writeJSON(w, http.StatusOK, run)
}

func (s *Server) handleCancelRun(w http.ResponseWriter, r *http.Request) {
	run, err := s.cfg.Store.CancelRun(r.Context(), r.PathValue("id"))
	if err != nil {
		s.writeStoreError(w, r, err)
		return
	}
	s.audit(r, principalFromContext(r.Context()).Subject, "run.cancel", "run", run.ID, map[string]any{"status": run.Status})
	s.writeJSON(w, http.StatusOK, run)
}

func (s *Server) handleReplayRun(w http.ResponseWriter, r *http.Request) {
	idemKey := strings.TrimSpace(r.Header.Get("Idempotency-Key"))
	run, job, replayed, err := s.cfg.Store.CreateReplayRun(r.Context(), r.PathValue("id"), idemKey)
	if err != nil {
		s.writeStoreError(w, r, err)
		return
	}
	if !replayed {
		s.metricsMu.Lock()
		s.runsCreated++
		s.metricsMu.Unlock()
		s.audit(r, principalFromContext(r.Context()).Subject, "run.replay", "run", run.ID, map[string]any{"source_run_id": r.PathValue("id")})
		s.writeJSON(w, http.StatusAccepted, map[string]any{"run": run, "job": job, "replayed": false})
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"run": run, "replayed": true})
}

// --- Evidence ---

func (s *Server) handleListRunEvents(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	var afterSeq uint64
	if raw := strings.TrimSpace(q.Get("after_seq")); raw != "" {
		v, err := strconv.ParseUint(raw, 10, 64)
		if err != nil {
			s.writeError(w, r, http.StatusBadRequest, "invalid_input", "after_seq must be a non-negative integer")
			return
		}
		afterSeq = v
	}
	var limit int
	if raw := strings.TrimSpace(q.Get("limit")); raw != "" {
		v, err := strconv.Atoi(raw)
		if err != nil || v < 1 {
			s.writeError(w, r, http.StatusBadRequest, "invalid_input", "limit must be a positive integer")
			return
		}
		limit = v
	}
	events, err := s.cfg.Store.ListRunEvents(r.Context(), r.PathValue("id"), queue.EventFilter{
		AfterSeq:      afterSeq,
		Component:     q.Get("component"),
		CorrelationID: q.Get("correlation_id"),
		Limit:         limit,
	})
	if err != nil {
		s.writeStoreError(w, r, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"events": events})
}

func (s *Server) handleListRunRequests(w http.ResponseWriter, r *http.Request) {
	reqs, err := s.cfg.Store.GetRunRequests(r.Context(), r.PathValue("id"))
	if err != nil {
		s.writeStoreError(w, r, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"requests": reqs})
}

func (s *Server) handleListRunInvariants(w http.ResponseWriter, r *http.Request) {
	invs, err := s.cfg.Store.ListRunInvariants(r.Context(), r.PathValue("id"))
	if err != nil {
		s.writeStoreError(w, r, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"invariants": invs})
}

func (s *Server) handleListRunArtifacts(w http.ResponseWriter, r *http.Request) {
	arts, err := s.cfg.Store.ListRunArtifacts(r.Context(), r.PathValue("id"))
	if err != nil {
		s.writeStoreError(w, r, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"artifacts": arts})
}

func (s *Server) handleDownloadRunArtifact(w http.ResponseWriter, r *http.Request) {
	if s.cfg.Artifacts == nil {
		s.writeError(w, r, http.StatusNotFound, "artifacts_disabled", "artifact storage is not configured")
		return
	}
	runID, err := queue.NormalizeUUID(r.PathValue("id"))
	if err != nil {
		s.writeError(w, r, http.StatusBadRequest, "invalid_path", err.Error())
		return
	}
	filename := r.PathValue("filename")
	if _, _, err := artifacts.ValidateFile(runID, filename); err != nil {
		s.writeError(w, r, http.StatusBadRequest, "invalid_path", err.Error())
		return
	}
	meta, err := s.cfg.Store.GetRunArtifact(r.Context(), runID, filename)
	if err != nil {
		s.writeStoreError(w, r, err)
		return
	}
	rc, contentType, err := s.cfg.Artifacts.OpenByStoragePath(meta.StoragePath)
	if err != nil {
		if errors.Is(err, artifacts.ErrNotFound) {
			s.writeError(w, r, http.StatusNotFound, "not_found", "artifact file missing")
			return
		}
		s.logger.Error("artifact read error", "run_id", runID, "filename", meta.Filename, "error", telemetry.SafeError(err))
		s.writeError(w, r, http.StatusInternalServerError, "artifact_read_error", "failed to read artifact")
		return
	}
	defer rc.Close()

	// Always serve untrusted run artifacts as attachments so HTML/JS cannot execute inline on the API origin.
	w.Header().Set("Content-Type", contentType)
	w.Header().Set("Content-Disposition", fmt.Sprintf("attachment; filename=%q", meta.Filename))
	w.WriteHeader(http.StatusOK)
	if _, err := io.Copy(w, io.LimitReader(rc, artifacts.MaxArtifactBytes)); err != nil {
		s.logger.Warn("artifact stream interrupted", "run_id", runID, "filename", meta.Filename, "error", telemetry.SafeError(err))
	}
}

func (s *Server) handleGetRunReport(w http.ResponseWriter, r *http.Request) {
	run, err := s.cfg.Store.GetRun(r.Context(), r.PathValue("id"))
	if err != nil {
		s.writeStoreError(w, r, err)
		return
	}
	if len(run.Result) == 0 {
		s.writeError(w, r, http.StatusNotFound, "report_not_ready", "run has not produced a report yet")
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(run.Result)
}

// --- Workers ---

func (s *Server) handleListWorkers(w http.ResponseWriter, r *http.Request) {
	list, err := s.cfg.Store.ListWorkers(r.Context())
	if err != nil {
		s.writeStoreError(w, r, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"workers": list})
}

func (s *Server) handleGetWorker(w http.ResponseWriter, r *http.Request) {
	wk, err := s.cfg.Store.GetWorker(r.Context(), r.PathValue("id"))
	if err != nil {
		s.writeStoreError(w, r, err)
		return
	}
	s.writeJSON(w, http.StatusOK, wk)
}

func (s *Server) handleRegisterWorker(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ID           string          `json:"id"`
		Version      string          `json:"version"`
		Capabilities json.RawMessage `json:"capabilities"`
	}
	if !s.decodeJSONOrRespond(w, r, &body) {
		return
	}
	wk, err := s.cfg.Store.RegisterWorker(r.Context(), body.ID, body.Version, body.Capabilities)
	if err != nil {
		s.writeStoreError(w, r, err)
		return
	}
	s.audit(r, "worker", "worker.register", "worker", wk.ID, map[string]any{"version": wk.Version})
	s.writeJSON(w, http.StatusOK, wk)
}

func (s *Server) handleWorkerHeartbeat(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Status string `json:"status"`
	}
	if !s.decodeJSONOrRespond(w, r, &body) {
		return
	}
	wk, err := s.cfg.Store.HeartbeatWorker(r.Context(), r.PathValue("id"), body.Status)
	if err != nil {
		s.writeStoreError(w, r, err)
		return
	}
	s.writeJSON(w, http.StatusOK, wk)
}

// --- Audit Logs ---

func (s *Server) handleListAuditLogs(w http.ResponseWriter, r *http.Request) {
	limit, offset := parseLimitOffset(r)
	entries, err := s.cfg.Store.ListAuditLogs(r.Context(), limit, offset)
	if err != nil {
		s.writeStoreError(w, r, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"audit_logs": entries})
}
