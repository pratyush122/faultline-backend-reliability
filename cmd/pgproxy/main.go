package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"log"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	pgproxy "github.com/pratyush122/faultline-backend-reliability/internal/proxy/postgres"
)

func main() {
	listenAddr := flag.String("listen", ":5432", "Data-plane listen address (inside isolated network)")
	controlAddr := flag.String("control", ":19002", "Control-plane listen address (management network only)")
	bindMgmt := flag.Bool("control-bind-mgmt", false, "Bind control port only to the default-route interface IP (excludes internal-only Docker network)")
	upstreamAddr := flag.String("upstream", "", "Upstream PostgreSQL host:port (required)")
	component := flag.String("component", "postgres_proxy", "Logical component name in emitted events")
	runID := flag.String("run-id", "", "Faultline run identifier")
	seed := flag.Int64("seed", 1, "Deterministic seed for probabilistic rules")
	startDisarmed := flag.Bool("start-disarmed", false, "Wait for authenticated POST /arm before matching fault rules")
	rulesJSON := flag.String("rules", "", "Optional JSON array of FaultRule objects")
	interleaveJSON := flag.String("interleave-plan", "", "Optional JSON InterleavePlan object for deterministic multi-session scheduling")
	flag.Parse()

	if *upstreamAddr == "" {
		log.Fatal("-upstream is required")
	}

	var rules []pgproxy.FaultRule
	if *rulesJSON != "" {
		dec := json.NewDecoder(bytes.NewReader([]byte(*rulesJSON)))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&rules); err != nil {
			log.Fatalf("invalid -rules JSON: %v", err)
		}
		var extra any
		if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
			log.Fatal("invalid -rules JSON: trailing data")
		}
	}

	var interleavePlan *pgproxy.InterleavePlan
	if *interleaveJSON != "" {
		var parsed pgproxy.InterleavePlan
		dec := json.NewDecoder(bytes.NewReader([]byte(*interleaveJSON)))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&parsed); err != nil {
			log.Fatalf("invalid -interleave-plan JSON: %v", err)
		}
		var extra any
		if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
			log.Fatal("invalid -interleave-plan JSON: trailing data")
		}
		if err := parsed.Validate(); err != nil {
			log.Fatalf("invalid -interleave-plan: %v", err)
		}
		interleavePlan = &parsed
	}

	resolvedControl := *controlAddr
	controlToken := os.Getenv("FAULTLINE_CONTROL_TOKEN")
	if *bindMgmt {
		if controlToken == "" {
			log.Fatal("FAULTLINE_CONTROL_TOKEN is required when -control-bind-mgmt is set")
		}
		_, port, err := net.SplitHostPort(*controlAddr)
		if err != nil {
			log.Fatalf("invalid -control address %q: %v", *controlAddr, err)
		}
		ip, ipErr := defaultRouteIPv4()
		if ipErr != nil {
			log.Fatalf("failed resolving management interface IP: %v", ipErr)
		}
		resolvedControl = net.JoinHostPort(ip, port)
	}

	proxy, err := pgproxy.New(pgproxy.Options{
		RunID:         *runID,
		Component:     *component,
		UpstreamAddr:  *upstreamAddr,
		Seed:          *seed,
		ControlToken:  controlToken,
		StartDisarmed: *startDisarmed,
		Rules:         rules,
		Interleave:    interleavePlan,
	})
	if err != nil {
		log.Fatalf("initialize pgproxy: %v", err)
	}

	ln, err := net.Listen("tcp", *listenAddr)
	if err != nil {
		log.Fatalf("listen %s: %v", *listenAddr, err)
	}
	ctrlSrv := &http.Server{
		Addr:              resolvedControl,
		Handler:           proxy.ControlHandler(),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      35 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	errCh := make(chan error, 2)
	go func() { errCh <- proxy.Serve(ln) }()
	go func() { errCh <- ctrlSrv.ListenAndServe() }()

	sigCh := make(chan os.Signal, 1)
	signal.Notify(sigCh, syscall.SIGINT, syscall.SIGTERM)

	var runErr error
	select {
	case <-sigCh:
	case err := <-errCh:
		if err != nil && err != http.ErrServerClosed {
			runErr = err
		}
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = ln.Close()
	_ = proxy.Shutdown(ctx)
	_ = ctrlSrv.Shutdown(ctx)
	if runErr != nil {
		log.Fatalf("server error: %v", runErr)
	}
}

// defaultRouteIPv4 selects the IPv4 address of the interface carrying the default route.
// In dual-homed Docker containers (internal: true + mgmt bridge), only mgmt carries a default route.
func defaultRouteIPv4() (string, error) {
	f, err := os.Open("/proc/net/route")
	if err != nil {
		return "", err
	}
	defer f.Close()

	var ifaceName string
	sc := bufio.NewScanner(f)
	for sc.Scan() {
		fields := strings.Fields(sc.Text())
		if len(fields) >= 8 && fields[1] == "00000000" && fields[7] == "00000000" {
			ifaceName = fields[0]
			break
		}
	}
	if err := sc.Err(); err != nil {
		return "", err
	}
	if ifaceName == "" {
		return "", fmt.Errorf("no default IPv4 route found")
	}

	iface, err := net.InterfaceByName(ifaceName)
	if err != nil {
		return "", err
	}
	addrs, err := iface.Addrs()
	if err != nil {
		return "", err
	}
	for _, a := range addrs {
		if ipNet, ok := a.(*net.IPNet); ok && ipNet.IP.To4() != nil {
			return ipNet.IP.String(), nil
		}
	}
	return "", fmt.Errorf("interface %s has no IPv4 address", ifaceName)
}
