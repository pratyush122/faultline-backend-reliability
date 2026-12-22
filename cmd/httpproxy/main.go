package main

import (
	"context"
	"encoding/json"
	"flag"
	"log"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"syscall"
	"time"

	httpproxy "github.com/pratyush122/faultline-backend-reliability/internal/proxy/http"
)

func main() {
	listenAddr := flag.String("listen", ":8080", "Data-plane listen address (inside isolated network)")
	controlAddr := flag.String("control", ":19001", "Control-plane listen address (management network only)")
	upstreamRaw := flag.String("upstream", "", "Upstream service URL (required)")
	component := flag.String("component", "http_proxy", "Logical component name in emitted events")
	runID := flag.String("run-id", "", "Faultline run identifier")
	seed := flag.Int64("seed", 1, "Deterministic seed for probabilistic rules")
	rulesJSON := flag.String("rules", "", "Optional JSON array of FaultRule objects")
	timeout := flag.Duration("timeout", 30*time.Second, "Upstream HTTP timeout")
	flag.Parse()

	if *upstreamRaw == "" {
		log.Fatal("-upstream is required")
	}
	upstreamURL, err := url.Parse(*upstreamRaw)
	if err != nil {
		log.Fatalf("invalid -upstream URL: %v", err)
	}

	var rules []httpproxy.FaultRule
	if *rulesJSON != "" {
		if err := json.Unmarshal([]byte(*rulesJSON), &rules); err != nil {
			log.Fatalf("invalid -rules JSON: %v", err)
		}
	}

	proxy, err := httpproxy.New(httpproxy.Options{
		RunID:     *runID,
		Component: *component,
		Upstream:  upstreamURL,
		Seed:      *seed,
		Timeout:   *timeout,
		Rules:     rules,
	})
	if err != nil {
		log.Fatalf("initialize httpproxy: %v", err)
	}

	dataSrv := &http.Server{
		Addr:              *listenAddr,
		Handler:           proxy,
		ReadHeaderTimeout: 10 * time.Second,
	}
	ctrlSrv := &http.Server{
		Addr:              *controlAddr,
		Handler:           proxy.ControlHandler(),
		ReadHeaderTimeout: 10 * time.Second,
	}

	errCh := make(chan error, 2)
	go func() {
		errCh <- dataSrv.ListenAndServe()
	}()
	go func() {
		errCh <- ctrlSrv.ListenAndServe()
	}()

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)

	select {
	case <-sigCh:
	case err := <-errCh:
		if err != nil && err != http.ErrServerClosed {
			log.Fatalf("server error: %v", err)
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = ctrlSrv.Shutdown(ctx)
	_ = dataSrv.Shutdown(ctx)
}
