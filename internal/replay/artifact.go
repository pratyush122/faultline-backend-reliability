package replay

import (
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/pratyush122/faultline-backend-reliability/internal/config"
	"github.com/pratyush122/faultline-backend-reliability/internal/domain"
	"github.com/pratyush122/faultline-backend-reliability/internal/telemetry"
	"gopkg.in/yaml.v3"
)

// ReplayRequest is a YAML-friendly projection of domain.RequestRecord.
type ReplayRequest struct {
	Index          int               `yaml:"index" json:"index"`
	CorrelationID  string            `yaml:"correlation_id" json:"correlation_id"`
	Method         string            `yaml:"method" json:"method"`
	Path           string            `yaml:"path" json:"path"`
	IdempotencyKey string            `yaml:"idempotency_key,omitempty" json:"idempotency_key,omitempty"`
	Headers        map[string]string `yaml:"headers,omitempty" json:"headers,omitempty"`
	StatusCode     int               `yaml:"status_code,omitempty" json:"status_code,omitempty"`
	DurationMS     int64             `yaml:"duration_ms" json:"duration_ms"`
	Error          string            `yaml:"error,omitempty" json:"error,omitempty"`
}

// ReplayEvent is a YAML-friendly projection of domain.Event with decoded Payload maps.
type ReplayEvent struct {
	RunID         string    `yaml:"run_id,omitempty" json:"run_id,omitempty"`
	Sequence      uint64    `yaml:"sequence" json:"sequence"`
	Component     string    `yaml:"component" json:"component"`
	Type          string    `yaml:"type" json:"type"`
	CorrelationID string    `yaml:"correlation_id,omitempty" json:"correlation_id,omitempty"`
	OffsetNS      int64     `yaml:"offset_ns" json:"offset_ns"`
	OccurredAt    time.Time `yaml:"occurred_at,omitempty" json:"occurred_at,omitempty"`
	ParentEventID uint64    `yaml:"parent_event_id,omitempty" json:"parent_event_id,omitempty"`
	Payload       any       `yaml:"payload,omitempty" json:"payload,omitempty"`
}

// Artifact captures everything required to reproduce a run honestly without exposing secrets.
type Artifact struct {
	SchemaVersion    string          `yaml:"schema_version" json:"schema_version"`
	FaultlineVersion string          `yaml:"faultline_version" json:"faultline_version"`
	RunID            string          `yaml:"run_id" json:"run_id"`
	Project          string          `yaml:"project" json:"project"`
	Scenario         string          `yaml:"scenario" json:"scenario"`
	AppImage         string          `yaml:"app_image" json:"app_image"`
	AppImageDigest   string          `yaml:"app_image_digest,omitempty" json:"app_image_digest,omitempty"`
	Seed             int64           `yaml:"seed" json:"seed"`
	ReplayMode       string          `yaml:"replay_mode" json:"replay_mode"`
	Verdict          domain.Verdict  `yaml:"verdict" json:"verdict"`
	FailureSignature string          `yaml:"failure_signature" json:"failure_signature"`
	Config           config.Config   `yaml:"config" json:"config"`
	Requests         []ReplayRequest `yaml:"requests" json:"requests"`
	FaultSchedule    []ReplayEvent   `yaml:"fault_schedule,omitempty" json:"fault_schedule,omitempty"`
}

// BuildArtifact constructs a sanitized, versioned replay artifact from config and run output.
func BuildArtifact(cfg *config.Config, report *domain.RunReport, imageDigest string) *Artifact {
	var safeCfg config.Config
	if cfg != nil {
		safeCfg = *cfg
		safeCfg.Scenario.Request.Path = sanitizePath(cfg.Scenario.Request.Path)
		safeCfg.Scenario.Request.Headers = telemetry.RedactHeaders(cfg.Scenario.Request.Headers)
		if cfg.Scenario.Request.Body != nil {
			if red, ok := telemetry.RedactAny(cfg.Scenario.Request.Body).(map[string]any); ok {
				safeCfg.Scenario.Request.Body = red
			}
		}
		if cfg.Scenario.Fault != nil {
			fcp := *cfg.Scenario.Fault
			if fcp.Match != nil {
				mcp := *fcp.Match
				fcp.Match = &mcp
			}
			safeCfg.Scenario.Fault = &fcp
		}
		if cfg.Scenario.Recovery != nil {
			rcp := *cfg.Scenario.Recovery
			safeCfg.Scenario.Recovery = &rcp
		}
		if cfg.Scenario.Verification.Invariants != nil {
			inv := make([]string, len(cfg.Scenario.Verification.Invariants))
			copy(inv, cfg.Scenario.Verification.Invariants)
			safeCfg.Scenario.Verification.Invariants = inv
		}
	}

	if report == nil {
		return &Artifact{SchemaVersion: "1", Config: safeCfg, ReplayMode: "best_effort", FailureSignature: "none"}
	}

	reqs := make([]ReplayRequest, len(report.Requests))
	for i, r := range report.Requests {
		reqs[i] = ReplayRequest{
			Index:          r.Index,
			CorrelationID:  r.CorrelationID,
			Method:         r.Method,
			Path:           sanitizePath(r.Path),
			IdempotencyKey: r.IdempotencyKey,
			Headers:        telemetry.RedactHeaders(r.Headers),
			StatusCode:     r.StatusCode,
			DurationMS:     r.DurationMS,
			Error:          telemetry.RedactDSN(r.Error),
		}
	}

	var faultEvents []ReplayEvent
	exactBoundary := false
	for _, ev := range report.Events {
		if ev.Type != "fault_triggered" && ev.Type != "crash_action_completed" && ev.Type != "app_recovered" {
			continue
		}
		var decoded any
		if len(ev.Payload) > 0 {
			if err := json.Unmarshal(ev.Payload, &decoded); err == nil {
				decoded = telemetry.RedactAny(decoded)
			}
		}
		if ev.Type == "fault_triggered" {
			if m, ok := decoded.(map[string]any); ok {
				action, _ := m["action"].(string)
				if action != "delay_response" && action != "" {
					exactBoundary = true
				}
			}
		}
		faultEvents = append(faultEvents, ReplayEvent{
			RunID:         ev.RunID,
			Sequence:      ev.Sequence,
			Component:     ev.Component,
			Type:          ev.Type,
			CorrelationID: ev.CorrelationID,
			OffsetNS:      ev.OffsetNS,
			OccurredAt:    ev.OccurredAt,
			ParentEventID: ev.ParentEventID,
			Payload:       decoded,
		})
	}

	mode := "best_effort"
	if exactBoundary {
		mode = "exact_boundary"
	}

	return &Artifact{
		SchemaVersion:    "1",
		FaultlineVersion: report.FaultlineVersion,
		RunID:            report.RunID,
		Project:          report.Project,
		Scenario:         report.Scenario,
		AppImage:         report.AppImage,
		AppImageDigest:   imageDigest,
		Seed:             report.Seed,
		ReplayMode:       mode,
		Verdict:          report.Verdict,
		FailureSignature: computeFailureSignature(report.Invariants),
		Config:           safeCfg,
		Requests:         reqs,
		FaultSchedule:    faultEvents,
	}
}

func sanitizePath(raw string) string {
	u, err := url.Parse(raw)
	if err != nil || u.RawQuery == "" {
		return raw
	}
	q := u.Query()
	for k := range q {
		if telemetry.IsSensitiveKey(k) {
			q.Set(k, telemetry.RedactedValue)
		}
	}
	u.RawQuery = q.Encode()
	return u.String()
}

func computeFailureSignature(results []domain.InvariantResult) string {
	var failed []string
	for _, r := range results {
		if r.Verdict == domain.VerdictFail || r.Verdict == domain.VerdictError {
			failed = append(failed, r.Name)
		}
	}
	if len(failed) == 0 {
		return "none"
	}
	sort.Strings(failed)
	return strings.Join(failed, "+")
}

// WriteYAML writes the replay artifact with restrictive 0600 permissions.
func WriteYAML(path string, art *Artifact) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o750); err != nil {
		return fmt.Errorf("create replay directory: %w", err)
	}
	data, err := yaml.Marshal(art)
	if err != nil {
		return fmt.Errorf("marshal replay yaml: %w", err)
	}
	if err := os.WriteFile(path, data, 0o600); err != nil {
		return fmt.Errorf("write replay yaml: %w", err)
	}
	return nil
}
