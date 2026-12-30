package api

import (
	"net/http"
	"net/netip"
	"os"
	"strings"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/pratyush122/faultline-backend-reliability/internal/invariants"
	"github.com/pratyush122/faultline-backend-reliability/internal/queue"
	"github.com/pratyush122/faultline-backend-reliability/internal/telemetry"
)

func (s *Server) authorizeCustomDSN(w http.ResponseWriter, r *http.Request, rawDSN string) bool {
	if principalFromContext(r.Context()).Role < RoleAdmin {
		s.writeError(w, r, http.StatusForbidden, "forbidden", "DSN-mode invariant operations require admin role")
		return false
	}
	if !strings.EqualFold(strings.TrimSpace(os.Getenv("FAULTLINE_ALLOW_CUSTOM_SQL_DSN")), "true") {
		s.writeError(w, r, http.StatusForbidden, "dsn_disabled", "live DSN access requires FAULTLINE_ALLOW_CUSTOM_SQL_DSN=true; pass inline schema JSON otherwise")
		return false
	}
	matched, err := matchesControlPlaneDB(s.cfg.ControlDBURL, rawDSN)
	if err != nil {
		s.writeError(w, r, http.StatusBadRequest, "invalid_dsn", telemetry.SafeError(err))
		return false
	}
	if matched {
		s.writeError(w, r, http.StatusForbidden, "control_db_forbidden", "custom SQL DSN must not target the control-plane database")
		return false
	}
	return true
}

func matchesControlPlaneDB(controlURL, candidateURL string) (bool, error) {
	controlURL = strings.TrimSpace(controlURL)
	if controlURL == "" {
		return false, nil
	}
	candCfg, err := pgconn.ParseConfig(candidateURL)
	if err != nil {
		return false, err
	}
	ctrlCfg, err := pgconn.ParseConfig(controlURL)
	if err != nil {
		// Control URL malformed: fail closed rather than allowing blind dial.
		return true, nil
	}
	ctrlDB := strings.TrimSpace(ctrlCfg.Database)
	candDB := strings.TrimSpace(candCfg.Database)
	if ctrlDB == "" || candDB == "" || ctrlDB != candDB {
		return false, nil
	}
	ctrlHosts := collectNormalizedDBHosts(ctrlCfg)
	candHosts := collectNormalizedDBHosts(candCfg)
	for h := range candHosts {
		if _, ok := ctrlHosts[h]; ok {
			return true, nil
		}
	}
	return false, nil
}

func collectNormalizedDBHosts(cfg *pgconn.Config) map[string]struct{} {
	hosts := make(map[string]struct{}, 1+len(cfg.Fallbacks))
	add := func(h string) {
		hosts[normalizeDBHost(h)] = struct{}{}
	}
	add(cfg.Host)
	for _, fb := range cfg.Fallbacks {
		add(fb.Host)
	}
	return hosts
}

func normalizeDBHost(h string) string {
	h = strings.ToLower(strings.TrimSpace(strings.Trim(h, "[]")))
	if h == "" || h == "localhost" {
		return "loopback"
	}
	if addr, err := netip.ParseAddr(h); err == nil {
		addr = addr.Unmap()
		if addr.IsLoopback() {
			return "loopback"
		}
		return addr.String()
	}
	return h
}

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
		if !s.authorizeCustomDSN(w, r, body.DBURL) {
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
	def, err := s.cfg.Store.ReviewInvariantDefinition(r.Context(), r.PathValue("id"), approve, reviewer, body.Note)
	if err != nil {
		s.writeStoreError(w, r, err)
		return
	}
	action := "invariant.rejected"
	if approve {
		action = "invariant.approved"
	}
	s.audit(r, principal.Subject, action, "invariant_definition", def.ID, map[string]any{"name": def.Name, "status": def.Status})
	s.writeJSON(w, http.StatusOK, def)
}

func (s *Server) handleExecuteInvariant(w http.ResponseWriter, r *http.Request) {
	var body struct {
		DBURL string `json:"database_url"`
	}
	if !s.decodeJSONOrRespond(w, r, &body) {
		return
	}
	if !s.authorizeCustomDSN(w, r, body.DBURL) {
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
