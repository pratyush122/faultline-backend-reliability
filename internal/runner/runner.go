package runner

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pratyush122/faultline-backend-reliability/internal/config"
	"github.com/pratyush122/faultline-backend-reliability/internal/domain"
	"github.com/pratyush122/faultline-backend-reliability/internal/driver"
	"github.com/pratyush122/faultline-backend-reliability/internal/faults"
	"github.com/pratyush122/faultline-backend-reliability/internal/invariants"
	httpproxy "github.com/pratyush122/faultline-backend-reliability/internal/proxy/http"
	pgproxy "github.com/pratyush122/faultline-backend-reliability/internal/proxy/postgres"
	"github.com/pratyush122/faultline-backend-reliability/internal/replay"
	"github.com/pratyush122/faultline-backend-reliability/internal/reports"
	"github.com/pratyush122/faultline-backend-reliability/internal/sandbox"
	"github.com/pratyush122/faultline-backend-reliability/internal/telemetry"
)

const MaxResponseBodyBytes = 1 << 20 // 1 MiB

var safeRunIDRe = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9-]{0,62}$`)

// Options controls a single CLI/API test execution.
type Options struct {
	FaultlineVersion string
	RunIDOverride    string
	OutDir           string
	SeedOverride     *int64
	ImageOverride    string
	RelayImage       string
	ProxyImage       string
	PGProxyImage     string
	RepeatCount      int
	KeepArtifacts    bool
	EnableDemoMode   bool
	RuntimeOverride  string
	RequestsOverride []replay.ReplayRequest
}

// EventRecorder collects events safely across concurrent goroutines anchored to one monotonic clock.
type EventRecorder struct {
	mu    sync.Mutex
	runID string
	start time.Time
	seq   uint64
	list  []domain.Event
}

func NewEventRecorder(runID string, start time.Time) *EventRecorder {
	return &EventRecorder{runID: runID, start: start}
}

func (e *EventRecorder) Record(component, eventType, correlationID string, payload any) uint64 {
	var raw json.RawMessage
	if payload != nil {
		if b, err := json.Marshal(telemetry.RedactAny(payload)); err == nil {
			raw = b
		}
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	e.seq++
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

// Merge interleaves external proxy events, remaps local ParentEventID references,
// guards zero timestamps, keeps local monotonic ordering via OffsetNS, and clamps OffsetNS
// to remain monotonically non-decreasing.
func (e *EventRecorder) Merge(extra []domain.Event) {
	if len(extra) == 0 {
		return
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	type tagged struct {
		ev       domain.Event
		local    bool
		sortTime time.Time
	}

	var baseTime time.Time
	updateBase := func(ts time.Time) {
		if ts.IsZero() {
			return
		}
		if baseTime.IsZero() || ts.Before(baseTime) {
			baseTime = ts
		}
	}
	hasLocalOffset := false
	var localAnchor time.Time
	for _, ev := range e.list {
		updateBase(ev.OccurredAt)
		if ev.OffsetNS != 0 {
			hasLocalOffset = true
		}
		if localAnchor.IsZero() && !ev.OccurredAt.IsZero() {
			localAnchor = ev.OccurredAt.Add(-time.Duration(ev.OffsetNS))
		}
	}
	for _, ev := range extra {
		updateBase(ev.OccurredAt)
	}
	if baseTime.IsZero() {
		if !e.start.IsZero() {
			baseTime = e.start.UTC()
		} else {
			baseTime = time.Now().UTC()
		}
	}
	if localAnchor.IsZero() {
		localAnchor = baseTime
	}

	combined := make([]tagged, 0, len(e.list)+len(extra))
	for _, ev := range e.list {
		st := ev.OccurredAt
		if hasLocalOffset {
			st = localAnchor.Add(time.Duration(ev.OffsetNS))
		} else if st.IsZero() {
			st = baseTime
		}
		combined = append(combined, tagged{ev: ev, local: true, sortTime: st})
	}
	for _, ev := range extra {
		st := ev.OccurredAt
		if st.IsZero() {
			st = baseTime
		}
		combined = append(combined, tagged{ev: ev, local: false, sortTime: st})
	}
	sort.SliceStable(combined, func(i, j int) bool {
		return combined[i].sortTime.Before(combined[j].sortTime)
	})

	localSeqMap := make(map[uint64]uint64, len(e.list))
	for idx, item := range combined {
		if item.local {
			localSeqMap[item.ev.Sequence] = uint64(idx + 1)
		}
	}

	merged := make([]domain.Event, len(combined))
	origin := combined[0].sortTime
	var prevOffset int64
	for i, item := range combined {
		ev := item.ev
		if ev.OccurredAt.IsZero() {
			ev.OccurredAt = item.sortTime
		}
		if item.local && ev.ParentEventID != 0 {
			ev.ParentEventID = localSeqMap[ev.ParentEventID]
		} else if !item.local {
			ev.ParentEventID = 0
		}
		ev.Sequence = uint64(i + 1)
		off := item.sortTime.Sub(origin).Nanoseconds()
		if off < prevOffset {
			off = prevOffset
		}
		ev.OffsetNS = off
		prevOffset = off
		merged[i] = ev
	}
	e.list = merged
	e.seq = uint64(len(merged))
}

func (e *EventRecorder) Events() []domain.Event {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := make([]domain.Event, len(e.list))
	copy(out, e.list)
	return out
}

// ValidateExecutionSupport fails fast before provisioning Docker if a valid v1 config
// requests a scenario type, fault component, or proxy rule not yet supported by this runner build.
func ValidateExecutionSupport(cfg *config.Config) error {
	switch cfg.Scenario.Type {
	case "smoke", "crash":
	case "duplicate":
		if cfg.Scenario.Concurrency == nil {
			return errors.New("scenario.concurrency is required for duplicate scenarios")
		}
		if cfg.Scenario.Concurrency.Requests < 1 {
			return errors.New("scenario.concurrency.requests must be at least 1")
		}
		if cfg.Scenario.Concurrency.Workers < 1 {
			return errors.New("scenario.concurrency.workers must be at least 1")
		}
		if cfg.Scenario.Concurrency.Workers > cfg.Scenario.Concurrency.Requests {
			return errors.New("scenario.concurrency.workers cannot exceed scenario.concurrency.requests")
		}
		if cfg.Scenario.Fault != nil && faults.IsLifecycleAction(cfg.Scenario.Fault.Action) {
			return fmt.Errorf("scenario.type %q does not yet support lifecycle fault action %q", cfg.Scenario.Type, cfg.Scenario.Fault.Action)
		}
		if cfg.Scenario.Recovery != nil && cfg.Scenario.Recovery.RetrySameRequest {
			return fmt.Errorf("scenario.type %q does not support recovery.retry_same_request", cfg.Scenario.Type)
		}
	case "deploy":
		if err := config.ValidateDeployConfig(cfg); err != nil {
			return err
		}
		if cfg.Scenario.Recovery != nil && cfg.Scenario.Recovery.RetrySameRequest {
			return errors.New("scenario.type \"deploy\" does not support recovery.retry_same_request")
		}
	default:
		return fmt.Errorf("scenario.type %q is not yet supported by this runner build", cfg.Scenario.Type)
	}
	if f := cfg.Scenario.Fault; f != nil {
		switch f.Component {
		case "app_container":
			if cfg.Scenario.Type != "deploy" {
				return errors.New("fault.component \"app_container\" is only supported for scenario.type \"deploy\"")
			}
		case "payment_proxy":
			rule := buildPaymentRule(cfg)
			if err := rule.Validate(); err != nil {
				return fmt.Errorf("fault rule unsupported or invalid for payment_proxy: %w", err)
			}
		case "postgres_proxy":
			rule := buildPostgresRule(cfg)
			if err := rule.Validate(); err != nil {
				return fmt.Errorf("fault rule unsupported or invalid for postgres_proxy: %w", err)
			}
		default:
			return fmt.Errorf("fault.component %q is not yet supported by this runner build", f.Component)
		}
	}
	return nil
}

func buildPostgresRule(cfg *config.Config) pgproxy.FaultRule {
	f := cfg.Scenario.Fault
	action := f.Action
	holdTimeout := ""
	if faults.IsLifecycleAction(action) {
		action = "hold_for_trigger"
		holdTimeout = "10s"
	}
	return pgproxy.FaultRule{
		ID:          cfg.Scenario.Name,
		Component:   f.Component,
		Event:       f.Event,
		Action:      action,
		Occurrence:  f.Occurrence,
		Delay:       f.Delay,
		HoldTimeout: holdTimeout,
	}
}

func buildPaymentRule(cfg *config.Config) httpproxy.FaultRule {
	f := cfg.Scenario.Fault
	action := f.Action
	holdTimeout := ""
	if faults.IsLifecycleAction(action) {
		// Hold response in proxy while host runner executes Docker lifecycle action (no docker.sock in proxy).
		action = "hold_for_trigger"
		holdTimeout = "10s"
	}
	rule := httpproxy.FaultRule{
		ID:          cfg.Scenario.Name,
		Component:   f.Component,
		Event:       f.Event,
		Action:      action,
		Occurrence:  f.Occurrence,
		Delay:       f.Delay,
		HoldTimeout: holdTimeout,
		HTTPStatus:  f.HTTPStatus,
	}
	if f.Match != nil {
		rule.Match = httpproxy.FaultMatch{
			Method: f.Match.Method,
			Path:   f.Match.Path,
			Status: f.Match.Status,
		}
	}
	return rule
}

func buildReplayHeaders(req replay.ReplayRequest) map[string]string {
	out := make(map[string]string, len(req.Headers)+1)
	for k, v := range req.Headers {
		if strings.Contains(v, telemetry.RedactedValue) {
			continue
		}
		out[k] = v
	}
	if req.IdempotencyKey != "" && !strings.Contains(req.IdempotencyKey, telemetry.RedactedValue) && driver.HeaderValue(out, "Idempotency-Key") == "" {
		out["Idempotency-Key"] = req.IdempotencyKey
	}
	return out
}

func buildDuplicateItemsFromReplay(cfg *config.Config, appBaseURL, runID string, reqs []replay.ReplayRequest) ([]driver.RequestItem, int, int, error) {
	var bodyBytes []byte
	if cfg.Scenario.Request.Body != nil {
		b, err := json.Marshal(cfg.Scenario.Request.Body)
		if err != nil {
			return nil, 0, 0, fmt.Errorf("marshal request body: %w", err)
		}
		bodyBytes = b
	}
	items := make([]driver.RequestItem, len(reqs))
	distinctKeys := make(map[string]struct{}, len(reqs))
	for i, r := range reqs {
		idx := i + 1
		method := r.Method
		if method == "" {
			method = cfg.Scenario.Request.Method
		}
		if err := config.ValidateHTTPMethod(fmt.Sprintf("requests_override[%d].method", i), method); err != nil {
			return nil, 0, 0, err
		}
		reqPath := r.Path
		if reqPath == "" {
			reqPath = cfg.Scenario.Request.Path
		}
		if err := config.ValidateSafePath(fmt.Sprintf("requests_override[%d].path", i), reqPath); err != nil {
			return nil, 0, 0, err
		}
		if err := config.ValidateRequestHeaders(fmt.Sprintf("requests_override[%d].headers", i), r.Headers); err != nil {
			return nil, 0, 0, err
		}
		headers := buildReplayHeaders(r)
		corrID := r.CorrelationID
		if corrID == "" {
			corrID = driver.HeaderValue(headers, "Idempotency-Key")
		}
		if corrID == "" {
			corrID = fmt.Sprintf("%s-req-%d", runID, idx)
		}
		key := driver.HeaderValue(headers, "Idempotency-Key")
		if key == "" {
			key = corrID
		}
		distinctKeys[key] = struct{}{}
		items[i] = driver.RequestItem{
			Index:         idx,
			CorrelationID: corrID,
			Method:        method,
			URL:           appBaseURL + reqPath,
			Path:          reqPath,
			Headers:       headers,
			Body:          bodyBytes,
		}
	}
	workers := 1
	if cfg.Scenario.Concurrency != nil && cfg.Scenario.Concurrency.Workers > 0 {
		workers = cfg.Scenario.Concurrency.Workers
	}
	if workers > len(items) {
		workers = len(items)
	}
	return items, len(distinctKeys), workers, nil
}

func buildDeployOptions(cfg *config.Config, appBaseURL, runID string, onEvent driver.EventCallback) (driver.DeployOptions, error) {
	if err := config.ValidateSafePath("scenario.request.path", cfg.Scenario.Request.Path); err != nil {
		return driver.DeployOptions{}, err
	}
	var bodyBytes []byte
	if cfg.Scenario.Request.Body != nil {
		b, err := json.Marshal(cfg.Scenario.Request.Body)
		if err != nil {
			return driver.DeployOptions{}, fmt.Errorf("marshal request body: %w", err)
		}
		bodyBytes = b
	}
	opts := driver.DeployOptions{
		Action:               cfg.Scenario.Fault.Action,
		Duration:             6 * time.Second,
		RequestInterval:      300 * time.Millisecond,
		Workers:              2,
		TriggerAfter:         1200 * time.Millisecond,
		DrainTimeout:         10 * time.Second,
		KeepAlive:            true,
		RestartAfterShutdown: cfg.Scenario.Recovery == nil || cfg.Scenario.Recovery.RestartApplication,
		OnEvent:              onEvent,
	}
	if d := cfg.Scenario.Deploy; d != nil {
		if d.Duration != "" {
			dur, err := time.ParseDuration(d.Duration)
			if err != nil {
				return driver.DeployOptions{}, fmt.Errorf("parse scenario.deploy.duration: %w", err)
			}
			opts.Duration = dur
		}
		if d.RequestInterval != "" {
			iv, err := time.ParseDuration(d.RequestInterval)
			if err != nil {
				return driver.DeployOptions{}, fmt.Errorf("parse scenario.deploy.request_interval: %w", err)
			}
			opts.RequestInterval = iv
		}
		if d.Workers > 0 {
			opts.Workers = d.Workers
		}
		if d.TriggerAfter != "" {
			ta, err := time.ParseDuration(d.TriggerAfter)
			if err != nil {
				return driver.DeployOptions{}, fmt.Errorf("parse scenario.deploy.trigger_after: %w", err)
			}
			opts.TriggerAfter = ta
		}
		if d.DrainTimeout != "" {
			dt, err := time.ParseDuration(d.DrainTimeout)
			if err != nil {
				return driver.DeployOptions{}, fmt.Errorf("parse scenario.deploy.drain_timeout: %w", err)
			}
			opts.DrainTimeout = dt
		}
		if d.KeepAlive != nil {
			opts.KeepAlive = *d.KeepAlive
		}
	}
	reqURL := appBaseURL + cfg.Scenario.Request.Path
	opts.BuildRequest = func(idx int) driver.RequestItem {
		headers := RenderHeaders(cfg.Scenario.Request.Headers, runID, idx)
		corrID := driver.HeaderValue(headers, "Idempotency-Key")
		if corrID == "" {
			corrID = fmt.Sprintf("%s-req-%d", runID, idx)
		}
		return driver.RequestItem{
			Index:         idx,
			CorrelationID: corrID,
			Method:        cfg.Scenario.Request.Method,
			URL:           reqURL,
			Path:          cfg.Scenario.Request.Path,
			Headers:       headers,
			Body:          bodyBytes,
		}
	}
	return opts, nil
}

func buildDuplicateItems(cfg *config.Config, appBaseURL, runID string) ([]driver.RequestItem, int, error) {
	var bodyBytes []byte
	if cfg.Scenario.Request.Body != nil {
		b, err := json.Marshal(cfg.Scenario.Request.Body)
		if err != nil {
			return nil, 0, fmt.Errorf("marshal request body: %w", err)
		}
		bodyBytes = b
	}
	items := make([]driver.RequestItem, cfg.Scenario.Concurrency.Requests)
	distinctKeys := make(map[string]struct{})
	for i := 0; i < cfg.Scenario.Concurrency.Requests; i++ {
		idx := i + 1
		headers := RenderHeaders(cfg.Scenario.Request.Headers, runID, idx)
		corrID := driver.HeaderValue(headers, "Idempotency-Key")
		if corrID == "" {
			corrID = fmt.Sprintf("%s-req-%d", runID, idx)
		}
		distinctKeys[corrID] = struct{}{}
		items[i] = driver.RequestItem{
			Index:         idx,
			CorrelationID: corrID,
			Method:        cfg.Scenario.Request.Method,
			URL:           appBaseURL + cfg.Scenario.Request.Path,
			Path:          cfg.Scenario.Request.Path,
			Headers:       headers,
			Body:          bodyBytes,
		}
	}
	return items, len(distinctKeys), nil
}

// Execute runs a configured scenario end-to-end inside an isolated Docker sandbox and returns the report.
func Execute(ctx context.Context, cfg *config.Config, opts Options) (*domain.RunReport, error) {
	if err := ValidateExecutionSupport(cfg); err != nil {
		return nil, err
	}
	if cfg.Scenario.Type == "duplicate" && opts.RepeatCount > 1 {
		return nil, errors.New("--repeat > 1 is not supported for duplicate scenarios; configure scenario.concurrency.requests")
	}
	if cfg.Scenario.Type == "deploy" && opts.RepeatCount > 1 {
		return nil, errors.New("--repeat > 1 is not supported for deploy scenarios; configure scenario.deploy.duration")
	}
	if cfg.Scenario.Type == "deploy" && opts.RequestsOverride != nil {
		return nil, errors.New("static request replay override is not yet supported for deploy scenarios")
	}
	if opts.RepeatCount > 1 && cfg.Scenario.Recovery != nil && cfg.Scenario.Recovery.RetrySameRequest {
		return nil, errors.New("--repeat > 1 cannot be combined with recovery.retry_same_request")
	}
	if opts.RequestsOverride != nil && len(opts.RequestsOverride) == 0 {
		return nil, errors.New("requests override slice must not be empty")
	}

	runID := strings.TrimSpace(opts.RunIDOverride)
	if runID != "" {
		if !safeRunIDRe.MatchString(runID) {
			return nil, fmt.Errorf("invalid RunIDOverride %q: must match ^[a-zA-Z0-9][a-zA-Z0-9-]{0,62}$", runID)
		}
	} else {
		var err error
		runID, err = sandbox.NewRunID()
		if err != nil {
			return nil, fmt.Errorf("generate run id: %w", err)
		}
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
		return finalizeReport(ctx, cfg, report, rec, opts, "", fmt.Errorf("parse sandbox.timeout: %w", err))
	}
	runCtx, cancel := context.WithTimeout(ctx, sandboxTimeout)
	defer cancel()
	runCtx, rootSpan := telemetry.StartSpan(runCtx, "faultline.run")
	defer rootSpan.End()

	cli, err := sandbox.NewDockerClient()
	if err != nil {
		return finalizeReport(runCtx, cfg, report, rec, opts, "", err)
	}
	defer cli.Close()

	var paymentRules []httpproxy.FaultRule
	var postgresRules []pgproxy.FaultRule
	if cfg.Scenario.Fault != nil {
		switch cfg.Scenario.Fault.Component {
		case "payment_proxy":
			paymentRules = append(paymentRules, buildPaymentRule(cfg))
		case "postgres_proxy":
			postgresRules = append(postgresRules, buildPostgresRule(cfg))
		}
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
			if proxyEvents, pErr := mgr.FetchPaymentProxyEvents(cleanupCtx); pErr != nil {
				rec.Record("runner", "proxy_events_fetch_failed", "", map[string]any{"component": "payment_proxy", "error": telemetry.SafeError(pErr)})
			} else {
				rec.Merge(proxyEvents)
			}
		}
		if mgr.PostgresProxyControlURL != "" {
			if pgEvents, pErr := mgr.FetchPostgresProxyEvents(cleanupCtx); pErr != nil {
				rec.Record("runner", "proxy_events_fetch_failed", "", map[string]any{"component": "postgres_proxy", "error": telemetry.SafeError(pErr)})
			} else {
				rec.Merge(pgEvents)
			}
		}
		report.Containers = mgr.InspectContainers(cleanupCtx)
		if cErr := sandbox.CleanupRun(cleanupCtx, cli, runID); cErr != nil {
			rec.Record("runner", "cleanup_failed", "", map[string]any{"error": telemetry.SafeError(cErr)})
		}
	}

	rec.Record("runner", "sandbox_starting", "", map[string]any{"image": appImage, "network": "internal", "payment_proxy": len(paymentRules) > 0, "postgres_proxy": len(postgresRules) > 0})
	if err := mgr.Start(runCtx, cfg, sandbox.StartOptions{
		RelayImage:      opts.RelayImage,
		ProxyImage:      opts.ProxyImage,
		PGProxyImage:    opts.PGProxyImage,
		Seed:            seed,
		PaymentRules:    paymentRules,
		PostgresRules:   postgresRules,
		EnableDemoMode:  opts.EnableDemoMode,
		RuntimeOverride: opts.RuntimeOverride,
	}); err != nil {
		rec.Record("runner", "sandbox_failed", "", map[string]any{"error": telemetry.SafeError(err)})
		collectAndCleanup()
		return finalizeReport(runCtx, cfg, report, rec, opts, "", err)
	}
	rec.Record("runner", "sandbox_ready", "", map[string]any{"app_url": mgr.AppBaseURL})
	imageDigest := mgr.AppImageDigest(runCtx, appImage)

	initialInv, err := invariants.SnapshotInventory(runCtx, mgr.CheckoutROURL)
	if err != nil {
		rec.Record("checker", "inventory_snapshot_failed", "", map[string]any{"error": telemetry.SafeError(err)})
		collectAndCleanup()
		return finalizeReport(runCtx, cfg, report, rec, opts, imageDigest, err)
	}
	rec.Record("checker", "inventory_snapshotted", "", map[string]any{"products": initialInv})

	// Arm PostgreSQL proxy strictly after startup migrations and readiness checks complete.
	if mgr.PostgresProxyControlURL != "" {
		if err := mgr.ArmPostgresProxy(runCtx); err != nil {
			rec.Record("runner", "postgres_proxy_arm_failed", "", map[string]any{"error": telemetry.SafeError(err)})
			collectAndCleanup()
			return finalizeReport(runCtx, cfg, report, rec, opts, imageDigest, err)
		}
		rec.Record("runner", "postgres_proxy_armed", "", nil)
	}

	retryMode := cfg.Scenario.Recovery != nil && cfg.Scenario.Recovery.RetrySameRequest && cfg.Scenario.Recovery.MaxRetries > 0 && repeat == 1
	totalRequests := repeat
	if len(opts.RequestsOverride) > 0 {
		totalRequests = len(opts.RequestsOverride)
	} else if retryMode {
		totalRequests = 1 + cfg.Scenario.Recovery.MaxRetries
	}

	lifecycleFault := cfg.Scenario.Fault != nil &&
		(cfg.Scenario.Fault.Component == "payment_proxy" || cfg.Scenario.Fault.Component == "postgres_proxy") &&
		faults.IsLifecycleAction(cfg.Scenario.Fault.Action)
	restartAfterCrash := cfg.Scenario.Recovery != nil && cfg.Scenario.Recovery.RestartApplication
	var crashDone chan error
	var crashApplied bool
	var crashStarted atomic.Bool
	var crashCancel context.CancelFunc
	if lifecycleFault {
		watchURL := mgr.PaymentProxyControlURL
		watchToken := mgr.PaymentProxyToken()
		if cfg.Scenario.Fault.Component == "postgres_proxy" {
			watchURL = mgr.PostgresProxyControlURL
			watchToken = mgr.PostgresProxyToken()
		}
		var watchCtx context.Context
		watchCtx, crashCancel = context.WithCancel(runCtx)
		crashDone = make(chan error, 1)
		ctrl := faults.NewController(mgr)
		faultAction := cfg.Scenario.Fault.Action
		go func() {
			applied, wErr := ctrl.WatchAndApply(watchCtx, watchURL, watchToken, faultAction, restartAfterCrash, func(comp, evType, corrID string, payload any) {
				if evType == "crash_action_started" {
					crashStarted.Store(true)
				}
				rec.Record(comp, evType, corrID, payload)
			})
			crashApplied = applied
			crashDone <- wErr
		}()
	}

	startupDur, _ := time.ParseDuration(cfg.Project.Application.StartupTimeout)
	if startupDur <= 0 {
		startupDur = 30 * time.Second
	}
	crashWaitTimeout := 15*time.Second + startupDur + 15*time.Second
	stopCrashWatcher := func() error {
		if crashCancel != nil {
			crashCancel()
		}
		if crashDone != nil {
			timer := time.NewTimer(15 * time.Second)
			defer timer.Stop()
			select {
			case err := <-crashDone:
				crashDone = nil
				return err
			case <-timer.C:
				crashDone = nil
				return errors.New("crash watcher did not exit within 15s after cancel")
			}
		}
		return nil
	}

	var succeededCount int
	expectedCheckouts := repeat
	if cfg.Scenario.Type == "duplicate" {
		var (
			items         []driver.RequestItem
			distinctCount int
			workers       = cfg.Scenario.Concurrency.Workers
			err           error
		)
		if len(opts.RequestsOverride) > 0 {
			items, distinctCount, workers, err = buildDuplicateItemsFromReplay(cfg, mgr.AppBaseURL, runID, opts.RequestsOverride)
		} else {
			items, distinctCount, err = buildDuplicateItems(cfg, mgr.AppBaseURL, runID)
		}
		if err != nil {
			_ = stopCrashWatcher()
			collectAndCleanup()
			return finalizeReport(runCtx, cfg, report, rec, opts, imageDigest, err)
		}
		expectedCheckouts = distinctCount
		dRes := driver.RunConcurrent(runCtx, driver.Options{
			Workers:    workers,
			UseBarrier: cfg.Scenario.Concurrency.UseBarrier,
			Timeout:    15 * time.Second,
			OnEvent: func(comp, evType, corrID string, payload any) {
				rec.Record(comp, evType, corrID, payload)
			},
		}, items)
		report.Requests = dRes.Records
		succeededCount = dRes.SucceededHTTPCount
	} else if cfg.Scenario.Type == "deploy" {
		dOpts, err := buildDeployOptions(cfg, mgr.AppBaseURL, runID, func(comp, evType, corrID string, payload any) {
			rec.Record(comp, evType, corrID, payload)
		})
		if err != nil {
			_ = stopCrashWatcher()
			collectAndCleanup()
			return finalizeReport(runCtx, cfg, report, rec, opts, imageDigest, err)
		}
		dRes, dErr := driver.RunDeploy(runCtx, dOpts, mgr)
		report.Requests = dRes.Records
		summary := dRes.Summary
		report.Deploy = &summary
		succeededCount = dRes.SucceededHTTPCount
		expectedCheckouts = dRes.SucceededHTTPCount
		if dErr != nil {
			_ = stopCrashWatcher()
			collectAndCleanup()
			return finalizeReport(runCtx, cfg, report, rec, opts, imageDigest, dErr)
		}
	} else {
		httpClient := &http.Client{
			Timeout:       15 * time.Second,
			CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		}
		defer httpClient.CloseIdleConnections()
		var stickyHeaders map[string]string
		for i := 1; i <= totalRequests; i++ {
			method := cfg.Scenario.Request.Method
			reqPath := cfg.Scenario.Request.Path
			var headers map[string]string
			var idemKey, corrID string
			if len(opts.RequestsOverride) > 0 {
				ov := opts.RequestsOverride[i-1]
				if ov.Method != "" {
					if err := config.ValidateHTTPMethod(fmt.Sprintf("requests_override[%d].method", i-1), ov.Method); err != nil {
						_ = stopCrashWatcher()
						collectAndCleanup()
						return finalizeReport(runCtx, cfg, report, rec, opts, imageDigest, err)
					}
					method = ov.Method
				}
				if ov.Path != "" {
					if err := config.ValidateSafePath(fmt.Sprintf("requests_override[%d].path", i-1), ov.Path); err != nil {
						_ = stopCrashWatcher()
						collectAndCleanup()
						return finalizeReport(runCtx, cfg, report, rec, opts, imageDigest, err)
					}
					reqPath = ov.Path
				}
				if err := config.ValidateRequestHeaders(fmt.Sprintf("requests_override[%d].headers", i-1), ov.Headers); err != nil {
					_ = stopCrashWatcher()
					collectAndCleanup()
					return finalizeReport(runCtx, cfg, report, rec, opts, imageDigest, err)
				}
				headers = buildReplayHeaders(ov)
				idemKey = driver.HeaderValue(headers, "Idempotency-Key")
				corrID = ov.CorrelationID
				if corrID == "" {
					corrID = idemKey
				}
				if corrID == "" {
					corrID = fmt.Sprintf("%s-req-%d", runID, i)
				}
			} else {
				if retryMode && i > 1 && stickyHeaders != nil {
					headers = stickyHeaders
				} else {
					headers = RenderHeaders(cfg.Scenario.Request.Headers, runID, i)
					if retryMode && i == 1 {
						stickyHeaders = headers
					}
				}
				idemKey = driver.HeaderValue(headers, "Idempotency-Key")
				corrID = idemKey
				if corrID == "" {
					corrID = fmt.Sprintf("%s-req-%d", runID, i)
				}
			}

			var bodyReader io.Reader
			if cfg.Scenario.Request.Body != nil {
				b, err := json.Marshal(cfg.Scenario.Request.Body)
				if err != nil {
					_ = stopCrashWatcher()
					collectAndCleanup()
					return finalizeReport(runCtx, cfg, report, rec, opts, imageDigest, fmt.Errorf("marshal request body: %w", err))
				}
				bodyReader = bytes.NewReader(b)
			}

			reqURL := mgr.AppBaseURL + reqPath
			req, err := http.NewRequestWithContext(runCtx, method, reqURL, bodyReader)
			if err != nil {
				_ = stopCrashWatcher()
				collectAndCleanup()
				return finalizeReport(runCtx, cfg, report, rec, opts, imageDigest, fmt.Errorf("build request: %w", err))
			}
			if cfg.Scenario.Request.Body != nil {
				req.Header.Set("Content-Type", "application/json")
			}
			for k, v := range headers {
				req.Header.Set(k, v)
			}
			telemetry.InjectTraceHeaders(runCtx, req)

			safePath := telemetry.SanitizePath(reqPath)
			rec.Record("driver", "request_sent", corrID, map[string]any{"index": i, "method": req.Method, "path": safePath})
			reqStart := time.Now()
			resp, reqErr := httpClient.Do(req)
			durMS := time.Since(reqStart).Milliseconds()

			rr := domain.RequestRecord{
				Index:          i,
				CorrelationID:  telemetry.RedactDSN(corrID),
				Method:         req.Method,
				Path:           safePath,
				IdempotencyKey: telemetry.RedactDSN(idemKey),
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

			// Wait for the crash controller once the proxy actually triggers the fault (avoiding
			// blind stalls when earlier or overridden requests do not match fault.Match).
			if lifecycleFault && crashStarted.Load() && crashDone != nil {
				timer := time.NewTimer(crashWaitTimeout)
				select {
				case cErr := <-crashDone:
					timer.Stop()
					crashDone = nil
					_ = stopCrashWatcher()
					if cErr != nil {
						collectAndCleanup()
						return finalizeReport(runCtx, cfg, report, rec, opts, imageDigest, fmt.Errorf("crash controller failed: %w", cErr))
					}
				case <-runCtx.Done():
					timer.Stop()
					_ = stopCrashWatcher()
					collectAndCleanup()
					return finalizeReport(runCtx, cfg, report, rec, opts, imageDigest, runCtx.Err())
				case <-timer.C:
					_ = stopCrashWatcher()
					collectAndCleanup()
					return finalizeReport(runCtx, cfg, report, rec, opts, imageDigest, fmt.Errorf("crash controller timed out after %s waiting for recovery", crashWaitTimeout))
				}
				if crashApplied && !restartAfterCrash {
					break
				}
			}

			if len(opts.RequestsOverride) == 0 && retryMode && reqErr == nil && rr.StatusCode < 500 && rr.StatusCode != http.StatusTooManyRequests {
				break
			}
		}
	}
	if cErr := stopCrashWatcher(); cErr != nil {
		collectAndCleanup()
		return finalizeReport(runCtx, cfg, report, rec, opts, imageDigest, fmt.Errorf("crash controller failed: %w", cErr))
	}

	settleTimeout, err := time.ParseDuration(cfg.Scenario.Verification.SettleTimeout)
	if err != nil {
		collectAndCleanup()
		return finalizeReport(runCtx, cfg, report, rec, opts, imageDigest, fmt.Errorf("parse settle_timeout: %w", err))
	}
	ev := domain.Evidence{
		RunID:              runID,
		CheckoutDBURL:      mgr.CheckoutROURL,
		PaymentDBURL:       mgr.PaymentROURL,
		PaymentAPIURL:      mgr.PaymentBaseURL,
		ExpectedCheckouts:  expectedCheckouts,
		InitialInventory:   initialInv,
		Requests:           report.Requests,
		SucceededHTTPCount: succeededCount,
	}
	rec.Record("checker", "verification_started", "", map[string]any{"invariants": cfg.Scenario.Verification.Invariants})
	results := invariants.EvaluateWithSettle(runCtx, invariants.DefaultRegistry(), cfg.Scenario.Verification.Invariants, ev, settleTimeout)
	report.Invariants = results
	report.Verdict, report.ExitCode = domain.OverallVerdict(results)
	if report.Deploy != nil {
		violations := 0
		for _, r := range results {
			if r.Verdict == domain.VerdictFail {
				violations++
			}
		}
		report.Deploy.DataViolations = violations
	}
	rec.Record("checker", "verification_finished", "", map[string]any{"verdict": report.Verdict})

	collectAndCleanup()
	return finalizeReport(runCtx, cfg, report, rec, opts, imageDigest, nil)
}

func finalizeReport(ctx context.Context, cfg *config.Config, report *domain.RunReport, rec *EventRecorder, opts Options, imageDigest string, infraErr error) (*domain.RunReport, error) {
	if infraErr != nil {
		report.Verdict = domain.VerdictError
		report.ExitCode = domain.ExitInfraError
		report.InfraError = telemetry.SafeError(infraErr)
	}
	if ctx != nil && (errors.Is(ctx.Err(), context.Canceled) || errors.Is(ctx.Err(), context.DeadlineExceeded)) {
		if report.Verdict == domain.VerdictError || report.Verdict == domain.VerdictInconclusive {
			report.ExitCode = domain.ExitCancelled
			if report.InfraError == "" {
				report.InfraError = ctx.Err().Error()
			}
		}
	}
	report.FinishedAt = time.Now().UTC()
	report.DurationMS = report.FinishedAt.Sub(report.StartedAt).Milliseconds()
	report.Events = rec.Events()
	telemetry.EmitEventSpans(ctx, report.Events)

	outDir := opts.OutDir
	if outDir == "" {
		outDir = filepath.Join("artifacts", report.RunID)
	}
	if opts.KeepArtifacts {
		replayPath := filepath.Join(outDir, "replay.yaml")
		art := replay.BuildArtifact(cfg, report, imageDigest)
		if err := replay.WriteYAML(replayPath, art); err != nil {
			writeErr := fmt.Errorf("write replay artifact: %w", err)
			report.Verdict = domain.VerdictError
			report.ExitCode = domain.ExitInfraError
			report.InfraError = telemetry.SafeError(errors.Join(infraErr, writeErr))
			return report, errors.Join(infraErr, writeErr)
		}
		// Seed replay.yaml before WriteArtifacts so report.json records all 4 artifact paths.
		report.Artifacts = []string{replayPath}
		if _, err := reports.WriteArtifacts(outDir, report); err != nil {
			writeErr := fmt.Errorf("write artifacts: %w", err)
			report.Verdict = domain.VerdictError
			report.ExitCode = domain.ExitInfraError
			report.InfraError = telemetry.SafeError(errors.Join(infraErr, writeErr))
			return report, errors.Join(infraErr, writeErr)
		}
	}
	return report, infraErr
}
