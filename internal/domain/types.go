package domain

import (
	"context"
	"encoding/json"
	"time"
)

// Verdict represents an invariant or run outcome.
// Infrastructure failures and query errors must never be reported as PASS.
type Verdict string

const (
	VerdictPass         Verdict = "PASS"
	VerdictFail         Verdict = "FAIL"
	VerdictInconclusive Verdict = "INCONCLUSIVE"
	VerdictError        Verdict = "ERROR"
	VerdictSkipped      Verdict = "SKIPPED"
)

// Exit codes shared across CLI and CI reporting.
const (
	ExitPass         = 0
	ExitInvariant    = 1
	ExitInvalidInput = 2
	ExitInfraError   = 3
	ExitInconclusive = 4
	ExitCancelled    = 5
)

// InvariantResult records the structured evidence from evaluating one invariant.
type InvariantResult struct {
	Name       string         `json:"name"`
	Verdict    Verdict        `json:"verdict"`
	Expected   string         `json:"expected,omitempty"`
	Actual     string         `json:"actual,omitempty"`
	Message    string         `json:"message,omitempty"`
	Evidence   map[string]any `json:"evidence,omitempty"`
	DurationMS int64          `json:"duration_ms"`
}

// Event captures a single monotonic-clock observation during a run.
type Event struct {
	RunID         string          `json:"run_id"`
	Sequence      uint64          `json:"sequence"`
	Component     string          `json:"component"`
	Type          string          `json:"type"`
	CorrelationID string          `json:"correlation_id,omitempty"`
	OffsetNS      int64           `json:"offset_ns"`
	OccurredAt    time.Time       `json:"occurred_at"`
	ParentEventID uint64          `json:"parent_event_id,omitempty"`
	Payload       json.RawMessage `json:"payload,omitempty"`
}

// RequestRecord stores sanitized HTTP request execution telemetry.
type RequestRecord struct {
	Index              int               `json:"index"`
	CorrelationID      string            `json:"correlation_id"`
	Method             string            `json:"method"`
	Path               string            `json:"path"`
	IdempotencyKey     string            `json:"idempotency_key,omitempty"`
	Headers            map[string]string `json:"headers,omitempty"`
	StatusCode         int               `json:"status_code,omitempty"`
	DurationMS         int64             `json:"duration_ms"`
	Error              string            `json:"error,omitempty"`
	Outcome            string            `json:"outcome,omitempty"`
	InFlightAtShutdown bool              `json:"in_flight_at_shutdown,omitempty"`
}

// DeploySummary captures transport availability, drain behavior, and container exit evidence
// separately from persistent-data invariant violations.
type DeploySummary struct {
	Signal               string         `json:"signal"`
	AppStateObserved     bool           `json:"app_state_observed"`
	AppExitCode          int            `json:"app_exit_code"`
	AppOOMKilled         bool           `json:"app_oom_killed"`
	DrainDurationMS      int64          `json:"drain_duration_ms"`
	DrainTimeoutExceeded bool           `json:"drain_timeout_exceeded"`
	ReadinessGapMS       int64          `json:"readiness_gap_ms"`
	ReadinessUnrestored  bool           `json:"readiness_unrestored,omitempty"`
	RecoveryTimeMS       int64          `json:"recovery_time_ms"`
	RequestsAttempted    int            `json:"requests_attempted"`
	RequestsCompleted    int            `json:"requests_completed"`
	RequestsFailed       int            `json:"requests_failed"`
	RequestsTimedOut     int            `json:"requests_timed_out"`
	RequestsRetried      int            `json:"requests_retried"`
	RequestsRecovered    int            `json:"requests_recovered"`
	InFlightAtShutdown   int            `json:"in_flight_at_shutdown"`
	InFlightInterrupted  int            `json:"in_flight_interrupted"`
	InFlightCompleted    int            `json:"in_flight_completed"`
	DataViolations       int            `json:"data_violations"`
	AvailabilityPct      float64        `json:"availability_pct"`
	LatencyP50MS         int64          `json:"latency_p50_ms"`
	LatencyP95MS         int64          `json:"latency_p95_ms"`
	LatencyP99MS         int64          `json:"latency_p99_ms"`
	OutcomeCounts        map[string]int `json:"outcome_counts"`
}

// ContainerState captures final container status to distinguish OOM kills from injected faults.
type ContainerState struct {
	Name      string `json:"name"`
	Role      string `json:"role"`
	Status    string `json:"status"`
	ExitCode  int    `json:"exit_code"`
	OOMKilled bool   `json:"oom_killed"`
}

// RunReport is the portable artifact written to report.json and rendered into terminal/HTML reports.
type RunReport struct {
	SchemaVersion    string            `json:"schema_version"`
	FaultlineVersion string            `json:"faultline_version"`
	RunID            string            `json:"run_id"`
	Project          string            `json:"project"`
	Scenario         string            `json:"scenario"`
	ScenarioType     string            `json:"scenario_type"`
	AppImage         string            `json:"app_image"`
	Seed             int64             `json:"seed"`
	StartedAt        time.Time         `json:"started_at"`
	FinishedAt       time.Time         `json:"finished_at"`
	DurationMS       int64             `json:"duration_ms"`
	Verdict          Verdict           `json:"verdict"`
	ExitCode         int               `json:"exit_code"`
	InfraError       string            `json:"infra_error,omitempty"`
	Requests         []RequestRecord   `json:"requests"`
	Invariants       []InvariantResult `json:"invariants"`
	Containers       []ContainerState  `json:"containers,omitempty"`
	Deploy           *DeploySummary    `json:"deploy,omitempty"`
	Events           []Event           `json:"events"`
	Artifacts        []string          `json:"artifacts,omitempty"`
}

// Runtime controls target application container lifecycle during a run.
type Runtime interface {
	StartApp(ctx context.Context) error
	StopApp(ctx context.Context) error
	KillApp(ctx context.Context) error
	RestartApp(ctx context.Context) error
	WaitReady(ctx context.Context) error
}

// Evidence provides read-only database/ledger handles and run context to invariants.
type Evidence struct {
	RunID              string
	CheckoutDBURL      string
	PaymentDBURL       string
	CheckoutPool       any
	PaymentPool        any
	PaymentAPIURL      string
	ExpectedCheckouts  int
	InitialInventory   map[string]int64
	Requests           []RequestRecord
	SucceededHTTPCount int
}

// Invariant defines a single persistent-data verification rule.
type Invariant interface {
	Name() string
	Check(ctx context.Context, ev Evidence) (InvariantResult, error)
}

// OverallVerdict aggregates invariant outcomes into a run verdict and CLI exit code.
func OverallVerdict(results []InvariantResult) (Verdict, int) {
	if len(results) == 0 {
		return VerdictInconclusive, ExitInconclusive
	}
	var hasError, hasFail, hasInconclusive, hasPass bool
	for _, r := range results {
		switch r.Verdict {
		case VerdictError:
			hasError = true
		case VerdictFail:
			hasFail = true
		case VerdictInconclusive:
			hasInconclusive = true
		case VerdictPass:
			hasPass = true
		case VerdictSkipped:
			// Ignored when other outcomes exist.
		default:
			hasError = true
		}
	}
	switch {
	case hasError:
		return VerdictError, ExitInfraError
	case hasFail:
		return VerdictFail, ExitInvariant
	case hasInconclusive:
		return VerdictInconclusive, ExitInconclusive
	case hasPass:
		return VerdictPass, ExitPass
	default:
		return VerdictInconclusive, ExitInconclusive
	}
}
