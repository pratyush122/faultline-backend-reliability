package httpproxy

import (
	"bytes"
	"context"
	crand "crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	mrand "math/rand/v2"
	"net"
	"net/http"
	"net/url"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/pratyush122/faultline-backend-reliability/internal/domain"
	"github.com/pratyush122/faultline-backend-reliability/internal/telemetry"
)

const (
	DefaultMaxBodyBytes   = 1 << 20 // 1 MiB
	DefaultMaxEvents      = 10_000
	DefaultHoldTimeout    = 10 * time.Second
	MaxRules              = 100
	MaxCorrelationIDBytes = 128
	MaxDelayDuration      = 60 * time.Second
	CorrelationHeader     = "X-Faultline-Correlation-ID"
)

// TriggerEvent carries the trigger ID, rule, and event payload emitted when hold_for_trigger fires.
type TriggerEvent struct {
	TriggerID string       `json:"trigger_id"`
	Rule      FaultRule    `json:"rule"`
	Event     domain.Event `json:"event"`
}

type pendingHold struct {
	event     TriggerEvent
	releaseCh chan bool
}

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
	HoldTimeout string     `json:"hold_timeout,omitempty"`
	HTTPStatus  int        `json:"http_status,omitempty"`
	Probability float64    `json:"probability,omitempty"` // 0 or 1 means always when occurrence matches.
}

var validMethods = map[string]struct{}{
	"GET": {}, "POST": {}, "PUT": {}, "PATCH": {}, "DELETE": {}, "HEAD": {}, "OPTIONS": {},
}

// Validate checks rule fields, action enums, match predicates, and bounded delays/statuses.
func (r *FaultRule) Validate() error {
	switch r.Event {
	case "before_request", "request_received", "before_response", "response_received":
	default:
		return fmt.Errorf("unsupported http proxy event %q", r.Event)
	}
	switch r.Action {
	case "delay_response", "drop_response", "close_connection", "synthetic_http_error", "notify_only", "hold_for_trigger":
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
	if r.Action == "hold_for_trigger" && r.HoldTimeout != "" {
		d, err := time.ParseDuration(r.HoldTimeout)
		if err != nil || d <= 0 || d > MaxDelayDuration {
			return fmt.Errorf("hold_timeout must be in (0, %s], got %q", MaxDelayDuration, r.HoldTimeout)
		}
	}
	if r.Action == "synthetic_http_error" {
		switch r.HTTPStatus {
		case 429, 500, 502, 503, 504:
		default:
			return fmt.Errorf("unsupported synthetic http_status %d", r.HTTPStatus)
		}
	}
	if math.IsNaN(r.Probability) || r.Probability < 0 || r.Probability > 1 {
		return fmt.Errorf("probability must be in [0, 1], got %v", r.Probability)
	}
	if r.Match.Method != "" {
		if _, ok := validMethods[strings.ToUpper(r.Match.Method)]; !ok {
			return fmt.Errorf("unsupported match.method %q", r.Match.Method)
		}
	}
	if r.Match.Status != 0 && (r.Match.Status < 100 || r.Match.Status > 599) {
		return fmt.Errorf("invalid match.status %d", r.Match.Status)
	}
	if r.Match.Path != "" {
		lower := strings.ToLower(r.Match.Path)
		if !strings.HasPrefix(r.Match.Path, "/") || strings.Contains(r.Match.Path, "..") ||
			strings.Contains(r.Match.Path, "\\") || strings.HasPrefix(r.Match.Path, "//") ||
			strings.Contains(lower, "%2e%2e") || strings.Contains(lower, "%2e.") ||
			strings.Contains(lower, ".%2e") || strings.Contains(lower, "%5c") ||
			strings.Contains(lower, "%2f%2f") || strings.Contains(lower, "%00") ||
			strings.ContainsAny(r.Match.Path, "\r\n\x00#") {
			return fmt.Errorf("unsafe match.path %q", r.Match.Path)
		}
	}
	return nil
}

// Stats reports proxy traffic and fault-injection counts.
type Stats struct {
	ForwardedRequests int `json:"forwarded_requests"`
	MatchedEvents     int `json:"matched_events"`
	TriggeredFaults   int `json:"triggered_faults"`
	DroppedEvents     int `json:"dropped_events"`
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
	MaxEvents    int
	ControlToken string
	Rules        []FaultRule
	Hook         FaultHook
	StartTime    time.Time
}

// Proxy forwards HTTP traffic to Upstream while observing events and injecting configured faults.
// Bind ControlHandler() strictly to a management listener and configure ControlToken.
type Proxy struct {
	runID        string
	component    string
	upstream     *url.URL
	client       *http.Client
	maxBodyBytes int64
	maxEvents    int
	controlToken []byte
	hook         FaultHook
	start        time.Time
	ctx          context.Context
	cancel       context.CancelFunc

	mu            sync.Mutex
	rules         []FaultRule
	hits          []int
	rng           *mrand.Rand
	seq           uint64
	events        []domain.Event
	stats         Stats
	pendingQueue  []*pendingHold
	pendingByID   map[string]*pendingHold
	triggerNotify chan struct{}
}

// New constructs a validated HTTP fault proxy.
func New(opts Options) (*Proxy, error) {
	if opts.Upstream == nil || (opts.Upstream.Scheme != "http" && opts.Upstream.Scheme != "https") {
		return nil, errors.New("upstream must be a valid http or https URL")
	}
	if len(opts.Rules) > MaxRules {
		return nil, fmt.Errorf("too many rules (%d > %d)", len(opts.Rules), MaxRules)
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
	maxEvents := opts.MaxEvents
	if maxEvents <= 0 {
		maxEvents = DefaultMaxEvents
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

	var tok []byte
	if opts.ControlToken != "" {
		tok = []byte(opts.ControlToken)
	}

	ctx, cancel := context.WithCancel(context.Background())
	return &Proxy{
		runID:         opts.RunID,
		component:     component,
		upstream:      opts.Upstream,
		client:        &http.Client{Timeout: timeout, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }},
		maxBodyBytes:  maxBody,
		maxEvents:     maxEvents,
		controlToken:  tok,
		hook:          opts.Hook,
		start:         start,
		ctx:           ctx,
		cancel:        cancel,
		rules:         rulesCopy,
		hits:          make([]int, len(rulesCopy)),
		events:        make([]domain.Event, 0),
		rng:           mrand.New(mrand.NewPCG(uint64(seed), uint64(seed)^0x9e3779b97f4a7c15)),
		pendingByID:   make(map[string]*pendingHold),
		triggerNotify: make(chan struct{}, 1),
	}, nil
}

// Shutdown cancels long-polling control handlers and aborts any held requests.
func (p *Proxy) Shutdown() {
	p.cancel()
	p.mu.Lock()
	for _, h := range p.pendingQueue {
		select {
		case h.releaseCh <- true:
		default:
		}
	}
	p.pendingQueue = nil
	p.pendingByID = make(map[string]*pendingHold)
	p.mu.Unlock()
}

// ServeHTTP handles data-plane proxied requests.
func (p *Proxy) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	corrID := correlationIDFor(r)
	cleanPath := cleanURLPath(r.URL.Path)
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
		"path":    cleanPath,
		"headers": reqHeaders,
	})

	if rule, ok := p.matchAndTrigger("before_request", r.Method, cleanPath, 0, r.Header); ok {
		if p.applyFault(w, r, rule, corrID, cleanPath, 0) {
			return
		}
	}
	if rule, ok := p.matchAndTrigger("request_received", r.Method, cleanPath, 0, r.Header); ok {
		if p.applyFault(w, r, rule, corrID, cleanPath, 0) {
			return
		}
	}

	targetURL := *p.upstream
	targetURL.Path = singleJoiningSlash(p.upstream.Path, cleanPath)
	targetURL.RawPath = ""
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
			"path":        cleanPath,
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
		"path":        cleanPath,
		"status":      upResp.StatusCode,
		"duration_ms": durMS,
		"headers":     flattenHeaders(upResp.Header),
	})

	if rule, ok := p.matchAndTrigger("response_received", r.Method, cleanPath, upResp.StatusCode, r.Header); ok {
		if p.applyFault(w, r, rule, corrID, cleanPath, upResp.StatusCode) {
			return
		}
	}
	if rule, ok := p.matchAndTrigger("before_response", r.Method, cleanPath, upResp.StatusCode, r.Header); ok {
		if p.applyFault(w, r, rule, corrID, cleanPath, upResp.StatusCode) {
			return
		}
	}

	copyHeaders(w.Header(), upResp.Header)
	w.Header().Set(CorrelationHeader, corrID)
	w.WriteHeader(upResp.StatusCode)
	_, _ = w.Write(respBody)
}

// matchAndTrigger advances hit counters for ALL matching rules so overlapping rules never drift,
// and returns the first rule whose occurrence (and optional probability) fires.
func (p *Proxy) matchAndTrigger(event, method, cleanPath string, status int, reqHeaders http.Header) (FaultRule, bool) {
	p.mu.Lock()
	defer p.mu.Unlock()

	var fired FaultRule
	didFire := false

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
		if rule.Match.Path != "" && cleanURLPath(rule.Match.Path) != cleanPath {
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
		if didFire || p.hits[i] != rule.Occurrence {
			continue
		}
		if rule.Probability > 0 && rule.Probability < 1 && p.rng.Float64() >= rule.Probability {
			continue
		}
		p.stats.TriggeredFaults++
		fired = rule
		didFire = true
	}
	return fired, didFire
}

// applyFault executes the matched action. Returns true when response handling must stop.
func (p *Proxy) applyFault(w http.ResponseWriter, r *http.Request, rule FaultRule, corrID, cleanPath string, upstreamStatus int) bool {
	ev := p.record(corrID, "fault_triggered", map[string]any{
		"rule_id":         rule.ID,
		"event":           rule.Event,
		"action":          rule.Action,
		"occurrence":      rule.Occurrence,
		"method":          r.Method,
		"path":            cleanPath,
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
	case "hold_for_trigger":
		holdDur := DefaultHoldTimeout
		if rule.HoldTimeout != "" {
			if d, err := time.ParseDuration(rule.HoldTimeout); err == nil && d > 0 {
				holdDur = d
			}
		}
		tidBytes := make([]byte, 8)
		_, _ = crand.Read(tidBytes)
		tid := "trg-" + hex.EncodeToString(tidBytes)
		hold := &pendingHold{
			event:     TriggerEvent{TriggerID: tid, Rule: rule, Event: ev},
			releaseCh: make(chan bool, 1),
		}
		p.mu.Lock()
		p.pendingQueue = append(p.pendingQueue, hold)
		p.pendingByID[tid] = hold
		p.signalTriggerLocked()
		p.mu.Unlock()

		drop := true
		timer := time.NewTimer(holdDur)
		defer timer.Stop()
		select {
		case relDrop := <-hold.releaseCh:
			drop = relDrop
		case <-timer.C:
			drop = true
		case <-r.Context().Done():
			drop = true
		case <-p.ctx.Done():
			drop = true
		}

		p.mu.Lock()
		delete(p.pendingByID, tid)
		for i, h := range p.pendingQueue {
			if h == hold {
				p.pendingQueue = append(p.pendingQueue[:i], p.pendingQueue[i+1:]...)
				break
			}
		}
		if len(p.pendingQueue) > 0 {
			p.signalTriggerLocked()
		}
		p.mu.Unlock()
		if drop {
			abruptClose(w)
			return true
		}
		return false
	case "delay_response":
		d, err := time.ParseDuration(rule.Delay)
		if err != nil {
			return false
		}
		timer := time.NewTimer(d)
		defer timer.Stop()
		select {
		case <-r.Context().Done():
			return true
		case <-p.ctx.Done():
			return true
		case <-timer.C:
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

// ControlHandler exposes management endpoints strictly for Faultline's control plane.
// When ControlToken is configured, every route requires Authorization: Bearer <token>.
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
		if r.Body == nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "request body is required"})
			return
		}
		var rules []FaultRule
		dec := json.NewDecoder(io.LimitReader(r.Body, DefaultMaxBodyBytes))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&rules); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		var trailing any
		if err := dec.Decode(&trailing); !errors.Is(err, io.EOF) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "unexpected trailing JSON data"})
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
	mux.HandleFunc("GET /trigger/wait", func(w http.ResponseWriter, r *http.Request) {
		waitDur := 5 * time.Second
		if raw := r.URL.Query().Get("timeout"); raw != "" {
			d, err := time.ParseDuration(raw)
			if err != nil || d <= 0 || d > 30*time.Second {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid timeout"})
				return
			}
			waitDur = d
		}
		nextPending := func() (TriggerEvent, bool) {
			p.mu.Lock()
			defer p.mu.Unlock()
			if len(p.pendingQueue) == 0 {
				return TriggerEvent{}, false
			}
			if len(p.pendingQueue) > 1 {
				p.signalTriggerLocked()
			}
			return p.pendingQueue[0].event, true
		}
		if trig, ok := nextPending(); ok {
			writeJSON(w, http.StatusOK, trig)
			return
		}

		timer := time.NewTimer(waitDur)
		defer timer.Stop()
		for {
			select {
			case <-p.triggerNotify:
				if trig, ok := nextPending(); ok {
					writeJSON(w, http.StatusOK, trig)
					return
				}
			case <-timer.C:
				w.WriteHeader(http.StatusNoContent)
				return
			case <-r.Context().Done():
				return
			case <-p.ctx.Done():
				w.WriteHeader(http.StatusNoContent)
				return
			}
		}
	})
	mux.HandleFunc("POST /trigger/release", func(w http.ResponseWriter, r *http.Request) {
		var body struct {
			TriggerID string `json:"trigger_id"`
			Drop      *bool  `json:"drop"`
		}
		if r.Body == nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "drop field is required"})
			return
		}
		dec := json.NewDecoder(io.LimitReader(r.Body, 4096))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&body); err != nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": err.Error()})
			return
		}
		var trailing any
		if err := dec.Decode(&trailing); !errors.Is(err, io.EOF) {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "unexpected trailing JSON data"})
			return
		}
		if body.Drop == nil {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "drop field is required"})
			return
		}
		p.mu.Lock()
		var hold *pendingHold
		if body.TriggerID != "" {
			hold = p.pendingByID[body.TriggerID]
			delete(p.pendingByID, body.TriggerID)
			for i, h := range p.pendingQueue {
				if h == hold {
					p.pendingQueue = append(p.pendingQueue[:i], p.pendingQueue[i+1:]...)
					break
				}
			}
		} else if len(p.pendingQueue) > 0 {
			hold = p.pendingQueue[0]
			p.pendingQueue = p.pendingQueue[1:]
			delete(p.pendingByID, hold.event.TriggerID)
		}
		if len(p.pendingQueue) > 0 {
			p.signalTriggerLocked()
		}
		p.mu.Unlock()
		if hold == nil {
			writeJSON(w, http.StatusConflict, map[string]string{"error": "no matching pending trigger"})
			return
		}
		select {
		case hold.releaseCh <- *body.Drop:
		default:
		}
		writeJSON(w, http.StatusOK, map[string]any{"released": true, "trigger_id": hold.event.TriggerID, "drop": *body.Drop})
	})

	if len(p.controlToken) == 0 {
		return mux
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth := r.Header.Get("Authorization")
		if !strings.HasPrefix(auth, "Bearer ") {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
			return
		}
		provided := []byte(strings.TrimPrefix(auth, "Bearer "))
		if subtle.ConstantTimeCompare(provided, p.controlToken) != 1 {
			writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
			return
		}
		mux.ServeHTTP(w, r)
	})
}

// SetRules validates and replaces active fault rules, resetting occurrence counters.
func (p *Proxy) SetRules(rules []FaultRule) error {
	if len(rules) > MaxRules {
		return fmt.Errorf("too many rules (%d > %d)", len(rules), MaxRules)
	}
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

// Events returns a non-nil copy of recorded monotonic proxy events.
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

func (p *Proxy) signalTriggerLocked() {
	select {
	case p.triggerNotify <- struct{}{}:
	default:
	}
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
	if len(p.events) >= p.maxEvents {
		p.stats.DroppedEvents++
		return ev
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
	dynamicHop := make(map[string]struct{})
	for _, connVal := range src.Values("Connection") {
		for _, tok := range strings.Split(connVal, ",") {
			if name := http.CanonicalHeaderKey(strings.TrimSpace(tok)); name != "" {
				dynamicHop[name] = struct{}{}
			}
		}
	}
	for k, vals := range src {
		canon := http.CanonicalHeaderKey(k)
		if _, skip := hopByHopHeaders[canon]; skip {
			continue
		}
		if _, skip := dynamicHop[canon]; skip {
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

func cleanURLPath(raw string) string {
	if raw == "" {
		return "/"
	}
	cleaned := path.Clean("/" + raw)
	if strings.HasSuffix(raw, "/") && cleaned != "/" {
		cleaned += "/"
	}
	return cleaned
}

func correlationIDFor(r *http.Request) string {
	for _, candidate := range []string{r.Header.Get(CorrelationHeader), r.Header.Get("Idempotency-Key")} {
		if safe := sanitizeCorrID(candidate); safe != "" {
			return safe
		}
	}
	b := make([]byte, 6)
	_, _ = crand.Read(b)
	return "req-" + hex.EncodeToString(b)
}

func sanitizeCorrID(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" || len(s) > MaxCorrelationIDBytes {
		return ""
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9') ||
			c == '-' || c == '_' || c == '.' || c == ':' {
			continue
		}
		return ""
	}
	return s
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
