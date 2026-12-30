package replay

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/pratyush122/faultline-backend-reliability/internal/config"
	"github.com/pratyush122/faultline-backend-reliability/internal/domain"
	"github.com/pratyush122/faultline-backend-reliability/internal/telemetry"
	"gopkg.in/yaml.v3"
)

const (
	MaxArtifactBytes    = 16 << 20 // 16 MiB
	MaxArtifactRequests = 500
	MaxReplayRepeat     = 50
)

// ErrArtifactIO wraps filesystem errors so CLI callers can exit 3 instead of 2.
var (
	ErrArtifactIO = errors.New("replay artifact io failed")
	repoDigestRe  = regexp.MustCompile(`^[^\s@]+@sha256:[0-9a-f]{64}$`)
)

// RunFunc executes one replay or minimization attempt without importing internal/runner.
type RunFunc func(ctx context.Context, cfg *config.Config, imageOverride string, seed int64, requests []ReplayRequest) (*domain.RunReport, error)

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
		safeCfg = *CloneConfig(cfg)
		safeCfg.Scenario.Request.Path = telemetry.SanitizePath(safeCfg.Scenario.Request.Path)
		safeCfg.Scenario.Request.Headers = telemetry.RedactHeaders(safeCfg.Scenario.Request.Headers)
		if safeCfg.Scenario.Request.Body != nil {
			if red, ok := telemetry.RedactAny(safeCfg.Scenario.Request.Body).(map[string]any); ok {
				safeCfg.Scenario.Request.Body = red
			}
		}
	}

	if report == nil {
		return &Artifact{SchemaVersion: "1", Config: safeCfg, ReplayMode: "best_effort", FailureSignature: "none"}
	}

	reqs := make([]ReplayRequest, len(report.Requests))
	for i, r := range report.Requests {
		reqs[i] = ReplayRequest{
			Index:          r.Index,
			CorrelationID:  telemetry.RedactDSN(r.CorrelationID),
			Method:         r.Method,
			Path:           telemetry.SanitizePath(r.Path),
			IdempotencyKey: telemetry.RedactDSN(r.IdempotencyKey),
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
				if action != "delay_response" && action != "notify_only" && action != "" {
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
		FailureSignature: ComputeFailureSignature(report.Invariants),
		Config:           safeCfg,
		Requests:         reqs,
		FaultSchedule:    faultEvents,
	}
}

// ComputeFailureSignature returns a deterministic canonical signature of failing/erroring invariants.
func ComputeFailureSignature(results []domain.InvariantResult) string {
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

// ResolveReplayImage selects the image to run for replay/minimization and honestly reports digest pinning.
func ResolveReplayImage(art *Artifact, imageOverride string, requireDigest bool) (image string, digestPinned bool, note string, err error) {
	if art == nil {
		return "", false, "", errors.New("replay artifact is nil")
	}
	override := strings.TrimSpace(imageOverride)
	if override != "" {
		if requireDigest {
			return "", false, "", errors.New("cannot use --image override when --require-digest is set")
		}
		return override, false, "using explicit --image override; digest pin bypassed", nil
	}
	trimmedDigest := strings.TrimSpace(art.AppImageDigest)
	if repoDigestRe.MatchString(trimmedDigest) {
		return trimmedDigest, true, "pinned to immutable repo digest", nil
	}
	if requireDigest {
		return "", false, "", errors.New("artifact has no pullable @sha256: repo digest")
	}
	if art.AppImageDigest != "" {
		return art.AppImage, false, "local image ID recorded (not a pullable @sha256: repo digest); running tag " + art.AppImage, nil
	}
	return art.AppImage, false, "no digest recorded; running tag " + art.AppImage, nil
}

// LoadYAML reads and strictly validates a single-document replay artifact YAML file.
func LoadYAML(path string) (*Artifact, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("%w: open replay yaml: %w", ErrArtifactIO, err)
	}
	defer f.Close()

	fi, err := f.Stat()
	if err != nil {
		return nil, fmt.Errorf("%w: stat replay yaml: %w", ErrArtifactIO, err)
	}
	if fi.IsDir() {
		return nil, fmt.Errorf("%w: replay yaml path is a directory", ErrArtifactIO)
	}
	if fi.Mode().IsRegular() && fi.Size() > MaxArtifactBytes {
		return nil, fmt.Errorf("replay artifact exceeds maximum size of %d bytes", MaxArtifactBytes)
	}

	data, err := io.ReadAll(io.LimitReader(f, MaxArtifactBytes+1))
	if err != nil {
		return nil, fmt.Errorf("%w: read replay yaml: %w", ErrArtifactIO, err)
	}
	if len(data) > MaxArtifactBytes {
		return nil, fmt.Errorf("replay artifact exceeds maximum size of %d bytes", MaxArtifactBytes)
	}
	if len(bytes.TrimSpace(data)) == 0 {
		return nil, errors.New("replay artifact is empty")
	}

	var art Artifact
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true)
	if err := dec.Decode(&art); err != nil {
		return nil, fmt.Errorf("decode replay yaml: %s", telemetry.RedactDSN(err.Error()))
	}

	var extra any
	if err := dec.Decode(&extra); err != io.EOF {
		if err == nil {
			return nil, errors.New("multi-document YAML replay artifacts are not allowed")
		}
		return nil, fmt.Errorf("decode trailing replay yaml: %s", telemetry.RedactDSN(err.Error()))
	}

	if art.SchemaVersion != "1" {
		return nil, fmt.Errorf("unsupported replay artifact schema_version %q (expected \"1\")", telemetry.RedactDSN(art.SchemaVersion))
	}
	if strings.TrimSpace(art.RunID) == "" {
		return nil, errors.New("replay artifact run_id is required")
	}
	if strings.TrimSpace(art.AppImage) == "" {
		return nil, errors.New("replay artifact app_image is required")
	}
	if len(art.Requests) > MaxArtifactRequests {
		return nil, fmt.Errorf("replay artifact has %d requests (maximum %d)", len(art.Requests), MaxArtifactRequests)
	}
	if err := config.Validate(&art.Config); err != nil {
		return nil, fmt.Errorf("invalid replay artifact config: %s", telemetry.RedactDSN(err.Error()))
	}
	for i, r := range art.Requests {
		if r.Method != "" {
			if err := config.ValidateHTTPMethod(fmt.Sprintf("requests[%d].method", i), r.Method); err != nil {
				return nil, fmt.Errorf("invalid replay artifact request method: %s", telemetry.RedactDSN(err.Error()))
			}
		}
		if r.Path != "" {
			if err := config.ValidateSafePath(fmt.Sprintf("requests[%d].path", i), r.Path); err != nil {
				return nil, fmt.Errorf("invalid replay artifact request path: %s", telemetry.RedactDSN(err.Error()))
			}
		}
		if err := config.ValidateRequestHeaders(fmt.Sprintf("requests[%d].headers", i), r.Headers); err != nil {
			return nil, fmt.Errorf("invalid replay artifact request headers: %s", telemetry.RedactDSN(err.Error()))
		}
	}
	return &art, nil
}

// WriteYAML atomically writes the replay artifact with restrictive 0600 permissions.
func WriteYAML(path string, art *Artifact) error {
	if art == nil {
		return errors.New("cannot write nil replay artifact")
	}
	data, err := yaml.Marshal(art)
	if err != nil {
		return fmt.Errorf("marshal replay yaml: %w", err)
	}

	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o750); err != nil {
		return fmt.Errorf("%w: create replay directory: %w", ErrArtifactIO, err)
	}

	tmp, err := os.CreateTemp(dir, ".replay-*.tmp")
	if err != nil {
		return fmt.Errorf("%w: create temp replay yaml: %w", ErrArtifactIO, err)
	}
	tmpPath := tmp.Name()
	defer func() {
		if tmpPath != "" {
			_ = os.Remove(tmpPath)
		}
	}()

	if err := tmp.Chmod(0o600); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("%w: chmod temp replay yaml: %w", ErrArtifactIO, err)
	}
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("%w: write temp replay yaml: %w", ErrArtifactIO, err)
	}
	if err := tmp.Sync(); err != nil {
		_ = tmp.Close()
		return fmt.Errorf("%w: sync temp replay yaml: %w", ErrArtifactIO, err)
	}
	if err := tmp.Close(); err != nil {
		return fmt.Errorf("%w: close temp replay yaml: %w", ErrArtifactIO, err)
	}
	if err := os.Rename(tmpPath, path); err != nil {
		return fmt.Errorf("%w: rename replay yaml: %w", ErrArtifactIO, err)
	}
	tmpPath = ""
	return nil
}
