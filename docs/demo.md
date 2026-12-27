# Faultline — 5-Minute Interview Demo Guide

This demo works completely free (**\$0**) using either the hosted static dashboard or local Docker.

## Option A — Instant Browser Demo (Zero Setup, \$0)

1. Open the live dashboard: **https://pratyush122.github.io/faultline-backend-reliability/**
   - Loaded from **20 real GitHub Actions CI-captured `report.json` runs** (`11 PASS`, `9 FAIL`; zero fabricated data).
2. **Overview:** Point out `Outcomes by scenario type` (`smoke`, `crash`, `duplicate`, `deploy`) and top violated invariants (`one_charge_per_checkout`, `one_order_per_checkout`, `inventory_consistent`, `payment_order_reconciled`).
3. **Crash after payment (`crash-after-payment`):**
   - Open **Test Runs** → filter `FAIL` → open `crash-after-payment` (`faultline/checkout:buggy-payment`).
   - Show the monotonic SVG swimlane timeline: charge succeeds → Faultline kills the app → restarts → retry → duplicate charge detected in the independent payment ledger.
   - Compare with `crash-after-payment` on `faultline/checkout:correct` (`PASS` — durable state machine reconciles instead of double-charging).
4. **Deploy & shutdown (`deploy-sigterm-buggy`):**
   - Open `deploy-sigterm-buggy` → show `Deploy & shutdown telemetry` (`SIGTERM`, `APP EXIT 1`, `IN-FLIGHT LOST 2/2`, `AVAILABILITY 40%`, `DATA VIOLATIONS 2`).
   - Click the red diamond `#6 shutdown_started` marker in the `fault-engine` swimlane to open the redacted JSON event inspector.
5. **Honesty check:** Open **Workers** to show Faultline explicitly reports that live worker rows are unavailable in Static CI Snapshot mode rather than inventing telemetry.

## Option B — Local Live Run (Docker Required)

```powershell
# 1. Verify toolchain & build demo images
go run ./cmd/faultline doctor
docker build -t faultline/payment-provider:local ./demo/payment-provider
docker build -t faultline/checkout:correct ./demo/checkout
docker build -t faultline/checkout:buggy-payment --build-arg CHECKOUT_VARIANT=buggy-payment ./demo/checkout
docker build -f cmd/netrelay/Dockerfile -t faultline/netrelay:local .
docker build -f cmd/httpproxy/Dockerfile -t faultline/httpproxy:local .
docker build -f cmd/pgproxy/Dockerfile -t faultline/pgproxy:local .

# 2. Reproduce crash-after-payment on buggy variant (expect exit 1)
go run ./cmd/faultline run --demo-mode --image faultline/checkout:buggy-payment --out artifacts/crash-buggy configs/examples/crash-after-payment.yaml

# 3. Verify identical scenario passes on correct durable state machine (expect exit 0)
go run ./cmd/faultline run --demo-mode --image faultline/checkout:correct --out artifacts/crash-correct configs/examples/crash-after-payment.yaml

# 4. Replay & minimize a failing artifact
go run ./cmd/faultline replay --repeat 2 artifacts/crash-buggy/replay.yaml
go run ./cmd/faultline minimize --out artifacts/minimized.yaml artifacts/crash-buggy/replay.yaml

# 5. Clean up Faultline-managed Docker resources
go run ./cmd/faultline cleanup
```

## Talking Points

- **Core thesis:** A crash is not automatically a bug — losing an order, duplicating a charge, or corrupting inventory is.
- **Hardest technical slice:** PostgreSQL 18 / Protocol 3.2 wire proxy distinguishing client `COMMIT` submission from DB commit completion and withheld ack (`C05`/`C06`), paired with cross-system ledger reconciliation.
- **Security:** `internal: true` per-run networks, `cap_drop: ["ALL"]`, `no-new-privileges`, read-only DB invariant checker role, fail-closed HMAC webhooks, two-job PR workflow executing zero PR code inside the `pull-requests: write` reporting job, and bounded per-IP rate limiting + audit logs on the control plane.
