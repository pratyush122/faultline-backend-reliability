package main

import (
	"context"
	"errors"
	"flag"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/jackc/pgx/v5/stdlib"
	"github.com/pratyush122/faultline-backend-reliability/internal/api"
	"github.com/pratyush122/faultline-backend-reliability/internal/artifacts"
	"github.com/pratyush122/faultline-backend-reliability/internal/queue"
	"github.com/pratyush122/faultline-backend-reliability/internal/telemetry"
	"github.com/pratyush122/faultline-backend-reliability/migrations"
)

const Version = "0.11.0-phase11"

func main() {
	listenAddr := flag.String("listen", "127.0.0.1:8080", "HTTP listen address")
	artifactDir := flag.String("artifact-dir", envOr("FAULTLINE_ARTIFACT_DIR", "./var/artifacts"), "Root directory for stored run artifacts")
	runMigrations := flag.Bool("migrate", true, "Apply embedded PostgreSQL migrations on startup")
	reaperInterval := flag.Duration("reaper-interval", 10*time.Second, "Lease-expiry reaper interval (0 to disable)")
	staleWorkerAfter := flag.Duration("worker-stale-after", 60*time.Second, "Mark workers offline after this heartbeat age")
	corsOrigins := flag.String("cors-origins", os.Getenv("FAULTLINE_CORS_ORIGINS"), "Comma-separated allowed CORS origins (empty disables CORS)")
	flag.Parse()

	logger := telemetry.NewLogger(os.Stdout, "json", slog.LevelInfo)
	dbURL := strings.TrimSpace(os.Getenv("DATABASE_URL"))
	if dbURL == "" {
		logger.Error("DATABASE_URL environment variable is required")
		os.Exit(2)
	}
	apiToken := strings.TrimSpace(os.Getenv("FAULTLINE_API_TOKEN"))
	workerToken := strings.TrimSpace(os.Getenv("FAULTLINE_WORKER_TOKEN"))
	if apiToken == "" || workerToken == "" || apiToken == workerToken {
		logger.Error("FAULTLINE_API_TOKEN and distinct FAULTLINE_WORKER_TOKEN are required (fail-closed)")
		os.Exit(2)
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	pool, err := pgxpool.New(ctx, dbURL)
	if err != nil {
		logger.Error("connect control-plane postgres failed", "error", telemetry.SafeError(err))
		os.Exit(3)
	}
	defer pool.Close()

	pingCtx, cancelPing := context.WithTimeout(ctx, 10*time.Second)
	err = pool.Ping(pingCtx)
	cancelPing()
	if err != nil {
		logger.Error("ping control-plane postgres failed", "error", telemetry.SafeError(err))
		os.Exit(3)
	}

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
		logger.Info("control-plane migrations applied")
	}

	artStore, err := artifacts.NewStore(*artifactDir)
	if err != nil {
		logger.Error("initialize artifact store failed", "error", telemetry.SafeError(err))
		os.Exit(3)
	}

	store := queue.NewStore(pool)
	var origins []string
	if strings.TrimSpace(*corsOrigins) != "" {
		origins = strings.Split(*corsOrigins, ",")
	}
	srv, err := api.NewServer(api.ServerConfig{
		Store:               store,
		Artifacts:           artStore,
		APIToken:            apiToken,
		WorkerToken:         workerToken,
		GitHubWebhookSecret: os.Getenv("GITHUB_WEBHOOK_SECRET"),
		CORSOrigins:         origins,
		Version:             Version,
		Logger:              logger,
	})
	if err != nil {
		logger.Error("build API server failed", "error", telemetry.SafeError(err))
		os.Exit(2)
	}

	var bgWG sync.WaitGroup
	if *reaperInterval > 0 {
		bgWG.Add(1)
		go func() {
			defer bgWG.Done()
			ticker := time.NewTicker(*reaperInterval)
			defer ticker.Stop()
			for {
				select {
				case <-ctx.Done():
					return
				case <-ticker.C:
					rCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
					if n, rErr := store.ReapExpiredLeases(rCtx, 2*time.Second); rErr != nil && ctx.Err() == nil {
						logger.Error("lease reaper failed", "error", telemetry.SafeError(rErr))
					} else if n > 0 {
						logger.Info("reaped expired leases", "count", n)
					}
					_, _ = store.MarkStaleWorkersOffline(rCtx, *staleWorkerAfter)
					cancel()
				}
			}
		}()
	}
	defer bgWG.Wait()

	httpSrv := &http.Server{
		Addr:              *listenAddr,
		Handler:           srv.Handler(),
		ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout:       15 * time.Second,
		WriteTimeout:      30 * time.Second,
		IdleTimeout:       60 * time.Second,
	}

	go func() {
		<-ctx.Done()
		shutCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = httpSrv.Shutdown(shutCtx)
	}()

	logger.Info("faultline api listening", "addr", *listenAddr, "version", Version)
	if err := httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		logger.Error("api server exited with error", "error", telemetry.SafeError(err))
		os.Exit(3)
	}
}

func envOr(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}
