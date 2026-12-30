package main

import (
	"context"
	"errors"
	"flag"
	"log/slog"
	"math"
	"net/http"
	"os"
	"os/signal"
	"strconv"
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

const Version = "1.1.1"

func main() {
	listenAddr := flag.String("listen", "127.0.0.1:8080", "HTTP listen address")
	artifactDir := flag.String("artifact-dir", envOr("FAULTLINE_ARTIFACT_DIR", "./var/artifacts"), "Root directory for stored run artifacts")
	runMigrations := flag.Bool("migrate", true, "Apply embedded PostgreSQL migrations on startup")
	reaperInterval := flag.Duration("reaper-interval", 10*time.Second, "Lease-expiry reaper interval (0 to disable)")
	staleWorkerAfter := flag.Duration("worker-stale-after", 60*time.Second, "Mark workers offline after this heartbeat age")
	corsOrigins := flag.String("cors-origins", os.Getenv("FAULTLINE_CORS_ORIGINS"), "Comma-separated allowed CORS origins (empty disables CORS)")
	rateLimitRPS := flag.Float64("rate-limit-rps", envFloat("FAULTLINE_RATE_LIMIT_RPS", 20), "Per-IP API rate limit in requests/sec (0 disables)")
	rateLimitBurst := flag.Int("rate-limit-burst", 40, "Per-IP API rate limit burst size")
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

	shutdownOTel, otelEnabled, err := telemetry.InitTracer(ctx, "faultline-api", Version)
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

	var oidcVerifier *api.OIDCVerifier
	if issuer := strings.TrimSpace(os.Getenv("FAULTLINE_OIDC_ISSUER")); issuer != "" {
		oidcVerifier, err = api.NewOIDCVerifier(api.OIDCConfig{
			Issuer:        issuer,
			Audience:      os.Getenv("FAULTLINE_OIDC_AUDIENCE"),
			JWKSURL:       os.Getenv("FAULTLINE_OIDC_JWKS_URL"),
			RoleClaim:     os.Getenv("FAULTLINE_OIDC_ROLE_CLAIM"),
			AdminRoles:    splitCSV(os.Getenv("FAULTLINE_OIDC_ADMIN_ROLES")),
			OperatorRoles: splitCSV(os.Getenv("FAULTLINE_OIDC_OPERATOR_ROLES")),
			ViewerRoles:   splitCSV(os.Getenv("FAULTLINE_OIDC_VIEWER_ROLES")),
		})
		if err != nil {
			logger.Error("initialize OIDC verifier failed", "error", telemetry.SafeError(err))
			os.Exit(2)
		}
		logger.Info("OIDC JWT authentication enabled", "issuer", issuer)
	}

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
		ControlDBURL:        dbURL,
		OIDC:                oidcVerifier,
		CORSOrigins:         origins,
		RateLimitRPS:        *rateLimitRPS,
		RateLimitBurst:      *rateLimitBurst,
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
					cancel()
					sCtx, sCancel := context.WithTimeout(ctx, 5*time.Second)
					if _, sErr := store.MarkStaleWorkersOffline(sCtx, *staleWorkerAfter); sErr != nil && ctx.Err() == nil {
						logger.Error("mark stale workers offline failed", "error", telemetry.SafeError(sErr))
					}
					sCancel()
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

	shutdownDone := make(chan struct{})
	go func() {
		defer close(shutdownDone)
		<-ctx.Done()
		shutCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		_ = httpSrv.Shutdown(shutCtx)
	}()

	logger.Info("faultline api listening", "addr", *listenAddr, "version", Version)
	if err := httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		logger.Error("api server exited with error", "error", telemetry.SafeError(err))
		stop()
		<-shutdownDone
		os.Exit(3)
	}
	// Wait for in-flight HTTP handlers to finish before defer pool.Close() runs.
	<-shutdownDone
}

func envOr(key, fallback string) string {
	if v := strings.TrimSpace(os.Getenv(key)); v != "" {
		return v
	}
	return fallback
}

func envFloat(key string, fallback float64) float64 {
	raw := strings.TrimSpace(os.Getenv(key))
	if raw == "" {
		return fallback
	}
	v, err := strconv.ParseFloat(raw, 64)
	if err != nil || math.IsNaN(v) || math.IsInf(v, 0) || v < 0 {
		return fallback
	}
	return v
}

func splitCSV(raw string) []string {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	parts := strings.Split(raw, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if trimmed := strings.TrimSpace(p); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}
