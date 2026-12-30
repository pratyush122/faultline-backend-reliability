package driver

import (
	"bytes"
	"context"
	"errors"
	"io"
	"math"
	"net"
	"net/http"
	"net/http/httptrace"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/pratyush122/faultline-backend-reliability/internal/domain"
	"github.com/pratyush122/faultline-backend-reliability/internal/telemetry"
)

const (
	OutcomeCompleted            = "completed"
	OutcomeHTTP5xx              = "http_5xx"
	OutcomeConnectionRefused    = "connection_refused"
	OutcomeRequestTimeout       = "request_timeout"
	OutcomeConnectionReset      = "connection_reset"
	OutcomeInFlightInterruption = "in_flight_interruption"
	OutcomeReadinessGap         = "readiness_gap"
	OutcomeUnknown              = "unknown"
)

const (
	phaseReady int32 = iota
	phaseShuttingDown
	phaseRecovering
	phaseRecovered
)

// GracefulStopper is optionally implemented by Runtime implementations supporting bounded SIGTERM drain deadlines.
type GracefulStopper interface {
	StopAppWithTimeout(ctx context.Context, timeout time.Duration) error
}

// StateInspector is optionally implemented by Runtime implementations exposing pre-restart container state.
type StateInspector interface {
	InspectAppState(ctx context.Context) (domain.ContainerState, bool)
}

// ReadyProbe is optionally implemented by Runtime implementations offering a single fast readiness probe.
type ReadyProbe interface {
	CheckReady(ctx context.Context) bool
}

// DeployOptions configures continuous-traffic deployment and shutdown verification.
type DeployOptions struct {
	Action               string
	Duration             time.Duration
	RequestInterval      time.Duration
	Workers              int
	TriggerAfter         time.Duration
	DrainTimeout         time.Duration
	KeepAlive            bool
	RestartAfterShutdown bool
	RequestTimeout       time.Duration
	BuildRequest         func(index int) RequestItem
	OnEvent              EventCallback
}

// DeployResult holds index-ordered request records, 2xx success count, and aggregated deploy metrics.
type DeployResult struct {
	Records            []domain.RequestRecord
	SucceededHTTPCount int
	Summary            domain.DeploySummary
}

type observedRequest struct {
	record       domain.RequestRecord
	sentAt       time.Time
	endAt        time.Time
	wroteReqAt   time.Time
	sentPhase    int32
	reqErr       error
	isTimeoutErr bool
}

// RunDeploy drives continuous HTTP traffic across a container shutdown/restart boundary,
// capturing pre-restart exit state (including OOMKilled), readiness gaps, and evidence-based
// request outcome classification.
func RunDeploy(ctx context.Context, opts DeployOptions, rt domain.Runtime) (DeployResult, error) {
	if rt == nil {
		return DeployResult{}, errors.New("deploy runtime is nil")
	}
	if opts.BuildRequest == nil {
		return DeployResult{}, errors.New("deploy BuildRequest callback is required")
	}
	if opts.Duration <= 0 {
		opts.Duration = 6 * time.Second
	}
	if opts.Duration > 2*time.Minute {
		return DeployResult{}, errors.New("deploy duration exceeds maximum of 2m")
	}
	if opts.RequestInterval <= 0 {
		opts.RequestInterval = 300 * time.Millisecond
	}
	if opts.RequestInterval < 10*time.Millisecond {
		return DeployResult{}, errors.New("deploy request_interval must be at least 10ms")
	}
	if opts.Workers <= 0 {
		opts.Workers = 2
	}
	if opts.Workers > 32 {
		return DeployResult{}, errors.New("deploy workers exceeds maximum of 32")
	}
	if opts.TriggerAfter <= 0 {
		opts.TriggerAfter = 1200 * time.Millisecond
	}
	if opts.TriggerAfter >= opts.Duration {
		return DeployResult{}, errors.New("deploy trigger_after must be less than duration")
	}
	if opts.DrainTimeout <= 0 {
		opts.DrainTimeout = 10 * time.Second
	}
	if opts.RequestTimeout <= 0 {
		opts.RequestTimeout = max(10*time.Second, opts.DrainTimeout+2*time.Second)
	}
	effectiveDrainLimit := time.Duration(math.Ceil(opts.DrainTimeout.Seconds())) * time.Second
	if effectiveDrainLimit < time.Second {
		effectiveDrainLimit = time.Second
	}
	sigLabel := signalLabel(opts.Action)
	if sigLabel == "" {
		return DeployResult{}, errors.New("unsupported deploy lifecycle action")
	}

	emit := func(comp, evType, corrID string, payload any) {
		if opts.OnEvent != nil {
			opts.OnEvent(comp, evType, corrID, payload)
		}
	}

	transport := &http.Transport{
		DisableKeepAlives:   !opts.KeepAlive,
		MaxIdleConns:        opts.Workers,
		MaxIdleConnsPerHost: opts.Workers,
		MaxConnsPerHost:     opts.Workers,
		IdleConnTimeout:     30 * time.Second,
	}
	defer transport.CloseIdleConnections()

	httpClient := &http.Client{
		Transport:     transport,
		Timeout:       opts.RequestTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}

	var (
		phase    atomic.Int32
		nextIdx  atomic.Int64
		tsMu     sync.RWMutex
		shutAt   time.Time
		recovAt  time.Time
		gapStart time.Time
		gapEnd   time.Time

		lifeErr    error
		appState   domain.ContainerState
		hasState   bool
		drainDurMS int64
		drainTimed bool
		recoveryMS int64
	)
	phase.Store(phaseReady)

	getTimestamps := func() (shutdownAt, recoveredAt time.Time) {
		tsMu.RLock()
		shutdownAt, recoveredAt = shutAt, recovAt
		tsMu.RUnlock()
		return shutdownAt, recoveredAt
	}

	trafficCtx, cancelTraffic := context.WithTimeout(ctx, opts.Duration)
	defer cancelTraffic()

	// Readiness poller observes real /ready unavailability across shutdown/restart.
	probeStop := make(chan struct{})
	probeDone := make(chan struct{})
	if prober, ok := rt.(ReadyProbe); ok {
		go func() {
			defer close(probeDone)
			ticker := time.NewTicker(30 * time.Millisecond)
			defer ticker.Stop()
			sawDown := false
			for {
				select {
				case <-probeStop:
					return
				case <-ctx.Done():
					return
				case <-ticker.C:
					curPhase := phase.Load()
					if curPhase == phaseReady || curPhase == phaseRecovered {
						continue
					}
					probeCtx, pCancel := context.WithTimeout(ctx, 750*time.Millisecond)
					ready := prober.CheckReady(probeCtx)
					pCancel()
					now := time.Now()
					if !ready && !sawDown {
						recorded := false
						tsMu.Lock()
						if recovAt.IsZero() && gapStart.IsZero() {
							gapStart = now
							recorded = true
						}
						tsMu.Unlock()
						if recorded {
							sawDown = true
							emit("deploy", "readiness_lost", "", nil)
						}
					} else if ready && sawDown {
						recorded := false
						tsMu.Lock()
						if gapEnd.IsZero() {
							gapEnd = now
							recorded = true
						}
						tsMu.Unlock()
						if recorded {
							emit("deploy", "readiness_restored", "", nil)
						}
						return
					}
				}
			}
		}()
	} else {
		close(probeDone)
	}

	lifeDone := make(chan struct{})
	go func() {
		defer close(lifeDone)
		timer := time.NewTimer(opts.TriggerAfter)
		defer timer.Stop()
		select {
		case <-timer.C:
		case <-ctx.Done():
			return
		}

		startShut := time.Now()
		tsMu.Lock()
		shutAt = startShut
		tsMu.Unlock()
		phase.Store(phaseShuttingDown)
		emit("fault-engine", "shutdown_started", "", map[string]any{"action": opts.Action, "signal": sigLabel, "drain_timeout_ms": opts.DrainTimeout.Milliseconds()})

		stopStart := time.Now()
		var aErr error
		switch opts.Action {
		case "send_sigterm", "stop_application":
			if gs, ok := rt.(GracefulStopper); ok {
				aErr = gs.StopAppWithTimeout(ctx, opts.DrainTimeout)
			} else {
				aErr = rt.StopApp(ctx)
			}
		case "send_sigkill", "kill_application":
			aErr = rt.KillApp(ctx)
		case "restart_application":
			aErr = rt.RestartApp(ctx)
		}
		drainDur := time.Since(stopStart)
		drainDurMS = drainDur.Milliseconds()

		// Capture ExitCode and OOMKilled BEFORE StartApp resets Docker container state.
		if insp, ok := rt.(StateInspector); ok && opts.Action != "restart_application" {
			inspectCtx, iCancel := context.WithTimeout(context.Background(), 5*time.Second)
			appState, hasState = insp.InspectAppState(inspectCtx)
			iCancel()
			if hasState && appState.Status != "running" && appState.Status != "created" && appState.Status != "restarting" {
				emit("fault-engine", "app_exited", "", map[string]any{
					"exit_code":  appState.ExitCode,
					"oom_killed": appState.OOMKilled,
					"status":     appState.Status,
					"drain_ms":   drainDurMS,
				})
				if appState.OOMKilled {
					emit("fault-engine", "oom_killed_detected", "", map[string]any{"exit_code": appState.ExitCode})
				}
			}
		}
		stopThreshold := effectiveDrainLimit - 250*time.Millisecond
		if stopThreshold < 0 {
			stopThreshold = 0
		}
		if (opts.Action == "send_sigterm" || opts.Action == "stop_application") &&
			hasState && appState.Status != "running" && appState.ExitCode == 137 && !appState.OOMKilled &&
			drainDur >= stopThreshold {
			drainTimed = true
			emit("fault-engine", "drain_timeout_exceeded", "", map[string]any{"drain_ms": drainDurMS, "limit_ms": effectiveDrainLimit.Milliseconds()})
		}

		if aErr != nil {
			lifeErr = aErr
			emit("fault-engine", "shutdown_failed", "", map[string]any{"action": opts.Action, "error": telemetry.SafeError(aErr)})
			return
		}
		emit("fault-engine", "shutdown_completed", "", map[string]any{"signal": sigLabel, "drain_ms": drainDurMS, "drain_timeout_exceeded": drainTimed})

		if !opts.RestartAfterShutdown && opts.Action != "restart_application" {
			return
		}

		phase.Store(phaseRecovering)
		if opts.Action != "restart_application" {
			if err := rt.StartApp(ctx); err != nil {
				lifeErr = err
				emit("fault-engine", "recovery_failed", "", map[string]any{"step": "start_app", "error": telemetry.SafeError(err)})
				return
			}
		}
		emit("fault-engine", "app_restarted", "", map[string]any{"after_action": opts.Action})
		if err := rt.WaitReady(ctx); err != nil {
			lifeErr = err
			emit("fault-engine", "recovery_failed", "", map[string]any{"step": "wait_ready", "error": telemetry.SafeError(err)})
			return
		}
		now := time.Now()
		tsMu.Lock()
		recovAt = now
		if !gapStart.IsZero() && gapEnd.IsZero() {
			gapEnd = now
		}
		tsMu.Unlock()
		recoveryMS = now.Sub(startShut).Milliseconds()
		phase.Store(phaseRecovered)
		emit("fault-engine", "app_recovered", "", map[string]any{"recovery_time_ms": recoveryMS})
	}()

	var (
		mu        sync.Mutex
		observed  []observedRequest
		succeeded int
		wg        sync.WaitGroup
	)
	for w := 0; w < opts.Workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for {
				if trafficCtx.Err() != nil {
					return
				}
				idx := int(nextIdx.Add(1))
				item := opts.BuildRequest(idx)
				sentPhase := phase.Load()
				sentAt := time.Now()

				var wrotePtr atomic.Pointer[time.Time]
				trace := &httptrace.ClientTrace{
					WroteRequest: func(info httptrace.WroteRequestInfo) {
						if info.Err == nil {
							now := time.Now()
							wrotePtr.CompareAndSwap(nil, &now)
						}
					},
				}
				// Use parent ctx (not trafficCtx) so requests already launched at the end of the
				// traffic window finish cleanly within RequestTimeout unless the whole run cancels.
				reqCtx := httptrace.WithClientTrace(ctx, trace)
				var bodyReader io.Reader
				if len(item.Body) > 0 {
					bodyReader = bytes.NewReader(item.Body)
				}
				req, buildErr := http.NewRequestWithContext(reqCtx, item.Method, item.URL, bodyReader)
				if buildErr == nil {
					// Disable Go net/http's silent retry on reused keep-alive Idempotency-Key POSTs
					// so transport interruptions are observed honestly rather than masked.
					req.GetBody = nil
				}
				safePath := telemetry.SanitizePath(item.Path)
				rr := domain.RequestRecord{
					Index:          idx,
					CorrelationID:  telemetry.RedactDSN(item.CorrelationID),
					Method:         item.Method,
					Path:           safePath,
					IdempotencyKey: telemetry.RedactDSN(HeaderValue(item.Headers, "Idempotency-Key")),
					Headers:        telemetry.RedactHeaders(item.Headers),
				}
				if buildErr != nil {
					rr.Error = telemetry.SafeError(buildErr)
					emit("driver", "request_error", rr.CorrelationID, map[string]any{"index": idx, "error": rr.Error})
					mu.Lock()
					observed = append(observed, observedRequest{record: rr, sentAt: sentAt, endAt: time.Now(), sentPhase: sentPhase, reqErr: buildErr})
					mu.Unlock()
				} else {
					if len(item.Body) > 0 {
						req.Header.Set("Content-Type", "application/json")
					}
					for k, v := range item.Headers {
						req.Header.Set(k, v)
					}
					telemetry.InjectTraceHeaders(reqCtx, req)
					emit("driver", "request_sent", rr.CorrelationID, map[string]any{"index": idx, "method": item.Method, "path": safePath, "phase": phaseName(sentPhase)})
					resp, reqErr := httpClient.Do(req)
					endAt := time.Now()
					rr.DurationMS = endAt.Sub(sentAt).Milliseconds()
					var wroteAt time.Time
					if p := wrotePtr.Load(); p != nil {
						wroteAt = *p
					}
					if reqErr != nil {
						rr.Error = telemetry.SafeError(reqErr)
						emit("driver", "request_error", rr.CorrelationID, map[string]any{"index": idx, "error": rr.Error, "duration_ms": rr.DurationMS})
					} else {
						_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, MaxResponseBodyBytes))
						_ = resp.Body.Close()
						rr.StatusCode = resp.StatusCode
						if resp.StatusCode >= 200 && resp.StatusCode < 300 {
							mu.Lock()
							succeeded++
							mu.Unlock()
						}
						emit("driver", "response_received", rr.CorrelationID, map[string]any{"index": idx, "status": resp.StatusCode, "duration_ms": rr.DurationMS})
					}
					mu.Lock()
					observed = append(observed, observedRequest{
						record:       rr,
						sentAt:       sentAt,
						endAt:        endAt,
						wroteReqAt:   wroteAt,
						sentPhase:    sentPhase,
						reqErr:       reqErr,
						isTimeoutErr: isTimeoutError(reqErr),
					})
					mu.Unlock()
				}

				sleepTimer := time.NewTimer(opts.RequestInterval)
				select {
				case <-trafficCtx.Done():
					sleepTimer.Stop()
					return
				case <-sleepTimer.C:
				}
			}
		}()
	}

	wg.Wait()
	<-lifeDone
	close(probeStop)
	<-probeDone

	shutdownAt, recoveredAt := getTimestamps()
	tsMu.RLock()
	gs, ge := gapStart, gapEnd
	tsMu.RUnlock()

	var readinessGapMS int64
	readinessUnrestored := false
	if !gs.IsZero() && !ge.IsZero() && ge.After(gs) {
		readinessGapMS = ge.Sub(gs).Milliseconds()
	} else if !gs.IsZero() && ge.IsZero() {
		readinessUnrestored = true
	}

	sort.SliceStable(observed, func(i, j int) bool {
		return observed[i].record.Index < observed[j].record.Index
	})

	outcomes := make(map[string]int)
	records := make([]domain.RequestRecord, len(observed))
	var completedLatencies []int64
	summary := domain.DeploySummary{
		Signal:               sigLabel,
		AppStateObserved:     hasState && appState.Status != "running" && appState.Status != "created" && appState.Status != "restarting",
		AppExitCode:          appState.ExitCode,
		AppOOMKilled:         appState.OOMKilled,
		DrainDurationMS:      drainDurMS,
		DrainTimeoutExceeded: drainTimed,
		ReadinessGapMS:       readinessGapMS,
		ReadinessUnrestored:  readinessUnrestored,
		RecoveryTimeMS:       recoveryMS,
		RequestsAttempted:    len(observed),
		OutcomeCounts:        outcomes,
	}

	for i, obs := range observed {
		// Use >= (not strict >) on endAt so same-tick Windows kills still classify honestly.
		inFlight := !shutdownAt.IsZero() && !obs.wroteReqAt.IsZero() && !obs.wroteReqAt.After(shutdownAt) && !obs.endAt.Before(shutdownAt)
		outcome := ClassifyOutcome(obs.record.StatusCode, obs.reqErr, obs.sentPhase, inFlight, obs.sentAt, obs.endAt, shutdownAt, recoveredAt)
		obs.record.Outcome = outcome
		obs.record.InFlightAtShutdown = inFlight
		records[i] = obs.record
		outcomes[outcome]++

		if inFlight {
			summary.InFlightAtShutdown++
			if obs.reqErr != nil || obs.record.StatusCode >= 500 || obs.record.StatusCode == 0 {
				summary.InFlightInterrupted++
			} else {
				summary.InFlightCompleted++
			}
		}
		if obs.isTimeoutErr {
			summary.RequestsTimedOut++
		}
		if obs.reqErr == nil && obs.record.StatusCode > 0 && obs.record.StatusCode < 500 {
			summary.RequestsCompleted++
			completedLatencies = append(completedLatencies, obs.record.DurationMS)
			if obs.record.StatusCode >= 200 && obs.record.StatusCode < 300 && !recoveredAt.IsZero() && !obs.sentAt.Before(recoveredAt) {
				summary.RequestsRecovered++
			}
		} else {
			summary.RequestsFailed++
		}
	}

	if summary.RequestsAttempted > 0 {
		summary.AvailabilityPct = math.Round((float64(summary.RequestsCompleted)/float64(summary.RequestsAttempted))*10000) / 100
	}
	if len(completedLatencies) > 0 {
		sort.Slice(completedLatencies, func(i, j int) bool { return completedLatencies[i] < completedLatencies[j] })
		summary.LatencyP50MS = nearestRankPercentile(completedLatencies, 50)
		summary.LatencyP95MS = nearestRankPercentile(completedLatencies, 95)
		summary.LatencyP99MS = nearestRankPercentile(completedLatencies, 99)
	}

	if lifeErr != nil && ctx.Err() != nil {
		return DeployResult{Records: records, SucceededHTTPCount: succeeded, Summary: summary}, errors.Join(lifeErr, ctx.Err())
	}
	if lifeErr != nil {
		return DeployResult{Records: records, SucceededHTTPCount: succeeded, Summary: summary}, lifeErr
	}
	if ctx.Err() != nil {
		return DeployResult{Records: records, SucceededHTTPCount: succeeded, Summary: summary}, ctx.Err()
	}
	return DeployResult{Records: records, SucceededHTTPCount: succeeded, Summary: summary}, nil
}

// ClassifyOutcome maps observed HTTP status/error and lifecycle timing to a single honest taxonomy bucket.
// Insufficient evidence always returns OutcomeUnknown rather than guessing a root cause.
func ClassifyOutcome(
	statusCode int,
	err error,
	sentPhase int32,
	inFlight bool,
	sentAt, endAt, shutdownAt, recoveredAt time.Time,
) string {
	if err == nil {
		if statusCode >= 500 {
			return OutcomeHTTP5xx
		}
		if statusCode > 0 {
			return OutcomeCompleted
		}
		return OutcomeUnknown
	}
	if inFlight {
		return OutcomeInFlightInterruption
	}
	inShutdownWindow := sentPhase == phaseShuttingDown || sentPhase == phaseRecovering ||
		(!shutdownAt.IsZero() && !endAt.Before(shutdownAt) && (recoveredAt.IsZero() || sentAt.Before(recoveredAt)))
	if inShutdownWindow {
		if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) ||
			isConnectionRefused(err) || isConnectionReset(err) || isTimeoutError(err) {
			return OutcomeReadinessGap
		}
	}
	if isConnectionRefused(err) {
		return OutcomeConnectionRefused
	}
	if isTimeoutError(err) {
		return OutcomeRequestTimeout
	}
	if isConnectionReset(err) {
		return OutcomeConnectionReset
	}
	return OutcomeUnknown
}

func isConnectionRefused(err error) bool {
	if err == nil {
		return false
	}
	return errors.Is(err, syscall.ECONNREFUSED) || strings.Contains(strings.ToLower(err.Error()), "connection refused")
}

func isTimeoutError(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, context.DeadlineExceeded) {
		return true
	}
	var netErr net.Error
	if errors.As(err, &netErr) && netErr.Timeout() {
		return true
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "timeout") || strings.Contains(msg, "deadline exceeded")
}

func isConnectionReset(err error) bool {
	if err == nil {
		return false
	}
	if errors.Is(err, syscall.ECONNRESET) || errors.Is(err, syscall.EPIPE) || errors.Is(err, io.ErrUnexpectedEOF) {
		return true
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "connection reset") || strings.Contains(msg, "broken pipe") || strings.Contains(msg, "unexpected eof")
}

func nearestRankPercentile(sorted []int64, pct int) int64 {
	if len(sorted) == 0 {
		return 0
	}
	rank := int(math.Ceil(float64(pct) / 100.0 * float64(len(sorted))))
	if rank < 1 {
		rank = 1
	}
	if rank > len(sorted) {
		rank = len(sorted)
	}
	return sorted[rank-1]
}

func signalLabel(action string) string {
	switch action {
	case "send_sigterm", "stop_application":
		return "SIGTERM"
	case "send_sigkill", "kill_application":
		return "SIGKILL"
	case "restart_application":
		return "RESTART"
	default:
		return ""
	}
}

func phaseName(p int32) string {
	switch p {
	case phaseReady:
		return "ready"
	case phaseShuttingDown:
		return "shutting_down"
	case phaseRecovering:
		return "recovering"
	case phaseRecovered:
		return "recovered"
	default:
		return "unknown"
	}
}
