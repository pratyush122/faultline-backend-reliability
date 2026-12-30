package main

import (
	"context"
	"flag"
	"log/slog"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pratyush122/faultline-backend-reliability/internal/artifacts"
	"github.com/pratyush122/faultline-backend-reliability/internal/domain"
	"github.com/pratyush122/faultline-backend-reliability/internal/queue"
	"github.com/pratyush122/faultline-backend-reliability/internal/runner"
	"github.com/pratyush122/faultline-backend-reliability/internal/sandbox"
	"github.com/pratyush122/faultline-backend-reliability/internal/telemetry"
	"github.com/pratyush122/faultline-backend-reliability/internal/worker"
	"github.com/pratyush122/faultline-backend-reliability/migrations"
)

const Version = "1.1.1"

func main() {
	workerID := flag.String("id", envOr("FAULTLINE_WORKER_ID", defaultWorkerID()), "Unique worker ID")
	artifactDir := flag.String("artifact-dir", envOr("FAULTLINE_ARTIFACT_DIR", "./var/artifacts"), "Root directory for stored run artifacts")
	pollInterval := flag.Duration("poll-interval", 1*time.Second, "Fallback queue polling interval")
	leaseDuration := flag.Duration("lease-duration", 30*time.Second, "Job lease duration")
	reaperInterval := flag.Duration("reaper-interval", 0, "Optional standalone lease reaper interval (0 disables)")
	runMigrations := flag.Bool("migrate", false, "Apply embedded PostgreSQL migrations before starting worker")
	demoMode := flag.Bool("demo-mode", false, "Pass FAULTLINE_DEMO_MODE=true into sandboxed target apps")
	runtimeName := flag.String("runtime", envOr("FAULTLINE_SANDBOX_RUNTIME", "docker"), "Sandbox isolation runtime: docker|gvisor|kata|firecracker")
	relayImage := flag.String("relay-image", sandbox.RelayImageDefault, "Image for isolated loopback netrelay")
	proxyImage := flag.String("proxy-image", sandbox.ProxyImageDefault, "Image for HTTP/payment fault proxy")
	pgProxyImage := flag.String("pgproxy-image", sandbox.PGProxyImageDefault, "Image for PostgreSQL 18 wire fault proxy")
	flag.Parse()

	logger := telemetry.NewLogger(os.Stdout, "json", slog.LevelInfo)
	dbURL := strings.TrimSpace(os.Getenv("DATABASE_URL"))
	if dbURL == "" {
		logger.Error("DATABASE_URL environment variable is required")
		os.Exit(2)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	rtProfile, err := sandbox.ResolveRuntime(*runtimeName)
	if err != nil {
		logger.Error("invalid sandbox runtime", "error", telemetry.SafeError(err))
		os.Exit(2)
	}
	shutdownOTel, otelEnabled, err := telemetry.InitTracer(ctx, "faultline-worker", Version)
	if err != nil {
		logger.Error("initialize OpenTelemetry tracer failed", "error", telemetry.SafeError(err))
		os.Exit(3)
	}
	if otelEnabled {
		logger.Info("OpenTelemetry trace export enabled")
	}
	defer func() {
		shutCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = shutdownOTel(shutCtx)
	}()

	pool, err := pgxpool.New(ctx, dbURL)
	if err != nil {
		logger.Error("connect control-plane postgres failed", "error", telemetry.SafeError(err))
		os.Exit(3)
	}
	defer pool.Close()

	if *runMigrations {
		sqlDB := stdlib.OpenDBFromPool(pool)
		migCtx, cancelMig := context.WithTimeout(ctx, 30*time.Second)
		err := migrations.Up(migCtx, sqlDB)
		cancelMig()
		_ = sqlDB.Close()
		if err != nil {
			logger.Error("apply migrations failed", "error", telemetry.SafeError(err))
			os.Exit(3)
		}
	}

	artStore, err := artifacts.NewStore(*artifactDir)
	if err != nil {
		logger.Error("initialize artifact store failed", "error", telemetry.SafeError(err))
		os.Exit(3)
	}

	execFn := func(jobCtx context.Context, cj *queue.ClaimedJob, outDir string) (*domain.RunReport, error) {
		seed := cj.Seed
		return runner.Execute(jobCtx, &cj.Config, runner.Options{
			FaultlineVersion: Version,
			RunIDOverride:    cj.RunID,
			OutDir:           outDir,
			SeedOverride:     &seed,
			RelayImage:       *relayImage,
			ProxyImage:       *proxyImage,
			PGProxyImage:     *pgProxyImage,
			KeepArtifacts:    true,
			EnableDemoMode:   *demoMode,
			RuntimeOverride:  rtProfile.Name,
		})
	}

	wk, err := worker.New(queue.NewStore(pool), execFn, worker.Options{
		WorkerID:       *workerID,
		Version:        Version,
		PollInterval:   *pollInterval,
		LeaseDuration:  *leaseDuration,
		ReaperInterval: *reaperInterval,
		Capabilities: map[string]any{
			"concurrency":    1,
			"sandbox":        "docker",
			"runtime":        rtProfile.Name,
			"isolation_tier": rtProfile.IsolationTier,
			"demo_mode":      *demoMode,
		},
		ArtifactStore: artStore,
		Logger:        logger,
	})
	if err != nil {
		logger.Error("initialize worker failed", "error", telemetry.SafeError(err))
		os.Exit(2)
	}

	if err := wk.Run(ctx); err != nil {
		logger.Error("worker exited with error", "error", telemetry.SafeError(err))
		os.Exit(3)
	}
	logger.Info("worker stopped cleanly", "worker_id", *workerID)
}

func defaultWorkerID() string {
	host, err := os.Hostname()
	if err != nil || host == "" {
		host = "worker"
	}
	id, err := queue.NewUUID()
	if err != nil {
		return host
	}
	return host + "-" + id[:8]
}

func envOr(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}
