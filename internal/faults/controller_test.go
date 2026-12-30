package faults

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	httpproxy "github.com/pratyush122/faultline-backend-reliability/internal/proxy/http"
)

type fakeRuntime struct {
	mu    sync.Mutex
	calls []string
}

func (f *fakeRuntime) StartApp(context.Context) error   { f.add("start"); return nil }
func (f *fakeRuntime) StopApp(context.Context) error    { f.add("stop"); return nil }
func (f *fakeRuntime) KillApp(context.Context) error    { f.add("kill"); return nil }
func (f *fakeRuntime) RestartApp(context.Context) error { f.add("restart"); return nil }
func (f *fakeRuntime) WaitReady(context.Context) error  { f.add("ready"); return nil }
func (f *fakeRuntime) add(s string)                     { f.mu.Lock(); f.calls = append(f.calls, s); f.mu.Unlock() }
func (f *fakeRuntime) snapshot() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]string, len(f.calls))
	copy(out, f.calls)
	return out
}

func TestExecuteLifecycleActions(t *testing.T) {
	cases := map[string]string{
		"kill_application":    "kill",
		"stop_application":    "stop",
		"send_sigterm":        "stop",
		"send_sigkill":        "kill",
		"restart_application": "restart",
	}
	for action, want := range cases {
		if !IsLifecycleAction(action) {
			t.Fatalf("expected %s to be lifecycle action", action)
		}
		rt := &fakeRuntime{}
		if err := ExecuteLifecycleAction(context.Background(), rt, action); err != nil {
			t.Fatalf("%s failed: %v", action, err)
		}
		if got := rt.snapshot(); len(got) != 1 || got[0] != want {
			t.Fatalf("%s called %v, want [%s]", action, got, want)
		}
	}
	if err := ExecuteLifecycleAction(context.Background(), &fakeRuntime{}, "drop_response"); err == nil {
		t.Fatal("expected error for non-lifecycle action")
	}
}

func TestWatchAndApplyKillsReleasesAndRestarts(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusCreated)
	}))
	defer upstream.Close()
	upURL, _ := url.Parse(upstream.URL)

	proxy, err := httpproxy.New(httpproxy.Options{
		RunID:        "run-ctrl",
		Component:    "payment_proxy",
		Upstream:     upURL,
		ControlToken: "ctrl-tok",
		Rules: []httpproxy.FaultRule{{
			ID:          "crash-pay",
			Event:       "response_received",
			Match:       httpproxy.FaultMatch{Method: "POST", Path: "/charges", Status: 201},
			Action:      "hold_for_trigger",
			HoldTimeout: "5s",
			Occurrence:  1,
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	proxySrv := httptest.NewServer(proxy)
	defer proxySrv.Close()
	ctrlSrv := httptest.NewServer(proxy.ControlHandler())
	defer ctrlSrv.Close()

	rt := &fakeRuntime{}
	var events []string
	var evMu sync.Mutex
	onEvent := func(_, evType, _ string, _ any) {
		evMu.Lock()
		events = append(events, evType)
		evMu.Unlock()
	}

	ctrl := NewController(rt)
	done := make(chan struct {
		applied bool
		err     error
	}, 1)
	go func() {
		applied, wErr := ctrl.WatchAndApply(context.Background(), ctrlSrv.URL, "ctrl-tok", "kill_application", true, onEvent)
		done <- struct {
			applied bool
			err     error
		}{applied, wErr}
	}()

	time.Sleep(30 * time.Millisecond)
	resp, reqErr := http.Post(proxySrv.URL+"/charges", "application/json", strings.NewReader(`{}`))
	if reqErr == nil {
		_ = resp.Body.Close()
		t.Fatal("expected held request to be aborted after kill")
	}

	res := <-done
	if res.err != nil || !res.applied {
		t.Fatalf("expected applied=true err=nil, got %+v", res)
	}
	calls := rt.snapshot()
	if strings.Join(calls, ",") != "kill,start,ready" {
		t.Fatalf("expected [kill start ready], got %v", calls)
	}
	evMu.Lock()
	gotEv := strings.Join(events, ",")
	evMu.Unlock()
	for _, want := range []string{"crash_action_started", "crash_action_completed", "app_restarted", "app_recovered"} {
		if !strings.Contains(gotEv, want) {
			t.Fatalf("missing expected event %q in %q", want, gotEv)
		}
	}
}

type failingKillRuntime struct {
	fakeRuntime
}

func (f *failingKillRuntime) KillApp(context.Context) error {
	return errors.New("boom postgres://u:secretpw@db/x")
}

func TestControllerDisablesRedirectAndRedactsActionError(t *testing.T) {
	c := NewController(&failingKillRuntime{})
	if c.client.CheckRedirect == nil || !errors.Is(c.client.CheckRedirect(nil, nil), http.ErrUseLastResponse) {
		t.Fatal("expected controller client to return http.ErrUseLastResponse on redirect")
	}
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusCreated)
	}))
	defer upstream.Close()
	upURL, _ := url.Parse(upstream.URL)
	proxy, err := httpproxy.New(httpproxy.Options{
		RunID:        "run-redact",
		Component:    "payment_proxy",
		Upstream:     upURL,
		ControlToken: "tok",
		Rules: []httpproxy.FaultRule{{
			ID:          "crash-pay",
			Event:       "response_received",
			Action:      "hold_for_trigger",
			HoldTimeout: "5s",
			Occurrence:  1,
		}},
	})
	if err != nil {
		t.Fatal(err)
	}
	proxySrv := httptest.NewServer(proxy)
	defer proxySrv.Close()
	ctrlSrv := httptest.NewServer(proxy.ControlHandler())
	defer ctrlSrv.Close()

	var mu sync.Mutex
	var payloads []any
	done := make(chan struct{})
	go func() {
		defer close(done)
		_, _ = c.WatchAndApply(context.Background(), ctrlSrv.URL, "tok", "kill_application", false, func(_, evType, _ string, payload any) {
			if evType == "crash_action_failed" {
				mu.Lock()
				payloads = append(payloads, payload)
				mu.Unlock()
			}
		})
	}()
	time.Sleep(30 * time.Millisecond)
	resp, err := http.Post(proxySrv.URL+"/charges", "application/json", nil)
	if err == nil {
		_ = resp.Body.Close()
	}
	<-done
	mu.Lock()
	defer mu.Unlock()
	if len(payloads) != 1 {
		t.Fatalf("expected 1 crash_action_failed event, got %d", len(payloads))
	}
	m := payloads[0].(map[string]any)
	if strings.Contains(m["error"].(string), "secretpw") {
		t.Fatalf("secret leaked in crash_action_failed payload: %+v", m)
	}
}
