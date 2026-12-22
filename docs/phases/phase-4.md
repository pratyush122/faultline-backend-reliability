# Phase 4 — Crash Engine & Replay Artifact

## Scope

- `internal/proxy/http/`: Added `hold_for_trigger` action (`HoldTimeout`, default `10s`) plus authenticated `/trigger/wait` (long-poll) and `/trigger/release` endpoints so the host runner can execute container kills strictly at HTTP/payment boundaries without mounting the Docker socket into the proxy.
- `internal/faults/`: Crash controller implementing `IsLifecycleAction`, `ExecuteLifecycleAction` (`kill_application`, `stop_application`, `send_sigterm`, `send_sigkill`, `restart_application`), and `WatchAndApply` (kill → abort held response → optional `StartApp` + `WaitReady` + monotonic events).
- `internal/replay/`: Sanitized, versioned `replay.yaml` artifact generator with immutable image digest pinning, deterministic `FailureSignature`, `ReplayMode` (`exact_boundary` vs `best_effort`), and recursive header/body secret redaction.
- `internal/runner/` & `internal/sandbox/`: Synchronized crash watcher goroutine before retry attempt 2, `AppImageDigest` lookup, `PaymentProxyToken` accessor, and `replay.yaml` written alongside `report.json`, `events.jsonl`, and `report.html`.
- `.github/workflows/phase4-e2e.yml`: Real Docker E2E verifying `crash-after-payment.yaml` kills the container right after `POST /charges 201`, restarts it, waits `/ready`, retries the same `Idempotency-Key`, catches `buggy-payment` double-charging (`exit 1`), proves `correct` recovers cleanly (`exit 0`), emits `replay.yaml`, and leaks zero resources.
