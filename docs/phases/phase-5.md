# Phase 5 — Duplicate-Request Engine & Static Trace Snapshot Export

## Scope

- `internal/driver/concurrent.go`: Barrier-synchronized concurrent HTTP driver using tuned `http.Transport` (`MaxConnsPerHost`/`MaxIdleConnsPerHost` sized to `workers`), `sync.WaitGroup` + `close(release)` start gate (cancel-safe), redacted headers, `Index`-ordered `[]domain.RequestRecord`, and `barrier_released` event telemetry.
- `internal/reports/snapshot.go` + `faultline snapshot --out <file> <report.json>...`: Double-redacts real CI-captured `report.json` runs into `DemoSnapshot` (`snapshot.json`) to power Phase 10's zero-cost GitHub Pages `static-demo` dashboard.
- `internal/runner/`: Enables `scenario.type: duplicate`, dispatches through `driver.RunConcurrent`, tracks distinct idempotency keys as `ExpectedCheckouts`.
- Example configs: `configs/examples/duplicate-checkout.yaml` (10 simultaneous identical requests) and `configs/examples/concurrent-last-item.yaml` (10 simultaneous distinct buyers fighting for `stock = 1`).
- `.github/workflows/phase5-e2e.yml`: Real Docker E2E verifying `correct` (`exit 0`) vs `buggy-race` (`exit 1`) and `buggy-inventory` (`exit 1`), generating `artifacts/snapshot.json`, and checking zero leaked containers/networks.
