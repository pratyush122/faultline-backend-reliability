package driver

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"sort"
	"sync"
	"time"

	"github.com/pratyush122/faultline-backend-reliability/internal/domain"
	"github.com/pratyush122/faultline-backend-reliability/internal/telemetry"
)

const MaxResponseBodyBytes = 1 << 20 // 1 MiB

// RequestItem defines a single pre-rendered HTTP request for concurrent dispatch.
type RequestItem struct {
	Index         int
	CorrelationID string
	Method        string
	URL           string
	Path          string
	Headers       map[string]string
	Body          []byte
}

// EventCallback records concurrent driver observations safely into a timeline.
type EventCallback func(component, eventType, corrID string, payload any)

// Options controls concurrent dispatch and start-barrier synchronization.
type Options struct {
	Workers    int
	UseBarrier bool
	Timeout    time.Duration
	OnEvent    EventCallback
}

// Result holds index-ordered sanitized request records and 2xx success count.
type Result struct {
	Records            []domain.RequestRecord
	SucceededHTTPCount int
}

// RunConcurrent dispatches items across Workers goroutines. When UseBarrier is true,
// the first min(Workers, len(items)) requests build their *http.Request objects and wait
// at a shared start gate before firing simultaneously.
func RunConcurrent(ctx context.Context, opts Options, items []RequestItem) Result {
	if len(items) == 0 {
		return Result{}
	}
	workers := opts.Workers
	if workers <= 0 {
		workers = 1
	}
	if workers > len(items) {
		workers = len(items)
	}
	timeout := opts.Timeout
	if timeout <= 0 {
		timeout = 15 * time.Second
	}

	transport := &http.Transport{
		MaxIdleConns:        workers,
		MaxIdleConnsPerHost: workers,
		MaxConnsPerHost:     workers,
		IdleConnTimeout:     30 * time.Second,
	}
	defer transport.CloseIdleConnections()
	client := &http.Client{
		Transport: transport,
		Timeout:   timeout,
	}

	emit := func(evType, corrID string, payload any) {
		if opts.OnEvent != nil {
			opts.OnEvent("driver", evType, corrID, payload)
		}
	}

	jobs := make(chan RequestItem, len(items))
	for _, it := range items {
		jobs <- it
	}
	close(jobs)

	var barrierWG sync.WaitGroup
	release := make(chan struct{})
	if opts.UseBarrier {
		barrierWG.Add(workers)
		go func() {
			doneWait := make(chan struct{})
			go func() {
				barrierWG.Wait()
				close(doneWait)
			}()
			select {
			case <-doneWait:
				emit("barrier_released", "", map[string]any{"participants": workers, "requests": len(items)})
			case <-ctx.Done():
			}
			close(release)
		}()
	} else {
		close(release)
	}

	var mu sync.Mutex
	records := make([]domain.RequestRecord, 0, len(items))
	succeeded := 0

	var wg sync.WaitGroup
	for w := 0; w < workers; w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			first := true
			for item := range jobs {
				var bodyReader io.Reader
				if len(item.Body) > 0 {
					bodyReader = bytes.NewReader(item.Body)
				}
				req, buildErr := http.NewRequestWithContext(ctx, item.Method, item.URL, bodyReader)
				if buildErr == nil {
					if len(item.Body) > 0 {
						req.Header.Set("Content-Type", "application/json")
					}
					for k, v := range item.Headers {
						req.Header.Set(k, v)
					}
				}

				if opts.UseBarrier && first {
					first = false
					barrierWG.Done()
					select {
					case <-release:
					case <-ctx.Done():
					}
				}

				rr := domain.RequestRecord{
					Index:          item.Index,
					CorrelationID:  item.CorrelationID,
					Method:         item.Method,
					Path:           item.Path,
					IdempotencyKey: item.Headers["Idempotency-Key"],
					Headers:        telemetry.RedactHeaders(item.Headers),
				}
				if buildErr != nil {
					rr.Error = telemetry.SafeError(buildErr)
					emit("request_error", item.CorrelationID, map[string]any{"index": item.Index, "error": rr.Error})
					mu.Lock()
					records = append(records, rr)
					mu.Unlock()
					continue
				}

				emit("request_sent", item.CorrelationID, map[string]any{"index": item.Index, "method": item.Method, "path": item.Path})
				start := time.Now()
				resp, reqErr := client.Do(req)
				durMS := time.Since(start).Milliseconds()
				rr.DurationMS = durMS

				if reqErr != nil {
					rr.Error = telemetry.SafeError(reqErr)
					emit("request_error", item.CorrelationID, map[string]any{"index": item.Index, "error": rr.Error})
				} else {
					_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, MaxResponseBodyBytes))
					_ = resp.Body.Close()
					rr.StatusCode = resp.StatusCode
					if resp.StatusCode >= 200 && resp.StatusCode < 300 {
						mu.Lock()
						succeeded++
						mu.Unlock()
					}
					emit("response_received", item.CorrelationID, map[string]any{"index": item.Index, "status": resp.StatusCode, "duration_ms": durMS})
				}

				mu.Lock()
				records = append(records, rr)
				mu.Unlock()
			}
		}()
	}
	wg.Wait()

	sort.Slice(records, func(i, j int) bool {
		return records[i].Index < records[j].Index
	})
	return Result{Records: records, SucceededHTTPCount: succeeded}
}
