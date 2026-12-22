package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/pratyush122/faultline-backend-reliability/internal/config"
	"github.com/pratyush122/faultline-backend-reliability/internal/domain"
	"github.com/pratyush122/faultline-backend-reliability/internal/reports"
	"github.com/pratyush122/faultline-backend-reliability/internal/runner"
	"github.com/pratyush122/faultline-backend-reliability/internal/sandbox"
)

const Version = "0.6.0-phase6"

const defaultConfigTemplate = `version: "1"
project:
  name: my-service
  application:
    image: my-service:local
    port: 8000
    health_path: /health
    readiness_path: /ready
    startup_timeout: 30s
dependencies:
  database:
    type: postgres
    version: "18"
    env_var: DATABASE_URL
    reset_strategy: template_clone
sandbox:
  cpu_limit: 1
  memory_limit: 512MiB
  pids_limit: 128
  timeout: 120s
  network: isolated
  privileged: false
scenario:
  name: smoke-checkout
  type: smoke
  seed: 42
  request:
    method: POST
    path: /checkout
    headers:
      Idempotency-Key: "checkout-{{run_id}}-{{request_index}}"
  verification:
    settle_timeout: 10s
    invariants:
      - one_order_per_checkout
`

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		printUsage(stderr)
		return domain.ExitInvalidInput
	}

	switch args[0] {
	case "version", "--version", "-v":
		fmt.Fprintf(stdout, "faultline %s (%s/%s, %s)\n", Version, runtime.GOOS, runtime.GOARCH, runtime.Version())
		return domain.ExitPass
	case "help", "--help", "-h":
		printUsage(stdout)
		return domain.ExitPass
	case "init":
		return cmdInit(args[1:], stdout, stderr)
	case "validate":
		return cmdValidate(args[1:], stdout, stderr)
	case "doctor":
		return cmdDoctor(args[1:], stdout, stderr)
	case "run":
		return cmdRun(args[1:], stdout, stderr)
	case "snapshot":
		return cmdSnapshot(args[1:], stdout, stderr)
	case "cleanup":
		return cmdCleanup(args[1:], stdout, stderr)
	default:
		fmt.Fprintf(stderr, "unknown command: %q\n\n", args[0])
		printUsage(stderr)
		return domain.ExitInvalidInput
	}
}

func printUsage(w io.Writer) {
	fmt.Fprintln(w, "Faultline — Data-aware backend reliability testing platform")
	fmt.Fprintln(w, "")
	fmt.Fprintln(w, "Usage:")
	fmt.Fprintln(w, "  faultline version                  Show CLI version and runtime")
	fmt.Fprintln(w, "  faultline init [--out path]        Generate a starter faultline.yaml")
	fmt.Fprintln(w, "  faultline validate <file>          Validate config against JSON Schema and security bounds")
	fmt.Fprintln(w, "  faultline run [flags] <file>       Execute scenario in isolated Docker sandbox")
	fmt.Fprintln(w, "  faultline snapshot --out <f> <r..> Export redacted snapshot.json for static dashboard")
	fmt.Fprintln(w, "  faultline doctor [--strict]        Check local toolchain and prerequisites")
	fmt.Fprintln(w, "  faultline cleanup [--run id]       Remove Faultline-managed Docker resources")
}

func cmdInit(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("init", flag.ContinueOnError)
	fs.SetOutput(stderr)
	outPath := fs.String("out", "faultline.yaml", "Output configuration path")
	force := fs.Bool("force", false, "Overwrite existing file")
	if err := fs.Parse(args); err != nil {
		return domain.ExitInvalidInput
	}
	if fs.NArg() != 0 {
		fmt.Fprintln(stderr, "init does not accept positional arguments")
		return domain.ExitInvalidInput
	}
	cleaned := filepath.Clean(*outPath)
	if !*force {
		if _, err := os.Stat(cleaned); err == nil {
			fmt.Fprintf(stderr, "refusing to overwrite existing %q (pass --force to replace)\n", cleaned)
			return domain.ExitInvalidInput
		}
	}
	if err := os.WriteFile(cleaned, []byte(defaultConfigTemplate), 0o600); err != nil {
		fmt.Fprintf(stderr, "failed to write %q: %v\n", cleaned, err)
		return domain.ExitInfraError
	}
	fmt.Fprintf(stdout, "wrote starter configuration to %s\n", cleaned)
	return domain.ExitPass
}

func cmdValidate(args []string, stdout, stderr io.Writer) int {
	if len(args) != 1 {
		fmt.Fprintln(stderr, "usage: faultline validate <config-file>")
		return domain.ExitInvalidInput
	}
	cfg, err := config.LoadFile(args[0])
	if err != nil {
		fmt.Fprintf(stderr, "INVALID %s: %v\n", args[0], err)
		return domain.ExitInvalidInput
	}
	fmt.Fprintf(stdout, "VALID %s (project=%s scenario=%s type=%s invariants=%d)\n",
		args[0], cfg.Project.Name, cfg.Scenario.Name, cfg.Scenario.Type, len(cfg.Scenario.Verification.Invariants))
	return domain.ExitPass
}

func cmdRun(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	fs.SetOutput(stderr)
	outDir := fs.String("out", "", "Directory for report.json, events.jsonl, and report.html")
	format := fs.String("format", "terminal", "Output format: terminal|json")
	seedFlag := fs.Int64("seed", 0, "Override scenario random seed")
	imageFlag := fs.String("image", "", "Override target application image")
	relayImage := fs.String("relay-image", sandbox.RelayImageDefault, "Image for isolated loopback netrelay")
	proxyImage := fs.String("proxy-image", sandbox.ProxyImageDefault, "Image for HTTP/payment fault proxy")
	pgProxyImage := fs.String("pgproxy-image", sandbox.PGProxyImageDefault, "Image for PostgreSQL 18 wire fault proxy")
	repeat := fs.Int("repeat", 1, "Number of sequential requests to send")
	demoMode := fs.Bool("demo-mode", false, "Explicitly pass FAULTLINE_DEMO_MODE=true to the target app container")
	if err := fs.Parse(args); err != nil {
		return domain.ExitInvalidInput
	}
	if fs.NArg() != 1 {
		fmt.Fprintln(stderr, "usage: faultline run [flags] <config-file>")
		return domain.ExitInvalidInput
	}
	fmtLower := strings.ToLower(*format)
	if fmtLower != "terminal" && fmtLower != "json" {
		fmt.Fprintf(stderr, "unsupported --format %q (expected terminal or json)\n", *format)
		return domain.ExitInvalidInput
	}
	if *repeat < 1 || *repeat > 50 {
		fmt.Fprintln(stderr, "--repeat must be between 1 and 50")
		return domain.ExitInvalidInput
	}

	cfg, err := config.LoadFile(fs.Arg(0))
	if err != nil {
		fmt.Fprintf(stderr, "INVALID %s: %v\n", fs.Arg(0), err)
		return domain.ExitInvalidInput
	}

	opts := runner.Options{
		FaultlineVersion: Version,
		OutDir:           *outDir,
		ImageOverride:    *imageFlag,
		RelayImage:       *relayImage,
		ProxyImage:       *proxyImage,
		PGProxyImage:     *pgProxyImage,
		RepeatCount:      *repeat,
		KeepArtifacts:    true,
		EnableDemoMode:   *demoMode,
	}
	seedSet := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "seed" {
			seedSet = true
		}
	})
	if seedSet {
		s := *seedFlag
		opts.SeedOverride = &s
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	report, err := runner.Execute(ctx, cfg, opts)
	if report != nil {
		switch fmtLower {
		case "json":
			enc := json.NewEncoder(stdout)
			enc.SetIndent("", "  ")
			if encErr := enc.Encode(report); encErr != nil {
				fmt.Fprintf(stderr, "failed encoding JSON report: %v\n", encErr)
				return domain.ExitInfraError
			}
		default:
			reports.FormatTerminal(stdout, report)
		}
		if err != nil && report.InfraError == "" {
			fmt.Fprintf(stderr, "run error: %v\n", err)
		}
		return report.ExitCode
	}
	fmt.Fprintf(stderr, "run failed: %v\n", err)
	return domain.ExitInvalidInput
}

func cmdSnapshot(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("snapshot", flag.ContinueOnError)
	fs.SetOutput(stderr)
	outPath := fs.String("out", "snapshot.json", "Output snapshot JSON path")
	if err := fs.Parse(args); err != nil {
		return domain.ExitInvalidInput
	}
	if fs.NArg() == 0 {
		fmt.Fprintln(stderr, "usage: faultline snapshot [--out path] <report1.json> [report2.json ...]")
		return domain.ExitInvalidInput
	}
	snap, err := reports.WriteDemoSnapshot(*outPath, Version, fs.Args())
	if err != nil {
		fmt.Fprintf(stderr, "snapshot failed: %v\n", err)
		if errors.Is(err, reports.ErrSnapshotIO) {
			return domain.ExitInfraError
		}
		return domain.ExitInvalidInput
	}
	fmt.Fprintf(stdout, "wrote snapshot %s (%d run(s))\n", *outPath, len(snap.Runs))
	return domain.ExitPass
}

func cmdCleanup(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("cleanup", flag.ContinueOnError)
	fs.SetOutput(stderr)
	runID := fs.String("run", "", "Clean up only resources matching this faultline.run_id")
	if err := fs.Parse(args); err != nil {
		return domain.ExitInvalidInput
	}
	if fs.NArg() != 0 {
		fmt.Fprintln(stderr, "cleanup does not accept positional arguments")
		return domain.ExitInvalidInput
	}

	if _, err := exec.LookPath("docker"); err != nil && os.Getenv("DOCKER_HOST") == "" {
		fmt.Fprintln(stdout, "cleanup: docker not found in PATH and DOCKER_HOST unset; nothing to clean up locally.")
		return domain.ExitPass
	}

	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()

	cli, err := sandbox.NewDockerClient()
	if err != nil {
		fmt.Fprintf(stderr, "cleanup failed to connect to Docker: %v\n", err)
		return domain.ExitInfraError
	}
	defer cli.Close()

	if *runID != "" {
		err = sandbox.CleanupRun(ctx, cli, *runID)
	} else {
		err = sandbox.CleanupAllManaged(ctx, cli)
	}
	if err != nil {
		fmt.Fprintf(stderr, "cleanup errors: %v\n", err)
		return domain.ExitInfraError
	}
	fmt.Fprintln(stdout, "cleanup: removed all matching Faultline-managed Docker resources.")
	return domain.ExitPass
}

type probe struct {
	name     string
	required bool
	status   string
	detail   string
}

func cmdDoctor(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("doctor", flag.ContinueOnError)
	fs.SetOutput(stderr)
	strict := fs.Bool("strict", false, "Exit non-zero if Docker (required for Phase 2+) is unavailable")
	if err := fs.Parse(args); err != nil {
		return domain.ExitInvalidInput
	}

	checks := []probe{
		{name: "go-runtime", required: true, status: "OK", detail: runtime.Version()},
		probeCommand("git", true, "git", "--version"),
		probeCommand("gh", false, "gh", "--version"),
		probeCommand("docker", *strict, "docker", "--version"),
		probeEnv("GOPATH", os.Getenv("GOPATH")),
		probeEnv("GOMODCACHE", os.Getenv("GOMODCACHE")),
		probeEnv("GOCACHE", os.Getenv("GOCACHE")),
		probeEnv("GH_CONFIG_DIR", os.Getenv("GH_CONFIG_DIR")),
	}
	if runtime.GOOS == "windows" {
		checks = append(checks, probeCommand("wsl", false, "wsl", "--status"))
	}

	fmt.Fprintln(stdout, "Faultline Doctor (Phase 6)")
	fmt.Fprintln(stdout, "--------------------------")
	failedRequired := false
	for _, c := range checks {
		fmt.Fprintf(stdout, "[%-4s] %-14s %s\n", c.status, c.name, c.detail)
		if c.required && c.status != "OK" {
			failedRequired = true
		}
	}
	if failedRequired {
		return domain.ExitInfraError
	}
	return domain.ExitPass
}

func probeCommand(name string, required bool, bin string, args ...string) probe {
	path, err := exec.LookPath(bin)
	if err != nil {
		status := "WARN"
		if required {
			status = "FAIL"
		}
		return probe{name: name, required: required, status: status, detail: fmt.Sprintf("%s not found in PATH", bin)}
	}
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	cmd := exec.CommandContext(ctx, path, args...)
	out, err := cmd.CombinedOutput()
	if ctx.Err() == context.DeadlineExceeded {
		return probe{name: name, required: required, status: "WARN", detail: fmt.Sprintf("%s timed out after 3s", bin)}
	}
	line := firstLine(string(out))
	if err != nil {
		status := "WARN"
		if required {
			status = "FAIL"
		}
		if line == "" {
			line = err.Error()
		}
		return probe{name: name, required: required, status: status, detail: line}
	}
	return probe{name: name, required: required, status: "OK", detail: line}
}

func probeEnv(name, val string) probe {
	if val == "" {
		return probe{name: name, required: false, status: "INFO", detail: "(unset; using tool default)"}
	}
	return probe{name: name, required: false, status: "OK", detail: val}
}

func firstLine(s string) string {
	// Strip UTF-16 null bytes occasionally emitted by Windows tools such as wsl.exe.
	cleaned := strings.ReplaceAll(s, "\x00", "")
	cleaned = strings.TrimSpace(cleaned)
	if idx := strings.IndexAny(cleaned, "\r\n"); idx >= 0 {
		return strings.TrimSpace(cleaned[:idx])
	}
	return cleaned
}
