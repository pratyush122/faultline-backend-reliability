package runner

import (
	"testing"
	"time"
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
