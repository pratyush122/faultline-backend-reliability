# Demo Checkout Variants & Expected Outcomes

Every variant lives in `demo/checkout/app/main.py` and is selected via `CHECKOUT_VARIANT`.
All variants run against real PostgreSQL 18 (`checkout_db`) and an independent fake payment provider (`payment_db`).

| Variant | Deliberate Defect | Expected Violation Scenario |
| --- | --- | --- |
| `buggy-payment` | Charges payment with random key before persisting recoverable state | Retry after crash/lost response creates duplicate charge & order |
| `buggy-idempotency` | Ignores `Idempotency-Key` header entirely | Repeated identical requests create duplicate charges & orders |
| `buggy-key-conflict` | Deduplicates key but skips request-payload fingerprinting | Same key + different `amount_minor` returns cached `200` instead of `409` |
| `buggy-race` | Check-then-insert without atomic lock or unique protection | Concurrent identical requests produce duplicate charges & orders |
| `buggy-inventory` | Non-atomic read-modify-write stock decrement | Concurrent buyers oversell `product-last-item` (stock goes negative) |
| `buggy-retry` | Retries payment with fresh random key instead of stable key | Duplicate successful charge recorded in payment ledger |
| `buggy-commit` | Blindly re-charges/re-inserts when post-commit ack is lost | Duplicate charge & order on ambiguous commit |
| `buggy-shutdown` | Hard-exits immediately (`os._exit(1)`) on `SIGTERM` | Abrupt termination instead of graceful drain |
| `correct` | Insert-first unique `checkout_requests`, SHA-256 fingerprint, state machine (`NEW -> PAYMENT_PENDING -> PAYMENT_CONFIRMED -> ORDER_COMPLETED`), external HTTP call strictly outside DB tx, atomic stock reservation/release, reconciliation lookup, graceful shutdown | Passes every invariant & recovery scenario |
