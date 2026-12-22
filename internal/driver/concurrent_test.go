package driver

import (
	"context"
	"net/http"
	"net/http/httptest"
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
			Path:          "/checkout",
			Headers: map[string]string{
				"Idempotency-Key": "dup-1",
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
		if rec.Headers["Authorization"] == "Bearer secret-tok" {
			t.Fatalf("Authorization leaked in RequestRecord: %+v", rec.Headers)
		}
	}
	mu.Lock()
	joined := strings.Join(events, ",")
	mu.Unlock()
	if !strings.Contains(joined, "barrier_released") {
		t.Fatalf("expected barrier_released event, got %q", joined)
	}
}

func TestRunConcurrentRespectsCanceledContextAndClampsWorkers(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	}))
	defer srv.Close()

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	items := []RequestItem{{Index: 1, CorrelationID: "c1", Method: http.MethodGet, URL: srv.URL, Path: "/"}}
	res := RunConcurrent(ctx, Options{Workers: 20, UseBarrier: true, Timeout: 2 * time.Second}, items)
	if len(res.Records) != 1 || res.Records[0].Error == "" {
		t.Fatalf("expected canceled request error without deadlock, got %+v", res.Records)
	}
}
