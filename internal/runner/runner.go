package runner

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"sort"
	"time"

	"github.com/pratyush122/faultline-backend-reliability/internal/config"
	"github.com/pratyush122/faultline-backend-reliability/internal/domain"
	"github.com/pratyush122/faultline-backend-reliability/internal/invariants"
	httpproxy "github.com/pratyush122/faultline-backend-reliability/internal/proxy/http"
	"github.com/pratyush122/faultline-backend-reliability/internal/reports"
	"github.com/pratyush122/faultline-backend-reliability/internal/sandbox"
	"github.com/pratyush122/faultline-backend-reliability/internal/telemetry"
)

const MaxResponseBodyBytes = 1 << 20 // 1 MiB

// Options controls a single CLI/API test execution.
type Options struct {
	FaultlineVersion string
	OutDir           string
	SeedOverride     *int64
	ImageOverride    string
	RelayImage       string
	ProxyImage       string
	RepeatCount      int
	KeepArtifacts    bool
}

// EventRecorder collects events anchored to a single monotonic start timestamp.
type EventRecorder struct {
	runID string
	start time.Time
	seq   uint64
	list  []domain.Event
}

func NewEventRecorder(runID string, start time.Time) *EventRecorder {
	return &EventRecorder{runID: runID, start: start}
}

func (e *EventRecorder) Record(component, eventType, correlationID string, payload any) uint64 {
	e.seq++
	var raw json.RawMessage
	if payload != nil {
		if b, err := json.Marshal(telemetry.RedactAny(payload)); err == nil {
			raw = b
		}
	}
	e.list = append(e.list, domain.Event{
		RunID:         e.runID,
		Sequence:      e.seq,
		Component:     component,
		Type:          eventType,
		CorrelationID: correlationID,
		OffsetNS:      time.Since(e.start).Nanoseconds(),
		OccurredAt:    time.Now().UTC(),
		Payload:       raw,
	})
	return e.seq
}

func (e *EventRecorder) Merge(extra []domain.Event) {
	if len(extra) == 0 {
		return
	}
	e.list = append(e.list, extra...)
	sort.SliceStable(e.list, func(i, j int) bool {
		return e.list[i].OccurredAt.Before(e.list[j].OccurredAt)
	})
	for i := range e.list {
		e.list[i].Sequence = uint64(i + 1)
		e.list[i].OffsetNS = e.list[i].OccurredAt.Sub(e.list[0].OccurredAt).Nanoseconds()
	}
	e.seq = uint64(len(e.list))
}

func (e *EventRecorder) Events() []domain.Event {
	out := make([]domain.Event, len(e.list))
	copy(out, e.list)
	return out
}

// Execute runs a Phase 2 config end-to-end inside an isolated Docker sandbox and returns the report.
func Execute(ctx context.Context, cfg *config.Config, opts Options) (*domain.RunReport, error) {
	runID, err := sandbox.NewRunID()
	if err != nil {
		return nil, fmt.Errorf("generate run id: %w", err)
	}
	started := time.Now().UTC()
	rec := NewEventRecorder(runID, time.Now())

	var seed int64
	if opts.SeedOverride != nil {
		seed = *opts.SeedOverride
	} else if cfg.Scenario.Seed != nil {
		seed = *cfg.Scenario.Seed
	}
	appImage := cfg.Project.Application.Image
	if opts.ImageOverride != "" {
		appImage = opts.ImageOverride
		copied := *cfg
		copied.Project.Application.Image = appImage
		cfg = &copied
	}
	repeat := opts.RepeatCount
	if repeat <= 0 {
		repeat = 1
	}

	report := &domain.RunReport{
		SchemaVersion:    "1",
		FaultlineVersion: opts.FaultlineVersion,
		RunID:            runID,
		Project:          cfg.Project.Name,
		Scenario:         cfg.Scenario.Name,
		ScenarioType:     cfg.Scenario.Type,
		AppImage:         appImage,
		Seed:             seed,
		StartedAt:        started,
		Verdict:          domain.VerdictError,
		ExitCode:         domain.ExitInfraError,
	}

	sandboxTimeout, err := time.ParseDuration(cfg.Sandbox.Timeout)
	if err != nil {
		return finalizeReport(report, rec, opts, fmt.Errorf("parse sandbox.timeout: %w", err))
	}
	runCtx, cancel := context.WithTimeout(ctx, sandboxTimeout)
	defer cancel()

	cli, err := sandbox.NewDockerClient()
	if err != nil {
		return finalizeReport(report, rec, opts, err)
	}
	defer cli.Close()

	var paymentRules []httpproxy.FaultRule
	if f := cfg.Scenario.Fault; f != nil && f.Component == "payment_proxy" {
		rule := httpproxy.FaultRule{
			ID:         cfg.Scenario.Name,
			Component:  f.Component,
			Event:      f.Event,
			Action:     f.Action,
			Occurrence: f.Occurrence,
			Delay:      f.Delay,
			HTTPStatus: f.HTTPStatus,
		}
		if f.Match != nil {
			rule.Match = httpproxy.FaultMatch{
				Method: f.Match.Method,
				Path:   f.Match.Path,
				Status: f.Match.Status,
			}
		}
		paymentRules = append(paymentRules, rule)
	}

	cleanedUp := false
	mgr := sandbox.NewManager(cli, runID)
	defer func() {
		if cleanedUp {
			return
		}
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cleanupCancel()
		_ = sandbox.CleanupRun(cleanupCtx, cli, runID)
	}()

	collectAndCleanup := func() {
		if cleanedUp {
			return
		}
		cleanedUp = true
		cleanupCtx, cleanupCancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cleanupCancel()
		if mgr.PaymentProxyControlURL != "" {
			if proxyEvents, pErr := mgr.FetchPaymentProxyEvents(cleanupCtx); pErr == nil {
				rec.Merge(proxyEvents)
			}
		}
		report.Containers = mgr.InspectContainers(cleanupCtx)
		_ = sandbox.CleanupRun(cleanupCtx, cli, runID)
	}

	rec.Record("runner", "sandbox_starting", "", map[string]any{"image": appImage, "network": "internal", "payment_proxy": len(paymentRules) > 0})
	if err := mgr.Start(runCtx, cfg, sandbox.StartOptions{
		RelayImage:   opts.RelayImage,
		ProxyImage:   opts.ProxyImage,
		Seed:         seed,
		PaymentRules: paymentRules,
	}); err != nil {
		rec.Record("runner", "sandbox_failed", "", map[string]any{"error": telemetry.SafeError(err)})
		collectAndCleanup()
		return finalizeReport(report, rec, opts, err)
	}
	rec.Record("runner", "sandbox_ready", "", map[string]any{"app_url": mgr.AppBaseURL})

	initialInv, err := invariants.SnapshotInventory(runCtx, mgr.CheckoutROURL)
	if err != nil {
		rec.Record("checker", "inventory_snapshot_failed", "", map[string]any{"error": telemetry.SafeError(err)})
		collectAndCleanup()
		return finalizeReport(report, rec, opts, err)
	}
	rec.Record("checker", "inventory_snapshotted", "", map[string]any{"products": initialInv})

	totalRequests := repeat
	if cfg.Scenario.Recovery != nil && cfg.Scenario.Recovery.RetrySameRequest && cfg.Scenario.Recovery.MaxRetries > 0 && repeat == 1 {
		totalRequests = 1 + cfg.Scenario.Recovery.MaxRetries
	}

	httpClient := &http.Client{Timeout: 15 * time.Second}
	var succeededCount int
	for i := 1; i <= totalRequests; i++ {
		headers := RenderHeaders(cfg.Scenario.Request.Headers, runID, i)
		corrID := headers["Idempotency-Key"]
		if corrID == "" {
			corrID = fmt.Sprintf("%s-req-%d", runID, i)
		}

		var bodyReader io.Reader
		if cfg.Scenario.Request.Body != nil {
			b, err := json.Marshal(cfg.Scenario.Request.Body)
			if err != nil {
				collectAndCleanup()
				return finalizeReport(report, rec, opts, fmt.Errorf("marshal request body: %w", err))
			}
			bodyReader = bytes.NewReader(b)
		}

		reqURL := mgr.AppBaseURL + cfg.Scenario.Request.Path
		req, err := http.NewRequestWithContext(runCtx, cfg.Scenario.Request.Method, reqURL, bodyReader)
		if err != nil {
			collectAndCleanup()
			return finalizeReport(report, rec, opts, fmt.Errorf("build request: %w", err))
		}
		if cfg.Scenario.Request.Body != nil {
			req.Header.Set("Content-Type", "application/json")
		}
		for k, v := range headers {
			req.Header.Set(k, v)
		}

		rec.Record("driver", "request_sent", corrID, map[string]any{"index": i, "method": req.Method, "path": cfg.Scenario.Request.Path})
		reqStart := time.Now()
		resp, reqErr := httpClient.Do(req)
		durMS := time.Since(reqStart).Milliseconds()

		rr := domain.RequestRecord{
			Index:          i,
			CorrelationID:  corrID,
			Method:         req.Method,
			Path:           cfg.Scenario.Request.Path,
			IdempotencyKey: headers["Idempotency-Key"],
			Headers:        telemetry.RedactHeaders(headers),
			DurationMS:     durMS,
		}
		if reqErr != nil {
			rr.Error = telemetry.SafeError(reqErr)
			rec.Record("driver", "request_error", corrID, map[string]any{"index": i, "error": rr.Error})
		} else {
			_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, MaxResponseBodyBytes))
			_ = resp.Body.Close()
			rr.StatusCode = resp.StatusCode
			if resp.StatusCode >= 200 && resp.StatusCode < 300 {
				succeededCount++
			}
			rec.Record("driver", "response_received", corrID, map[string]any{"index": i, "status": resp.StatusCode, "duration_ms": durMS})
		}
		report.Requests = append(report.Requests, rr)
	}

	settleTimeout, err := time.ParseDuration(cfg.Scenario.Verification.SettleTimeout)
	if err != nil {
		collectAndCleanup()
		return finalizeReport(report, rec, opts, fmt.Errorf("parse settle_timeout: %w", err))
	}
	ev := domain.Evidence{
		RunID:              runID,
		CheckoutDBURL:      mgr.CheckoutROURL,
		PaymentDBURL:       mgr.PaymentROURL,
		PaymentAPIURL:      mgr.PaymentBaseURL,
		ExpectedCheckouts:  totalRequests,
		InitialInventory:   initialInv,
		Requests:           report.Requests,
		SucceededHTTPCount: succeededCount,
	}
	rec.Record("checker", "verification_started", "", map[string]any{"invariants": cfg.Scenario.Verification.Invariants})
	results := invariants.EvaluateWithSettle(runCtx, invariants.DefaultRegistry(), cfg.Scenario.Verification.Invariants, ev, settleTimeout)
	report.Invariants = results
	report.Verdict, report.ExitCode = domain.OverallVerdict(results)
	rec.Record("checker", "verification_finished", "", map[string]any{"verdict": report.Verdict})

	if runCtx.Err() != nil && report.Verdict == domain.VerdictError {
		report.ExitCode = domain.ExitCancelled
	}
	collectAndCleanup()
	return finalizeReport(report, rec, opts, nil)
}

func finalizeReport(report *domain.RunReport, rec *EventRecorder, opts Options, infraErr error) (*domain.RunReport, error) {
	if infraErr != nil {
		report.Verdict = domain.VerdictError
		report.ExitCode = domain.ExitInfraError
		report.InfraError = telemetry.SafeError(infraErr)
	}
	report.FinishedAt = time.Now().UTC()
	report.DurationMS = report.FinishedAt.Sub(report.StartedAt).Milliseconds()
	report.Events = rec.Events()

	outDir := opts.OutDir
	if outDir == "" {
		outDir = filepath.Join("artifacts", report.RunID)
	}
	if opts.KeepArtifacts {
		if _, err := reports.WriteArtifacts(outDir, report); err != nil {
			return report, fmt.Errorf("write artifacts: %w", err)
		}
	}
	return report, infraErr
}
