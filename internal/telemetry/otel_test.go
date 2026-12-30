package telemetry

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/pratyush122/faultline-backend-reliability/internal/domain"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

func TestInitTracerDisabledWhenUnset(t *testing.T) {
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "")
	t.Setenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT", "")

	shutdown, enabled, err := InitTracer(context.Background(), "faultline-test", "1.1.0")
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if enabled {
		t.Fatal("expected tracing disabled when OTLP endpoint is unset")
	}
	if err := shutdown(context.Background()); err != nil {
		t.Fatalf("noop shutdown failed: %v", err)
	}
}

func TestEmitEventSpansLinksRunAndRedactsSecrets(t *testing.T) {
	exp := tracetest.NewInMemoryExporter()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exp))
	prevTP := otel.GetTracerProvider()
	prevProp := otel.GetTextMapPropagator()
	otel.SetTracerProvider(tp)
	otel.SetTextMapPropagator(propagation.TraceContext{})
	defer func() {
		_ = tp.Shutdown(context.Background())
		otel.SetTracerProvider(prevTP)
		otel.SetTextMapPropagator(prevProp)
	}()

	ctx, root := StartSpan(context.Background(), "faultline.run")
	req := httptest.NewRequest(http.MethodPost, "http://127.0.0.1:8000/checkout", nil)
	InjectTraceHeaders(ctx, req)
	if !strings.HasPrefix(req.Header.Get("Traceparent"), "00-") {
		t.Fatalf("expected W3C traceparent header, got %q", req.Header.Get("Traceparent"))
	}

	now := time.Now().UTC()
	EmitEventSpans(ctx, []domain.Event{
		{
			RunID:         "run-abc",
			Sequence:      1,
			Component:     "driver",
			Type:          "request_sent",
			CorrelationID: "checkout-1",
			OffsetNS:      0,
			OccurredAt:    now,
			Payload:       json.RawMessage(`{"method":"POST","authorization":"Bearer supersecret","note":"postgresql://u:pw@db/app"}`),
		},
		{
			RunID:         "run-abc",
			Sequence:      2,
			Component:     "payment_proxy",
			Type:          "fault_triggered",
			CorrelationID: "checkout-1",
			OffsetNS:      5_000_000,
			OccurredAt:    now.Add(5 * time.Millisecond),
			Payload:       json.RawMessage(`{"action":"kill_application","status":201}`),
		},
		{
			RunID:         "run-abc",
			Sequence:      3,
			Component:     "postgres_proxy",
			Type:          "fault_triggered",
			CorrelationID: "checkout-1",
			OffsetNS:      8_000_000,
			OccurredAt:    now.Add(8 * time.Millisecond),
			Payload:       json.RawMessage(`{"boundary":"after_commit_before_ack"}`),
		},
	})
	root.End()

	spans := exp.GetSpans()
	if len(spans) != 4 {
		t.Fatalf("got %d spans, want 4 (root + 3 events)", len(spans))
	}
	rootTraceID := spans[3].SpanContext.TraceID()
	for _, s := range spans {
		if s.SpanContext.TraceID() != rootTraceID {
			t.Fatalf("span %q has mismatched trace ID", s.Name)
		}
		for _, a := range s.Attributes {
			if strings.Contains(string(a.Key), "authorization") {
				t.Fatalf("sensitive attribute key leaked: %s", a.Key)
			}
			if strings.Contains(a.Value.AsString(), "supersecret") || strings.Contains(a.Value.AsString(), ":pw@") {
				t.Fatalf("secret leaked in attribute %s=%s", a.Key, a.Value.AsString())
			}
		}
	}
}

func TestEmitEventSpansRedactBeforeTruncateAndTimingWindow(t *testing.T) {
	exp := tracetest.NewInMemoryExporter()
	tp := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exp))
	prevTP := otel.GetTracerProvider()
	otel.SetTracerProvider(tp)
	defer func() {
		_ = tp.Shutdown(context.Background())
		otel.SetTracerProvider(prevTP)
	}()

	ctx, root := StartSpan(context.Background(), "root")
	longMsg := strings.Repeat("é", 120) + " postgres://app:my_hidden_pass@db:5432/orders"
	ts := time.Date(2026, 12, 30, 12, 0, 10, 0, time.UTC)

	EmitEventSpans(ctx, []domain.Event{
		{
			RunID:      "r1",
			Sequence:   1,
			Component:  "driver",
			Type:       "response_received",
			OccurredAt: ts,
			Payload:    json.RawMessage(`{"duration_ms":25.5,"detail":` + mustJSONString(longMsg) + `}`),
		},
		{
			RunID:      "r1",
			Sequence:   2,
			Component:  "driver",
			Type:       "request_error",
			OccurredAt: ts,
			Payload:    json.RawMessage(`{"duration_ms":0.5}`),
		},
		{
			RunID:      "r1",
			Sequence:   3,
			Component:  "runner",
			Type:       "step_done",
			OccurredAt: ts,
			Payload:    json.RawMessage(`{"duration_ms":1e30}`),
		},
	})
	root.End()

	spans := exp.GetSpans()
	if len(spans) != 4 {
		t.Fatalf("got %d spans, want 4", len(spans))
	}
	byName := make(map[string]tracetest.SpanStub, len(spans))
	for _, s := range spans {
		byName[s.Name] = s
	}

	resp := byName["driver.response_received"]
	if !resp.EndTime.Equal(ts) || !resp.StartTime.Equal(ts.Add(-25500*time.Microsecond)) {
		t.Fatalf("response_received window got [%v, %v], want [%v, %v]", resp.StartTime, resp.EndTime, ts.Add(-25500*time.Microsecond), ts)
	}
	for _, a := range resp.Attributes {
		if a.Key == "faultline.payload.detail" {
			val := a.Value.AsString()
			if !utf8.ValidString(val) {
				t.Fatalf("detail attribute has invalid UTF-8: %q", val)
			}
			if strings.Contains(val, "my_hidden_pass") {
				t.Fatalf("DSN password leaked across truncation boundary: %q", val)
			}
		}
	}

	reqErr := byName["driver.request_error"]
	if !reqErr.EndTime.Equal(ts) || !reqErr.StartTime.Equal(ts.Add(-500*time.Microsecond)) {
		t.Fatalf("request_error sub-ms window got [%v, %v], want [%v, %v]", reqErr.StartTime, reqErr.EndTime, ts.Add(-500*time.Microsecond), ts)
	}
	if reqErr.Status.Code != codes.Error {
		t.Fatalf("expected error status on request_error, got %v", reqErr.Status)
	}

	huge := byName["runner.step_done"]
	if huge.EndTime.Sub(huge.StartTime) != 24*time.Hour {
		t.Fatalf("expected overflow duration clamped to 24h, got %v", huge.EndTime.Sub(huge.StartTime))
	}
}

func mustJSONString(s string) string {
	b, _ := json.Marshal(s)
	return string(b)
}
