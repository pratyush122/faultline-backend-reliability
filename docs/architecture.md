# Faultline — Architecture

## 1. Core Principle

Faultline tests whether **persistent business data** stays correct under production-style failures (process crashes, lost payment acknowledgements, ambiguous PostgreSQL commits, concurrent duplicate requests, abrupt restarts/shutdowns). A failed HTTP request is not automatically a bug; a lost order, duplicate charge, negative inventory, or unbalanced ledger is a bug.

## 2. Trust Boundaries & Planes

1. **Control Plane** (Phase 9+): REST API, PostgreSQL metadata DB, job queue (`SKIP LOCKED` + lease reaper + monotonic `BIGINT` fencing token + `UUID` lease token), artifact storage, dashboard. Never shares a database with target applications.
2. **Execution Plane** (Phase 2+): Go runner controlling isolated Docker sandboxes via Docker Engine Go SDK, label-based cleanup janitor (`faultline.managed=true`, `faultline.run_id=<uuid>`), readiness polling, monotonic clock event recorder.
3. **Data Plane (per-run sandbox):** Dedicated `internal: true` Docker network (`faultline-run-<uuid>`) containing the target app, HTTP/payment fault proxies, PostgreSQL wire proxy, PostgreSQL 18 instance, fake payment ledger, and traffic driver. Target containers never receive the Docker socket, host mounts, GitHub tokens, or unrestricted internet access.

## 3. Observation Modes

- **Black-box mode:** HTTP and container lifecycle boundaries only.
- **Protocol-aware mode:** HTTP + PostgreSQL wire-protocol message boundaries (Phase 6: `pgproto3`, Protocol 3.2 `BackendKeyData`, `SSLRequest`/`GSSEncRequest`/`CancelRequest`, extended query + pipelining FIFO queue, `CommandComplete` + `ReadyForQuery` state tracking).
- **Instrumented mode (optional):** Application-emitted checkpoints for internal code boundaries that no external proxy can observe.

## 4. Key Components

- `configs/schemas/faultline-v1.schema.json`: Single source of truth (JSON Schema Draft 2020-12) for v1 configuration and event enums.
- `internal/config`: Size-bounded YAML parser, JSON Schema validator, and semantic/security guardrails.
- `internal/telemetry`: Structured `slog` logging and recursive header/map/DSN secret redaction.
- `cmd/faultline`: CLI with CI-safe exit codes (`0` pass, `1` invariant fail, `2` invalid input, `3` infra error, `4` inconclusive, `5` cancelled/timeout).
- **Planned (Phases 1–12):** See [README Roadmap](../README.md#roadmap) and [ADR-0001](decisions/0001-architecture-and-build-order.md).

## 5. Free ($0) Demo Architecture

- **CI:** GitHub Actions on public repo (unlimited standard Linux runners with Docker).
- **Static Live Demo:** GitHub Pages deployed via `actions/deploy-pages`, loading real CI-captured run snapshots in `web/` (`snapshot` mode).
- **Live Interactive Demo:** Local Docker Compose + `cloudflared` quick tunnel (polling/WebSockets; no SSE).
