# Phase 9 — Control-Plane REST API & PostgreSQL Job Queue

## Scope

- **`migrations/` (`pressly/goose` v3 + `embed.FS`):** Concurrency-safe `goose.NewProvider` over `00001_control_plane.sql` (`projects`, `scenarios` with `UNIQUE (id, project_id)`, `test_runs` with composite FK preventing cross-project scenario references, `jobs`, `workers`, `run_events`, `invariant_results`, `artifacts`), partial hot-claim index, partial lease-reaper index, and partial unique `(project_id, idempotency_key)` index.
- **`internal/artifacts/store.go`:** Rooted local artifact store using `os.OpenRoot`, canonical UUIDs, strict filename allowlist, symlink rejection, fenced `<runID>/<fenceToken>/<filename>` storage (with `DeleteFenceDir` rollback on `ErrLeaseLost`), `16 MiB` limit, `0o600` atomic writes, and SHA-256 checksums.
- **`internal/queue/`:** PostgreSQL `FOR UPDATE SKIP LOCKED` job queue with monotonic `BIGINT` `fence_token` + UUID `lease_token`, unified `test_runs -> jobs` lock order across `StartJob`/`CompleteJob`/`FailJob`/`RequeueOnShutdown`/`ReapExpiredLeases`/`CancelRun`, immediate fence bump on expiry/requeue, `RequeueOnShutdown` avoiding consuming attempts or bumping `failed_jobs`, post-commit `pg_notify('faultline_jobs', ...)` wake-up hint, secret header/body rejection, and Bearer+DSN error redaction.
- **`internal/worker/worker.go`:** Single-concurrency worker loop owning per-job temp dirs until fenced ingestion completes, `LISTEN/NOTIFY` wake-up + `1s` polling fallback, `sync.WaitGroup`-joined shutdown, non-starved reaper ticks, heartbeat lease renewal, cooperative cancellation on `ErrLeaseLost` or `cancel_requested`, and graceful `SIGTERM` requeue.
- **`internal/api/`:** Stdlib `net/http` REST API ([docs/api.md](../api.md)) with fail-closed Bearer auth separating trimmed `API_TOKEN` from `WORKER_TOKEN`, strict JSON validation (`413` on oversized bodies), `X-Request-Id` allowlist, HTTP method metric allowlist, `Content-Disposition: attachment` downloads via `OpenByStoragePath`, optional explicit CORS allowlist (`Vary: Origin`), and low-cardinality Prometheus `/metrics`.
- **Binaries (`cmd/api`, `cmd/worker`):** Standalone control-plane API and worker executables (`0.9.0-phase9`; `runner.Options.RunIDOverride` keeps report IDs matched to `test_runs.id`), plus `.github/workflows/phase9-e2e.yml` running `-race -tags=integration` against real PostgreSQL 18 and live API + worker smoke checks.

## Known Limitations

- Control-plane API uses bearer-token auth (no multi-user RBAC / project membership / GitHub OAuth yet — scheduled for Phase 11–12).
- `POST /api/v1/runs/{id}/minimize` async queue jobs are not yet wired (use `faultline minimize` CLI).
- Local artifact storage writes under a local directory; hosted deployments should swap in object storage behind the same interface.
- `cmd/worker` executes Docker sandboxes when Docker is available; CI smoke verifies live API/queue/PostgreSQL 18 integration without nested Docker-in-Docker inside the API smoke job.
