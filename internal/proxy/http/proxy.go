package httpproxy

import (
	"bytes"
	"context"
	crand "crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	mrand "math/rand/v2"
	"net"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/pratyush122/faultline-backend-reliability/internal/domain"
	"github.com/pratyush122/faultline-backend-reliability/internal/telemetry"
)

const (
	DefaultMaxBodyBytes = 1 << 20 // 1 MiB
	MaxDelayDuration    = 60 * time.Second
	CorrelationHeader   = "X-Faultline-Correlation-ID"
)

// FaultMatch specifies optional HTTP predicates for matching a fault rule.
type FaultMatch struct {
	Method      string `json:"method,omitempty"`
	Path        string `json:"path,omitempty"`
	Status      int    `json:"status,omitempty"`
	HeaderKey   string `json:"header_key,omitempty"`
	HeaderValue string `json:"header_value,omitempty"`
}

// FaultRule defines a deterministic or seeded-probabilistic HTTP fault injection rule.
type FaultRule struct {
	ID          string     `json:"id,omitempty"`
	Component   string     `json:"component,omitempty"`
	Event       string     `json:"event"`
	Match       FaultMatch `json:"match"`
	Action      string     `json:"action"`
	Occurrence  int        `json:"occurrence"`
	Delay       string     `json:"delay,omitempty"`
	HTTPStatus  int        `json:"http_status,omitempty"`
	Probability float64    `json:"probability,omitempty"` // 0 or 1 means always when occurrence matches.
}

// Validate checks rule fields, action enums, and bounded delays/statuses.
func (r *FaultRule) Validate() error {
	switch r.Event {
	case "before_request", "request_received", "before_response", "response_received":
	default:
		return fmt.Errorf("unsupported http proxy event %q", r.Event)
	}
	switch r.Action {
	case "delay_response", "drop_response", "close_connection", "synthetic_http_error", "notify_only":
	default:
		return fmt.Errorf("unsupported http proxy action %q", r.Action)
	}
	if r.Occurrence <= 0 {
		return errors.New("occurrence must be >= 1")
	}
	if r.Action == "delay_response" {
		d, err := time.ParseDuration(r.Delay)
		if err != nil || d <= 0 || d > MaxDelayDuration {
			return fmt.Errorf("delay must be in (0, %s], got %q", MaxDelayDuration, r.Delay)
		}
	}
	if r.Action == "synthetic_http_error" {
		switch r.HTTPStatus {
		case 429, 500, 502, 503, 504:
		default:
			return fmt.Errorf("unsupported synthetic http_status %d", r.HTTPStatus)
		}
	}
	if r.Probability < 0 || r.Probability > 1 {
		return fmt.Errorf("probability must be in [0, 1], got %v", r.Probability)
	}
	if r.Match.Path != "" && !strings.HasPrefix(r.Match.Path, "/") {
		return fmt.Errorf("match.path must start with '/': %q", r.Match.Path)
	}
	return nil
}

// Stats reports proxy traffic and fault-injection counts.
type Stats struct {
	ForwardedRequests int `json:"forwarded_requests"`
	MatchedEvents     int `json:"matched_events"`
	TriggeredFaults   int `json:"triggered_faults"`
}

// FaultHook is invoked synchronously when a rule matches (used by Phase 4 crash controller).
type FaultHook func(ctx context.Context, rule FaultRule, event domain.Event)

// Options configures a fault-injecting HTTP reverse proxy.
type Options struct {
	RunID        string
	Component    string
	Upstream     *url.URL
	Seed         int64
	Timeout      time.Duration
	MaxBodyBytes int64
	Rules        []FaultRule
	Hook         FaultHook
	StartTime    time.Time
}

// Proxy forwards HTTP traffic to Upstream while observing events and injecting configured faults.
// Keep ControlHandler() bound strictly to an internal management listener, never the target app network.
type Proxy struct {
	runID        string
	component    string
	upstream     *url.URL
	client       *http.Client
	maxBodyBytes int64
	hook         FaultHook
	start        time.Time

	mu      sync.Mutex
	rules   []FaultRule
	hits    []int
	rng     *mrand.Rand
	seq     uint64
	events  []domain.Event
	stats   Stats
}

// New constructs a validated HTTP fault proxy.
func New(opts Options) (*Proxy, error) {
	if opts.Upstream == nil || (opts.Upstream.Scheme != "http" && opts.Upstream.Scheme != "https") {
		return nil, errors.New("upstream must be a valid http or https URL")
	}
	for i := range opts.Rules {
		if err := opts.Rules[i].Validate(); err != nil {
			return nil, fmt.Errorf("rule %d: %w", i, err)
		}
	}
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = 30 * time.Second
	}
	maxBody := opts.MaxBodyBytes
	if maxBody <= 0 {
		maxBody = DefaultMaxBodyBytes
	}
	component := opts.Component
	if component == "" {
		component = "http_proxy"
	}
	start := opts.StartTime
	if start.IsZero() {
		start = time.Now()
	}
	seed := opts.Seed
	if seed == 0 {
		seed = 1
	}

	rulesCopy := make([]FaultRule, len(opts.Rules))
	copy(rulesCopy, opts.Rules)

	return &Proxy{
		runID:        opts.RunID,
		component:    component,
		upstream:     opts.Upstream,
		client:       &http.Client{Timeout: timeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
		maxBodyBytes: maxBody,
		hook:         opts.Hook,
		start:        start,
		rules:        rulesCopy,
		hits:         make([]int, len(rulesCopy)),
		rng:          mrand.New(mrand.NewPCG(uint64(seed), uint64(seed)^0x9e3779b97f4a7c15)),
	}, nil
}

// ServeHTTP handles data-plane proxied requests.
func (p *Proxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	corrID := correlationIDFor(r)
	reqHeaders := flattenHeaders(r.Header)

	bodyBytes, err := io.ReadAll(io.LimitReader(r.Body, p.maxBodyBytes+1))
	_ = r.Body.Close()
	if err != nil {
		http.Error(w, "failed reading request body", http.StatusBadRequest)
		return
	}
	if int64(len(bodyBytes)) > p.maxBodyBytes {
		http.Error(w, "request body exceeds configured limit", http.StatusRequestEntityTooLarge)
		return
	}

	p.record(corrID, "request_received", map[string]any{
		"method":  r.Method,
		"path":    r.URL.Path,
		"headers": telemetry.RedactHeaders(reqHeaders),
	})

	if rule, ok := p.matchAndTrigger("before_request", r.Method, r.URL.Path, 0, r.Header); ok {
		if p.applyFault(w, r, rule, corrID, 0) {
			return
		}
	}
	if rule, ok := p.matchAndTrigger("request_received", r.Method, r.URL.Path, 0, r.Header); ok {
		if p.applyFault(w, r, rule, corrID, 0) {
			return
		}
	}

	targetURL := *p.upstream
	targetURL.Path = singleJoiningSlash(p.upstream.Path, r.URL.Path)
	targetURL.RawQuery = r.URL.RawQuery

	upReq, err := http.NewRequestWithContext(r.Context(), r.Method, targetURL.String(), bytes.NewReader(bodyBytes))
	if err != nil {
		http.Error(w, "failed building upstream request", http.StatusBadGateway)
		return
	}
	copyHeaders(upReq.Header, r.Header)
	upReq.Header.Set(CorrelationHeader, corrID)

	reqStart := time.Now()
	upResp, err := p.client.Do(upReq)
	durMS := time.Since(reqStart).Milliseconds()
	if err != nil {
		p.record(corrID, "upstream_error", map[string]any{
			"method":      r.Method,
			"path":        r.URL.Path,
			"duration_ms": durMS,
			"error":       telemetry.SafeError(err),
		})
		http.Error(w, "upstream request failed", http.StatusBadGateway)
		return
	}
	defer upResp.Body.Close()

	respBody, err := io.ReadAll(io.LimitReader(upResp.Body, p.maxBodyBytes+1))
	if err != nil {
		http.Error(w, "failed reading upstream response", http.StatusBadGateway)
		return
	}
	if int64(len(respBody)) > p.maxBodyBytes {
		http.Error(w, "upstream response exceeds configured limit", http.StatusBadGateway)
		return
	}

	p.mu.Lock()
	p.stats.ForwardedRequests++
	p.mu.Unlock()

	p.record(corrID, "response_received", map[string]any{
		"method":      r.Method,
		"path":        r.URL.Path,
		"status":      upResp.StatusCode,
		"duration_ms": durMS,
		"headers":     telemetry.RedactHeaders(flattenHeaders(upResp.Header)),
	})

	if rule, ok := p.matchAndTrigger("response_received", r.Method, r.URL.Path, upResp.StatusCode, r.Header); ok {
		if p.applyFault(w, r, rule, corrID, upResp.StatusCode) {
			return
		}
	}
	if rule, ok := p.matchAndTrigger("before_response", r.Method, r.URL.Path, upResp.StatusCode, r.Header); ok {
		if p.applyFault(w, r, rule, corrID, upResp.StatusCode) {
			return
		}
	}

	copyHeaders(w.Header(), upResp.Header)
	w.Header().Set(CorrelationHeader, corrID)
	w.WriteHeader(upResp.StatusCode)
	_, _ = w.Write(respBody)
}

func (p *Proxy) matchAndTrigger(event, method, path string, status int, reqHeaders http.Header) (FaultRule, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()

	for i, rule := range p.rules {
		if rule.Component != "" && rule.Component != p.component {
			continue
		}
		if rule.Event != event {
			continue
		}
		if rule.Match.Method != "" && !strings.EqualFold(rule.Match.Method, method) {
			continue
		}
		if rule.Match.Path != "" && rule.Match.Path != path {
			continue
		}
		if rule.Match.Status != 0 && rule.Match.Status != status {
			continue
		}
		if rule.Match.HeaderKey != "" && reqHeaders.Get(rule.Match.HeaderKey) != rule.Match.HeaderValue {
			continue
		}

		p.hits[i]++
		p.stats.MatchedEvents++
		if p.hits[i] != rule.Occurrence {
			continue
		}
		if rule.Probability > 0 && rule.Probability < 1 && p.rng.Float64() >= rule.Probability {
			continue
		}
		p.stats.TriggeredFaults++
		return rule, true
	}
	return FaultRule{}, false
}

// applyFault executes the matched action. Returns true when response handling must stop.
func (p *Proxy) applyFault(w http.ResponseWriter, r *http.Request, rule FaultRule, corrID string, upstreamStatus int) bool {
	ev := p.record(corrID, "fault_triggered", map[string]any{
		"rule_id":         rule.ID,
		"event":           rule.Event,
		"action":          rule.Action,
		"occurrence":      rule.Occurrence,
		"method":          r.Method,
		"path":            r.URL.Path,
		"upstream_status": upstreamStatus,
		"http_status":     rule.HTTPStatus,
		"delay":           rule.Delay,
	})
	if p.hook != nil {
		p.hook(r.Context(), rule, ev)
	}

	switch rule.Action {
	case "notify_only":
		return false
	case "delay_response":
		d, err := time.ParseDuration(rule.Delay)
		if err != nil {
			return false
		}
		select {
		case <-r.Context().Done():
			return true
		case <-time.After(d):
			return false
		}
	case "synthetic_http_error":
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set(CorrelationHeader, corrID)
		w.WriteHeader(rule.HTTPStatus)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"error":  "faultline_injected_error",
			"status": rule.HTTPStatus,
		})
		return true
	case "drop_response", "close_connection":
		abruptClose(w)
		return true
	default:
		return false
	}
}

func abruptClose(w http.ResponseWriter) {
	hj, ok := w.(http.Hijacker)
	if !ok {
		panic(http.ErrAbortHandler)
	}
	conn, _, err := hj.Hijack()
	if err != nil {
		panic(http.ErrAbortHandler)
	}
	if tc, ok := conn.(*net.TCPConn); ok {
		_ = tc.SetLinger(0)
	}
	_ = conn.Close()
}

// ControlHandler exposes management endpoints strictly for Faultline's control network.
func (p *Proxy) ControlHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /health", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok", "component": p.component})
	})
	mux.HandleFunc("GET /events", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, p.Events())
	})
	mux.HandleFunc("GET /stats", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, p.Stats())
	})
	mux.HandleFunc("POST /rules", func(w http.ResponseWriter, r *http.Request) {
		var rules []FaultRule
		dec := json.NewDecoder(io.LimitReader(r.Body, DefaultMaxBodyBytes))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&rules); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		if err := p.SetRules(rules); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"armed": len(rules)})
	})
	mux.HandleFunc("DELETE /rules", func(w http.ResponseWriter, _ *http.Request) {
		_ = p.SetRules(nil)
		writeJSON(w, http.StatusOK, map[string]any{"armed": 0})
	})
	return mux
}

// SetRules validates and replaces active fault rules, resetting occurrence counters.
func (p *Proxy) SetRules(rules []FaultRule) error {
	for i := range rules {
		if err := rules[i].Validate(); err != nil {
			return fmt.Errorf("rule %d: %w", i, err)
		}
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.rules = make([]FaultRule, len(rules))
	copy(p.rules, rules)
	p.hits = make([]int, len(rules))
	return nil
}

// Events returns a copy of recorded monotonic proxy events.
func (p *Proxy) Events() []domain.Event {
	p.mu.Lock()
	defer p.mu.Unlock()
	out := make([]domain.Event, len(p.events))
	copy(out, p.events)
	return out
}

// Stats returns current forwarding and fault-injection metrics.
func (p *Proxy) Stats() Stats {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.stats
}

func (p *Proxy) record(corrID, eventType string, payload any) domain.Event {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.seq++
	var raw json.RawMessage
	if payload != nil {
		if b, err := json.Marshal(telemetry.RedactAny(payload)); err == nil {
			raw = b
		}
	}
	ev := domain.Event{
		RunID:         p.runID,
		Sequence:      p.seq,
		Component:     p.component,
		Type:          eventType,
		CorrelationID: corrID,
		OffsetNS:      time.Since(p.start).Nanoseconds(),
		OccurredAt:    time.Now().UTC(),
		Payload:       raw,
	}
	p.events = append(p.events, ev)
	return ev
}

var hopByHopHeaders = map[string]struct{}{
	"Connection":          {},
	"Keep-Alive":          {},
	"Proxy-Authenticate":  {},
	"Proxy-Authorization": {},
	"Te":                  {},
	"Trailer":             {},
	"Transfer-Encoding":   {},
	"Upgrade":             {},
	"Content-Length":      {},
}

func copyHeaders(dst, src http.Header) {
	for k, vals := range src {
		if _, skip := hopByHopHeaders[http.CanonicalHeaderKey(k)]; skip {
			continue
		}
		for _, v := range vals {
			dst.Add(k, v)
		}
	}
}

func flattenHeaders(h http.Header) map[string]string {
	out := make(map[string]string, len(h))
	for k, vals := range h {
		out[k] = strings.Join(vals, ", ")
	}
	return out
}

func correlationIDFor(r *http.Request) string {
	if id := strings.TrimSpace(r.Header.Get(CorrelationHeader)); id != "" {
		return id
	}
	if key := strings.TrimSpace(r.Header.Get("Idempotency-Key")); key != "" {
		return key
	}
	b := make([]byte, 6)
	_, _ = crand.Read(b)
	return "req-" + hex.EncodeToString(b)
}

func singleJoiningSlash(a, b string) string {
	aslash := strings.HasSuffix(a, "/")
	bslash := strings.HasPrefix(b, "/")
	switch {
	case aslash && bslash:
		return a + b[1:]
	case !aslash && !bslash:
		return a + "/" + b
	default:
		return a + b
	}
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}
