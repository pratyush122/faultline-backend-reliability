package replay

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/pratyush122/faultline-backend-reliability/internal/config"
	"github.com/pratyush122/faultline-backend-reliability/internal/domain"
	"github.com/pratyush122/faultline-backend-reliability/internal/telemetry"
	"gopkg.in/yaml.v3"
)

// Artifact captures everything required to reproduce a run honestly without exposing secrets.
type Artifact struct {
	SchemaVersion    string                 `yaml:"schema_version" json:"schema_version"`
	FaultlineVersion string                 `yaml:"faultline_version" json:"faultline_version"`
	RunID            string                 `yaml:"run_id" json:"run_id"`
	Project          string                 `yaml:"project" json:"project"`
	Scenario         string                 `yaml:"scenario" json:"scenario"`
	AppImage         string                 `yaml:"app_image" json:"app_image"`
	AppImageDigest   string                 `yaml:"app_image_digest,omitempty" json:"app_image_digest,omitempty"`
	Seed             int64                  `yaml:"seed" json:"seed"`
	ReplayMode       string                 `yaml:"replay_mode" json:"replay_mode"`
	Verdict          domain.Verdict         `yaml:"verdict" json:"verdict"`
	FailureSignature string                 `yaml:"failure_signature" json:"failure_signature"`
	Config           config.Config          `yaml:"config" json:"config"`
	Requests         []domain.RequestRecord `yaml:"requests" json:"requests"`
	FaultSchedule    []domain.Event         `yaml:"fault_schedule,omitempty" json:"fault_schedule,omitempty"`
}

// BuildArtifact constructs a sanitized, versioned replay artifact from config and run output.
func BuildArtifact(cfg *config.Config, report *domain.RunReport, imageDigest string) *Artifact {
	sanitizedCfg := *cfg
	sanitizedCfg.Scenario.Request.Headers = telemetry.RedactHeaders(cfg.Scenario.Request.Headers)
	if cfg.Scenario.Request.Body != nil {
		if red, ok := telemetry.RedactAny(cfg.Scenario.Request.Body).(map[string]any); ok {
			sanitizedCfg.Scenario.Request.Body = red
		}
	}

	reqs := make([]domain.RequestRecord, len(report.Requests))
	for i, r := range report.Requests {
		cp := r
		cp.Headers = telemetry.RedactHeaders(r.Headers)
		reqs[i] = cp
	}

	var faultEvents []domain.Event
	for _, ev := range report.Events {
		if ev.Type == "fault_triggered" || ev.Type == "crash_action_completed" || ev.Type == "app_recovered" {
			faultEvents = append(faultEvents, ev)
		}
	}

	mode := "best_effort"
	if len(faultEvents) > 0 {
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
		Config:           sanitizedCfg,
		Requests:         reqs,
		FaultSchedule:    faultEvents,
	}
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
