# Phase 1 — Demo Applications & Durable Payment Ledger

## Scope

- `demo/fixtures/init-db.sql`: provisions separate `checkout_db`, `payment_db`, least-privilege app users, and read-only `faultline_ro` invariant role (`default_transaction_read_only = on`, `statement_timeout = '5s'`).
- `demo/payment-provider/`: FastAPI + `psycopg` v3 fake payment provider with independent durable PostgreSQL ledger (`charges`, `refunds`), payload-fingerprinted idempotency (`409` on key conflict), transactional refund cap (`422`), demo-gated `X-Fake-Behavior` (`decline`, `slow:<ms>`, `rate_limit`, `outage`), demo-gated `POST /admin/reset`, and non-root Dockerfile (`UID 10001`).
- `demo/checkout/`: FastAPI + `psycopg` v3 checkout API with `correct` durable state machine (`NEW -> PAYMENT_PENDING -> PAYMENT_CONFIRMED -> ORDER_COMPLETED`, insert-first unique `checkout_requests`, SHA-256 payload fingerprint, external HTTP calls outside DB transaction, atomic inventory reservation/release, reconciliation lookup) plus 8 deliberate buggy variants (`buggy-payment`, `buggy-idempotency`, `buggy-key-conflict`, `buggy-race`, `buggy-inventory`, `buggy-retry`, `buggy-commit`, `buggy-shutdown`).
- `compose.yaml`: adds `--profile demo` for `payment-provider` + `checkout` while keeping default Compose lightweight.
- `tests/integration/test_demo_apps.py` + `.github/workflows/demo-integration.yml` (SHA-pinned actions, `permissions: contents: read`): verifies every variant and Docker non-root execution against real PostgreSQL 18 in GitHub Actions (Option A — zero extra disk on local `C:`/`D:`).

## Acceptance Criteria

- [x] Fake payment provider enforces durable idempotency, key conflict `409`, refund cap `422`, and demo-only reset gating.
- [x] `correct` passes normal checkout, retry replay, key conflict, decline stock release, 10 concurrent identical requests, 10 concurrent buyers for `stock=1`, and post-payment crash recovery.
- [x] All 8 `buggy-*` variants reproduce their intended defects against real PostgreSQL 18.
- [x] `faultline_ro` role cannot mutate data (`ReadOnlySqlTransaction`).
- [x] Both Docker images build cleanly, pass `/ready`, and run as non-root UID `10001` (GitHub Actions run `50929791689`, 1m8s on `ubuntu-latest`).
