# Faultline — Research Findings & Blueprint Review

This document preserves the pre-implementation engineering audit of the Faultline blueprint inside the repository so any developer, IDE, or agent can see the exact design rationale.

---

## 1. Competitive Positioning (Verified)

| Tool | Language / Focus | Verified Capabilities | How Faultline Differentiates |
| --- | --- | --- | --- |
| **PgLoom** (`Voskan/pgloom`) | Language-agnostic PG wire proxy | Gate-held concurrent round-trips; deterministic one-turn-at-a-time interleaving; deadlock detection via `pg_blocking_pids()`; unlogged `_pgloom_snap` table reset; exact replay files | PgLoom covers PostgreSQL interleavings only. Faultline combines HTTP/payment proxies, container crash/restart, graceful-shutdown testing, cross-system ledger reconciliation, delta debugging, and PR UX. |
| **ResilienceCheck** (`kirilkirkov/node-resilience-check`) | Node.js GitHub Action | Audits event-loop blocking, retry storms, backpressure, concurrency, and shutdowns in Node.js | Node.js-specific auditing vs. language-independent persistent-data verification. |
| **Toxiproxy** | Go TCP chaos proxy | Network latency, jitter, resets, slow close, bandwidth limits | TCP-only; unaware of PostgreSQL transaction/commit boundaries or business invariants. |
| **Jepsen** | Clojure distributed checker | Distributed database cluster partitions, clock skew, node kills, linearizability | Multi-node DB clusters rather than single-service app business invariants. |
| **Antithesis** | Commercial hypervisor | Full-stack deterministic simulation and replay | Proprietary enterprise platform; Faultline is open source and lightweight for local/CI workflows. |

**Design takeaway:** Adopt PgLoom's fast state-reset pattern (`CREATE DATABASE ... TEMPLATE` cloning or unlogged snapshots) instead of slow container restarts between replay/minimization runs.

---

## 2. Key Technical Improvements Over Initial Blueprint

### PostgreSQL 18 & Wire Protocol 3.2 (Phase 6)
- `postgres:18` shipped **Protocol Version 3.2** (expanding `BackendKeyData` cancel keys from 4 bytes to up to 32 bytes / 256 bits).
- **`github.com/jackc/pgx/v5` added Protocol 3.2 support in `v5.9.0`.** Use `pgx/v5/pgproto3` wrapped in a strict frame-length guard instead of hand-rolling all encoders/decoders.
- Explicitly handle pre-startup packets: **`SSLRequest` (`80877103`)**, **`GSSEncRequest` (`80877104`)**, and out-of-band **`CancelRequest` (`80877102`)** mapped via `BackendKeyData`.
- Always call `.Flush()` after `.Send()` in `pgproto3` to avoid write-buffer deadlocks.
- Track a **FIFO queue of extended-protocol commands** per connection to handle pipelining (`psycopg` v3 `pipeline()`, `pgx` batches) and error skipping until `Sync`.
- Distinguish commit vs. rollback on server responses using `CommandComplete` tag (`COMMIT` vs. `ROLLBACK`—`COMMIT` on an aborted `'E'` transaction returns `ROLLBACK`) paired with `ReadyForQuery` status byte (`'I'`, `'T'`, `'E'`). Only parse/tokenize client-bound SQL to intercept outgoing `COMMIT` before forwarding.
- On commit-ack suppression (`C06`), terminate **both** client and backend TCP sockets (or kill the app container) so pooled connections do not leak open locks.
- Demo checkout uses **`psycopg` v3**; Phase 6 protocol tests also verify **`asyncpg`** compatibility.

### Sandbox, Config & Build Order
- Add explicit env-var bindings in v1 YAML config (`dependencies.database.env_var`, `dependencies.payment.env_var`) and template variables (`{{run_id}}`, `{{request_index}}`) for idempotency keys.
- Formalize `fault.event` as a strict JSON Schema Draft 2020-12 enum shared by CLI, API, and UI.
- Use Docker Engine Go SDK with `internal: true` per-run network (`faultline-run-<uuid>`), `cap_drop: ["ALL"]`, `security_opt: ["no-new-privileges:true"]`, `pids_limit`, bounded `tmpfs`, `State.OOMKilled` inspection, and label-based janitor (`faultline.managed=true`, `faultline.run_id=<uuid>`).
- **Use Section 35 build order** (Duplicate-Request Testing *before* the PostgreSQL protocol proxy) to reach a complete MVP earlier.

### Job Queue, Database Schema & Invariants
- Add a **lease-expiry reaper** moving expired `'leased'`/`'running'` jobs back to `'queued'` (or `'failed'` at `max_attempts`).
- Use a **monotonic `BIGINT` fencing token** alongside `lease_token UUID`.
- Add partial index `WHERE status = 'queued' AND attempts < max_attempts` on `jobs` and tune autovacuum to prevent MVCC bloat.
- Separate `job_status` and `test_verdict` columns on `test_runs`, add `idempotency_key TEXT UNIQUE`, and enforce `CHECK` constraints.
- Treat PostgreSQL `LISTEN/NOTIFY` strictly as a wake-up hint backed by periodic polling.
- Enforce read-only SQL invariants using a dedicated read-only PostgreSQL role (`default_transaction_read_only = on`, `statement_timeout = '5s'`, single-statement execution).
- Add `buggy-key-conflict` demo variant (same `Idempotency-Key`, different payload) and gate `POST /admin/reset` behind `FAULTLINE_DEMO_MODE=true`.

### Minimization, Replay & Security
- Delta debugging (`ddmin`) operates on causal logical operations + fault triggers (pinned prerequisites), enforces replay count and wall-clock budgets, and reports `reproduction_rate` (`m/k`, flagging flaky failures honestly).
- Replay artifacts pin immutable image digests and fixture SHA-256 hashes, rejecting path traversal or mount/network overrides.
- GitHub Actions workflows use full commit SHA pinning for third-party actions and top-level `permissions: contents: read`.

### Dashboard & Visualization
- Use **Recharts** only for Overview summary charts (pass rates, latency distributions).
- Build the signature **Run Details swimlane timeline** with custom SVG / `@visx/scale` + `@visx/zoom` (or virtualized HTML lanes + SVG causal edge overlay), anchored to monotonic `offset_ns` from the runner/proxy clock plus `parent_event_id`.
- Build `web/` with two data-source adapters: `api` (live backend) and `snapshot` (static JSON demo for GitHub Pages).
- Keep Prometheus/Grafana behind `docker compose --profile observability` so local RAM stays light.

---

## 3. Zero-Cost (`$0`) Demo & Hosting Architecture

Free PaaS tiers (Vercel, Render Free, Fly.io, Koyeb, Cloudflare Pages) cannot run Docker-in-Docker child sandboxes. Faultline achieves a **$0, zero-credit-card** public demo using three free tiers:

1. **Always-on interactive demo — GitHub Pages (`$0`, no sleep, no card):** Deploys the React dashboard in `snapshot` mode powered by **real CI-captured JSON traces, timelines, payment ledgers, and replay YAML** (no fake mock data). Deployed via `actions/deploy-pages` so no bot commits appear on `main`.
2. **Real backend execution & binaries — GitHub Actions + Releases + GHCR (`$0`, unlimited Linux minutes for public repos):** Runs real Docker sandboxes (2-core / 7 GB RAM), uploads replay artifacts, publishes CLI binaries, and updates the GitHub Pages snapshot on push.
3. **Live interactive interview demo — Local Docker Compose + Cloudflare Quick Tunnel (`trycloudflare.com`, `$0`):** Ephemeral public HTTPS URL with zero account required (200 in-flight requests cap; **no SSE**, so live streaming uses polling or WebSockets).
4. **Optional browser sandbox — GitHub Codespaces (`.devcontainer/`):** 120 free core-hours/month on personal accounts.

Oracle Cloud Always Free VPS (up to 2 ARM A1 OCPUs / 12 GB RAM or 2 AMD Micros) is **optional only** (requires card verification, faces capacity limits, and enforces 7-day idle reclamation below 20% CPU/Net/Mem).
