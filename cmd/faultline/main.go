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
	gh "github.com/pratyush122/faultline-backend-reliability/internal/github"
	"github.com/pratyush122/faultline-backend-reliability/internal/minimize"
	"github.com/pratyush122/faultline-backend-reliability/internal/replay"
	"github.com/pratyush122/faultline-backend-reliability/internal/reports"
	"github.com/pratyush122/faultline-backend-reliability/internal/runner"
	"github.com/pratyush122/faultline-backend-reliability/internal/sandbox"
	"github.com/pratyush122/faultline-backend-reliability/internal/telemetry"
)

const Version = "1.2.0"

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
	case "replay":
		return cmdReplay(args[1:], stdout, stderr)
	case "minimize":
		return cmdMinimize(args[1:], stdout, stderr)
	case "snapshot":
		return cmdSnapshot(args[1:], stdout, stderr)
	case "pr-report":
		return cmdPRReport(args[1:], stdout, stderr)
	case "sarif":
		return cmdSarif(args[1:], stdout, stderr)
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
	fmt.Fprintln(w, "  faultline replay [flags] <yaml>    Reproduce a recorded failure artifact (m/k rate)")
	fmt.Fprintln(w, "  faultline minimize [flags] <yaml>  Shrink a failing replay artifact via causal ddmin")
	fmt.Fprintln(w, "  faultline snapshot --out <f> <r..> Export redacted snapshot.json for static dashboard")
	fmt.Fprintln(w, "  faultline sarif [--out <f>] <r..>  Export OASIS SARIF v2.1.0 report(s)")
	fmt.Fprintln(w, "  faultline pr-report [flags] <r..>  Render (or post via GITHUB_TOKEN) Markdown PR report")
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
	format := fs.String("format", "terminal", "Output format: terminal|json|sarif")
	sarifOut := fs.String("sarif-out", "", "Optional path to atomically write SARIF v2.1.0 output alongside stdout format")
	seedFlag := fs.Int64("seed", 0, "Override scenario random seed")
	imageFlag := fs.String("image", "", "Override target application image")
	relayImage := fs.String("relay-image", sandbox.RelayImageDefault, "Image for isolated loopback netrelay")
	proxyImage := fs.String("proxy-image", sandbox.ProxyImageDefault, "Image for HTTP/payment fault proxy")
	pgProxyImage := fs.String("pgproxy-image", sandbox.PGProxyImageDefault, "Image for PostgreSQL 18 wire fault proxy")
	repeat := fs.Int("repeat", 1, "Number of sequential requests to send")
	demoMode := fs.Bool("demo-mode", false, "Explicitly pass FAULTLINE_DEMO_MODE=true to the target app container")
	runtimeFlag := fs.String("runtime", "", "Override sandbox runtime: docker|gvisor|kata|firecracker")
	if err := fs.Parse(args); err != nil {
		return domain.ExitInvalidInput
	}
	if fs.NArg() != 1 {
		fmt.Fprintln(stderr, "usage: faultline run [flags] <config-file>")
		return domain.ExitInvalidInput
	}
	fmtLower := strings.ToLower(*format)
	if fmtLower != "terminal" && fmtLower != "json" && fmtLower != "sarif" {
		fmt.Fprintf(stderr, "unsupported --format %q (expected terminal, json, or sarif)\n", *format)
		return domain.ExitInvalidInput
	}
	sarifOutSet := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "sarif-out" {
			sarifOutSet = true
		}
	})
	if sarifOutSet {
		if code := validateOutputFilePath(*sarifOut, "SARIF report", stderr); code != domain.ExitPass {
			return code
		}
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
		RuntimeOverride:  *runtimeFlag,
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

	shutdownOTel, _, otelErr := telemetry.InitTracer(ctx, "faultline-cli", Version)
	if otelErr == nil {
		defer func() {
			shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = shutdownOTel(shutCtx)
		}()
	}

	report, err := runner.Execute(ctx, cfg, opts)
	if report != nil {
		if sarifOutSet {
			if sErr := reports.WriteSARIFFile(*sarifOut, []*domain.RunReport{report}); sErr != nil {
				fmt.Fprintf(stderr, "failed writing SARIF report: %v\n", sErr)
				return domain.ExitInfraError
			}
		}
		switch fmtLower {
		case "json":
			enc := json.NewEncoder(stdout)
			enc.SetIndent("", "  ")
			if encErr := enc.Encode(report); encErr != nil {
				fmt.Fprintf(stderr, "failed encoding JSON report: %v\n", encErr)
				return domain.ExitInfraError
			}
		case "sarif":
			if sErr := reports.WriteSARIF(stdout, []*domain.RunReport{report}); sErr != nil {
				fmt.Fprintf(stderr, "failed encoding SARIF report: %v\n", sErr)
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

func cmdReplay(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("replay", flag.ContinueOnError)
	fs.SetOutput(stderr)
	repeat := fs.Int("repeat", 1, "Number of reproduction attempts (1..50)")
	imageFlag := fs.String("image", "", "Override application image (disables digest pinning)")
	requireDigest := fs.Bool("require-digest", false, "Fail if artifact lacks a pullable @sha256: repo digest")
	format := fs.String("format", "terminal", "Output format: terminal|json")
	relayImage := fs.String("relay-image", sandbox.RelayImageDefault, "Image for isolated loopback netrelay")
	proxyImage := fs.String("proxy-image", sandbox.ProxyImageDefault, "Image for HTTP/payment fault proxy")
	pgProxyImage := fs.String("pgproxy-image", sandbox.PGProxyImageDefault, "Image for PostgreSQL 18 wire fault proxy")
	demoMode := fs.Bool("demo-mode", false, "Explicitly pass FAULTLINE_DEMO_MODE=true to the target app container")
	if err := fs.Parse(args); err != nil {
		return domain.ExitInvalidInput
	}
	if fs.NArg() != 1 {
		fmt.Fprintln(stderr, "usage: faultline replay [flags] <replay.yaml>")
		return domain.ExitInvalidInput
	}
	if *repeat < 1 || *repeat > replay.MaxReplayRepeat {
		fmt.Fprintf(stderr, "--repeat must be between 1 and %d\n", replay.MaxReplayRepeat)
		return domain.ExitInvalidInput
	}
	fmtLower := strings.ToLower(*format)
	if fmtLower != "terminal" && fmtLower != "json" {
		fmt.Fprintf(stderr, "unsupported --format %q (expected terminal or json)\n", *format)
		return domain.ExitInvalidInput
	}

	artPath := fs.Arg(0)
	art, err := replay.LoadYAML(artPath)
	if err != nil {
		fmt.Fprintf(stderr, "load replay %q failed: %v\n", artPath, err)
		if errors.Is(err, replay.ErrArtifactIO) {
			return domain.ExitInfraError
		}
		return domain.ExitInvalidInput
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	runFn := func(rCtx context.Context, cfg *config.Config, imgOverride string, seed int64, reqs []replay.ReplayRequest) (*domain.RunReport, error) {
		s := seed
		return runner.Execute(rCtx, cfg, runner.Options{
			FaultlineVersion: Version,
			SeedOverride:     &s,
			ImageOverride:    imgOverride,
			RelayImage:       *relayImage,
			ProxyImage:       *proxyImage,
			PGProxyImage:     *pgProxyImage,
			KeepArtifacts:    false,
			EnableDemoMode:   *demoMode,
			RequestsOverride: reqs,
		})
	}

	res, err := replay.Reproduce(ctx, art, replay.ReplayOptions{
		Repeat:        *repeat,
		ImageOverride: *imageFlag,
		RequireDigest: *requireDigest,
	}, runFn)
	if res != nil {
		res.ArtifactPath = artPath
		if fmtLower == "json" {
			enc := json.NewEncoder(stdout)
			enc.SetIndent("", "  ")
			if encErr := enc.Encode(res); encErr != nil {
				fmt.Fprintf(stderr, "failed encoding replay JSON: %v\n", encErr)
				return domain.ExitInfraError
			}
		} else {
			replay.FormatReplayTerminal(stdout, res)
		}
	}
	if ctx.Err() != nil {
		return domain.ExitCancelled
	}
	if err != nil {
		fmt.Fprintf(stderr, "replay failed: %v\n", err)
		return domain.ExitInvalidInput
	}
	switch res.Classification {
	case "passed", "not_reproduced":
		return domain.ExitPass
	case "reproduced", "flaky", "regressed":
		return domain.ExitInvariant
	case "inconclusive":
		return domain.ExitInconclusive
	default:
		return domain.ExitInfraError
	}
}

func cmdMinimize(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("minimize", flag.ContinueOnError)
	fs.SetOutput(stderr)
	outPath := fs.String("out", "minimized-replay.yaml", "Output path for minimized replay.yaml")
	maxAttempts := fs.Int("max-attempts", minimize.DefaultMaxAttempts, "Maximum ddmin + confirm attempts (1..200)")
	maxDuration := fs.Duration("max-duration", minimize.DefaultMaxDuration, "Maximum minimization duration (up to 30m)")
	confirmRuns := fs.Int("confirm", minimize.DefaultConfirmRuns, "Confirmation attempts on minimized sequence (0..10)")
	imageFlag := fs.String("image", "", "Override application image (disables digest pinning)")
	requireDigest := fs.Bool("require-digest", false, "Fail if artifact lacks a pullable @sha256: repo digest")
	format := fs.String("format", "terminal", "Output format: terminal|json")
	relayImage := fs.String("relay-image", sandbox.RelayImageDefault, "Image for isolated loopback netrelay")
	proxyImage := fs.String("proxy-image", sandbox.ProxyImageDefault, "Image for HTTP/payment fault proxy")
	pgProxyImage := fs.String("pgproxy-image", sandbox.PGProxyImageDefault, "Image for PostgreSQL 18 wire fault proxy")
	demoMode := fs.Bool("demo-mode", false, "Explicitly pass FAULTLINE_DEMO_MODE=true to the target app container")
	if err := fs.Parse(args); err != nil {
		return domain.ExitInvalidInput
	}
	if fs.NArg() != 1 {
		fmt.Fprintln(stderr, "usage: faultline minimize [flags] <replay.yaml>")
		return domain.ExitInvalidInput
	}
	if *maxAttempts < 1 || *maxAttempts > minimize.MaxAllowedAttempts {
		fmt.Fprintf(stderr, "--max-attempts must be between 1 and %d\n", minimize.MaxAllowedAttempts)
		return domain.ExitInvalidInput
	}
	if *maxDuration <= 0 || *maxDuration > minimize.MaxAllowedDuration {
		fmt.Fprintf(stderr, "--max-duration must be in (0, %s]\n", minimize.MaxAllowedDuration)
		return domain.ExitInvalidInput
	}
	if *confirmRuns < 0 || *confirmRuns > minimize.MaxConfirmRuns {
		fmt.Fprintf(stderr, "--confirm must be between 0 and %d\n", minimize.MaxConfirmRuns)
		return domain.ExitInvalidInput
	}
	fmtLower := strings.ToLower(*format)
	if fmtLower != "terminal" && fmtLower != "json" {
		fmt.Fprintf(stderr, "unsupported --format %q (expected terminal or json)\n", *format)
		return domain.ExitInvalidInput
	}
	cleanedOut := strings.TrimSpace(*outPath)
	if cleanedOut == "" {
		fmt.Fprintln(stderr, "--out path must not be empty")
		return domain.ExitInvalidInput
	}
	if fi, statErr := os.Stat(filepath.Clean(cleanedOut)); statErr == nil && fi.IsDir() {
		fmt.Fprintf(stderr, "--out path %q is a directory\n", cleanedOut)
		return domain.ExitInfraError
	}

	artPath := fs.Arg(0)
	art, err := replay.LoadYAML(artPath)
	if err != nil {
		fmt.Fprintf(stderr, "load replay %q failed: %v\n", artPath, err)
		if errors.Is(err, replay.ErrArtifactIO) {
			return domain.ExitInfraError
		}
		return domain.ExitInvalidInput
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	runFn := func(rCtx context.Context, cfg *config.Config, imgOverride string, seed int64, reqs []replay.ReplayRequest) (*domain.RunReport, error) {
		s := seed
		return runner.Execute(rCtx, cfg, runner.Options{
			FaultlineVersion: Version,
			SeedOverride:     &s,
			ImageOverride:    imgOverride,
			RelayImage:       *relayImage,
			ProxyImage:       *proxyImage,
			PGProxyImage:     *pgProxyImage,
			KeepArtifacts:    false,
			EnableDemoMode:   *demoMode,
			RequestsOverride: reqs,
		})
	}

	res, err := minimize.Minimize(ctx, art, minimize.Options{
		MaxAttempts:   *maxAttempts,
		MaxDuration:   *maxDuration,
		ConfirmRuns:   *confirmRuns,
		ImageOverride: *imageFlag,
		RequireDigest: *requireDigest,
	}, runFn)
	if res != nil && res.Minimized != nil {
		if wErr := replay.WriteYAML(cleanedOut, res.Minimized); wErr != nil {
			fmt.Fprintf(stderr, "write minimized replay failed: %v\n", wErr)
			return domain.ExitInfraError
		}
	}
	if res != nil {
		if fmtLower == "json" {
			enc := json.NewEncoder(stdout)
			enc.SetIndent("", "  ")
			if encErr := enc.Encode(res); encErr != nil {
				fmt.Fprintf(stderr, "failed encoding minimize JSON: %v\n", encErr)
				return domain.ExitInfraError
			}
			if res.Minimized != nil {
				fmt.Fprintf(stderr, "wrote minimized replay to %s\n", cleanedOut)
			}
		} else {
			minimize.FormatMinimizeTerminal(stdout, res)
			if res.Minimized != nil {
				fmt.Fprintf(stdout, "Wrote minimized replay: %s\n", cleanedOut)
			}
		}
	}
	if ctx.Err() != nil {
		return domain.ExitCancelled
	}
	if err != nil {
		fmt.Fprintf(stderr, "minimize failed: %v\n", err)
		return domain.ExitInvalidInput
	}
	switch res.Status {
	case "minimized", "already_minimal":
		return domain.ExitPass
	default:
		return domain.ExitInconclusive
	}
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

func cmdPRReport(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("pr-report", flag.ContinueOnError)
	fs.SetOutput(stderr)
	outPath := fs.String("out", "", "Optional output Markdown path (defaults to stdout)")
	repo := fs.String("repo", "", "GitHub repository owner/repo")
	prNum := fs.Int("pr", 0, "Pull request number")
	commitSHA := fs.String("commit", "", "Commit SHA pinned to the report")
	post := fs.Bool("post", false, "Upsert the comment via GitHub API (reads GITHUB_TOKEN or GITHUB_APP_* env)")
	authorLogin := fs.String("author", "github-actions[bot]", "Only update existing PR comments authored by this login (defaults to empty when using GitHub App auth; empty disables check)")
	apiBase := fs.String("github-api-url", "", "Optional GitHub API base URL (defaults to https://api.github.com)")
	if err := fs.Parse(args); err != nil {
		return domain.ExitInvalidInput
	}
	authorSet := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "author" {
			authorSet = true
		}
	})
	if fs.NArg() == 0 {
		fmt.Fprintln(stderr, "usage: faultline pr-report [flags] <report1.json> [report2.json ...]")
		return domain.ExitInvalidInput
	}
	var appAuth *gh.AppTokenSource
	var appInstID int64
	var usingAppAuth bool
	if *post {
		if _, err := gh.NormalizeRepo(*repo); err != nil || *prNum <= 0 {
			fmt.Fprintln(stderr, "--post requires valid --repo owner/repo and positive --pr number")
			return domain.ExitInvalidInput
		}
		var aErr error
		appAuth, appInstID, usingAppAuth, aErr = gh.LoadAppAuthFromEnv(*apiBase)
		if aErr != nil {
			fmt.Fprintf(stderr, "invalid GitHub App auth config: %v\n", aErr)
			return domain.ExitInvalidInput
		}
		if !usingAppAuth && strings.TrimSpace(os.Getenv("GITHUB_TOKEN")) == "" {
			fmt.Fprintln(stderr, "--post requires GITHUB_TOKEN or GITHUB_APP_ID + GITHUB_APP_INSTALLATION_ID + GITHUB_APP_PRIVATE_KEY(_PATH)")
			return domain.ExitInvalidInput
		}
	}
	if strings.TrimSpace(*outPath) != "" {
		if code := validateOutputFilePath(*outPath, "PR report", stderr); code != domain.ExitPass {
			return code
		}
	}

	reps, code := loadReportFiles(fs.Args(), stderr)
	if code != domain.ExitPass {
		return code
	}

	md := gh.RenderMarkdownReport(reps, gh.PRMetadata{
		Repository: *repo,
		PRNumber:   *prNum,
		CommitSHA:  *commitSHA,
	})

	if strings.TrimSpace(*outPath) != "" {
		cleaned := filepath.Clean(*outPath)
		if err := os.WriteFile(cleaned, []byte(md), 0o600); err != nil {
			fmt.Fprintf(stderr, "write PR report %q failed: %v\n", cleaned, err)
			return domain.ExitInfraError
		}
		fmt.Fprintf(stdout, "wrote PR report %s (%d run(s))\n", cleaned, len(reps))
	} else {
		_, _ = io.WriteString(stdout, md)
	}

	if *post {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		token := os.Getenv("GITHUB_TOKEN")
		if usingAppAuth {
			var tErr error
			token, tErr = appAuth.InstallationToken(ctx, appInstID)
			if tErr != nil {
				fmt.Fprintf(stderr, "mint GitHub App installation token failed: %v\n", tErr)
				return domain.ExitInfraError
			}
		}
		effectiveAuthor := *authorLogin
		if usingAppAuth && !authorSet {
			effectiveAuthor = ""
		}
		res, err := gh.UpsertPRComment(ctx, gh.ClientConfig{
			BaseURL:     *apiBase,
			Token:       token,
			Repository:  *repo,
			AuthorLogin: effectiveAuthor,
		}, *prNum, md)
		if err != nil {
			fmt.Fprintf(stderr, "post PR comment failed: %v\n", err)
			return domain.ExitInfraError
		}
		action := "created"
		if res.Updated {
			action = "updated"
		}
		fmt.Fprintf(stdout, "%s PR comment %d (%s)\n", action, res.CommentID, res.HTMLURL)
	}
	return domain.ExitPass
}

func cmdSarif(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("sarif", flag.ContinueOnError)
	fs.SetOutput(stderr)
	outPath := fs.String("out", "", "Optional output SARIF v2.1.0 path (defaults to stdout)")
	if err := fs.Parse(args); err != nil {
		return domain.ExitInvalidInput
	}
	if fs.NArg() == 0 {
		fmt.Fprintln(stderr, "usage: faultline sarif [--out path] <report1.json> [report2.json ...]")
		return domain.ExitInvalidInput
	}
	outSet := false
	fs.Visit(func(f *flag.Flag) {
		if f.Name == "out" {
			outSet = true
		}
	})
	if outSet {
		if code := validateOutputFilePath(*outPath, "SARIF report", stderr); code != domain.ExitPass {
			return code
		}
	}

	reps, code := loadReportFiles(fs.Args(), stderr)
	if code != domain.ExitPass {
		return code
	}

	if outSet {
		if err := reports.WriteSARIFFile(*outPath, reps); err != nil {
			fmt.Fprintf(stderr, "write SARIF report failed: %v\n", err)
			if errors.Is(err, reports.ErrSARIFIO) {
				return domain.ExitInfraError
			}
			return domain.ExitInvalidInput
		}
		fmt.Fprintf(stdout, "wrote SARIF report %s (%d run(s))\n", filepath.Clean(strings.TrimSpace(*outPath)), len(reps))
		return domain.ExitPass
	}
	if err := reports.WriteSARIF(stdout, reps); err != nil {
		fmt.Fprintf(stderr, "encode SARIF report failed: %v\n", err)
		return domain.ExitInfraError
	}
	return domain.ExitPass
}

func validateOutputFilePath(rawPath, label string, stderr io.Writer) int {
	trimmed := strings.TrimSpace(rawPath)
	if trimmed == "" {
		fmt.Fprintf(stderr, "%s output path must not be empty\n", label)
		return domain.ExitInvalidInput
	}
	cleaned := filepath.Clean(trimmed)
	if fi, statErr := os.Lstat(cleaned); statErr == nil {
		if fi.IsDir() || fi.Mode()&os.ModeSymlink != 0 {
			fmt.Fprintf(stderr, "refusing to write %s to directory or symlink %q\n", label, cleaned)
			return domain.ExitInfraError
		}
	}
	return domain.ExitPass
}

func loadReportFiles(paths []string, stderr io.Writer) ([]*domain.RunReport, int) {
	const (
		maxReportBytes     = 16 << 20 // 16 MiB per report file
		maxTotalReportSize = 64 << 20 // 64 MiB aggregate across all reports
		maxReportFiles     = 100
	)
	if len(paths) > maxReportFiles {
		fmt.Fprintf(stderr, "too many report files (%d > %d)\n", len(paths), maxReportFiles)
		return nil, domain.ExitInvalidInput
	}
	reps := make([]*domain.RunReport, 0, len(paths))
	seenIDs := make(map[string]struct{}, len(paths))
	var totalBytes int64
	for _, p := range paths {
		f, err := os.Open(p)
		if err != nil {
			fmt.Fprintf(stderr, "open report %q failed: %v\n", p, err)
			return nil, domain.ExitInfraError
		}
		data, readErr := io.ReadAll(io.LimitReader(f, maxReportBytes+1))
		_ = f.Close()
		if readErr != nil {
			fmt.Fprintf(stderr, "read report %q failed: %v\n", p, readErr)
			return nil, domain.ExitInfraError
		}
		if len(data) > maxReportBytes {
			fmt.Fprintf(stderr, "report %q exceeds %d bytes\n", p, maxReportBytes)
			return nil, domain.ExitInvalidInput
		}
		totalBytes += int64(len(data))
		if totalBytes > maxTotalReportSize {
			fmt.Fprintf(stderr, "aggregate report size exceeds %d bytes\n", maxTotalReportSize)
			return nil, domain.ExitInvalidInput
		}
		var rep domain.RunReport
		if err := json.Unmarshal(data, &rep); err != nil {
			fmt.Fprintf(stderr, "parse report %q failed: %v\n", p, err)
			return nil, domain.ExitInvalidInput
		}
		if rep.SchemaVersion != "1" || strings.TrimSpace(rep.RunID) == "" {
			fmt.Fprintf(stderr, "report %q must have schema_version \"1\" and non-empty run_id\n", p)
			return nil, domain.ExitInvalidInput
		}
		if _, dup := seenIDs[rep.RunID]; dup {
			fmt.Fprintf(stderr, "duplicate run_id %q in report inputs\n", rep.RunID)
			return nil, domain.ExitInvalidInput
		}
		seenIDs[rep.RunID] = struct{}{}
		reps = append(reps, &rep)
	}
	return reps, domain.ExitPass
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
	if _, err := exec.LookPath("docker"); err == nil || os.Getenv("DOCKER_HOST") != "" {
		rCtx, rCancel := context.WithTimeout(context.Background(), 3*time.Second)
		if cli, err := sandbox.NewDockerClient(); err == nil {
			if rts, err := sandbox.ListAvailableRuntimes(rCtx, cli); err == nil {
				checks = append(checks, probe{name: "oci-runtimes", required: false, status: "OK", detail: strings.Join(rts, ", ")})
			}
			_ = cli.Close()
		}
		rCancel()
	}

	fmt.Fprintf(stdout, "Faultline Doctor (v%s)\n", Version)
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
