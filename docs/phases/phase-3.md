# Phase 3 — HTTP Fault Proxy

## Scope

- `internal/proxy/http/`: Reverse proxy supporting transparent pass-through, correlation IDs (`X-Faultline-Correlation-ID`), deterministic occurrence matching, seeded probability (`math/rand/v2`), latency injection (`delay_response`), abrupt TCP drop (`drop_response`/`close_connection` via `http.Hijacker` + `SetLinger(0)`), synthetic errors (`429`, `500`, `502`, `503`, `504`), `notify_only` hook (ready for Phase 4 crash controller), size limits (`1 MiB`), hop-by-hop header stripping, secret redaction, and separate management control handler (`GET /health`, `GET /events`, `GET /stats`, `POST /rules`, `DELETE /rules`).
- `cmd/httpproxy/`: Standalone static Go proxy binary (`FROM scratch`, UID `10001`). Data-plane port stays on `internal: true` network; control port binds strictly to the default-route (`mgmt`) interface via `-control-bind-mgmt` and requires per-run constant-time `Authorization: Bearer <FAULTLINE_CONTROL_TOKEN>`.
- `internal/sandbox/docker.go` & `internal/runner/runner.go`: Automatically interposes `payment_proxy` when configured (`PAYMENT_API_URL=http://payment-proxy:8080`), honors `recovery.retry_same_request`/`max_retries`, merges proxy events + container states **before** writing `report.json`/`events.jsonl`/`report.html`.
- `configs/examples/payment-response-dropped.yaml` (`C09` — payment `201` committed on ledger, response abruptly dropped before reaching app).
- `.github/workflows/phase3-e2e.yml`: Real Docker E2E verifying `correct` reconciles (`exit 0`, all 4 invariants `PASS`), `buggy-payment` double-charges (`exit 1`, `one_charge_per_checkout: FAIL`), synthetic `504` recovery passes (`exit 0`), proxy `fault_triggered` events appear in `report.json`, and zero Docker resources leak.

## Acceptance Criteria

- [x] `go vet ./...`, `go test -race -count=1 ./...` (CI run `50934887721`), and builds (`faultline`, `netrelay`, `httpproxy`) pass cleanly.
- [x] `C09` `payment-response-dropped.yaml` passes on `correct` (exit `0`) and fails on `buggy-payment` (exit `1`, `one_charge_per_checkout: FAIL`).
- [x] Synthetic `504` fault passes on `correct` (exit `0`) with `fault_triggered` recorded in `report.json`.
- [x] Zero leaked `faultline.managed=true` containers or networks remain (Phase 3 E2E run `50934887684`, 1m33s; Phase 2 E2E run `50934887756`, 1m16s).
