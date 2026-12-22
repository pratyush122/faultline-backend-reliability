package driver

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/pratyush122/faultline-backend-reliability/internal/domain"
)

type fakeDeployRuntime struct {
	ready     atomic.Bool
	stateMu   sync.Mutex
	exitCode  int
	oomKilled bool
	status    string
	stopFn    func(ctx context.Context, timeout time.Duration) error
	killFn    func(ctx context.Context) error
	startFn   func(ctx context.Context) error
}

func (f *fakeDeployRuntime) StartApp(ctx context.Context) error {
	if f.startFn != nil {
		return f.startFn(ctx)
	}
	f.ready.Store(true)
	return nil
}

func (f *fakeDeployRuntime) StopApp(ctx context.Context) error {
	return f.StopAppWithTimeout(ctx, 10*time.Second)
}

func (f *fakeDeployRuntime) StopAppWithTimeout(ctx context.Context, timeout time.Duration) error {
	if f.stopFn != nil {
		return f.stopFn(ctx, timeout)
	}
	f.ready.Store(false)
	f.setState("exited", 0, false)
	return nil
}

func (f *fakeDeployRuntime) KillApp(ctx context.Context) error {
	if f.killFn != nil {
		return f.killFn(ctx)
	}
	f.ready.Store(false)
	f.setState("exited", 137, false)
	return nil
}

func (f *fakeDeployRuntime) RestartApp(ctx context.Context) error {
	if err := f.StopApp(ctx); err != nil {
		return err
	}
	return f.StartApp(ctx)
}

func (f *fakeDeployRuntime) WaitReady(ctx context.Context) error {
	for !f.ready.Load() {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(10 * time.Millisecond):
		}
	}
	return nil
}

func (f *fakeDeployRuntime) CheckReady(_ context.Context) bool {
	return f.ready.Load()
}

func (f *fakeDeployRuntime) InspectAppState(_ context.Context) (domain.ContainerState, bool) {
	f.stateMu.Lock()
	defer f.stateMu.Unlock()
	return domain.ContainerState{Name: "fake-app", Role: "app", Status: f.status, ExitCode: f.exitCode, OOMKilled: f.oomKilled}, true
}

func (f *fakeDeployRuntime) setState(status string, exitCode int, oom bool) {
	f.stateMu.Lock()
	f.status = status
	f.exitCode = exitCode
	f.oomKilled = oom
	f.stateMu.Unlock()
}

func sumOutcomes(m map[string]int) int {
	total := 0
	for _, v := range m {
		total += v
	}
	return total
}

func TestRunDeployGracefulSIGTERMDrainsInFlight(t *testing.T) {
	var inFlightWG sync.WaitGroup
	var acceptMu sync.RWMutex
	accepting := true

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		acceptMu.RLock()
		if !accepting {
			acceptMu.RUnlock()
			hj, ok := w.(http.Hijacker)
			if ok {
				if conn, _, err := hj.Hijack(); err == nil {
					_ = conn.Close()
					return
				}
			}
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		inFlightWG.Add(1)
		acceptMu.RUnlock()
		defer inFlightWG.Done()
		time.Sleep(120 * time.Millisecond)
		w.WriteHeader(http.StatusCreated)
	}))
	defer srv.Close()

	rt := &fakeDeployRuntime{}
	rt.ready.Store(true)
	rt.stopFn = func(_ context.Context, _ time.Duration) error {
		acceptMu.Lock()
		accepting = false
		acceptMu.Unlock()
		rt.ready.Store(false)
		inFlightWG.Wait()
		rt.setState("exited", 0, false)
		return nil
	}
	rt.startFn = func(_ context.Context) error {
		time.Sleep(70 * time.Millisecond)
		acceptMu.Lock()
		accepting = true
		acceptMu.Unlock()
		rt.ready.Store(true)
		return nil
	}

	res, err := RunDeploy(context.Background(), DeployOptions{
		Action:               "send_sigterm",
		Duration:             500 * time.Millisecond,
		RequestInterval:      20 * time.Millisecond,
		Workers:              2,
		TriggerAfter:         50 * time.Millisecond,
		DrainTimeout:         2 * time.Second,
		KeepAlive:            true,
		RestartAfterShutdown: true,
		BuildRequest: func(idx int) RequestItem {
			return RequestItem{
				Index:         idx,
				CorrelationID: fmt.Sprintf("c-%d", idx),
				Method:        http.MethodPost,
				URL:           srv.URL + "/checkout",
				Path:          "/checkout",
				Headers:       map[string]string{"Idempotency-Key": fmt.Sprintf("k-%d", idx)},
			}
		},
	}, rt)
	if err != nil {
		t.Fatalf("RunDeploy graceful failed: %v", err)
	}
	s := res.Summary
	if s.Signal != "SIGTERM" || s.AppExitCode != 0 || s.AppOOMKilled || s.DrainTimeoutExceeded {
		t.Fatalf("unexpected graceful deploy metadata: %+v", s)
	}
	if s.InFlightAtShutdown < 1 || s.InFlightInterrupted != 0 || s.InFlightCompleted < 1 {
		t.Fatalf("expected all in-flight requests drained cleanly, got %+v", s)
	}
	if s.ReadinessGapMS <= 0 || s.RecoveryTimeMS <= 0 {
		t.Fatalf("expected positive readiness gap and recovery time, got %+v", s)
	}
	if sumOutcomes(s.OutcomeCounts) != s.RequestsAttempted {
		t.Fatalf("outcome counts %v do not sum to attempted %d", s.OutcomeCounts, s.RequestsAttempted)
	}
	if s.RequestsRecovered < 1 || s.LatencyP50MS <= 0 {
		t.Fatalf("expected post-recovery completions and latency metrics, got %+v", s)
	}
}

func TestRunDeploySIGKILLInterruptsInFlight(t *testing.T) {
	var mu sync.Mutex
	conns := make([]io.Closer, 0)
	var alive atomic.Bool
	alive.Store(true)

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !alive.Load() {
			if hj, ok := w.(http.Hijacker); ok {
				if c, _, err := hj.Hijack(); err == nil {
					_ = c.Close()
					return
				}
			}
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		hj, ok := w.(http.Hijacker)
		if !ok {
			time.Sleep(300 * time.Millisecond)
			w.WriteHeader(http.StatusCreated)
			return
		}
		c, _, err := hj.Hijack()
		if err != nil {
			return
		}
		mu.Lock()
		if !alive.Load() {
			mu.Unlock()
			_ = c.Close()
			return
		}
		conns = append(conns, c)
		mu.Unlock()
	}))
	defer srv.Close()

	rt := &fakeDeployRuntime{}
	rt.ready.Store(true)
	rt.killFn = func(_ context.Context) error {
		alive.Store(false)
		rt.ready.Store(false)
		mu.Lock()
		for _, c := range conns {
			_ = c.Close()
		}
		conns = nil
		mu.Unlock()
		rt.setState("exited", 137, false)
		return nil
	}
	rt.startFn = func(_ context.Context) error {
		time.Sleep(60 * time.Millisecond)
		alive.Store(true)
		rt.ready.Store(true)
		return nil
	}

	res, err := RunDeploy(context.Background(), DeployOptions{
		Action:               "send_sigkill",
		Duration:             250 * time.Millisecond,
		RequestInterval:      20 * time.Millisecond,
		Workers:              2,
		TriggerAfter:         60 * time.Millisecond,
		DrainTimeout:         1 * time.Second,
		KeepAlive:            true,
		RestartAfterShutdown: true,
		RequestTimeout:       400 * time.Millisecond,
		BuildRequest: func(idx int) RequestItem {
			return RequestItem{
				Index:         idx,
				CorrelationID: fmt.Sprintf("kill-%d", idx),
				Method:        http.MethodPost,
				URL:           srv.URL + "/checkout",
				Path:          "/checkout",
			}
		},
	}, rt)
	if err != nil {
		t.Fatalf("RunDeploy SIGKILL failed: %v", err)
	}
	s := res.Summary
	if s.Signal != "SIGKILL" || s.AppExitCode != 137 || s.AppOOMKilled {
		t.Fatalf("unexpected SIGKILL summary: %+v", s)
	}
	if s.InFlightAtShutdown < 1 || s.InFlightInterrupted < 1 {
		t.Fatalf("expected interrupted in-flight requests, got %+v records=%+v", s, res.Records)
	}
	if s.OutcomeCounts[OutcomeInFlightInterruption] < 1 {
		t.Fatalf("expected in_flight_interruption bucket populated, got %v", s.OutcomeCounts)
	}
	if sumOutcomes(s.OutcomeCounts) != s.RequestsAttempted {
		t.Fatalf("outcome counts %v do not sum to attempted %d", s.OutcomeCounts, s.RequestsAttempted)
	}
}

func TestRunDeployOOMKilledAndDrainTimeoutDistinction(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()
	build := func(idx int) RequestItem {
		return RequestItem{Index: idx, CorrelationID: fmt.Sprintf("c-%d", idx), Method: http.MethodGet, URL: srv.URL, Path: "/"}
	}

	t.Run("oom_killed_not_drain_timeout", func(t *testing.T) {
		rt := &fakeDeployRuntime{}
		rt.ready.Store(true)
		rt.stopFn = func(_ context.Context, dt time.Duration) error {
			time.Sleep(dt)
			rt.ready.Store(false)
			rt.setState("exited", 137, true)
			return nil
		}
		res, err := RunDeploy(context.Background(), DeployOptions{
			Action:               "send_sigterm",
			Duration:             1200 * time.Millisecond,
			RequestInterval:      100 * time.Millisecond,
			Workers:              1,
			TriggerAfter:         40 * time.Millisecond,
			DrainTimeout:         1 * time.Second,
			RestartAfterShutdown: true,
			BuildRequest:         build,
		}, rt)
		if err != nil {
			t.Fatal(err)
		}
		if !res.Summary.AppStateObserved || !res.Summary.AppOOMKilled || res.Summary.DrainTimeoutExceeded {
			t.Fatalf("expected AppStateObserved=true OOMKilled=true DrainTimeoutExceeded=false, got %+v", res.Summary)
		}
	})

	t.Run("drain_timeout_exceeded", func(t *testing.T) {
		rt := &fakeDeployRuntime{}
		rt.ready.Store(true)
		rt.stopFn = func(_ context.Context, dt time.Duration) error {
			time.Sleep(dt)
			rt.ready.Store(false)
			rt.setState("exited", 137, false)
			return nil
		}
		res, err := RunDeploy(context.Background(), DeployOptions{
			Action:               "send_sigterm",
			Duration:             1200 * time.Millisecond,
			RequestInterval:      100 * time.Millisecond,
			Workers:              1,
			TriggerAfter:         40 * time.Millisecond,
			DrainTimeout:         1 * time.Second,
			RestartAfterShutdown: true,
			BuildRequest:         build,
		}, rt)
		if err != nil {
			t.Fatal(err)
		}
		if !res.Summary.AppStateObserved || res.Summary.AppOOMKilled || !res.Summary.DrainTimeoutExceeded {
			t.Fatalf("expected AppStateObserved=true OOMKilled=false DrainTimeoutExceeded=true, got %+v", res.Summary)
		}
	})

	t.Run("fast_exit_137_not_drain_timeout", func(t *testing.T) {
		rt := &fakeDeployRuntime{}
		rt.ready.Store(true)
		rt.stopFn = func(_ context.Context, _ time.Duration) error {
			time.Sleep(20 * time.Millisecond)
			rt.ready.Store(false)
			rt.setState("exited", 137, false)
			return nil
		}
		res, err := RunDeploy(context.Background(), DeployOptions{
			Action:               "send_sigterm",
			Duration:             300 * time.Millisecond,
			RequestInterval:      50 * time.Millisecond,
			Workers:              1,
			TriggerAfter:         40 * time.Millisecond,
			DrainTimeout:         1 * time.Second,
			RestartAfterShutdown: true,
			BuildRequest:         build,
		}, rt)
		if err != nil {
			t.Fatal(err)
		}
		if !res.Summary.AppStateObserved || res.Summary.AppExitCode != 137 || res.Summary.DrainTimeoutExceeded {
			t.Fatalf("expected fast exit 137 without drain timeout, got %+v", res.Summary)
		}
	})
}

func TestClassifyOutcomeAndValidation(t *testing.T) {
	t0 := time.Now()
	shut := t0.Add(100 * time.Millisecond)
	recov := t0.Add(500 * time.Millisecond)

	cases := []struct {
		name      string
		status    int
		err       error
		phase     int32
		inFlight  bool
		sent, end time.Time
		want      string
	}{
		{"completed_201", 201, nil, phaseReady, false, t0, t0.Add(10 * time.Millisecond), OutcomeCompleted},
		{"http_503", 503, nil, phaseReady, false, t0, t0.Add(10 * time.Millisecond), OutcomeHTTP5xx},
		{"in_flight_eof", 0, io.EOF, phaseReady, true, t0, shut.Add(5 * time.Millisecond), OutcomeInFlightInterruption},
		{"same_tick_readiness_gap", 0, io.EOF, phaseReady, false, t0, shut, OutcomeReadinessGap},
		{"readiness_gap_eof", 0, io.EOF, phaseShuttingDown, false, shut.Add(5 * time.Millisecond), shut.Add(10 * time.Millisecond), OutcomeReadinessGap},
		{"conn_refused_ready", 0, syscall.ECONNREFUSED, phaseReady, false, t0, t0.Add(5 * time.Millisecond), OutcomeConnectionRefused},
		{"timeout_ready", 0, context.DeadlineExceeded, phaseReady, false, t0, t0.Add(5 * time.Millisecond), OutcomeRequestTimeout},
		{"reset_recovered", 0, syscall.ECONNRESET, phaseRecovered, false, recov.Add(5 * time.Millisecond), recov.Add(10 * time.Millisecond), OutcomeConnectionReset},
		{"unknown_err", 0, errors.New("mystery failure"), phaseReady, false, t0, t0.Add(5 * time.Millisecond), OutcomeUnknown},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ClassifyOutcome(tc.status, tc.err, tc.phase, tc.inFlight, tc.sent, tc.end, shut, recov)
			if got != tc.want {
				t.Fatalf("got %q, want %q", got, tc.want)
			}
		})
	}

	if got := nearestRankPercentile([]int64{10, 20, 30, 40, 100}, 95); got != 100 {
		t.Fatalf("p95=%d, want 100", got)
	}

	rt := &fakeDeployRuntime{}
	build := func(idx int) RequestItem { return RequestItem{Index: idx} }
	if _, err := RunDeploy(context.Background(), DeployOptions{Action: "send_sigterm", BuildRequest: build}, nil); err == nil {
		t.Fatal("expected error for nil runtime")
	}
	if _, err := RunDeploy(context.Background(), DeployOptions{Action: "send_sigterm"}, rt); err == nil {
		t.Fatal("expected error for nil BuildRequest")
	}
	if _, err := RunDeploy(context.Background(), DeployOptions{Action: "send_sigterm", Duration: time.Second, TriggerAfter: time.Second, BuildRequest: build}, rt); err == nil {
		t.Fatal("expected error when trigger_after >= duration")
	}
	if _, err := RunDeploy(context.Background(), DeployOptions{Action: "delay_response", BuildRequest: build}, rt); err == nil {
		t.Fatal("expected error for unsupported deploy action")
	}
}
