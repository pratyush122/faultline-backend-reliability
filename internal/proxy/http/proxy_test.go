package httpproxy

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func mustParseURL(t *testing.T, raw string) *url.URL {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	return u
}

func TestPassThroughAndHeaderRedaction(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Set-Cookie", "sid=supersecret")
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer upstream.Close()

	p, err := New(Options{RunID: "run-1", Component: "payment_proxy", Upstream: mustParseURL(t, upstream.URL), Seed: 42})
	if err != nil {
		t.Fatal(err)
	}
	proxySrv := httptest.NewServer(p)
	defer proxySrv.Close()

	req, _ := http.NewRequest(http.MethodPost, proxySrv.URL+"/charges", strings.NewReader(`{}`))
	req.Header.Set("Authorization", "Bearer topsecret")
	req.Header.Set("Idempotency-Key", "pay-1")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusCreated {
		t.Fatalf("expected 201, got %d", resp.StatusCode)
	}
	if resp.Header.Get(CorrelationHeader) != "pay-1" {
		t.Fatalf("expected correlation header pay-1, got %q", resp.Header.Get(CorrelationHeader))
	}

	evs := p.Events()
	raw, _ := json.Marshal(evs)
	if strings.Contains(string(raw), "topsecret") || strings.Contains(string(raw), "supersecret") {
		t.Fatalf("secret leaked in proxy events: %s", raw)
	}
	if p.Stats().ForwardedRequests != 1 || p.Stats().TriggeredFaults != 0 {
		t.Fatalf("unexpected stats: %+v", p.Stats())
	}
}

func TestDropResponseAfterUpstreamCommits(t *testing.T) {
	var charges atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		charges.Add(1)
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"status":"succeeded"}`))
	}))
	defer upstream.Close()

	p, err := New(Options{
		RunID:     "run-c09",
		Component: "payment_proxy",
		Upstream:  mustParseURL(t, upstream.URL),
		Rules: []FaultRule{{
			ID:         "drop-first-charge",
			Component:  "payment_proxy",
			Event:      "response_received",
			Match:      FaultMatch{Method: "POST", Path: "/charges", Status: 201},
			Action:     "drop_response",
			Occurrence: 1,
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	proxySrv := httptest.NewServer(p)
	defer proxySrv.Close()

	// First request commits on upstream, then proxy drops response abruptly.
	resp, err := http.Post(proxySrv.URL+"/charges", "application/json", strings.NewReader(`{}`))
	if err == nil {
		_ = resp.Body.Close()
		t.Fatalf("expected transport error on dropped response, got HTTP %d", resp.StatusCode)
	}
	if charges.Load() != 1 {
		t.Fatalf("expected upstream to have committed charge #1, got %d", charges.Load())
	}

	// Second request (occurrence 2) passes through normally.
	resp2, err := http.Post(proxySrv.URL+"/charges", "application/json", strings.NewReader(`{}`))
	if err != nil {
		t.Fatalf("expected second request to pass through, got %v", err)
	}
	_ = resp2.Body.Close()
	if resp2.StatusCode != http.StatusCreated {
		t.Fatalf("expected 201 on second request, got %d", resp2.StatusCode)
	}
	if charges.Load() != 2 || p.Stats().TriggeredFaults != 1 {
		t.Fatalf("unexpected charges=%d stats=%+v", charges.Load(), p.Stats())
	}
}

func TestSyntheticErrorAndDelayAndOccurrence(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer upstream.Close()

	p, err := New(Options{
		RunID:     "run-syn",
		Component: "payment_proxy",
		Upstream:  mustParseURL(t, upstream.URL),
		Rules: []FaultRule{
			{
				ID:         "syn-504",
				Event:      "response_received",
				Match:      FaultMatch{Method: "POST", Path: "/charges", Status: 200},
				Action:     "synthetic_http_error",
				HTTPStatus: 504,
				Occurrence: 2,
			},
			{
				ID:         "delay-first",
				Event:      "before_request",
				Match:      FaultMatch{Method: "GET", Path: "/slow"},
				Action:     "delay_response",
				Delay:      "40ms",
				Occurrence: 1,
			},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	proxySrv := httptest.NewServer(p)
	defer proxySrv.Close()

	// Occurrence 1 passes through.
	r1, err := http.Post(proxySrv.URL+"/charges", "application/json", nil)
	if err != nil || r1.StatusCode != 200 {
		t.Fatalf("expected 200 on occurrence 1, got resp=%v err=%v", r1, err)
	}
	_ = r1.Body.Close()

	// Occurrence 2 gets synthetic 504.
	r2, err := http.Post(proxySrv.URL+"/charges", "application/json", nil)
	if err != nil || r2.StatusCode != 504 {
		t.Fatalf("expected 504 on occurrence 2, got resp=%v err=%v", r2, err)
	}
	_ = r2.Body.Close()

	// Delay rule adds >= 35ms.
	start := time.Now()
	r3, err := http.Get(proxySrv.URL + "/slow")
	if err != nil || r3.StatusCode != 200 {
		t.Fatalf("expected 200 on /slow, got resp=%v err=%v", r3, err)
	}
	_ = r3.Body.Close()
	if time.Since(start) < 35*time.Millisecond {
		t.Fatalf("expected delay >= 35ms, got %s", time.Since(start))
	}
}

func TestControlPlaneArmAndRejectInvalid(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer upstream.Close()

	p, err := New(Options{RunID: "run-ctrl", Upstream: mustParseURL(t, upstream.URL)})
	if err != nil {
		t.Fatal(err)
	}
	ctrl := httptest.NewServer(p.ControlHandler())
	defer ctrl.Close()

	badResp, err := http.Post(ctrl.URL+"/rules", "application/json", strings.NewReader(`[{"event":"bad","action":"drop_response","occurrence":1}]`))
	if err != nil || badResp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 on invalid rule, got resp=%v err=%v", badResp, err)
	}
	_ = badResp.Body.Close()

	goodResp, err := http.Post(ctrl.URL+"/rules", "application/json", strings.NewReader(`[{"id":"r1","event":"before_request","action":"synthetic_http_error","http_status":429,"occurrence":1}]`))
	if err != nil || goodResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on valid rule, got resp=%v err=%v", goodResp, err)
	}
	_ = goodResp.Body.Close()
}

func TestControlPlaneRequiresBearerTokenWhenConfigured(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer upstream.Close()

	p, err := New(Options{RunID: "run-auth", Upstream: mustParseURL(t, upstream.URL), ControlToken: "secret-tok-123"})
	if err != nil {
		t.Fatal(err)
	}
	ctrl := httptest.NewServer(p.ControlHandler())
	defer ctrl.Close()

	unauth, err := http.Get(ctrl.URL + "/events")
	if err != nil || unauth.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 without token, got resp=%v err=%v", unauth, err)
	}
	_ = unauth.Body.Close()

	req, _ := http.NewRequest(http.MethodDelete, ctrl.URL+"/rules", nil)
	req.Header.Set("Authorization", "Bearer wrong")
	wrongResp, err := http.DefaultClient.Do(req)
	if err != nil || wrongResp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 with wrong token, got resp=%v err=%v", wrongResp, err)
	}
	_ = wrongResp.Body.Close()

	reqOK, _ := http.NewRequest(http.MethodGet, ctrl.URL+"/events", nil)
	reqOK.Header.Set("Authorization", "Bearer secret-tok-123")
	okResp, err := http.DefaultClient.Do(reqOK)
	if err != nil || okResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 with valid token, got resp=%v err=%v", okResp, err)
	}
	var evs []any
	if err := json.NewDecoder(okResp.Body).Decode(&evs); err != nil {
		t.Fatalf("expected JSON array (not null) from /events: %v", err)
	}
	_ = okResp.Body.Close()
}

func TestOverlappingRulesAdvanceHitCountersAndPathCleaned(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer upstream.Close()

	p, err := New(Options{
		RunID:    "run-overlap",
		Upstream: mustParseURL(t, upstream.URL),
		Rules: []FaultRule{
			{ID: "first", Event: "before_request", Match: FaultMatch{Method: "POST", Path: "/charges"}, Action: "synthetic_http_error", HTTPStatus: 503, Occurrence: 1},
			{ID: "second", Event: "before_request", Match: FaultMatch{Method: "POST", Path: "/charges"}, Action: "synthetic_http_error", HTTPStatus: 429, Occurrence: 2},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	proxySrv := httptest.NewServer(p)
	defer proxySrv.Close()

	r1, err := http.Post(proxySrv.URL+"/x/../charges", "application/json", nil)
	if err != nil || r1.StatusCode != 503 {
		t.Fatalf("expected 503 on cleaned path occurrence 1, got resp=%v err=%v", r1, err)
	}
	_ = r1.Body.Close()

	r2, err := http.Post(proxySrv.URL+"/charges", "application/json", nil)
	if err != nil || r2.StatusCode != 429 {
		t.Fatalf("expected 429 on overlapping rule occurrence 2, got resp=%v err=%v", r2, err)
	}
	_ = r2.Body.Close()
}

func TestHoldForTriggerBlocksUntilReleasedAndAborts(t *testing.T) {
	var committed atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		committed.Add(1)
		w.WriteHeader(http.StatusCreated)
		_, _ = w.Write([]byte(`{"status":"succeeded"}`))
	}))
	defer upstream.Close()

	p, err := New(Options{
		RunID:        "run-hold",
		Component:    "payment_proxy",
		Upstream:     mustParseURL(t, upstream.URL),
		ControlToken: "hold-secret",
		Rules: []FaultRule{{
			ID:          "crash-after-pay",
			Event:       "response_received",
			Match:       FaultMatch{Method: "POST", Path: "/charges", Status: 201},
			Action:      "hold_for_trigger",
			HoldTimeout: "5s",
			Occurrence:  1,
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	proxySrv := httptest.NewServer(p)
	defer proxySrv.Close()
	ctrlSrv := httptest.NewServer(p.ControlHandler())
	defer ctrlSrv.Close()

	reqDone := make(chan error, 1)
	go func() {
		resp, reqErr := http.Post(proxySrv.URL+"/charges", "application/json", strings.NewReader(`{}`))
		if reqErr == nil {
			_ = resp.Body.Close()
		}
		reqDone <- reqErr
	}()

	waitReq, _ := http.NewRequest(http.MethodGet, ctrlSrv.URL+"/trigger/wait?timeout=3s", nil)
	waitReq.Header.Set("Authorization", "Bearer hold-secret")
	waitResp, err := http.DefaultClient.Do(waitReq)
	if err != nil || waitResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 from /trigger/wait, got resp=%v err=%v", waitResp, err)
	}
	var trig TriggerEvent
	if err := json.NewDecoder(waitResp.Body).Decode(&trig); err != nil {
		t.Fatalf("decode trigger event: %v", err)
	}
	_ = waitResp.Body.Close()
	if trig.Rule.ID != "crash-after-pay" || committed.Load() != 1 {
		t.Fatalf("unexpected trigger=%+v committed=%d", trig, committed.Load())
	}

	// Held request must still be blocked prior to release.
	select {
	case err := <-reqDone:
		t.Fatalf("request finished before release: %v", err)
	case <-time.After(40 * time.Millisecond):
	}

	relReq, _ := http.NewRequest(http.MethodPost, ctrlSrv.URL+"/trigger/release", strings.NewReader(`{"drop":true}`))
	relReq.Header.Set("Authorization", "Bearer hold-secret")
	relReq.Header.Set("Content-Type", "application/json")
	relResp, err := http.DefaultClient.Do(relReq)
	if err != nil || relResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 from /trigger/release, got resp=%v err=%v", relResp, err)
	}
	_ = relResp.Body.Close()
	if trig.TriggerID == "" {
		t.Fatal("expected non-empty TriggerID in TriggerEvent")
	}

	// Releasing unknown trigger ID returns 409 Conflict.
	staleReq, _ := http.NewRequest(http.MethodPost, ctrlSrv.URL+"/trigger/release", strings.NewReader(`{"trigger_id":"bogus","drop":true}`))
	staleReq.Header.Set("Authorization", "Bearer hold-secret")
	staleReq.Header.Set("Content-Type", "application/json")
	staleResp, err := http.DefaultClient.Do(staleReq)
	if err != nil || staleResp.StatusCode != http.StatusConflict {
		t.Fatalf("expected 409 on unknown trigger_id, got resp=%v err=%v", staleResp, err)
	}
	_ = staleResp.Body.Close()

	select {
	case err := <-reqDone:
		if err == nil {
			t.Fatal("expected dropped held response to error on client")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("held request did not unblock after release")
	}
}

func TestHoldForTriggerUnblocksOnTimeout(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusCreated)
	}))
	defer upstream.Close()

	p, err := New(Options{
		RunID:     "run-timeout",
		Component: "payment_proxy",
		Upstream:  mustParseURL(t, upstream.URL),
		Rules: []FaultRule{{
			ID:          "hold-short",
			Event:       "response_received",
			Action:      "hold_for_trigger",
			HoldTimeout: "60ms",
			Occurrence:  1,
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	proxySrv := httptest.NewServer(p)
	defer proxySrv.Close()

	start := time.Now()
	resp, err := http.Post(proxySrv.URL+"/charges", "application/json", nil)
	if err == nil {
		_ = resp.Body.Close()
		t.Fatal("expected hold timeout to abort response cleanly")
	}
	if time.Since(start) < 50*time.Millisecond {
		t.Fatalf("returned too early: %s", time.Since(start))
	}
}

func TestTriggerWaitRequiresBearerToken(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer upstream.Close()

	p, err := New(Options{RunID: "run-tok", Upstream: mustParseURL(t, upstream.URL), ControlToken: "tok"})
	if err != nil {
		t.Fatal(err)
	}
	ctrlSrv := httptest.NewServer(p.ControlHandler())
	defer ctrlSrv.Close()

	resp, err := http.Get(ctrlSrv.URL + "/trigger/wait?timeout=1s")
	if err != nil || resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 without token, got resp=%v err=%v", resp, err)
	}
	_ = resp.Body.Close()
}

func TestResponseHookMatchesRequestHeadersAndNilRulesBody(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Resp", "other")
		w.WriteHeader(http.StatusCreated)
	}))
	defer upstream.Close()

	p, err := New(Options{
		RunID:    "run-hdr",
		Upstream: mustParseURL(t, upstream.URL),
		Rules: []FaultRule{{
			ID:         "req-hdr-match",
			Event:      "response_received",
			Match:      FaultMatch{Method: "POST", Path: "/charges", HeaderKey: "X-Fault-Target", HeaderValue: "hit"},
			Action:     "synthetic_http_error",
			HTTPStatus: 503,
			Occurrence: 1,
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	proxySrv := httptest.NewServer(p)
	defer proxySrv.Close()

	req, _ := http.NewRequest(http.MethodPost, proxySrv.URL+"/charges", nil)
	req.Header.Set("X-Fault-Target", "hit")
	resp, err := http.DefaultClient.Do(req)
	if err != nil || resp.StatusCode != 503 {
		t.Fatalf("expected response_received rule to match request header and return 503, got resp=%v err=%v", resp, err)
	}
	_ = resp.Body.Close()

	// Guard r.Body == nil on POST /rules.
	rec := httptest.NewRecorder()
	nilReq := httptest.NewRequest(http.MethodPost, "/rules", nil)
	nilReq.Body = nil
	p.ControlHandler().ServeHTTP(rec, nilReq)
	if rec.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 on nil POST /rules body, got %d", rec.Code)
	}
}

func TestUnsafeMatchPathRejected(t *testing.T) {
	for _, bad := range []string{"/%2e./x", "/.%2e/x", "/a%5cb", "/a\rb", "/a\x00b"} {
		r := FaultRule{Event: "before_request", Action: "notify_only", Occurrence: 1, Match: FaultMatch{Path: bad}}
		if err := r.Validate(); err == nil {
			t.Fatalf("expected unsafe match.path %q to be rejected", bad)
		}
	}
}

func TestDelayResponseStopsOnShutdown(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer upstream.Close()
	p, err := New(Options{
		RunID:    "run-shut",
		Upstream: mustParseURL(t, upstream.URL),
		Rules: []FaultRule{{
			Event:      "before_request",
			Action:     "delay_response",
			Delay:      "30s",
			Occurrence: 1,
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodGet, "/slow", nil)
		p.ServeHTTP(rec, req)
	}()
	time.Sleep(25 * time.Millisecond)
	p.Shutdown()
	select {
	case <-done:
	case <-time.After(1 * time.Second):
		t.Fatal("delay_response did not exit promptly on Shutdown()")
	}
}
