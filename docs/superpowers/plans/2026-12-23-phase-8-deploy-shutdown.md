# Phase 8 — Deploy & Graceful-Shutdown Testing Plan

## Goal
Add continuous-traffic deployment and shutdown testing (`SIGTERM` vs `SIGKILL` vs restart), readiness-gap measurement, pre-restart `OOMKilled` / exit-code capture, and evidence-based HTTP request outcome classification while keeping transport interruptions strictly separate from persistent-data invariant violations.

## Contracts & Scope
1. **Schema & Config (`configs/schemas/faultline-v1.schema.json`, `internal/config/config.go`):**
   - Optional `scenario.deploy` (`duration`, `request_interval`, `workers`, `trigger_after`, `drain_timeout`, `keep_alive`).
   - Validate `scenario.type == "deploy"` requires `scenario.fault` with `component == "app_container"`, `event == "during_shutdown"`, and lifecycle action (`send_sigterm`, `send_sigkill`, `stop_application`, `kill_application`, `restart_application`).
   - Reject `scenario.deploy` on non-`deploy` scenario types; enforce bounded durations (`duration <= 2m`, `request_interval` in `[10ms, 5s]`, `drain_timeout` in `[100ms, 30s]`, `trigger_after < duration`, `workers` in `[1, 32]`).
2. **Domain Types (`internal/domain/types.go`):**
   - Add `DeploySummary` and optional `RunReport.Deploy`.
   - Add optional `Outcome` and `InFlightAtShutdown` on `RequestRecord`.
   - Keep `sum(DeploySummary.OutcomeCounts) == RequestsAttempted` so every request has exactly one primary evidence-based classification (`completed`, `http_5xx`, `connection_refused`, `request_timeout`, `connection_reset`, `in_flight_interruption`, `readiness_gap`, `unknown`).
   - Track `AppExitCode`, `AppOOMKilled`, `DrainDurationMS`, `DrainTimeoutExceeded`, `ReadinessGapMS`, and `RecoveryTimeMS` explicitly.
3. **Sandbox Runtime Extensions (`internal/sandbox/docker.go`):**
   - Keep `domain.Runtime` unchanged for backwards compatibility.
   - Add `StopAppWithTimeout(ctx, timeout)`, `InspectAppState(ctx)` (captures pre-restart `ExitCode` and `OOMKilled` before Docker resets them on `StartApp`), and `CheckReady(ctx)` (single bounded readiness probe).
4. **Deploy Driver (`internal/driver/deploy.go` + tests):**
   - Run `Workers` concurrent HTTP workers (with configurable keep-alive reuse) dispatching unique idempotency-key checkouts every `request_interval` across `duration`.
   - Use `net/http/httptrace.ClientTrace` (`WroteRequest`) so only requests actually written onto the socket before `shutdownStartedAt` are flagged `InFlightAtShutdown`.
   - Poll `CheckReady` every `30ms` while shutting down/recovering (never after recovery) to measure `ReadinessGapMS` and `RecoveryTimeMS`, and set `ReadinessUnrestored` when readiness is lost without recovery.
   - Execute `StopAppWithTimeout` / `KillApp` / `RestartApp`, inspect pre-restart container state (`ExitCode`, `OOMKilled`, `drain_timeout_exceeded`), restart via `StartApp` + `WaitReady`, and continue traffic until `duration` expires.
   - Compute p50/p95/p99 latencies (completed requests), availability %, `RequestsRecovered` (post-recovery 2xx), and honest `unknown` classification when evidence is insufficient.
5. **Runner, Reports & CLI (`internal/runner/runner.go`, `internal/reports/render.go`, `cmd/faultline/main.go`):**
   - Support `scenario.type == "deploy"` in `ValidateExecutionSupport` and `Execute` (reject `--repeat > 1` and `RequestsOverride`).
   - Set `report.Deploy.DataViolations` after `invariants.EvaluateWithSettle`.
   - Render `Deploy Summary` in terminal and HTML reports when `r.Deploy != nil`.
   - Bump CLI version to `0.8.0-phase8`.
6. **Examples, Docs & Real Docker E2E:**
   - Reuse existing `demo/checkout` variants (`correct` with uvicorn graceful shutdown vs `buggy-shutdown` with `os._exit(1)` on `SIGTERM`) and `demo/payment-provider` `X-Fake-Behavior: slow:1200`.
   - Add `configs/examples/deploy-sigterm-graceful.yaml`, `deploy-sigterm-buggy.yaml`, and `deploy-sigkill.yaml`.
   - Add `.github/workflows/phase8-e2e.yml` verifying all 3 scenarios on real Docker + PostgreSQL 18 with zero leaked resources.
   - Add `docs/phases/phase-8.md`, update `README.md` and `docs/setup-log.md`.

## Non-Goals / Constraints
- Do not modify `demo/` unless E2E exposes a real defect.
- Do not guess root causes; insufficient error evidence maps to `unknown`.
- Keep local tests Docker-free; run full Docker + PG 18 E2E and `go test -race` on GitHub Actions.
- Sole authorship: `Pratyush Mishra <135117986+pratyush122@users.noreply.github.com>`.
