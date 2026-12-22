# Phase 8 — Deploy & Graceful-Shutdown Testing

## Scope

- **Schema & Config (`configs/schemas/faultline-v1.schema.json`, `internal/config/config.go`):**
  - Optional `scenario.deploy` block (`duration`, `request_interval`, `workers`, `trigger_after`, `drain_timeout`, `keep_alive`).
  - Validates `scenario.type == "deploy"` requires `fault.component: "app_container"`, `fault.event: "during_shutdown"`, and a container lifecycle fault action (`send_sigterm`, `send_sigkill`, `stop_application`, `kill_application`, `restart_application`).
- **Domain (`internal/domain/types.go`):**
  - `DeploySummary` on `RunReport.Deploy` (including `AppStateObserved` and `ReadinessUnrestored`), plus `Outcome` and `InFlightAtShutdown` on `RequestRecord`.
  - Outcome partition invariant: `sum(outcome_counts) == requests_attempted` across `completed`, `http_5xx`, `connection_refused`, `request_timeout`, `connection_reset`, `in_flight_interruption`, `readiness_gap`, and `unknown`.
- **Sandbox Runtime (`internal/sandbox/docker.go`):**
  - `StopAppWithTimeout`, `InspectAppState` (captures `ExitCode` and `OOMKilled` right after termination, before Docker resets them on restart), and `CheckReady` (bounded non-redirecting readiness probe reusing a per-manager `http.Client`).
- **Deploy Driver (`internal/driver/deploy.go`):**
  - Continuous multi-worker traffic with configurable keep-alive reuse (`req.GetBody = nil` disables Go's silent retry on reused keep-alive POSTs so drops are observed honestly), `httptrace.ClientTrace` `WroteRequest` tracking for honest `in_flight_at_shutdown` detection, readiness-gap polling every `30ms` (never after recovery), `drain_timeout_exceeded` detection aligned to Docker's whole-second stop deadline (`>= 1s`), `p50`/`p95`/`p99` latency, availability %, and post-recovery success counting.
- **Runner & Reports (`internal/runner/runner.go`, `internal/reports/render.go`, `cmd/faultline/main.go` `0.8.0-phase8`):**
  - Separates transport interruptions (`in_flight_interruption`, `readiness_gap`, `connection_reset`, `request_timeout`, `drain_timeout_exceeded`, `app_oom_killed`) from persistent-data invariant violations (`data_violations`).
  - Renders `Deploy Summary` in both terminal and HTML reports.
- **Examples & E2E (`.github/workflows/phase8-e2e.yml`):**
  - `configs/examples/deploy-sigterm-graceful.yaml` (`correct` + `SIGTERM` → exit `0`, zero interrupted in-flight requests, all 4 invariants `PASS`).
  - `configs/examples/deploy-sigterm-buggy.yaml` (`buggy-shutdown` + `SIGTERM` → exit `1`, `app_exit_code == 1`, interrupted in-flight requests, `payment_order_reconciled` `FAIL`).
  - `configs/examples/deploy-sigkill.yaml` (`correct` + `SIGKILL` → exit `1`, `app_exit_code == 137`, interrupted in-flight requests, `payment_order_reconciled` `FAIL`).

## Known Limitations

- Single-instance restarts naturally exhibit a non-zero `readiness_gap_ms` while the sole container restarts; rolling multi-instance replacement is deferred to a later milestone.
- `restart_application` wraps Docker `ContainerRestart`, which restarts inside one daemon call; pre-restart `ExitCode` / `OOMKilled` inspection applies to `send_sigterm`, `stop_application`, `send_sigkill`, and `kill_application`.
- Static request replay (`Options.RequestsOverride`) and `--repeat > 1` are explicitly rejected for `deploy` scenarios.
- `X-Fake-Behavior: slow:1200` in the example configs requires `--demo-mode` on `faultline run` so `demo/checkout` forwards the fake behavior header to `payment-provider`.
- Docker's `ContainerStop` timeout has whole-second granularity, so `scenario.deploy.drain_timeout` enforces a `1s` minimum and rounds fractional seconds up via `math.Ceil`.
- An in-flight request that receives an HTTP `5xx` response is classified under `outcome_counts["http_5xx"]` (complete HTTP response) while still incrementing `in_flight_interrupted`.
