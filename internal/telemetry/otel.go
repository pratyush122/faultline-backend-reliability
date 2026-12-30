package telemetry

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net/http"
	"os"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/pratyush122/faultline-backend-reliability/internal/domain"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
)

const DefaultTracerName = "github.com/pratyush122/faultline-backend-reliability"

// InitTracer configures the global OpenTelemetry TracerProvider when
// OTEL_EXPORTER_OTLP_ENDPOINT (or OTEL_EXPORTER_OTLP_TRACES_ENDPOINT) is set.
// When unset, it returns a no-op shutdown function and enabled=false with zero overhead.
func InitTracer(ctx context.Context, serviceName, version string) (shutdown func(context.Context) error, enabled bool, err error) {
	noop := func(context.Context) error { return nil }
	endpoint := strings.TrimSpace(os.Getenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT"))
	if endpoint == "" {
		endpoint = strings.TrimSpace(os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT"))
	}
	if endpoint == "" {
		return noop, false, nil
	}

	if override := strings.TrimSpace(os.Getenv("OTEL_SERVICE_NAME")); override != "" {
		serviceName = override
	}
	if serviceName == "" {
		serviceName = "faultline"
	}

	exp, err := otlptracehttp.New(ctx)
	if err != nil {
		return noop, false, fmt.Errorf("create OTLP HTTP trace exporter: %w", err)
	}

	res, err := resource.New(ctx,
		resource.WithAttributes(
			attribute.String("service.name", serviceName),
			attribute.String("service.version", version),
		),
	)
	if err != nil {
		_ = exp.Shutdown(ctx)
		return noop, false, fmt.Errorf("build OTel resource: %w", err)
	}

	tp := sdktrace.NewTracerProvider(
		sdktrace.WithBatcher(exp),
		sdktrace.WithResource(res),
	)
	otel.SetTracerProvider(tp)
	otel.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator(
		propagation.TraceContext{},
		propagation.Baggage{},
	))
	return func(shutCtx context.Context) error {
		return tp.Shutdown(shutCtx)
	}, true, nil
}

// StartSpan starts a span using the global TracerProvider (no-op if tracing is disabled).
func StartSpan(ctx context.Context, name string, opts ...trace.SpanStartOption) (context.Context, trace.Span) {
	return otel.Tracer(DefaultTracerName).Start(ctx, name, opts...)
}

// InjectTraceHeaders injects W3C traceparent/tracestate headers into outbound HTTP requests.
func InjectTraceHeaders(ctx context.Context, req *http.Request) {
	if req == nil || !trace.SpanContextFromContext(ctx).IsValid() {
		return
	}
	otel.GetTextMapPropagator().Inject(ctx, propagation.HeaderCarrier(req.Header))
}

// EmitEventSpans converts Faultline's monotonic timeline events (driver, HTTP/payment proxy,
// PostgreSQL wire proxy, fault-engine, and invariant checker) into linked child spans under ctx.
// Exporting from the host preserves internal: true sandbox network isolation while producing
// a complete end-to-end waterfall in Tempo or any OTLP collector.
func EmitEventSpans(ctx context.Context, events []domain.Event) {
	if len(events) == 0 || !trace.SpanContextFromContext(ctx).IsValid() {
		return
	}
	const maxSpanDuration = 24 * time.Hour
	tracer := otel.Tracer(DefaultTracerName)
	for _, ev := range events {
		ts := ev.OccurredAt
		if ts.IsZero() {
			ts = time.Now().UTC()
		}
		var payloadAttrs []attribute.KeyValue
		var dur time.Duration
		hasDur := false
		if len(ev.Payload) > 0 {
			var payload map[string]any
			if err := json.Unmarshal(ev.Payload, &payload); err == nil {
				for k, v := range payload {
					if IsSensitiveKey(k) {
						continue
					}
					switch val := v.(type) {
					case string:
						redacted := truncateUTF8Bytes(RedactDSN(val), 256)
						payloadAttrs = append(payloadAttrs, attribute.String("faultline.payload."+k, redacted))
					case bool:
						payloadAttrs = append(payloadAttrs, attribute.Bool("faultline.payload."+k, val))
					case float64:
						payloadAttrs = append(payloadAttrs, attribute.Float64("faultline.payload."+k, val))
						if k == "duration_ms" && val > 0 && !math.IsNaN(val) && !math.IsInf(val, 0) {
							ns := val * float64(time.Millisecond)
							if ns > float64(maxSpanDuration) {
								dur = maxSpanDuration
							} else {
								dur = time.Duration(ns)
							}
							if dur > 0 {
								hasDur = true
							}
						}
					}
				}
			}
		}

		startTS := ts
		endTS := ts.Add(time.Millisecond)
		if hasDur {
			if ev.Type == "response_received" || ev.Type == "request_error" {
				startTS = ts.Add(-dur)
				endTS = ts
			} else {
				startTS = ts
				endTS = ts.Add(dur)
			}
		}

		kind := trace.SpanKindInternal
		if ev.Component == "driver" {
			kind = trace.SpanKindClient
		}
		spanName := fmt.Sprintf("%s.%s", sanitizeSpanSegment(ev.Component), sanitizeSpanSegment(ev.Type))
		_, span := tracer.Start(ctx, spanName,
			trace.WithTimestamp(startTS),
			trace.WithSpanKind(kind),
		)

		attrs := []attribute.KeyValue{
			attribute.String("faultline.run_id", ev.RunID),
			attribute.String("faultline.component", ev.Component),
			attribute.String("faultline.event_type", ev.Type),
			attribute.Int64("faultline.sequence", int64(ev.Sequence)),
			attribute.Int64("faultline.offset_ns", ev.OffsetNS),
		}
		if ev.CorrelationID != "" {
			attrs = append(attrs, attribute.String("faultline.correlation_id", RedactDSN(ev.CorrelationID)))
		}
		if ev.ParentEventID > 0 {
			attrs = append(attrs, attribute.Int64("faultline.parent_sequence", int64(ev.ParentEventID)))
		}
		attrs = append(attrs, payloadAttrs...)
		span.SetAttributes(attrs...)
		if ev.Type == "fault_triggered" || strings.HasSuffix(ev.Type, "_failed") || ev.Type == "request_error" {
			span.SetStatus(codes.Error, ev.Type)
		} else {
			span.SetStatus(codes.Ok, "")
		}
		span.End(trace.WithTimestamp(endTS))
	}
}

// WrapHTTPTraceMiddleware extracts inbound W3C trace context and wraps API requests in a server span.
func WrapHTTPTraceMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/health/live" || r.URL.Path == "/health/ready" {
			next.ServeHTTP(w, r)
			return
		}
		ctx := otel.GetTextMapPropagator().Extract(r.Context(), propagation.HeaderCarrier(r.Header))
		ctx, span := StartSpan(ctx, "http "+r.Method, trace.WithSpanKind(trace.SpanKindServer))
		defer span.End()

		span.SetAttributes(
			attribute.String("http.request.method", r.Method),
			attribute.String("url.path", SanitizePath(r.URL.Path)),
		)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

func sanitizeSpanSegment(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return "unknown"
	}
	return truncateUTF8Bytes(s, 64)
}

func truncateUTF8Bytes(s string, maxBytes int) string {
	if maxBytes <= 0 {
		return ""
	}
	if len(s) <= maxBytes {
		return s
	}
	end := maxBytes
	for end > 0 && !utf8.RuneStart(s[end]) {
		end--
	}
	return s[:end]
}

// RecordSpanError marks a span as failed with a redacted error description.
func RecordSpanError(span trace.Span, err error) {
	if span == nil || err == nil {
		return
	}
	msg := SafeError(err)
	span.RecordError(errors.New(msg))
	span.SetStatus(codes.Error, msg)
}
