package main

import (
	"context"
	"flag"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"time"

	"github.com/pratyush122/faultline-backend-reliability/internal/config"
)

const (
	Version = "0.1.0-phase0"

	ExitPass         = 0
	ExitInvariant    = 1
	ExitInvalidInput = 2
	ExitInfraError   = 3
	ExitInconclusive = 4
	ExitCancelled    = 5
)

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
		return ExitInvalidInput
	}

	switch args[0] {
	case "version", "--version", "-v":
		fmt.Fprintf(stdout, "faultline %s (%s/%s, %s)\n", Version, runtime.GOOS, runtime.GOARCH, runtime.Version())
		return ExitPass
	case "help", "--help", "-h":
		printUsage(stdout)
		return ExitPass
	case "init":
		return cmdInit(args[1:], stdout, stderr)
	case "validate":
		return cmdValidate(args[1:], stdout, stderr)
	case "doctor":
		return cmdDoctor(args[1:], stdout, stderr)
	case "cleanup":
		fmt.Fprintln(stdout, "cleanup: no managed sandbox containers created yet (Docker runner lands in Phase 2).")
		return ExitPass
	default:
		fmt.Fprintf(stderr, "unknown command: %q\n\n", args[0])
		printUsage(stderr)
		return ExitInvalidInput
	}
}

func printUsage(w io.Writer) {
	fmt.Fprintln(w, "Faultline — Data-aware backend reliability testing platform")
	fmt.Fprintln(w, "")
	fmt.Fprintln(w, "Usage:")
	fmt.Fprintln(w, "  faultline version                  Show CLI version and runtime")
	fmt.Fprintln(w, "  faultline init [--out path]        Generate a starter faultline.yaml")
	fmt.Fprintln(w, "  faultline validate <file>          Validate config against JSON Schema and security bounds")
	fmt.Fprintln(w, "  faultline doctor [--strict]        Check local toolchain and prerequisites")
	fmt.Fprintln(w, "  faultline cleanup                  Clean up Faultline-managed sandbox resources (Phase 2+)")
}

func cmdInit(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("init", flag.ContinueOnError)
	fs.SetOutput(stderr)
	outPath := fs.String("out", "faultline.yaml", "Output configuration path")
	force := fs.Bool("force", false, "Overwrite existing file")
	if err := fs.Parse(args); err != nil {
		return ExitInvalidInput
	}
	cleaned := filepath.Clean(*outPath)
	if !*force {
		if _, err := os.Stat(cleaned); err == nil {
			fmt.Fprintf(stderr, "refusing to overwrite existing %q (pass --force to replace)\n", cleaned)
			return ExitInvalidInput
		}
	}
	if err := os.WriteFile(cleaned, []byte(defaultConfigTemplate), 0o600); err != nil {
		fmt.Fprintf(stderr, "failed to write %q: %v\n", cleaned, err)
		return ExitInfraError
	}
	fmt.Fprintf(stdout, "wrote starter configuration to %s\n", cleaned)
	return ExitPass
}

func cmdValidate(args []string, stdout, stderr io.Writer) int {
	if len(args) != 1 {
		fmt.Fprintln(stderr, "usage: faultline validate <config-file>")
		return ExitInvalidInput
	}
	cfg, err := config.LoadFile(args[0])
	if err != nil {
		fmt.Fprintf(stderr, "INVALID %s: %v\n", args[0], err)
		return ExitInvalidInput
	}
	fmt.Fprintf(stdout, "VALID %s (project=%s scenario=%s type=%s invariants=%d)\n",
		args[0], cfg.Project.Name, cfg.Scenario.Name, cfg.Scenario.Type, len(cfg.Scenario.Verification.Invariants))
	return ExitPass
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
	strict := fs.Bool("strict", false, "Exit non-zero if Docker (required for Phase 1/2+) is unavailable")
	if err := fs.Parse(args); err != nil {
		return ExitInvalidInput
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

	fmt.Fprintln(stdout, "Faultline Doctor (Phase 0)")
	fmt.Fprintln(stdout, "--------------------------")
	failedRequired := false
	for _, c := range checks {
		fmt.Fprintf(stdout, "[%-4s] %-14s %s\n", c.status, c.name, c.detail)
		if c.required && c.status != "OK" {
			failedRequired = true
		}
	}
	if failedRequired {
		return ExitInfraError
	}
	return ExitPass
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
