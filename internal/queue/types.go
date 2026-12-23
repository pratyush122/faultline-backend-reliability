package queue

import (
	"encoding/json"
	"errors"
	"time"

	"github.com/pratyush122/faultline-backend-reliability/internal/config"
	"github.com/pratyush122/faultline-backend-reliability/internal/domain"
)

const (
	NotifyChannel = "faultline_jobs"

	JobQueued    = "queued"
	JobLeased    = "leased"
	JobRunning   = "running"
	JobRetryWait = "retry_wait"
	JobSucceeded = "succeeded"
	JobFailed    = "failed"
	JobCancelled = "cancelled"

	RunQueued    = "queued"
	RunRunning   = "running"
	RunCompleted = "completed"
	RunFailed    = "failed"
	RunCancelled = "cancelled"

	WorkerOnline    = "ONLINE"
	WorkerBusy      = "BUSY"
	WorkerDraining  = "DRAINING"
	WorkerOffline   = "OFFLINE"
	WorkerUnhealthy = "UNHEALTHY"

	DefaultMaxAttempts = 3
	DefaultLeaseDur    = 30 * time.Second
	DefaultPageLimit   = 50
	MaxPageLimit       = 100
)

var (
	ErrNotFound     = errors.New("resource not found")
	ErrConflict     = errors.New("resource conflict")
	ErrLeaseLost    = errors.New("job lease lost or fenced")
	ErrInvalidInput = errors.New("invalid input")
)

type Project struct {
	ID            string          `json:"id"`
	Name          string          `json:"name"`
	RepositoryURL string          `json:"repository_url"`
	DefaultBranch string          `json:"default_branch"`
	Config        json.RawMessage `json:"config"`
	CreatedAt     time.Time       `json:"created_at"`
	UpdatedAt     time.Time       `json:"updated_at"`
}

type Scenario struct {
	ID        string          `json:"id"`
	ProjectID string          `json:"project_id"`
	Name      string          `json:"name"`
	Type      string          `json:"type"`
	Config    json.RawMessage `json:"config"`
	CreatedAt time.Time       `json:"created_at"`
	UpdatedAt time.Time       `json:"updated_at"`
}

type TestRun struct {
	ID              string          `json:"id"`
	ProjectID       string          `json:"project_id"`
	ScenarioID      *string         `json:"scenario_id,omitempty"`
	CommitSHA       string          `json:"commit_sha,omitempty"`
	ScenarioName    string          `json:"scenario_name"`
	ScenarioType    string          `json:"scenario_type"`
	IdempotencyKey  *string         `json:"idempotency_key,omitempty"`
	Config          json.RawMessage `json:"config"`
	Status          string          `json:"status"`
	Verdict         *string         `json:"verdict,omitempty"`
	ExitCode        *int            `json:"exit_code,omitempty"`
	Seed            int64           `json:"seed"`
	InfraError      string          `json:"infra_error,omitempty"`
	CancelRequested bool            `json:"cancel_requested"`
	Result          json.RawMessage `json:"result,omitempty"`
	StartedAt       *time.Time      `json:"started_at,omitempty"`
	FinishedAt      *time.Time      `json:"finished_at,omitempty"`
	CreatedAt       time.Time       `json:"created_at"`
}

type Job struct {
	ID             string     `json:"id"`
	RunID          string     `json:"run_id"`
	Status         string     `json:"status"`
	Priority       int        `json:"priority"`
	Attempts       int        `json:"attempts"`
	MaxAttempts    int        `json:"max_attempts"`
	LeaseOwner     *string    `json:"lease_owner,omitempty"`
	LeaseToken     *string    `json:"lease_token,omitempty"`
	FenceToken     int64      `json:"fence_token"`
	LeaseExpiresAt *time.Time `json:"lease_expires_at,omitempty"`
	AvailableAt    time.Time  `json:"available_at"`
	LastError      string     `json:"last_error,omitempty"`
	CreatedAt      time.Time  `json:"created_at"`
	UpdatedAt      time.Time  `json:"updated_at"`
}

// ClaimedJob pairs a fenced job lease with the frozen run configuration to execute.
type ClaimedJob struct {
	Job             Job
	RunID           string
	ProjectID       string
	ScenarioName    string
	CommitSHA       string
	Seed            int64
	CancelRequested bool
	Config          config.Config
}

type Worker struct {
	ID            string          `json:"id"`
	Status        string          `json:"status"`
	LastHeartbeat time.Time       `json:"last_heartbeat"`
	CurrentJobID  *string         `json:"current_job_id,omitempty"`
	CompletedJobs int64           `json:"completed_jobs"`
	FailedJobs    int64           `json:"failed_jobs"`
	Version       string          `json:"version"`
	Capabilities  json.RawMessage `json:"capabilities"`
	CreatedAt     time.Time       `json:"created_at"`
}

type ArtifactRecord struct {
	ID          string    `json:"id"`
	RunID       string    `json:"run_id"`
	Kind        string    `json:"kind"`
	Filename    string    `json:"filename"`
	ContentType string    `json:"content_type"`
	SizeBytes   int64     `json:"size_bytes"`
	SHA256      string    `json:"sha256"`
	StoragePath string    `json:"storage_path"`
	CreatedAt   time.Time `json:"created_at"`
}

type QueueStats struct {
	Queued    int64 `json:"queued"`
	RetryWait int64 `json:"retry_wait"`
	Leased    int64 `json:"leased"`
	Running   int64 `json:"running"`
	Succeeded int64 `json:"succeeded"`
	Failed    int64 `json:"failed"`
	Cancelled int64 `json:"cancelled"`
}

type CreateRunParams struct {
	ProjectID      string
	ScenarioID     *string
	CommitSHA      string
	IdempotencyKey string
	Seed           *int64
	Priority       int
	MaxAttempts    int
	Config         config.Config
}

type RunFilter struct {
	ProjectID string
	Status    string
	Verdict   string
	Limit     int
	Offset    int
}

type EventFilter struct {
	AfterSeq      uint64
	Component     string
	CorrelationID string
	Limit         int
}

// CompletedArtifact carries metadata to insert inside CompleteJob's fenced transaction.
type CompletedArtifact struct {
	Kind        string
	Filename    string
	ContentType string
	SizeBytes   int64
	SHA256      string
	StoragePath string
}

// ReportPayload bundles persisted report evidence written atomically by CompleteJob.
type ReportPayload struct {
	Report    *domain.RunReport
	Artifacts []CompletedArtifact
}
