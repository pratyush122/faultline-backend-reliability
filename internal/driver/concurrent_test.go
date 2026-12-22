package driver

import (
	"context"
	"net/http"
	"net/http/httptest"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

func TestRunConcurrentBarrierDeliversSimultaneously(t *testing.T) {
	const n = 10
	var arrived atomic.Int32
	allArrived := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if arrived.Add(1) == n {
			close(allArrived)
		}
		select {
		case <-allArrived:
			w.WriteHeader(http.StatusCreated)
		case <-time.After(2 * time.Second):
			w.WriteHeader(http.StatusRequestTimeout)
		}
	}))
	defer srv.Close()

	items := make([]RequestItem, n)
	for i := range items {
		items[i] = RequestItem{
			Index:         i + 1,
			CorrelationID: "dup-1",
			Method:        http.MethodPost,
			URL:           srv.URL + "/checkout",
			Path:          "/checkout?token=path-secret&ok=1",
			Headers: map[string]string{
				"idempotency-key": "dup-1",
				"Authorization":   "Bearer secret-tok",
			},
			Body: []byte(`{"ok":true}`),
		}
	}

	var mu sync.Mutex
	var events []string
	res := RunConcurrent(context.Background(), Options{
		Workers:    n,
		UseBarrier: true,
		Timeout:    5 * time.Second,
		OnEvent: func(_, evType, _ string, _ any) {
			mu.Lock()
			events = append(events, evType)
			mu.Unlock()
		},
	}, items)

	if res.SucceededHTTPCount != n {
		t.Fatalf("expected all %d concurrent requests to arrive simultaneously and get 201, got %d (records=%+v)", n, res.SucceededHTTPCount, res.Records)
	}
	if len(res.Records) != n {
		t.Fatalf("expected %d records, got %d", n, len(res.Records))
	}
	for i, rec := range res.Records {
		if rec.Index != i+1 {
			t.Fatalf("records not sorted by Index at %d: %+v", i, rec)
		}
		if rec.IdempotencyKey != "dup-1" {
			t.Fatalf("case-insensitive Idempotency-Key missed: %+v", rec)
		}
		if rec.Headers["Authorization"] != "[REDACTED]" {
			t.Fatalf("expected Authorization == [REDACTED], got %q", rec.Headers["Authorization"])
		}
		if strings.Contains(rec.Path, "path-secret") {
			t.Fatalf("path secret leaked in RequestRecord: %q", rec.Path)
		}
	}
	mu.Lock()
	joined := strings.Join(events, ",")
	mu.Unlock()
	if !strings.Contains(joined, "barrier_released") {
		t.Fatalf("expected barrier_released event, got %q", joined)
	}
}

func TestRunConcurrentSortsOutOfOrderCompletions(t *testing.T) {
	const n = 5
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		idx, _ := strconv.Atoi(r.Header.Get("X-Idx"))
		// Earlier indices sleep longer so responses finish in reverse order.
		time.Sleep(time.Duration(n-idx) * 20 * time.Millisecond)
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	items := make([]RequestItem, n)
	for i := range items {
		items[i] = RequestItem{
			Index:         i + 1,
			CorrelationID: "ord",
			Method:        http.MethodGet,
			URL:           srv.URL + "/ok",
			Path:          "/ok",
			Headers:       map[string]string{"X-Idx": strconv.Itoa(i + 1)},
		}
	}

	res := RunConcurrent(context.Background(), Options{Workers: n, UseBarrier: false, Timeout: 5 * time.Second}, items)
	if res.SucceededHTTPCount != n || len(res.Records) != n {
		t.Fatalf("expected %d successes, got %+v", n, res)
	}
	for i, rec := range res.Records {
		if rec.Index != i+1 {
			t.Fatalf("out-of-order completion not sorted at %d: %+v", i, res.Records)
		}
	}
}

func TestRunConcurrentMultiWorkerCancelNoLeakOrPostReturnEvent(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	runtime.GC()
	before := runtime.NumGoroutine()

	const n = 10
	items := make([]RequestItem, n)
	for i := range items {
		items[i] = RequestItem{Index: i + 1, CorrelationID: "cancel", Method: http.MethodGet, URL: srv.URL, Path: "/"}
	}

	var returned atomic.Bool
	var postReturn atomic.Bool
	var barrierEmitted atomic.Bool

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	res := RunConcurrent(ctx, Options{
		Workers:    n,
		UseBarrier: true,
		Timeout:    2 * time.Second,
		OnEvent: func(_, evType, _ string, _ any) {
			if returned.Load() {
				postReturn.Store(true)
			}
			if evType == "barrier_released" {
				barrierEmitted.Store(true)
			}
		},
	}, items)
	returned.Store(true)

	if len(res.Records) != n {
		t.Fatalf("expected %d records, got %d", n, len(res.Records))
	}
	for _, rec := range res.Records {
		if rec.Error == "" {
			t.Fatalf("expected error on canceled request, got %+v", rec)
		}
	}
	if barrierEmitted.Load() {
		t.Fatal("barrier_released must not be emitted when context is already canceled")
	}
	time.Sleep(30 * time.Millisecond)
	if postReturn.Load() {
		t.Fatal("OnEvent called after RunConcurrent returned")
	}
	after := runtime.NumGoroutine()
	if after > before+2 {
		t.Fatalf("possible goroutine leak across canceled multi-worker barrier: before=%d after=%d", before, after)
	}
}

func TestRunConcurrentEdgeCasesAndDSNErrorRedaction(t *testing.T) {
	if res := RunConcurrent(context.Background(), Options{Workers: 4, UseBarrier: true}, nil); len(res.Records) != 0 || res.SucceededHTTPCount != 0 {
		t.Fatalf("expected empty result for nil items, got %+v", res)
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	// workers < len(items) and workers <= 0 clamped to 1
	items := []RequestItem{
		{Index: 1, Method: http.MethodGet, URL: srv.URL + "/a", Path: "/a"},
		{Index: 2, Method: http.MethodGet, URL: srv.URL + "/b", Path: "/b"},
		{Index: 3, Method: http.MethodGet, URL: srv.URL + "/c", Path: "/c"},
		{Index: 4, Method: http.MethodGet, URL: srv.URL + "/d", Path: "/d"},
	}
	if res := RunConcurrent(context.Background(), Options{Workers: 2, UseBarrier: true, Timeout: 2 * time.Second}, items); res.SucceededHTTPCount != 4 {
		t.Fatalf("expected workers < len(items) to complete all 4, got %+v", res)
	}
	if res := RunConcurrent(context.Background(), Options{Workers: 0, UseBarrier: false, Timeout: 2 * time.Second}, items[:2]); res.SucceededHTTPCount != 2 {
		t.Fatalf("expected workers <= 0 clamped to 1 to complete both, got %+v", res)
	}

	// DSN password in malformed URL error must be redacted.
	bad := []RequestItem{{Index: 1, Method: http.MethodGet, URL: "http://user:topsecret@127.0.0.1:0/bad\n", Path: "/bad"}}
	res := RunConcurrent(context.Background(), Options{Workers: 1, UseBarrier: false, Timeout: time.Second}, bad)
	if len(res.Records) != 1 || res.Records[0].Error == "" || strings.Contains(res.Records[0].Error, "topsecret") {
		t.Fatalf("expected redacted build error, got %+v", res.Records)
	}
}
