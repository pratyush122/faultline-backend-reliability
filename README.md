# Faultline

[![CI](https://github.com/pratyush122/faultline-backend-reliability/actions/workflows/ci.yml/badge.svg)](https://github.com/pratyush122/faultline-backend-reliability/actions/workflows/ci.yml)
[![Demo Integration](https://github.com/pratyush122/faultline-backend-reliability/actions/workflows/demo-integration.yml/badge.svg)](https://github.com/pratyush122/faultline-backend-reliability/actions/workflows/demo-integration.yml)
[![Phase 2 Sandbox E2E](https://github.com/pratyush122/faultline-backend-reliability/actions/workflows/phase2-e2e.yml/badge.svg)](https://github.com/pratyush122/faultline-backend-reliability/actions/workflows/phase2-e2e.yml)
[![Phase 3 HTTP Proxy E2E](https://github.com/pratyush122/faultline-backend-reliability/actions/workflows/phase3-e2e.yml/badge.svg)](https://github.com/pratyush122/faultline-backend-reliability/actions/workflows/phase3-e2e.yml)
[![Phase 4 Crash Engine E2E](https://github.com/pratyush122/faultline-backend-reliability/actions/workflows/phase4-e2e.yml/badge.svg)](https://github.com/pratyush122/faultline-backend-reliability/actions/workflows/phase4-e2e.yml)
[![Phase 5 Duplicate Engine E2E](https://github.com/pratyush122/faultline-backend-reliability/actions/workflows/phase5-e2e.yml/badge.svg)](https://github.com/pratyush122/faultline-backend-reliability/actions/workflows/phase5-e2e.yml)
[![Phase 6 PostgreSQL Proxy E2E](https://github.com/pratyush122/faultline-backend-reliability/actions/workflows/phase6-e2e.yml/badge.svg)](https://github.com/pratyush122/faultline-backend-reliability/actions/workflows/phase6-e2e.yml)
[![Phase 7 Replay & Minimize E2E](https://github.com/pratyush122/faultline-backend-reliability/actions/workflows/phase7-e2e.yml/badge.svg)](https://github.com/pratyush122/faultline-backend-reliability/actions/workflows/phase7-e2e.yml)
[![Phase 8 Deploy & Shutdown E2E](https://github.com/pratyush122/faultline-backend-reliability/actions/workflows/phase8-e2e.yml/badge.svg)](https://github.com/pratyush122/faultline-backend-reliability/actions/workflows/phase8-e2e.yml)
[![Phase 9 API & Queue E2E](https://github.com/pratyush122/faultline-backend-reliability/actions/workflows/phase9-e2e.yml/badge.svg)](https://github.com/pratyush122/faultline-backend-reliability/actions/workflows/phase9-e2e.yml)
[![Phase 10 Web Dashboard](https://github.com/pratyush122/faultline-backend-reliability/actions/workflows/phase10-web.yml/badge.svg)](https://github.com/pratyush122/faultline-backend-reliability/actions/workflows/phase10-web.yml)
[![Phase 11 GitHub Integration E2E](https://github.com/pratyush122/faultline-backend-reliability/actions/workflows/phase11-e2e.yml/badge.svg)](https://github.com/pratyush122/faultline-backend-reliability/actions/workflows/phase11-e2e.yml)
[![Deploy GitHub Pages](https://github.com/pratyush122/faultline-backend-reliability/actions/workflows/pages.yml/badge.svg)](https://github.com/pratyush122/faultline-backend-reliability/actions/workflows/pages.yml)
[![Security & Fuzz](https://github.com/pratyush122/faultline-backend-reliability/actions/workflows/security.yml/badge.svg)](https://github.com/pratyush122/faultline-backend-reliability/actions/workflows/security.yml)
[![Release](https://github.com/pratyush122/faultline-backend-reliability/actions/workflows/release.yml/badge.svg)](https://github.com/pratyush122/faultline-backend-reliability/actions/workflows/release.yml)
[![License: MIT](https://img.shields.io/badge/License-MIT-blue.svg)](LICENSE)

**Crash-test your backend before production does.**
Faultline injects real production failures — dropped payment responses, ambiguous PostgreSQL commits, container crashes, concurrent duplicate bursts, and abrupt `SIGTERM`/`SIGKILL` shutdowns — and **proves whether persistent business data stayed correct**.

**[Explore Live Dashboard (20 Real CI Runs) →](https://pratyush122.github.io/faultline-backend-reliability/)** · **[Watch 69s Walkthrough (MP4)](docs/media/faultline-demo.mp4)** · **[GitHub Action & SARIF](docs/github-action.md)** · **[PG Interleaving Gate](docs/pg-interleaving.md)** · **[Roadmap](docs/roadmap-modern-features.md)** · **[Showcase Kit](docs/showcase.md)**

![Faultline live dashboard walkthrough](docs/media/faultline-demo.gif)

> **Core principle:** A server crashing is not automatically a test failure. A server crashing and permanently losing an order, duplicating a charge, or overselling inventory is a test failure.

---

## Why Faultline (`v1.2.0`)

| Capability | What Ships in `v1.2.0` |
| --- | --- |
| **Language-independent sandbox** | Tests any containerized backend inside an isolated `internal: true` Docker network (`cap_drop: ["ALL"]`, `no-new-privileges`, non-root, per-run CSPRNG DB passwords, backend-only proxy isolation, fail-closed `gVisor` / `Kata` / `Firecracker` profiles) |
| **HTTP payment fault proxy** | Injects `drop_response`, `close_connection`, `synthetic_http_error` (e.g. `504`), and `hold_for_trigger` between your app and external payment APIs |
| **PostgreSQL 18 / Protocol 3.2 proxy** | Wire-level `pgproto3` proxy with `C05` (`before_commit`), `C06` (`after_commit_before_ack`), **deterministic multi-session interleaving gate** (`GenerateSchedules`, completion-gated barrier handoff, exact schedule replay), and `psycopg` v3 / `asyncpg` compatibility |
| **Crash, concurrency & deploy engines** | Barrier-synchronized duplicate requests (`10` simultaneous buyers), mid-checkout crashes, and `SIGTERM` vs. `SIGKILL` / `OOMKilled` / readiness-gap deploy telemetry |
| **Read-only invariant verification** | Dedicated read-only PG role (`default_transaction_read_only = on`, `5s` timeout) producing `PASS` / `FAIL` / `INCONCLUSIVE` / `ERROR` / `SKIPPED` plus human-approved schema-derived SQL invariant candidates |
| **Replay & delta debugging** | Digest-pinned replay (`exact_boundary` and honest `m/k` best-effort concurrency replay) + causal-preserving `ddmin` minimization (e.g. `10` requests → `2`) |
| **CI/CD Action & SARIF v2.1.0** | Drop-in reusable [action.yml](action.yml) composite action + `--format sarif` / `--sarif-out` / `faultline sarif` for GitHub Code Scanning annotations |
| **Side-by-side Trace Diff & permalinks** | Interactive **Compare** page (`PASS` vs. `FAIL` presets, invariant delta table, dual monotonic SVG swimlanes) with shareable `?run=` & `?compare=` URL permalinks |
| **Control plane, auth & observability** | Go REST API, PostgreSQL `SKIP LOCKED` queue with monotonic fence tokens, OIDC JWT RBAC, GitHub App RS256 JWT rotation, OTel → Tempo / Prometheus / Grafana (`--profile observability`), 7 Go fuzz targets, and SHA-pinned workflows |
| **Cross-platform releases** | GitHub Releases publishes `linux/amd64`, `linux/arm64`, and `windows/amd64` binaries (`faultline`, `api`, `worker`, `httpproxy`, `pgproxy`) with SHA-256 checksums |

The live GitHub Pages dashboard runs completely free in **static CI snapshot mode** from **20 real CI-captured runs** (**11 `PASS` · 9 `FAIL`**) — zero mock data, zero credit card required.

---

## Architecture

```mermaid
flowchart LR
    CLI["CLI / REST API / Queue (Go)"] --> Runner["Execution Runner (Docker SDK)"]
    subgraph Sandbox["Isolated internal: true Network (faultline-run-uuid)"]
        Driver["Traffic & Barrier Driver"] --> HTTPProxy["HTTP Fault Proxy"]
        HTTPProxy --> App["Target App (Any Language)"]
        App --> PayProxy["Payment Fault Proxy"]
        PayProxy --> PayAPI["Durable Payment Ledger"]
        App --> PGProxy["PostgreSQL 18 Wire Proxy"]
        PGProxy --> DB["PostgreSQL 18"]
    end
    Runner --> Sandbox
    Runner --> Checker["Read-Only Invariant Checker"]
    Checker --> Output["Reports + Replay YAML + Monotonic Timeline"]
```

Control-plane metadata and target application databases remain strictly separated, and target containers never receive Docker sockets or host credentials. See [docs/architecture.md](docs/architecture.md) and [docs/threat-model.md](docs/threat-model.md).

---

## How Faultline Compares

| Tool | Focus & Model | Key Difference vs. Faultline |
| --- | --- | --- |
| **Antithesis** | Commercial deterministic hypervisor ($2,999/mo Teams) | Proprietary instruction-level determinism vs. MIT / $0 container & proxy testing (Faultline is **not** a deterministic hypervisor) |
| **FoundationDB DST / TigerBeetle VOPR / MadSim** | In-process deterministic async simulation (OSS) | Requires writing apps on a simulation runtime; Faultline tests unmodified black-box containers (**not** seed-deterministic thread scheduling) |
| **PgLoom** (`Voskan/pgloom`) | Rust PG v3 proxy for systematic tx interleaving gates | Lacks HTTP/payment proxy, crash/`SIGTERM` deploy tests, ledger reconciliation, `ddmin`, and dashboard. Faultline `v1.2.0` adds a deterministic 2–4 session SQL interleaving gate (`pgproxy -interleave-plan`) — see [docs/pg-interleaving.md](docs/pg-interleaving.md) |
| **Jepsen** | Multi-node distributed DB linearizability (Clojure) | Targets DB cluster internals rather than single-service app business invariants & CI ledger reconciliation |
| **ResilienceCheck** (`kirilkirkov/node-resilience-check`) | Node.js/TS runtime resilience CLI | Language-specific (Node/TS) vs. language-independent Docker + PG wire-protocol invariants |
| **Toxiproxy** | TCP network chaos proxy (Go, MIT) | Unaware of PG commit boundaries, HTTP correlation, crash orchestration, or SQL invariants |
| **Chaos Mesh** | Kubernetes CRD chaos operator (CNCF) | Requires K8s; lacks app-level payment/DB ledger invariants and `ddmin` minimization |
| **Steadybit** | Commercial enterprise chaos SaaS (~$995/mo Starter) | Paid governance platform vs. $0 MIT CI tool focused on persistent-data correctness |
| **Keploy** | eBPF traffic capture into mocks/regression tests | Records happy-path mocks vs. actively injecting crashes/drops and verifying DB state |
| **Schemathesis** | OpenAPI/GraphQL/gRPC property-based fuzzing | Checks API contract/500 compliance rather than crash recovery or commit-ack ambiguity |
| **Testcontainers** | Ephemeral Docker dependency lifecycle | Complementary test provisioning; lacks fault proxies, read-only invariant engine, and replay UI |

Full verified matrix & references: [docs/roadmap-modern-features.md](docs/roadmap-modern-features.md).

---

## Quickstart

Requirements: **Go 1.27+** (Docker is required for `faultline run`; unit tests run without Docker).

```powershell
# Inspect local environment and prerequisites
go run ./cmd/faultline doctor

# Print version
go run ./cmd/faultline version

# Validate all 10 example scenarios against JSON Schema + security rules
go run ./cmd/faultline validate configs/examples/basic-checkout.yaml
go run ./cmd/faultline validate configs/examples/payment-response-dropped.yaml
go run ./cmd/faultline validate configs/examples/crash-after-payment.yaml
go run ./cmd/faultline validate configs/examples/duplicate-checkout.yaml
go run ./cmd/faultline validate configs/examples/concurrent-last-item.yaml
go run ./cmd/faultline validate configs/examples/commit-ack-dropped.yaml
go run ./cmd/faultline validate configs/examples/before-commit-dropped.yaml
go run ./cmd/faultline validate configs/examples/deploy-sigterm-graceful.yaml
go run ./cmd/faultline validate configs/examples/deploy-sigterm-buggy.yaml
go run ./cmd/faultline validate configs/examples/deploy-sigkill.yaml

# Run unit tests with race detector
go test -race -count=1 ./...
```

---

## Zero-Cost ($0) Demo Options

- **Live GitHub Pages Dashboard** (`actions/deploy-pages`): [pratyush122.github.io/faultline-backend-reliability](https://pratyush122.github.io/faultline-backend-reliability/)
- **GitHub Actions** (public repo, free standard Linux runners with Docker): runs real E2E sandboxes, fuzz smoke tests, and Playwright UI verification.
- **GitHub Codespaces** ([.devcontainer/devcontainer.json](.devcontainer/devcontainer.json)): browser-based workspace for running Go tests and Docker sandboxes.
- **Optional Local Observability / Live Backend**: `docker compose --profile observability up -d` or [deploy/oracle-arm64/README.md](deploy/oracle-arm64/README.md).

---

## CLI Exit Codes

| Code | Meaning |
| --- | --- |
| `0` | Success / all required invariants passed |
| `1` | Application invariant failed |
| `2` | Invalid configuration or CLI usage |
| `3` | Infrastructure or environment error |
| `4` | Inconclusive verification |
| `5` | Cancelled or timed out |

---

## Completed Phases & Planned Roadmap

| Phase | Scope | Status |
| --- | --- | --- |
| 0 | Foundation (JSON Schema, CLI skeleton, logger/redaction, Compose PG 18, CI) | **Done (CI green)** |
| 1 | Demo FastAPI checkout (`psycopg` v3) + durable payment ledger + buggy/correct variants | **Done (CI green)** |
| 2 | Docker SDK sandbox runner & read-only invariant checker | **Done (E2E green)** |
| 3 | HTTP fault proxy & payment response suppression | **Done (E2E green)** |
| 4 | Crash engine & monotonic event timeline | **Done (E2E green)** |
| 5 | Duplicate-request engine (barrier concurrency) + static snapshot export | **Done (E2E green)** |
| 6 | PostgreSQL 18 / Protocol 3.2 proxy & commit-ack suppression (`C05`/`C06`) | **Done (E2E green)** |
| 7 | Digest-pinned replay & causal-preserving delta debugging (`ddmin`) | **Done (E2E green)** |
| 8 | Deploy & graceful-shutdown testing (`SIGTERM` vs. `SIGKILL`) | **Done (E2E green)** |
| 9 | Control-plane REST API & PostgreSQL `SKIP LOCKED` job queue | **Done (E2E green)** |
| 10 | React dashboard (`live` API + `static-demo` GitHub Pages mode) | **Done (Playwright & Pages live)** |
| 11 | GitHub PR integration & `.devcontainer` | **Done (E2E green)** |
| 12 | Hardening (rate limits, audit logs, 7 fuzz targets, `security.yml`, `release.yml`) | **Done (`v1.0.2`)** |
| 13 | Observability (OTel/Tempo/Prometheus/Grafana), human-approved SQL invariants, GitHub App JWT rotation, OIDC RBAC, `gVisor`/`Kata`/`Firecracker` profiles | **Done (`v1.1.0`)** |
| 14 | Full-repo audit fixes, bundle split (`707 kB → 37 kB` entry), reusable `action.yml` + SARIF v2.1.0, side-by-side Trace Diff + permalinks, `pgproxy` deterministic interleaving gate | **Built (`v1.2.0` — local tests green, CI verification pending)** |
| **Next** | `retry_storm` / out-of-order webhooks, read-only `faultline mcp`, JUnit XML + Testcontainers example, OpenAPI auto-discovery, DDL lock-safety gate | **Planned** ([full roadmap](docs/roadmap-modern-features.md)) |

---

## Documentation

- [docs/demo.md](docs/demo.md) — 5-minute $0 walkthrough (live Pages + local Docker)
- [docs/showcase.md](docs/showcase.md) — Resume bullets, LinkedIn post & Codespaces kit
- [docs/github-action.md](docs/github-action.md) — Reusable `action.yml` & SARIF v2.1.0 Code Scanning integration
- [docs/pg-interleaving.md](docs/pg-interleaving.md) — Deterministic multi-session PostgreSQL interleaving gate
- [docs/roadmap-modern-features.md](docs/roadmap-modern-features.md) — Competitive analysis & future planned features
- [docs/deployment.md](docs/deployment.md) — `$0` Pages, Compose observability, VPS (OIDC/GitHub App), and microVM workers
- [docs/architecture.md](docs/architecture.md) · [docs/threat-model.md](docs/threat-model.md) · [docs/api.md](docs/api.md) · [docs/configuration.md](docs/configuration.md)
- [docs/blueprint-review.md](docs/blueprint-review.md) · [docs/decisions/0001-architecture-and-build-order.md](docs/decisions/0001-architecture-and-build-order.md)
- [docs/phases/phase-10.md](docs/phases/phase-10.md) · [docs/phases/phase-11.md](docs/phases/phase-11.md) · [docs/phases/phase-12.md](docs/phases/phase-12.md)
- [AGENTS.md](AGENTS.md) · [docs/setup-log.md](docs/setup-log.md)

---

## License

[MIT](LICENSE) — Copyright (c) 2026 Pratyush Mishra.
