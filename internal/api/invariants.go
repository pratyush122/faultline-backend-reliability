package api

import (
	"net/http"
	"os"
	"strings"

	"github.com/pratyush122/faultline-backend-reliability/internal/invariants"
	"github.com/pratyush122/faultline-backend-reliability/internal/queue"
	"github.com/pratyush122/faultline-backend-reliability/internal/telemetry"
)

func (s *Server) handleSuggestInvariants(w http.ResponseWriter, r *http.Request) {
	projectID := r.PathValue("id")
	var body struct {
		Schema   *invariants.DatabaseSchema `json:"schema"`
		DBURL    string                     `json:"database_url"`
		DBSchema string                     `json:"db_schema"`
		UseLLM   bool                       `json:"use_llm"`
	}
	if !s.decodeJSONOrRespond(w, r, &body) {
		return
	}

	var schema invariants.DatabaseSchema
	switch {
	case body.Schema != nil:
		schema = *body.Schema
	case strings.TrimSpace(body.DBURL) != "":
		if !strings.EqualFold(strings.TrimSpace(os.Getenv("FAULTLINE_ALLOW_CUSTOM_SQL_DSN")), "true") {
			s.writeError(w, r, http.StatusForbidden, "dsn_disabled", "live DSN schema inspection requires FAULTLINE_ALLOW_CUSTOM_SQL_DSN=true; pass inline schema JSON otherwise")
			return
		}
		inspected, err := invariants.InspectSchema(r.Context(), body.DBURL, body.DBSchema)
		if err != nil {
			s.writeError(w, r, http.StatusBadRequest, "schema_inspect_failed", telemetry.SafeError(err))
			return
		}
		schema = inspected
	default:
		s.writeError(w, r, http.StatusBadRequest, "invalid_input", "either schema or database_url is required")
		return
	}

	candidates := invariants.SuggestFromSchema(schema)
	llmUsed := false
	if body.UseLLM {
		if llmCfg, ok := invariants.LoadLLMConfigFromEnv(); ok {
			llmCands, err := invariants.SuggestWithLLM(r.Context(), llmCfg, schema)
			if err != nil {
				s.logger.Warn("LLM invariant suggestion failed; returning heuristic suggestions", "error", telemetry.SafeError(err))
			} else {
				candidates = append(candidates, llmCands...)
				llmUsed = true
			}
		}
	}

	principal := principalFromContext(r.Context())
	stored, err := s.cfg.Store.UpsertSuggestedInvariants(r.Context(), projectID, principal.Subject, candidates)
	if err != nil {
		s.writeStoreError(w, r, err)
		return
	}
	s.audit(r, principal.Subject, "invariant.suggested", "project", projectID, map[string]any{
		"count":    len(stored),
		"llm_used": llmUsed,
		"source":   principal.AuthMethod,
	})
	s.writeJSON(w, http.StatusOK, map[string]any{
		"invariants":         stored,
		"schema_fingerprint": schema.Fingerprint(),
		"llm_used":           llmUsed,
	})
}

func (s *Server) handleListProjectInvariants(w http.ResponseWriter, r *http.Request) {
	status := r.URL.Query().Get("status")
	list, err := s.cfg.Store.ListInvariantDefinitions(r.Context(), r.PathValue("id"), status)
	if err != nil {
		s.writeStoreError(w, r, err)
		return
	}
	s.writeJSON(w, http.StatusOK, map[string]any{"invariants": list})
}

func (s *Server) handleCreateInvariant(w http.ResponseWriter, r *http.Request) {
	var body struct {
		ProjectID        string `json:"project_id"`
		Name             string `json:"name"`
		Description      string `json:"description"`
		Category         string `json:"category"`
		QuerySQL         string `json:"query_sql"`
		ExpectedOperator string `json:"expected_operator"`
		Rationale        string `json:"rationale"`
	}
	if !s.decodeJSONOrRespond(w, r, &body) {
		return
	}
	principal := principalFromContext(r.Context())
	def, err := s.cfg.Store.CreateInvariantDefinition(r.Context(), queue.CreateInvariantParams{
		ProjectID:        body.ProjectID,
		Name:             body.Name,
		Description:      body.Description,
		Category:         body.Category,
		QuerySQL:         body.QuerySQL,
		ExpectedOperator: body.ExpectedOperator,
		Source:           "manual",
		Rationale:        body.Rationale,
		CreatedBy:        principal.Subject,
	})
	if err != nil {
		s.writeStoreError(w, r, err)
		return
	}
	s.audit(r, principal.Subject, "invariant.created", "invariant_definition", def.ID, map[string]any{"name": def.Name, "status": def.Status})
	s.writeJSON(w, http.StatusCreated, def)
}

func (s *Server) handleApproveInvariant(w http.ResponseWriter, r *http.Request) {
	s.reviewInvariant(w, r, true)
}

func (s *Server) handleRejectInvariant(w http.ResponseWriter, r *http.Request) {
	s.reviewInvariant(w, r, false)
}

func (s *Server) reviewInvariant(w http.ResponseWriter, r *http.Request, approve bool) {
	var body struct {
		Reviewer string `json:"reviewer"`
		Note     string `json:"note"`
	}
	if r.Body != nil && r.ContentLength != 0 {
		if !s.decodeJSONOrRespond(w, r, &body) {
			return
		}
	}
	principal := principalFromContext(r.Context())
	reviewer := principal.Subject
	if principal.AuthMethod == "api_token" && strings.TrimSpace(body.Reviewer) != "" {
		reviewer = strings.TrimSpace(body.Reviewer)
	}
	def, err := s.cfg.Store.ReviewInvariantDefinition(r.Context(), r.PathValue("id"), approve, reviewer, body.Note)
	if err != nil {
		s.writeStoreError(w, r, err)
		return
	}
	action := "invariant.rejected"
	if approve {
		action = "invariant.approved"
	}
	s.audit(r, reviewer, action, "invariant_definition", def.ID, map[string]any{"name": def.Name, "status": def.Status})
	s.writeJSON(w, http.StatusOK, def)
}

func (s *Server) handleExecuteInvariant(w http.ResponseWriter, r *http.Request) {
	var body struct {
		DBURL string `json:"database_url"`
	}
	if !s.decodeJSONOrRespond(w, r, &body) {
		return
	}
	if !strings.EqualFold(strings.TrimSpace(os.Getenv("FAULTLINE_ALLOW_CUSTOM_SQL_DSN")), "true") {
		s.writeError(w, r, http.StatusForbidden, "dsn_disabled", "ad-hoc DSN execution requires FAULTLINE_ALLOW_CUSTOM_SQL_DSN=true")
		return
	}
	def, err := s.cfg.Store.GetInvariantDefinition(r.Context(), r.PathValue("id"))
	if err != nil {
		s.writeStoreError(w, r, err)
		return
	}
	if def.Status != "approved" {
		s.writeError(w, r, http.StatusConflict, "unapproved_invariant", invariants.ErrUnapprovedInvariant.Error())
		return
	}
	res := invariants.EvaluateCustomSQLScalar(r.Context(), body.DBURL, invariants.CustomInvariantSpec{
		Name:             def.Name,
		QuerySQL:         def.QuerySQL,
		ExpectedOperator: def.ExpectedOperator,
		Status:           def.Status,
	})
	principal := principalFromContext(r.Context())
	s.audit(r, principal.Subject, "invariant.executed", "invariant_definition", def.ID, map[string]any{"name": def.Name, "verdict": res.Verdict})
	s.writeJSON(w, http.StatusOK, res)
}
