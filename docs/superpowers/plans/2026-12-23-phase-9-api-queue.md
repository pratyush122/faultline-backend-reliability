# Phase 9 — Control-Plane REST API & PostgreSQL Job Queue Plan

## Goal
Add a durable, fenced PostgreSQL 18 job queue (`pressly/goose` v3 embedded migrations, `FOR UPDATE SKIP LOCKED`, lease-expiry reaper, monotonic `BIGINT` fence token + UUID lease token, partial indexes, `LISTEN/NOTIFY` wake-up hint), isolated artifact store, worker daemon (`concurrency=1` locally), and authenticated stdlib `net/http` REST API (`cmd/api`, `cmd/worker`), separating infrastructure job status from application test verdicts.

## Architecture & File Ownership
1. **Migrations (`migrations/embed.go`, `migrations/00001_control_plane.sql`):**
   - `pressly/goose` v3 `NewProvider` over `embed.FS` (no global state mutation).
   - Tables: `projects`, `scenarios`, `test_runs`, `jobs`, `workers`, `run_events`, `invariant_results`, `artifacts`.
   - Partial hot-claim index on `jobs (priority DESC, created_at ASC) WHERE status IN ('queued', 'retry_wait')`.
   - Partial reaper index on `jobs (lease_expires_at ASC) WHERE status IN ('leased', 'running')`.
   - Partial unique index on `test_runs (project_id, idempotency_key) WHERE idempotency_key IS NOT NULL`.
   - `CHECK` constraints enforcing valid statuses, verdicts, and non-negative counters.
2. **Artifact Store (`internal/artifacts/store.go` + test):**
   - Strict UUID run-ID check, allowlisted basenames (`report.json`, `events.jsonl`, `report.html`, `replay.yaml`), `filepath.Rel` traversal guard, `16 MiB` limit, atomic `0o600` writes, SHA-256 checksums.
3. **Queue & Metadata Store (`internal/queue/{uuid,types,queue,store}.go` + tests):**
   - `ClaimNext`: CTE with `FOR UPDATE SKIP LOCKED`, increments `attempts` and `fence_token`, mints fresh `lease_token` UUID.
   - `StartJob`, `RenewLease`, `CompleteJob`, `FailJob`: fenced conditional updates requiring `(id, lease_owner, lease_token, fence_token)`; expired/stale workers receive `ErrLeaseLost` and never overwrite newer results.
   - `ReapExpiredLeases`: `FOR UPDATE SKIP LOCKED`, increments `fence_token` immediately on expiry, requeues with exponential backoff + jitter up to `max_attempts`, or marks terminal `failed`/`cancelled`.
   - `pg_notify('faultline_jobs', ...)` used strictly as a wake-up hint; durable `1s` polling remains source of truth.
   - Full CRUD + pagination (`1..100`) for projects, scenarios, runs (`idempotency_key` + `409` payload-hash mismatch detection), events, invariants, artifacts, and workers.
   - Separation of concerns: invariant `FAIL` persists `jobs.status = 'succeeded'`, `test_runs.status = 'completed'`, `test_runs.verdict = 'FAIL'`.
4. **Worker Daemon (`internal/worker/worker.go` + test):**
   - Pluggable `Executor` function (enables real Docker-free PG 18 concurrency tests).
   - Default `Concurrency = 1`.
   - Dedicated `LISTEN faultline_jobs` conn with automatic fallback to `1s` polling.
   - Heartbeat goroutine renewing every `LeaseDuration/6`; cancels job context on `ErrLeaseLost` or `cancel_requested == true`.
   - Optional background reaper tick; graceful `SIGTERM` drain marking worker `DRAINING` → `OFFLINE`.
5. **REST API (`internal/api/{auth,server,handlers}.go` + test):**
   - Stdlib Go 1.22+ `http.ServeMux` routing, `1 MiB` body cap, `DisallowUnknownFields`, request IDs, structured redacted `slog` access logs, panic recovery, optional explicit CORS allowlist.
   - Fail-closed Bearer auth with constant-time comparison and distinct `API_TOKEN` vs `WORKER_TOKEN`.
   - Low-cardinality Prometheus `/metrics`, `/health/live`, `/health/ready` (DB ping + queue depth).
   - Endpoints under `/api/v1` matching `docs/api.md`.
6. **Binaries (`cmd/api/main.go`, `cmd/worker/main.go`) & Version (`0.9.0-phase9`):**
   - `cmd/api` runs migrations by default, starts lease reaper, serves API with explicit HTTP timeouts and graceful shutdown.
   - `cmd/worker` wires `runner.Execute` and `artifacts.Store` into `worker.Worker`.
7. **Verification (`.github/workflows/phase9-e2e.yml`):**
   - Real `postgres:18-alpine` service container running `-race -tags=integration` concurrency/fencing/reaper/cancel/NOTIFY tests AND live `api` + `worker` HTTP smoke checks (`401` auth enforcement, idempotent `202`/`200`/`409` run creation, cancel, workers, metrics).

## Non-Goals / Constraints
- No Redis, Kafka, Kubernetes, or dynamic plugin execution.
- Control-plane DB remains strictly separate from sandboxed target app DBs.
- Sole authorship: `Pratyush Mishra <135117986+pratyush122@users.noreply.github.com>`.
