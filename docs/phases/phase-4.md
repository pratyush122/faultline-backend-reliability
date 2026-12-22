# Phase 4 — Crash Engine & Replay Artifact

## Scope

- `internal/proxy/http/`: Added `hold_for_trigger` action (`HoldTimeout`, default `10s`) plus authenticated `/trigger/wait` (long-poll) and `/trigger/release` endpoints so the host runner can execute container kills strictly at HTTP/payment boundaries without mounting the Docker socket into the proxy.
- `internal/faults/`: Crash controller implementing `IsLifecycleAction`, `ExecuteLifecycleAction` (`kill_application`, `stop_application`, `send_sigterm`, `send_sigkill`, `restart_application`), and `WatchAndApply` (kill → abort held response → optional `StartApp` + `WaitReady` + monotonic events).
- `internal/replay/`: Sanitized, versioned `replay.yaml` artifact generator with immutable image digest pinning, deterministic `FailureSignature`, `ReplayMode` (`exact_boundary` vs `best_effort`), and recursive header/body secret redaction.
- `internal/runner/` & `internal/sandbox/`: Synchronized crash watcher goroutine before retry attempt 2, `AppImageDigest` lookup, `PaymentProxyToken` accessor, and `replay.yaml` written alongside `report.json`, `events.jsonl`, and `report.html`.
- `.github/workflows/phase4-e2e.yml`: Real Docker E2E verifying `crash-after-payment.yaml` kills the container right after `POST /charges 201`, restarts it, waits `/ready`, retries the same `Idempotency-Key`, catches `buggy-payment` double-charging (`exit 1`), proves `correct` recovers cleanly (`exit 0`), emits `replay.yaml` (asserted in `report.json` `artifacts` + `failure_signature` + `offset_ns`), and leaks zero resources.

## Acceptance Criteria

- [x] `EventRecorder` mutex-protected (`go test -race` clean) and crash watcher drained via `stopCrashWatcher()` on every exit path.
- [x] `hold_for_trigger` uses per-hold `trigger_id` FIFO queue behind authenticated `:19001` (`mgmt` interface only, zero Docker socket in proxy).
- [x] `replay.yaml` emits `snake_case` YAML keys with decoded `payload` maps, immutable image digest, deterministic `failure_signature`, redacted headers/bodies/query params, and `0600` permissions.
- [x] `crash-after-payment.yaml` E2E passes on `correct` (exit `0`) and catches duplicate charge on `buggy-payment` (exit `1`).
