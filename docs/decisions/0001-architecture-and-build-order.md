# ADR 0001 — Architecture, Stack & Build Order

- **Status:** Accepted
- **Date:** 2026-12-22

## Decision

1. **Modular monolith + Go worker:** Keep backend/CLI/proxies in Go with PostgreSQL 18 (`postgres:18-alpine` locally to stay lean on disk). Do not add Kafka, Redis, Kubernetes, or microservices unless a measured requirement arises.
2. **Build order (Section 35 order):** Build Demo Apps → Runner & Invariant Checker → HTTP Fault Proxy → Crash Engine → Duplicate-Request Engine → PostgreSQL 18 Wire Proxy → Replay & Minimization → Deploy Testing → API & Queue → Dashboard → GitHub Integration → Hardening. Moving duplicate-request testing ahead of the PostgreSQL proxy delivers a complete MVP earlier without blocking on wire-protocol complexity.
3. **Single-source config schema:** JSON Schema Draft 2020-12 (`configs/schemas/faultline-v1.schema.json`) embedded directly in Go via `configs/schemas/embed.go` so CLI, API, and UI share one contract.
4. **PG 18 / Protocol 3.2 strategy (Phase 6):** Use `github.com/jackc/pgx/v5` (`>= v5.9.0`) and `pgproto3` behind a strict frame-size guard; explicitly handle `SSLRequest`, `GSSEncRequest`, `CancelRequest`, and extended-query pipelining FIFO state.
5. **Fast DB reset:** Prefer `CREATE DATABASE ... TEMPLATE` cloning (or unlogged snapshots) between replay/minimization attempts over container restarts.
6. **Dashboard visualization (Phase 10):** Use Recharts for summary charts only; build timeline swimlanes with custom SVG/Visx anchored to monotonic `offset_ns`. Ship `live` (`api`) and `static-demo` (`snapshot`) modes for free GitHub Pages hosting.
7. **Zero-cost CI & hosting:** Use GitHub Actions (public repo), `actions/deploy-pages` (no bot branch commits), and local Compose + `cloudflared` quick tunnels for temporary live demos.
