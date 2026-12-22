package main

import (
	"bufio"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	httpproxy "github.com/pratyush122/faultline-backend-reliability/internal/proxy/http"
)

func main() {
	listenAddr := flag.String("listen", ":8080", "Data-plane listen address (inside isolated network)")
	controlAddr := flag.String("control", ":19001", "Control-plane listen address (management network only)")
	bindMgmt := flag.Bool("control-bind-mgmt", false, "Bind control port only to the default-route interface IP (excludes internal-only Docker network)")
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

	resolvedControl := *controlAddr
	if *bindMgmt {
		if _, port, err := net.SplitHostPort(*controlAddr); err == nil {
			if ip, ipErr := defaultRouteIPv4(); ipErr == nil {
				resolvedControl = net.JoinHostPort(ip, port)
			} else {
				log.Fatalf("failed resolving management interface IP: %v", ipErr)
			}
		}
	}

	proxy, err := httpproxy.New(httpproxy.Options{
		RunID:        *runID,
		Component:    *component,
		Upstream:     upstreamURL,
		Seed:         *seed,
		Timeout:      *timeout,
		ControlToken: os.Getenv("FAULTLINE_CONTROL_TOKEN"),
		Rules:        rules,
	})
	if err != nil {
		log.Fatalf("initialize httpproxy: %v", err)
	}

	dataSrv := &http.Server{
		Addr:              *listenAddr,
		Handler:           proxy,
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       30 * time.Second,
		IdleTimeout:       60 * time.Second,
	}
	ctrlSrv := &http.Server{
		Addr:              resolvedControl,
		Handler:           proxy.ControlHandler(),
		ReadHeaderTimeout: 10 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      15 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	errCh := make(chan error, 2)
	go func() { errCh <- dataSrv.ListenAndServe() }()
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
	_ = ctrlSrv.Shutdown(ctx)
	_ = dataSrv.Shutdown(ctx)
	if runErr != nil {
		log.Fatalf("server error: %v", runErr)
	}
}

// defaultRouteIPv4 picks the IPv4 address of the Linux interface carrying the default gateway.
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
		if len(fields) >= 2 && fields[1] == "00000000" {
			ifaceName = fields[0]
			break
		}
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
