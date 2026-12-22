# Phase 2 — Basic Runner & Read-Only Invariant Checker

## Scope

- `internal/domain/`: Shared contracts for Phases 2–12 (`Verdict`, `InvariantResult`, `Event`, `RequestRecord`, `ContainerState`, `RunReport`, `Runtime`, `Evidence`, `Invariant`, `OverallVerdict`).
- `internal/invariants/`: Dedicated read-only PostgreSQL pool (`default_transaction_read_only=on`, `statement_timeout=5000`), single-statement SQL guard, built-in invariants (`one_order_per_checkout`, `one_charge_per_checkout`, `inventory_consistent`, `payment_order_reconciled`), and bounded settle-polling evaluator. Unknown invariants and query errors return `ERROR`, never `PASS`.
- `cmd/netrelay/`: Minimal static Go TCP relay (`FROM scratch`, UID `10001`) bridging `127.0.0.1:<ephemeral>` into the target's `internal: true` network so the target container keeps zero internet egress.
- `internal/sandbox/`: Docker Engine SDK manager (`FromEnv`, API negotiation), isolated `internal: true` run network (`faultline-run-<runID>`), management network for DB/payment/relay loopback ports, hardened `HostConfig` (`CapDrop: ["ALL"]`, `no-new-privileges:true`, `PidsLimit`, memory/CPU limits, bounded `tmpfs`, zero host mounts/Docker socket), `State.OOMKilled` inspection, validated `CREATE DATABASE ... TEMPLATE` helper, and label-based janitor (`faultline.managed=true`, `faultline.run_id=<runID>`).
- `internal/reports/`: Terminal summary renderer, `report.json`, `events.jsonl`, and XSS-escaped dark-navy self-contained `report.html`.
- `internal/runner/`: Template placeholder substitution (`{{run_id}}`, `{{request_index}}`), monotonic `offset_ns` event recorder with secret redaction, end-to-end execution with guaranteed `defer` cleanup.
- `cmd/faultline/`: Added `faultline run` and real Docker janitor `faultline cleanup`.
- `.github/workflows/phase2-e2e.yml`: Real Docker E2E verification against `postgres:18-alpine`, `payment-provider`, `netrelay`, `correct`, and `buggy-payment` (verifies exit `0`, exit `1` duplicate violation detection, and zero leaked containers/networks).

## Acceptance Criteria

- [x] `go vet ./...`, `go test -race -count=1 ./...` (CI run `50932726368`, 55s), and `go build` pass cleanly.
- [x] `faultline run` on `correct` passes all 4 read-only/cross-system invariants (exit `0`) and emits `report.json`, `events.jsonl`, `report.html`.
- [x] `faultline run` on `buggy-payment` (`--repeat 2`, same key) catches real duplicate orders and duplicate charges (exit `1`).
- [x] Zero leaked `faultline.managed=true` Docker containers or networks remain after runs (Phase 2 E2E run `50933014567`, 1m14s on `ubuntu-latest`).
