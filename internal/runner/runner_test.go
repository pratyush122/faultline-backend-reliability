package runner

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pratyush122/faultline-backend-reliability/internal/config"
	"github.com/pratyush122/faultline-backend-reliability/internal/domain"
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
	deployCfg := &config.Config{Scenario: config.Scenario{Name: "dep", Type: "deploy"}}
	if err := ValidateExecutionSupport(deployCfg); err == nil || !strings.Contains(err.Error(), "deploy") {
		t.Fatalf("expected rejection for deploy scenario type, got %v", err)
	}
	pgCfg := &config.Config{Scenario: config.Scenario{Name: "pg", Type: "crash", Fault: &config.FaultSpec{Component: "postgres_proxy", Event: "before_commit", Action: "close_connection", Occurrence: 1}}}
	if err := ValidateExecutionSupport(pgCfg); err == nil || !strings.Contains(err.Error(), "postgres_proxy") {
		t.Fatalf("expected rejection for postgres_proxy, got %v", err)
	}
	_, err := Execute(context.Background(), deployCfg, Options{FaultlineVersion: "test"})
	if err == nil {
		t.Fatal("expected Execute to fail fast on unsupported config")
	}
}

func TestValidateExecutionSupportAcceptsDuplicate(t *testing.T) {
	dupCfg, err := config.LoadFile("../../configs/examples/duplicate-checkout.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if err := ValidateExecutionSupport(dupCfg); err != nil {
		t.Fatalf("expected duplicate-checkout.yaml to be supported in Phase 5, got %v", err)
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
