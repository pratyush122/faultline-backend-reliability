package api

import (
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"

	gh "github.com/pratyush122/faultline-backend-reliability/internal/github"
	"github.com/pratyush122/faultline-backend-reliability/internal/queue"
	"github.com/pratyush122/faultline-backend-reliability/internal/telemetry"
)

func (s *Server) handleGitHubWebhook(w http.ResponseWriter, r *http.Request) {
	secret := strings.TrimSpace(s.cfg.GitHubWebhookSecret)
	if secret == "" {
		s.writeError(w, r, http.StatusServiceUnavailable, "webhook_disabled", "GitHub webhook secret is not configured")
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, MaxRequestBodyBytes)
	body, err := io.ReadAll(r.Body)
	if err != nil {
		var mbe *http.MaxBytesError
		if errors.As(err, &mbe) {
			s.writeError(w, r, http.StatusRequestEntityTooLarge, "body_too_large", "webhook body exceeds maximum size")
			return
		}
		s.writeError(w, r, http.StatusBadRequest, "invalid_body", "failed to read webhook body")
		return
	}

	if err := gh.VerifySignature(secret, body, r.Header.Get("X-Hub-Signature-256")); err != nil {
		if errors.Is(err, gh.ErrWebhookDisabled) {
			s.writeError(w, r, http.StatusServiceUnavailable, "webhook_disabled", "GitHub webhook secret is not configured")
			return
		}
		s.writeError(w, r, http.StatusUnauthorized, "invalid_signature", "invalid X-Hub-Signature-256 signature")
		return
	}

	deliveryID, err := gh.ValidateDeliveryID(r.Header.Get("X-GitHub-Delivery"))
	if err != nil {
		s.writeError(w, r, http.StatusBadRequest, "invalid_delivery", err.Error())
		return
	}
	evType := r.Header.Get("X-GitHub-Event")
	parsed, err := gh.ParseWebhookEvent(evType, body)
	if err != nil {
		s.writeError(w, r, http.StatusBadRequest, "invalid_webhook", err.Error())
		return
	}

	res, err := s.cfg.Store.ProcessGitHubWebhook(r.Context(), deliveryID, gh.PayloadSHA256(body), parsed)
	if err != nil {
		s.logger.Error("process github webhook failed", "delivery_id", deliveryID, "error", telemetry.SafeError(err))
		switch {
		case errors.Is(err, queue.ErrNotFound), errors.Is(err, queue.ErrConflict), errors.Is(err, queue.ErrInvalidInput), errors.Is(err, queue.ErrInvalidUUID):
			s.writeStoreError(w, r, err)
		default:
			s.writeError(w, r, http.StatusInternalServerError, "internal_error", "internal server error")
		}
		return
	}
	if res.RunCreated {
		s.metricsMu.Lock()
		s.runsCreated++
		s.metricsMu.Unlock()
		s.audit(r, "github-webhook", "webhook.run_created", "run", res.RunID, map[string]any{"delivery_id": deliveryID, "cancelled_runs": res.CancelledRuns})
	} else if res.CancelledRuns > 0 {
		s.audit(r, "github-webhook", "webhook.runs_cancelled", "pr", parsed.Repository, map[string]any{"delivery_id": deliveryID, "pr_number": parsed.PRNumber, "cancelled_runs": res.CancelledRuns})
	}
	s.writeJSON(w, http.StatusOK, res)
}

func (s *Server) handleUpsertGitHubInstallation(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ID           int64   `json:"id"`
		AccountLogin string  `json:"account_login"`
		Repository   string  `json:"repository"`
		ProjectID    string  `json:"project_id"`
		ScenarioID   *string `json:"scenario_id"`
		Status       string  `json:"status"`
	}
	if !s.decodeJSONOrRespond(w, r, &body) {
		return
	}
	inst, err := s.cfg.Store.UpsertGitHubInstallation(r.Context(), queue.UpsertGitHubInstallationParams{
		ID:           body.ID,
		AccountLogin: body.AccountLogin,
		Repository:   body.Repository,
		ProjectID:    body.ProjectID,
		ScenarioID:   body.ScenarioID,
		Status:       body.Status,
	})
	if err != nil {
		s.writeStoreError(w, r, err)
		return
	}
	s.audit(r, principalFromContext(r.Context()).Subject, "github.installation.upsert", "github_installation", strconv.FormatInt(inst.ID, 10), map[string]any{"repository": inst.Repository, "status": inst.Status})
	s.writeJSON(w, http.StatusOK, inst)
}

func (s *Server) handleListGitHubInstallations(w http.ResponseWriter, r *http.Request) {
	list, err := s.cfg.Store.ListGitHubInstallations(r.Context())
	if err != nil {
		s.writeStoreError(w, r, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"installations": list})
}

func (s *Server) handleSyncGitHubInstallation(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil || id <= 0 {
		s.writeError(w, r, http.StatusBadRequest, "invalid_input", "installation id must be a positive integer")
		return
	}
	inst, err := s.cfg.Store.SyncGitHubInstallation(r.Context(), id)
	if err != nil {
		s.writeStoreError(w, r, err)
		return
	}
	s.audit(r, principalFromContext(r.Context()).Subject, "github.installation.sync", "github_installation", strconv.FormatInt(inst.ID, 10), map[string]any{"repository": inst.Repository, "status": inst.Status})
	s.writeJSON(w, http.StatusOK, inst)
}
