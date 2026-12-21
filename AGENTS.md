# Faultline — Agent & IDE Engineering Instructions

This file is the single source of truth for any developer, IDE, or coding agent working on **Faultline** (`faultline-backend-reliability`). Always read this file and `docs/setup-log.md` before making changes.

## 1. Mission & Positioning

**Faultline** is a language-independent, data-aware backend reliability testing platform that deliberately injects production-style failures (crashes, payment response drops, ambiguous PostgreSQL commits, concurrent duplicate requests, abrupt restarts/shutdowns) and verifies whether persistent business data remains correct.

**Core engineering principle:** Prove what happened to persistent data (orders, payments, inventory, balances), not just whether an HTTP request failed.

**Differentiation (keep claims accurate):**
- **PgLoom** (`Voskan/pgloom`): PostgreSQL wire-protocol interleaving exploration only (no HTTP/payment proxy, container crash/restart, deploy testing, or cross-system ledger reconciliation).
- **ResilienceCheck** (`kirilkirkov/node-resilience-check`): Node.js-specific static/runtime resilience audit.
- **Toxiproxy**: TCP network chaos only (no PG transaction semantics or invariant verification).
- **Jepsen**: Distributed database cluster linearizability testing (not single-service business invariants).
- **Antithesis**: Commercial deterministic hypervisor platform.

## 2. Hard User Constraints (Mandatory)

1. **Drive policy (`D:` first):** Always keep repository files, toolchains, caches, temp files, virtualenvs, and container data on **`D:`**. Use `C:` **only** when a Windows installer or OS component strictly requires it.
   - Tools: `D:\tools\` (`D:\tools\gh\bin`, future `D:\tools\go\bin`)
   - Config: `D:\tools\gh-config` (`GH_CONFIG_DIR`)
   - Caches: `D:\caches\{go-path,go-mod,go-build,npm,pip}`
   - Temp: `D:\tmp`
2. **Sole authorship & contributor rule (`Pratyush Mishra` only):**
   - Local Git identity: `user.name = "Pratyush Mishra"`, `user.email = "135117986+pratyush122@users.noreply.github.com"` (verified GitHub account: `pratyush122`, ID `135117986`).
   - **Never** add `Co-authored-by:` trailers referencing any AI model, tool, or bot.
   - **Never** attribute Gemini, Antigravity, or any AI tool in commits, `LICENSE`, `package.json`, `AUTHORS`, or `README.md`.
   - Deploy GitHub Pages via **`actions/deploy-pages`** (artifact deployment) rather than bot-committed `gh-pages` branch pushes.
3. **Zero-cost ($0) demo requirement:**
   - The repo is designed to run completely free with no credit card:
     - **GitHub Actions** (public repo: free unlimited standard Linux runners with Docker) runs real sandboxed integration tests.
     - **GitHub Pages** serves the React dashboard in `static-demo` snapshot mode loaded from real CI-captured traces/reports (never fabricated mock data).
     - **Local Docker Compose + `cloudflared` quick tunnel** supports free temporary live interview demos (note: quick tunnels do **not** support SSE — use polling or WebSockets).
     - **GitHub Codespaces** (`.devcontainer/`) provides optional free browser-based runs.
4. **No secrets in chat, logs, Git, or target containers:** Redact `Authorization`, cookies, API keys, DB passwords, tokens, and payment fields. Verify GitHub webhook HMAC signatures and keep credentials strictly outside target containers.

## 3. Repository & Documentation Conventions

- **Primary workspace:** `d:\projects\swe project`
- **Target GitHub repository:** `https://github.com/pratyush122/faultline-backend-reliability`
- **Environment & action log:** `docs/setup-log.md` (update whenever tools, env vars, Git config, remotes, or machine blockers change so any IDE can resume cleanly).
- **Planned repo layout** (created starting in Phase 0 once approved):
  - `cmd/` (`faultline`, `api`, `worker`, `pgproxy`, `httpproxy`)
  - `internal/` (`config`, `domain`, `api`, `queue`, `worker`, `sandbox`, `runner`, `driver`, `faults`, `proxy/{postgres,http}`, `invariants`, `replay`, `minimize`, `reports`, `github`, `artifacts`, `telemetry`, `security`)
  - `migrations/` (`pressly/goose` v3 with `embed.FS`)
  - `demo/` (`checkout` FastAPI + `psycopg` v3, `payment-provider` durable ledger, `fixtures`, `scenarios`)
  - `web/` (React + TypeScript + Tailwind v4; supports `api` live mode and `snapshot` static-demo mode; Recharts for summary charts + custom SVG/Visx for timeline swimlanes)
  - `configs/schemas/` (JSON Schema Draft 2020-12 as single source of truth for config & event enums)
  - `tests/` (`integration`, `e2e`, `protocol`, `fixtures`, `security`)
  - `docs/` (`setup-log.md`, `architecture.md`, `threat-model.md`, `protocol.md`, `api.md`, `configuration.md`, `replay.md`, `demo.md`, `decisions/`, `phases/`)

## 4. Technical Decisions & Approved Improvements

- **Stack:** Go (API, CLI, worker, runner, proxies), PostgreSQL 18 (`postgres:18`), `pgx/v5` (`>= v5.9.0` for PG 18 Protocol 3.2 support) + `pgproto3`, Docker Engine Go SDK, FastAPI (`psycopg` v3 primary; test `asyncpg` compatibility in Phase 6), React + TypeScript + Tailwind v4, GitHub Actions (SHA-pinned actions, `permissions: contents: read`), structured `slog` logs (optional Prometheus/Grafana behind Compose `--profile observability`).
- **No unnecessary infrastructure:** Do not add Kafka, Redis, Kubernetes, microservices, or vector DBs unless a measured requirement emerges.
- **Build order (Section 35 order — ship MVP before PG proxy):**
  0. Foundation (docs, schema, CLI skeleton, Compose PG 18, CI)
  1. Demo apps (FastAPI checkout + fake payment ledger + buggy variants including `buggy-key-conflict` + `correct` durable state machine)
  2. Basic runner & read-only invariant checker (`PASS`/`FAIL`/`INCONCLUSIVE`/`ERROR`/`SKIPPED`)
  3. HTTP fault proxy
  4. Crash engine & monotonic event timeline
  5. Duplicate-request engine (barrier-synchronized concurrency) + static trace snapshot export
  6. PostgreSQL protocol proxy (framing guard + `pgproto3` + Protocol 3.2 `BackendKeyData` + `SSLRequest`/`GSSEncRequest`/`CancelRequest` + extended query/pipelining FIFO state + `C05`/`C06` commit ack suppression)
  7. Replay & failure minimization (digest-pinned replay, causal-preserving `ddmin`, attempt/time budgets, `m/k` flakiness rate)
  8. Deploy & shutdown testing (`SIGTERM` vs `SIGKILL`, readiness gaps, `OOMKilled` detection)
  9. Control-plane API & PostgreSQL job queue (`FOR UPDATE SKIP LOCKED`, lease-expiry reaper, monotonic `BIGINT` fence token + UUID lease token, partial index, `LISTEN/NOTIFY` as wake-up hint only, `idempotency_key` on runs)
  10. Dashboard (`live` API mode + `static-demo` GitHub Pages snapshot mode; Playwright verification)
  11. GitHub integration (Actions PR workflow, updating PR comment, optional GitHub App, `.devcontainer`)
  12. Hardening & portfolio polish (auth, rate limits, fuzz tests, `go test -race ./...`, security tests, demo media)
- **Sandbox rules:** Isolated `internal: true` network (`faultline-run-<uuid>`), `cap_drop: ["ALL"]`, `security_opt: ["no-new-privileges:true"]`, `pids_limit`, bounded `tmpfs`, CPU/memory limits, non-root user, no Docker socket in target containers, label-based janitor (`faultline.managed=true`, `faultline.run_id=<uuid>`).
- **DB invariants:** Use a dedicated read-only PostgreSQL role (`default_transaction_read_only = on`, `statement_timeout = '5s'`, single-statement queries); never treat query errors as `PASS`.
- **State reset:** Prefer PostgreSQL `CREATE DATABASE ... TEMPLATE` cloning (or unlogged table snapshots) over slow container restarts.
- **Hardware constraint:** Local machine has 15.3 GB RAM — keep `worker concurrency = 1` and **serialize Docker integration test runs** even when coding in parallel.

## 5. Multi-Agent & Coding Workflow

- Implement **only the current approved phase**; stop at the milestone boundary.
- Freeze shared Go interfaces, JSON Schema, and API contracts before running parallel workers (2–4 workers max, disjoint file ownership).
- Never claim a test passed without running it; never fabricate output, metrics, or results.
- Keep `docs/setup-log.md` updated with exact commands executed and verified outputs.
- For every completed task, report: files changed, design decisions, exact commands executed, actual test results, known limitations, and next steps.
