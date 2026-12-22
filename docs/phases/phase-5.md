# Phase 5 — Duplicate-Request Engine & Static Trace Snapshot Export

## Scope

- `internal/driver/concurrent.go`: Barrier-synchronized concurrent HTTP driver using a tuned `http.Transport` (`MaxConnsPerHost`/`MaxIdleConnsPerHost` sized to `workers`), lock-free `arrived atomic.Int32` + `releaseOnce sync.Once` start gate (zero goroutine leaks and zero post-return `OnEvent` races on cancellation), case-insensitive `HeaderValue`, sanitized paths/headers/DSN errors, `Index`-ordered `[]domain.RequestRecord` (`sort.SliceStable`), and `barrier_released` event telemetry.
- `internal/reports/snapshot.go` + `faultline snapshot --out <file> <report.json>...`: Double-redacts real CI-captured `report.json` runs (headers, query paths, correlation/idempotency fields, `Invariants` messages/evidence/expected/actual, `Events` payloads decoded with `UseNumber()`, and host `Artifacts` stripped to basenames) with input/aggregate caps, `schema_version` + duplicate `run_id` checks, atomic temp-file rename (`0o600`), and `ErrSnapshotIO` exit code mapping (`3`).
- `internal/runner/`: Enables `scenario.type: duplicate`, dispatches through `driver.RunConcurrent`, tracks distinct case-insensitive idempotency keys as `ExpectedCheckouts`, and fails fast on missing/invalid concurrency specs, `--repeat > 1`, `recovery.retry_same_request`, or combined `duplicate` + lifecycle `payment_proxy` faults until orchestrated recovery is implemented.
- Example configs: `configs/examples/duplicate-checkout.yaml` (10 simultaneous identical requests) and `configs/examples/concurrent-last-item.yaml` (10 simultaneous distinct buyers fighting for `stock = 1`).
- `.github/workflows/phase5-e2e.yml`: Real Docker E2E verifying `correct` (`exit 0`) vs `buggy-race` (`exit 1`) and `buggy-inventory` (`exit 1`), generating and redaction-checking `artifacts/snapshot.json`, and checking zero leaked containers/networks (`if: always()`).

## Acceptance Criteria

- [x] Barrier delivers 10 simultaneous requests without Go `MaxIdleConnsPerHost=2` serialization and records `barrier_released` with `participants: 10`.
- [x] Multi-worker context cancellation leaks zero barrier goroutines and never invokes `OnEvent` after `RunConcurrent` returns.
- [x] Out-of-order completions are returned deterministically sorted by `Index`.
- [x] `faultline snapshot` bundles multiple real `report.json` runs, preserves >`2^53` integer precision, redacts all sensitive fields/DSNs/query params, strips host paths, rejects malformed/duplicate/unsupported reports without clobbering prior output, and exits `3` on write errors.
- [x] `ValidateExecutionSupport` accepts `duplicate-checkout.yaml` and `concurrent-last-item.yaml` and rejects unsupported `duplicate` combinations (`nil` concurrency, invalid bounds, lifecycle faults, `retry_same_request`).
- [x] Real Docker E2E passes on `ubuntu-latest` for `correct`, `buggy-race`, and `buggy-inventory` with zero leaked resources and a verified 4-run `artifacts/snapshot.json`.

## Known Limitations

- Combined `duplicate` + lifecycle container crash/restart is intentionally rejected in `ValidateExecutionSupport` until dedicated multi-request crash orchestration is added.
- `domain.Evidence.ExpectedCheckouts` is populated from distinct idempotency keys for future invariant rules, though existing Phase 2–5 built-ins check uniqueness/inventory/reconciliation directly.
- `replay.yaml` `FaultSchedule` currently captures fault/crash/recovery events rather than `barrier_released` events (revisited in Phase 7).
- `buggy-key-conflict` (same idempotency key with conflicting payload) is covered in Phase 1 `pytest` integration tests, not yet a separate concurrent YAML example.
