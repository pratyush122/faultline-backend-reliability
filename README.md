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

**Crash-test your backend before production does.** · **[Live Dashboard Demo →](https://pratyush122.github.io/faultline-backend-reliability/)**

Faultline is a language-independent, data-aware backend reliability testing platform that deliberately injects production-style failures (crashes, lost payment responses, ambiguous PostgreSQL commits, concurrent duplicate requests, abrupt restarts/shutdowns) and verifies whether persistent business data remains correct.

> A server crashing is not automatically a test failure. A server crashing and permanently losing an order, duplicating a payment, or corrupting inventory is a test failure.

![Faultline live dashboard walkthrough](docs/media/faultline-demo.gif)

*[Watch the full 69-second walkthrough video (MP4)](docs/media/faultline-demo.mp4) · [Resume, LinkedIn & Codespaces showcase kit](docs/showcase.md) · [Oracle ARM64 deploy bundle](deploy/oracle-arm64/README.md)*

---

## Status

**Current release:** **`v1.1.0`** — End-to-end backend reliability testing platform with OpenTelemetry trace export (`--profile observability` Tempo/Prometheus/Grafana), schema-derived human-approved read-only SQL invariants, GitHub App RS256 JWT auto-rotation, OIDC JWT RBAC auth, and fail-closed `gVisor` / `Kata` / `Firecracker` sandbox runtime support — alongside all 12 core phases and the live React dashboard on GitHub Pages.

See [Roadmap](#roadmap), [docs/deployment.md](docs/deployment.md) for deployment tiers (`$0` GitHub Pages through microVM production clusters), and [docs/demo.md](docs/demo.md) for the 5-minute walkthrough.

---

## How Faultline Compares

| Tool | Focus | Difference from Faultline |
| --- | --- | --- |
| **PgLoom** (`Voskan/pgloom`) | PostgreSQL wire-protocol interleaving exploration | No HTTP/payment proxy, container crash/restart, deploy testing, or cross-system ledger reconciliation |
| **ResilienceCheck** (`kirilkirkov/node-resilience-check`) | Node.js static/runtime resilience audit | Node.js-specific rather than language-independent data-invariant verification |
| **Toxiproxy** | TCP network chaos proxy | Unaware of PostgreSQL transaction/commit boundaries or persistent business invariants |
| **Jepsen** | Distributed database cluster linearizability | Targets multi-node DB clusters rather than single-service app invariants |
| **Antithesis** | Commercial deterministic hypervisor | Enterprise proprietary platform vs. open-source local/CI developer workflow |

---

## Architecture Overview

```mermaid
flowchart LR
    CLI["CLI / Control Plane (Go)"] --> Runner["Execution Plane (Docker Sandbox)"]
    subgraph Sandbox["Isolated internal: true Network (faultline-run-uuid)"]
        Driver["Traffic Driver"] --> HTTPProxy["HTTP Fault Proxy"]
        HTTPProxy --> App["Target App (Any Language)"]
        App --> PayProxy["Payment Fault Proxy"]
        PayProxy --> PayAPI["Fake Payment Ledger"]
        App --> PGProxy["PostgreSQL Wire Proxy"]
        PGProxy --> DB["PostgreSQL 18"]
    end
    Runner --> Sandbox
    Runner --> Checker["Read-Only Invariant Checker"]
    Checker --> Report["Reports + Replay Artifact (JSON / HTML / MD)"]
```

Control-plane metadata and target application databases remain strictly separated. See [docs/architecture.md](docs/architecture.md) and [docs/threat-model.md](docs/threat-model.md).

---

## Quickstart

Requirements: **Go 1.27+** (Docker is required for `faultline run`; unit tests run without Docker).

```powershell
# Inspect environment and prerequisites
go run ./cmd/faultline doctor

# Print version info
go run ./cmd/faultline version

# Validate example configurations against JSON Schema + security rules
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

## Zero-Cost ($0) Demo Strategy

Faultline is built to run and showcase completely free with zero credit card required:

- **GitHub Actions** (public repository: unlimited standard Linux runners with Docker) runs real integration sandboxes and captures real traces/replay artifacts.
- **GitHub Pages** (deployed via `actions/deploy-pages`) hosts the React dashboard in `static-demo` mode loaded from 20 real CI-captured run snapshots: [https://pratyush122.github.io/faultline-backend-reliability/](https://pratyush122.github.io/faultline-backend-reliability/) (enabled by `.github/workflows/pages.yml`).
- **Local Docker Compose + `cloudflared` quick tunnel** supports free temporary live interview demos (polling/WebSockets instead of SSE).
- **GitHub Codespaces** ([.devcontainer/devcontainer.json](.devcontainer/devcontainer.json)) supports free browser-based runs.

---

## CLI Exit Codes

| Code | Meaning |
| --- | --- |
| `0` | Success / all required checks passed |
| `1` | Application invariant failed |
| `2` | Invalid configuration or CLI usage |
| `3` | Infrastructure or environment error |
| `4` | Inconclusive verification |
| `5` | Cancelled or timed out |

---

## Roadmap

| Phase | Scope | Status |
| --- | --- | --- |
| 0 | Foundation (schema, CLI skeleton, logger/redaction, Compose PG 18, CI, docs) | **Done (CI green)** |
| 1 | Demo FastAPI checkout (`psycopg` v3) + fake payment ledger + buggy/correct variants | **Done (CI green)** |
| 2 | Docker SDK sandbox runner & read-only invariant checker | **Done (E2E green)** |
| 3 | HTTP fault proxy & payment response suppression | **Done (E2E green)** |
| 4 | Crash engine & monotonic event timeline | **Done (E2E green)** |
| 5 | Duplicate-request engine (barrier concurrency) + static trace snapshot export | **Done (E2E green)** |
| 6 | PostgreSQL 18 / Protocol 3.2 proxy & commit-ack suppression (`C05`/`C06`) | **Done (E2E green)** |
| 7 | Digest-pinned replay & causal-preserving delta debugging (`ddmin`) | **Done (E2E green)** |
| 8 | Deploy & graceful-shutdown testing (`SIGTERM` vs `SIGKILL`) | **Done (E2E green)** |
| 9 | Control-plane REST API & PostgreSQL `SKIP LOCKED` job queue | **Done (E2E green)** |
| 10 | React dashboard (`live` API + `static-demo` GitHub Pages mode) | **Done (Playwright & Pages live)** |
| 11 | GitHub PR integration & `.devcontainer` | **Done (10/10 CI/E2E green)** |
| 12 | Hardening (rate limits, audit logs, fuzz tests, `security.yml`, `release.yml`, demo guide) | **Done (`v1.0.2` — all CI/E2E/Security/Fuzz green)** |
| 13 | Observability (OTel traces + Tempo/Prometheus/Grafana), human-approved SQL invariants, GitHub App JWT rotation, OIDC RBAC, `gVisor`/`Kata`/`Firecracker` runtimes | **Done (`v1.1.0`)** |

---

## Documentation

- [AGENTS.md](AGENTS.md) — Engineering constraints & instructions for developers and IDEs
- [docs/setup-log.md](docs/setup-log.md) — Chronological machine setup & command verification log
- [docs/api.md](docs/api.md) — Control-plane REST API v1 contract & auth model
- [docs/phases/phase-10.md](docs/phases/phase-10.md) — Dashboard architecture, data modes, and verification notes
- [docs/deployment.md](docs/deployment.md) — Deployment guide (`$0` Pages, Compose observability, VPS + OIDC/GitHub App, microVM workers)
- [docs/showcase.md](docs/showcase.md) — Ready-to-use resume bullets, LinkedIn post, and Codespaces walkthrough
- [docs/demo.md](docs/demo.md) — 5-minute $0 interview demo walkthrough (live Pages + local Docker)
- [docs/phases/phase-11.md](docs/phases/phase-11.md) — GitHub webhooks, secure PR reporting workflow, and Codespaces devcontainer
- [docs/phases/phase-12.md](docs/phases/phase-12.md) — v1.0.0 hardening, fuzzing, security audit, and release workflow
- [docs/architecture.md](docs/architecture.md) — System boundaries, components, and invariants
- [docs/threat-model.md](docs/threat-model.md) — Sandbox security model & trust boundaries
- [docs/configuration.md](docs/configuration.md) — v1 YAML configuration contract
- [docs/blueprint-review.md](docs/blueprint-review.md) — Pre-implementation research & design audit
- [docs/decisions/0001-architecture-and-build-order.md](docs/decisions/0001-architecture-and-build-order.md) — Architecture Decision Record

---

## License

[MIT](LICENSE) — Copyright (c) 2026 Pratyush Mishra.
