package runner

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pratyush122/faultline-backend-reliability/internal/config"
	"github.com/pratyush122/faultline-backend-reliability/internal/domain"
	"github.com/pratyush122/faultline-backend-reliability/internal/replay"
	"github.com/pratyush122/faultline-backend-reliability/internal/telemetry"
)

func TestRenderHeaders(t *testing.T) {
	out := RenderHeaders(map[string]string{
		"Idempotency-Key": "chk-{{run_id}}-{{request_index}}",
		"X-Static":        "ok",
	}, "run-123", 2)

	if out["Idempotency-Key"] != "chk-run-123-2" {
		t.Fatalf("unexpected rendered key: %q", out["Idempotency-Key"])
	}
	if out["X-Static"] != "ok" {
		t.Fatalf("static header modified: %q", out["X-Static"])
	}
}

func TestEventRecorderMonotonicAndRedacts(t *testing.T) {
	rec := NewEventRecorder("run-1", time.Now())
	s1 := rec.Record("driver", "req", "c1", map[string]any{"authorization": "Bearer secret", "k": "v"})
	time.Sleep(1 * time.Millisecond)
	s2 := rec.Record("checker", "done", "c1", nil)
	if s1 != 1 || s2 != 2 {
		t.Fatalf("unexpected sequences: %d, %d", s1, s2)
	}
	evs := rec.Events()
	if evs[1].OffsetNS < evs[0].OffsetNS {
		t.Fatalf("offsets not monotonic: %d < %d", evs[1].OffsetNS, evs[0].OffsetNS)
	}
	if string(evs[0].Payload) == "" || string(evs[0].Payload) == `{"authorization":"Bearer secret","k":"v"}` {
		t.Fatalf("secret leaked in event payload: %s", evs[0].Payload)
	}
}

func TestEventRecorderMergeRemapsParentAndKeepsMonotonic(t *testing.T) {
	t0 := time.Now().UTC()
	rec := NewEventRecorder("run-1", t0)
	rec.list = []domain.Event{
		{Sequence: 1, Component: "driver", Type: "a", OccurredAt: t0},
		{Sequence: 2, Component: "driver", Type: "b", ParentEventID: 1, OccurredAt: t0.Add(20 * time.Millisecond)},
	}
	rec.Merge([]domain.Event{
		{Sequence: 1, Component: "payment_proxy", Type: "p", OccurredAt: t0.Add(10 * time.Millisecond)},
	})
	evs := rec.Events()
	if len(evs) != 3 {
		t.Fatalf("expected 3 events, got %d", len(evs))
	}
	if evs[2].Type != "b" || evs[2].ParentEventID != 1 {
		t.Fatalf("expected parent_event_id preserved as 1, got %+v", evs[2])
	}
	if evs[1].OffsetNS < evs[0].OffsetNS || evs[2].OffsetNS < evs[1].OffsetNS {
		t.Fatalf("offsets not monotonic after merge: %+v", evs)
	}
}

func TestValidateExecutionSupportRejectsUnsupported(t *testing.T) {
	httpCfg := &config.Config{Scenario: config.Scenario{Name: "hp", Type: "crash", Fault: &config.FaultSpec{Component: "http_proxy", Event: "before_request", Action: "close_connection", Occurrence: 1}}}
	if err := ValidateExecutionSupport(httpCfg); err == nil || !strings.Contains(err.Error(), "http_proxy") {
		t.Fatalf("expected rejection for http_proxy, got %v", err)
	}
	pgBadCfg := &config.Config{Scenario: config.Scenario{Name: "pgbad", Type: "crash", Fault: &config.FaultSpec{Component: "postgres_proxy", Event: "before_request", Action: "close_connection", Occurrence: 1}}}
	if err := ValidateExecutionSupport(pgBadCfg); err == nil {
		t.Fatal("expected rejection for invalid postgres_proxy event")
	}
	appBadCfg := &config.Config{Scenario: config.Scenario{Name: "ab", Type: "crash", Fault: &config.FaultSpec{Component: "app_container", Event: "during_shutdown", Action: "send_sigterm", Occurrence: 1}}}
	if err := ValidateExecutionSupport(appBadCfg); err == nil {
		t.Fatal("expected rejection for app_container on crash scenario")
	}
	_, err := Execute(context.Background(), httpCfg, Options{FaultlineVersion: "test"})
	if err == nil {
		t.Fatal("expected Execute to fail fast on unsupported config")
	}
}

func TestValidateExecutionSupportAcceptsDeployAndRejectsOverrides(t *testing.T) {
	for _, path := range []string{
		"../../configs/examples/deploy-sigterm-graceful.yaml",
		"../../configs/examples/deploy-sigterm-buggy.yaml",
		"../../configs/examples/deploy-sigkill.yaml",
	} {
		depCfg, err := config.LoadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := ValidateExecutionSupport(depCfg); err != nil {
			t.Fatalf("expected %s to be supported in Phase 8, got %v", path, err)
		}
	}
	depCfg, _ := config.LoadFile("../../configs/examples/deploy-sigterm-graceful.yaml")
	if _, err := Execute(context.Background(), depCfg, Options{RepeatCount: 2}); err == nil {
		t.Fatal("expected rejection for --repeat > 1 on deploy scenario")
	}
	if _, err := Execute(context.Background(), depCfg, Options{RequestsOverride: []replay.ReplayRequest{}}); err == nil {
		t.Fatal("expected rejection for RequestsOverride on deploy scenario")
	}
	depCfg.Scenario.Recovery = &config.Recovery{RetrySameRequest: true, MaxRetries: 1}
	if err := ValidateExecutionSupport(depCfg); err == nil {
		t.Fatal("expected rejection for retry_same_request on deploy scenario")
	}
}

func TestValidateExecutionSupportAcceptsPostgresProxyExamples(t *testing.T) {
	for _, path := range []string{
		"../../configs/examples/commit-ack-dropped.yaml",
		"../../configs/examples/before-commit-dropped.yaml",
	} {
		pgCfg, err := config.LoadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := ValidateExecutionSupport(pgCfg); err != nil {
			t.Fatalf("expected %s to be supported in Phase 6, got %v", path, err)
		}
	}
	c06Cfg, _ := config.LoadFile("../../configs/examples/commit-ack-dropped.yaml")
	rule := buildPostgresRule(c06Cfg)
	if rule.Action != "hold_for_trigger" || rule.HoldTimeout == "" {
		t.Fatalf("expected kill_application translated to hold_for_trigger with timeout, got %+v", rule)
	}
}

func TestValidateExecutionSupportAcceptsDuplicate(t *testing.T) {
	for _, path := range []string{
		"../../configs/examples/duplicate-checkout.yaml",
		"../../configs/examples/concurrent-last-item.yaml",
	} {
		dupCfg, err := config.LoadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := ValidateExecutionSupport(dupCfg); err != nil {
			t.Fatalf("expected %s to be supported in Phase 5, got %v", path, err)
		}
	}
}

func TestValidateExecutionSupportRejectsInvalidDuplicateCombos(t *testing.T) {
	cases := []struct {
		name string
		cfg  *config.Config
	}{
		{
			name: "nil concurrency",
			cfg:  &config.Config{Scenario: config.Scenario{Name: "d", Type: "duplicate"}},
		},
		{
			name: "zero requests",
			cfg:  &config.Config{Scenario: config.Scenario{Name: "d", Type: "duplicate", Concurrency: &config.Concurrency{Requests: 0, Workers: 1}}},
		},
		{
			name: "workers exceed requests",
			cfg:  &config.Config{Scenario: config.Scenario{Name: "d", Type: "duplicate", Concurrency: &config.Concurrency{Requests: 2, Workers: 5}}},
		},
		{
			name: "duplicate with lifecycle fault",
			cfg: &config.Config{Scenario: config.Scenario{
				Name:        "d",
				Type:        "duplicate",
				Concurrency: &config.Concurrency{Requests: 5, Workers: 5},
				Fault:       &config.FaultSpec{Component: "payment_proxy", Event: "response_received", Action: "kill_application", Occurrence: 1},
			}},
		},
		{
			name: "duplicate with retry_same_request",
			cfg: &config.Config{Scenario: config.Scenario{
				Name:        "d",
				Type:        "duplicate",
				Concurrency: &config.Concurrency{Requests: 5, Workers: 5},
				Recovery:    &config.Recovery{RetrySameRequest: true, MaxRetries: 1},
			}},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if err := ValidateExecutionSupport(tc.cfg); err == nil {
				t.Fatalf("expected rejection for %s", tc.name)
			}
		})
	}
}

func TestBuildDuplicateItemsCaseInsensitiveKey(t *testing.T) {
	cfg := &config.Config{
		Scenario: config.Scenario{
			Concurrency: &config.Concurrency{Requests: 3, Workers: 3},
			Request: config.RequestSpec{
				Method:  "POST",
				Path:    "/checkout",
				Headers: map[string]string{"idempotency-key": "same-{{run_id}}"},
			},
		},
	}
	items, expected, err := buildDuplicateItems(cfg, "http://app", "run-9")
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 3 || expected != 1 {
		t.Fatalf("expected 3 items and 1 distinct checkout key, got len=%d expected=%d", len(items), expected)
	}
}

func TestFinalizeReportArtifactWriteFailureForcesErrorExitCode(t *testing.T) {
	dir := t.TempDir()
	blocker := filepath.Join(dir, "not-a-dir")
	if err := os.WriteFile(blocker, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg := &config.Config{
		Version: "1",
		Project: config.Project{Name: "p", Application: config.Application{Image: "img"}},
		Scenario: config.Scenario{
			Name:    "s",
			Type:    "smoke",
			Request: config.RequestSpec{Method: "POST", Path: "/checkout"},
		},
	}
	rep := &domain.RunReport{
		SchemaVersion: "1",
		RunID:         "run-art-fail",
		Verdict:       domain.VerdictPass,
		ExitCode:      domain.ExitPass,
	}
	rec := NewEventRecorder(rep.RunID, time.Now())
	got, err := finalizeReport(context.Background(), cfg, rep, rec, Options{
		OutDir:        blocker,
		KeepArtifacts: true,
	}, "", nil)
	if err == nil {
		t.Fatal("expected artifact write error")
	}
	if got.Verdict != domain.VerdictError || got.ExitCode != domain.ExitInfraError {
		t.Fatalf("expected ERROR/exit %d on artifact write failure, got %s/%d", domain.ExitInfraError, got.Verdict, got.ExitCode)
	}
}

func TestExecuteRejectsRepeatWithRetrySameRequest(t *testing.T) {
	cfg, err := config.LoadFile("../../configs/examples/crash-after-payment.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Execute(context.Background(), cfg, Options{RepeatCount: 2}); err == nil {
		t.Fatal("expected rejection for --repeat > 1 with retry_same_request")
	}
}

func TestBuildDuplicateItemsFromReplaySkipsRedactedHeaders(t *testing.T) {
	cfg := &config.Config{
		Scenario: config.Scenario{
			Type:        "duplicate",
			Concurrency: &config.Concurrency{Requests: 10, Workers: 10, UseBarrier: true},
			Request:     config.RequestSpec{Method: "POST", Path: "/checkout"},
		},
	}
	reqs := []replay.ReplayRequest{
		{
			Index:          1,
			CorrelationID:  "dup-1",
			IdempotencyKey: "dup-1",
			Headers: map[string]string{
				"Authorization":   telemetry.RedactedValue,
				"Idempotency-Key": "dup-1",
				"X-Trace":         "ok",
			},
		},
		{
			Index:          2,
			CorrelationID:  "dup-1",
			IdempotencyKey: "dup-1",
			Headers:        map[string]string{"Authorization": telemetry.RedactedValue},
		},
	}
	items, distinct, workers, err := buildDuplicateItemsFromReplay(cfg, "http://app", "run-r", reqs)
	if err != nil {
		t.Fatal(err)
	}
	if len(items) != 2 || distinct != 1 || workers != 2 {
		t.Fatalf("unexpected replay build result: len=%d distinct=%d workers=%d", len(items), distinct, workers)
	}
	for _, it := range items {
		if _, leaked := it.Headers["Authorization"]; leaked {
			t.Fatalf("literal [REDACTED] Authorization header must not be sent: %+v", it.Headers)
		}
		if it.Headers["Idempotency-Key"] != "dup-1" {
			t.Fatalf("expected Idempotency-Key restored, got %+v", it.Headers)
		}
	}
}

func TestValidateExecutionSupportAcceptsCrashLifecycleAndTranslates(t *testing.T) {
	crashCfg, err := config.LoadFile("../../configs/examples/crash-after-payment.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if err := ValidateExecutionSupport(crashCfg); err != nil {
		t.Fatalf("expected crash-after-payment.yaml to be supported in Phase 4, got %v", err)
	}
	rule := buildPaymentRule(crashCfg)
	if rule.Action != "hold_for_trigger" || rule.HoldTimeout == "" {
		t.Fatalf("expected kill_application translated to hold_for_trigger with timeout, got %+v", rule)
	}
}

func TestEventRecorderConcurrentSafety(t *testing.T) {
	rec := NewEventRecorder("run-race", time.Now())
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 50; i++ {
				rec.Record("worker", "tick", "c1", map[string]any{"g": id, "i": i})
				if i%10 == 0 {
					_ = rec.Events()
				}
			}
		}(g)
	}
	wg.Wait()
	if got := len(rec.Events()); got != 400 {
		t.Fatalf("expected 400 events, got %d", got)
	}
}

func TestExecuteRejectsEmptyNonNilRequestsOverride(t *testing.T) {
	cfg, err := config.LoadFile("../../configs/examples/basic-checkout.yaml")
	if err != nil {
		t.Fatal(err)
	}
	_, err = Execute(context.Background(), cfg, Options{RequestsOverride: []replay.ReplayRequest{}})
	if err == nil || !strings.Contains(err.Error(), "requests override") {
		t.Fatalf("expected empty non-nil RequestsOverride rejection, got %v", err)
	}
}

func TestBuildDuplicateItemsFromReplayRejectsSSRFPath(t *testing.T) {
	cfg := &config.Config{
		Scenario: config.Scenario{
			Type:        "duplicate",
			Concurrency: &config.Concurrency{Requests: 2, Workers: 2},
			Request:     config.RequestSpec{Method: "POST", Path: "/checkout"},
		},
	}
	_, _, _, err := buildDuplicateItemsFromReplay(cfg, "http://app", "run-ssrf", []replay.ReplayRequest{
		{Index: 1, Method: "POST", Path: "@evil.example/hook"},
	})
	if err == nil {
		t.Fatal("expected SSRF path rejection in buildDuplicateItemsFromReplay")
	}
}

func TestBuildReplayHeadersSkipsPartialRedactedDSN(t *testing.T) {
	got := buildReplayHeaders(replay.ReplayRequest{
		IdempotencyKey: "k-" + telemetry.RedactedValue,
		Headers: map[string]string{
			"X-DSN":   "postgres://u:" + telemetry.RedactedValue + "@db/app",
			"X-Valid": "ok",
		},
	})
	if _, leaked := got["X-DSN"]; leaked {
		t.Fatalf("partial redacted DSN header must be skipped: %+v", got)
	}
	if _, leaked := got["Idempotency-Key"]; leaked {
		t.Fatalf("partial redacted Idempotency-Key must not be restored: %+v", got)
	}
	if got["X-Valid"] != "ok" {
		t.Fatalf("expected valid header preserved, got %+v", got)
	}
}

func TestEventRecorderMergeGuardsZeroAndKeepsLocalMonotonic(t *testing.T) {
	t0 := time.Now().UTC()
	rec := NewEventRecorder("run-zero", t0)
	// Simulate wall-clock jumping backward on local event 2 while OffsetNS stays monotonic.
	rec.list = []domain.Event{
		{Sequence: 1, Component: "driver", Type: "a", OffsetNS: 1_000_000, OccurredAt: t0.Add(10 * time.Millisecond)},
		{Sequence: 2, Component: "driver", Type: "b", OffsetNS: 2_000_000, OccurredAt: t0.Add(-10 * time.Millisecond)},
	}
	rec.Merge([]domain.Event{
		{Sequence: 1, Component: "proxy", Type: "zero_ts"},
	})
	evs := rec.Events()
	if len(evs) != 3 {
		t.Fatalf("expected 3 events, got %d", len(evs))
	}
	for i, ev := range evs {
		if ev.OccurredAt.IsZero() {
			t.Fatalf("event %d has zero OccurredAt after merge: %+v", i, ev)
		}
		if i > 0 && ev.OffsetNS < evs[i-1].OffsetNS {
			t.Fatalf("offsets not monotonic at %d: %+v", i, evs)
		}
	}
	idxA, idxB := -1, -1
	for i, ev := range evs {
		if ev.Type == "a" {
			idxA = i
		}
		if ev.Type == "b" {
			idxB = i
		}
	}
	if idxA >= idxB {
		t.Fatalf("local monotonic order violated (a=%d b=%d): %+v", idxA, idxB, evs)
	}
}

func TestBuildDuplicateItemsFromReplayRejectsBadMethodAndTransportHeader(t *testing.T) {
	cfg := &config.Config{
		Scenario: config.Scenario{
			Type:        "duplicate",
			Concurrency: &config.Concurrency{Requests: 2, Workers: 2},
			Request:     config.RequestSpec{Method: "POST", Path: "/checkout"},
		},
	}
	if _, _, _, err := buildDuplicateItemsFromReplay(cfg, "http://app", "r1", []replay.ReplayRequest{
		{Index: 1, Method: "TRACE", Path: "/checkout"},
	}); err == nil {
		t.Fatal("expected invalid replay method rejection")
	}
	if _, _, _, err := buildDuplicateItemsFromReplay(cfg, "http://app", "r1", []replay.ReplayRequest{
		{Index: 1, Method: "POST", Path: "/checkout", Headers: map[string]string{"Host": "evil.example"}},
	}); err == nil {
		t.Fatal("expected forbidden transport header rejection")
	}
	if _, _, _, err := buildDuplicateItemsFromReplay(cfg, "http://app", "r1", []replay.ReplayRequest{
		{Index: 1, Method: "POST", Path: "/checkout", Headers: map[string]string{"X-Test": "a\r\nb"}},
	}); err == nil {
		t.Fatal("expected CRLF header rejection")
	}
}
