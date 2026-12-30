# Faultline — Competitive Positioning & Modern Feature Roadmap

This document tracks Faultline's **verified competitive landscape** as of **`v1.1.0`**, honest capability gaps, and **planned** post-`v1.1.0` features prioritized for high developer/recruiter impact under the **$0 public demo** constraint.

> **Status note:** Everything in Sections 2–4 below is **planned / not yet implemented** unless explicitly listed under the `v1.1.0` baseline.

---

## 1. Current Shipped Baseline (`v1.1.0`)

Already built and verified in CI:
- **Sandboxed execution plane:** Isolated `internal: true` Docker networks, `cap_drop: ["ALL"]`, `no-new-privileges`, resource limits, non-root execution, and fail-closed `gVisor` / `Kata` / `Firecracker` worker runtime profiles.
- **Scenario engines:** `smoke`, `crash`, `duplicate` (barrier-synchronized concurrency), and `deploy` (`SIGTERM` / `SIGKILL` / `OOMKilled` / readiness gap telemetry).
- **Fault proxies:** HTTP payment proxy (`drop_response`, `close_connection`, `synthetic_http_error`, `hold_for_trigger`) and PostgreSQL 18 / Protocol 3.2 wire proxy (`C05` pre-commit / `C06` after-commit-before-ack drop).
- **Verification & replay:** Read-only invariant checker (`PASS` / `FAIL` / `INCONCLUSIVE` / `ERROR` / `SKIPPED`), schema-derived human-approved SQL invariant candidates, digest-pinned replay, and causal-preserving delta debugging (`ddmin`).
- **Platform & security:** Control-plane REST API + PostgreSQL `SKIP LOCKED` job queue with lease fence tokens, live + static GitHub Pages React dashboard (20 real CI-captured runs + GIF/MP4 walkthrough), GitHub App RS256 JWT rotation, OIDC JWT RBAC, OTel/Tempo/Prometheus/Grafana observability profile, 7 Go fuzz targets, and `.devcontainer`.

**Verified current gaps (not yet in the repository):**
- No root `action.yml` reusable GitHub Action
- No SARIF or JUnit XML output formats
- No MCP server (`faultline mcp`)
- No `retry_storm` / out-of-order webhook delivery mode
- No systematic multi-session PostgreSQL transaction interleaving gate
- No OpenAPI spec endpoint auto-discovery
- No DDL migration-lock chaos scenario
- No Redis, Kafka, or gRPC fault proxy
- No eBPF syscall fault injection profile

---

## 2. Verified Competitive Positioning Matrix

| Tool | License / Cost | Primary Layer & Mechanism | Honest Comparison vs. Faultline |
| --- | --- | --- | --- |
| **Antithesis** | Commercial ($2,999/mo Teams for 2,400 compute hrs; $2.50/hr overage; Enterprise custom) | Custom deterministic hypervisor with instruction-level determinism, autonomous exploration, and time-travel debugging | Enterprise proprietary platform. Faultline is MIT / $0 local & CI using container/proxy faults — **not** instruction-level hypervisor determinism |
| **FoundationDB DST / TigerBeetle VOPR / MadSim / Turmoil** | OSS (FDB Apache-2.0; Rust async simulators) | Single-threaded/in-process deterministic simulation overriding clock, network, disk, and RNG by seed | Requires building the app on a simulation runtime. Faultline tests black-box unmodified containers in any language — **not** seed-deterministic thread scheduling |
| **Jepsen** | EPL OSS framework; paid audits/consulting | Multi-node distributed DB/consensus cluster linearizability and split-brain testing (Clojure) | Targets distributed database cluster internals rather than single-service business invariants and payment ledger reconciliation in CI |
| **PgLoom** (`Voskan/pgloom`) | Apache-2.0 (Rust) | PG v3 wire-protocol proxy holding concurrent queries at gates to systematically explore tx interleavings with exact schedule replay | Lacks HTTP/payment proxy, crash/`SIGTERM`/`SIGKILL` deploy testing, ledger reconciliation, `ddmin`, control plane, and dashboard. **Real Faultline gap:** no systematic multi-session SQL interleaving gate yet |
| **ResilienceCheck** (`kirilkirkov/node-resilience-check`) | OSS CLI | Node.js/TypeScript runtime resilience agent (slow clients, dependency drops, concurrency, `SIGTERM`) | Language-specific (Node/TS) vs. Faultline's language-independent Docker + PostgreSQL wire-protocol invariant model |
| **Toxiproxy** | MIT OSS (Go) | TCP proxy injecting latency, bandwidth caps, drops, and resets | Unaware of PostgreSQL transaction/commit boundaries, HTTP correlation, crash orchestration, or SQL invariants |
| **Chaos Mesh** | Apache-2.0 (CNCF Incubating) | Kubernetes CRD operator (pod kill, network, I/O, kernel/clock chaos) | Requires a Kubernetes cluster; lacks app-level payment/DB ledger invariant checks and `ddmin` minimization |
| **Steadybit** | Commercial (~$995/mo Starter; custom Pro/Ent; OSS extensions + MCP) | Platform-agnostic enterprise chaos (K8s, cloud, host) with governance | Paid SaaS platform vs. $0 MIT CI tool focused on persistent-data correctness |
| **Keploy** | Apache-2.0 core; Pro $19/user/mo; Enterprise custom | eBPF/network traffic capture into deterministic mocks and regression tests | Captures happy-path mocks for regression vs. Faultline actively injecting crashes/drops and asserting DB state |
| **Schemathesis** | MIT OSS core; paid hosted add-ons | Spec-driven property-based API fuzzing (OpenAPI/GraphQL/gRPC) | Checks API contract/500 compliance rather than crash recovery, commit-ack ambiguity, or persistent ledger integrity |
| **Testcontainers** | MIT (Go/Java/.NET/JS), Apache-2.0 (Python); paid Cloud | Ephemeral Docker dependency lifecycle for tests | Complementary provisioning layer; lacks fault proxies, read-only invariant engine, `ddmin`, and replay UI |
| **Grafana k6 (`+ xk6-disruptor`)** | OSS load engine (+ K8s fault extension) | Load testing and K8s HTTP/gRPC fault injection under traffic | Targets throughput/latency SLOs under load rather than DB commit-boundary crashes, `SIGTERM`, or data reconciliation |
| **eBPF / Cilium** | OSS Linux kernel technology | Zero-instrumentation syscall errors (`EIO`/`ENOMEM`), TC/socket drops, kernel tracing | Requires privileged Linux host capabilities (incompatible with default rootless/`gVisor` CI profiles) and has no SQL/app semantic awareness |

---

## 3. Top 10 Planned Features (Ranked by Impact vs. Build Effort)

All items below are **planned** and designed to stay **$0** on GitHub Actions / GitHub Pages / local Docker.

| Rank | Feature (Planned) | Impact / Effort | Cost / Infra | Why It Matters |
| --- | --- | --- | --- | --- |
| 1 | **Reusable GitHub Action (`action.yml`) + SARIF export (`--format sarif`)** | Very High / Low | $0 (GitHub Actions + public Code Scanning) | Makes Faultline a 6-line drop-in CI gate surfacing invariant bugs directly in PR annotations and Security -> Code Scanning |
| 2 | **Side-by-side "Buggy vs. Correct" swimlane diff + URL permalinks on Pages** | Very High / Low | $0 (static GitHub Pages, real CI artifacts) | Immediate visual comprehension: click once to compare `buggy-commit` diverging from `correct` at the exact fault boundary |
| 3 | **PG wire-proxy interleaving gate ("PgLoom-lite")** | Very High / Medium | $0 (extends `internal/proxy/postgres`) | Closes the sharpest comparison vs. `PgLoom`: hold 2–3 concurrent sessions at SQL barriers (`SELECT`/`UPDATE`/`BEGIN`) and permute deterministic schedules to catch `READ COMMITTED` lost updates and write skew with exact replay |
| 4 | **Retry-storm & out-of-order webhook replay (`retry_storm`)** | High / Low–Medium | $0 (reuses `httpproxy` + `concurrent` driver) | Directly exercises payment-webhook failure modes: duplicate bursts, reversed delivery order, `429`/`503` retry amplification, and outbox deduplication |
| 5 | **Read-only Faultline MCP server (`faultline mcp` over `stdio`)** | High / Low–Medium | $0 (local stdio, zero cloud) | Lets coding agents validate configs, inspect minimized `replay.yaml`, and propose unapproved human-gated scenarios without exposing Docker sockets |
| 6 | **JUnit XML export (`--format junit`) + Testcontainers example** | Med–High / Low | $0 (CLI formatter + example repo docs) | Drops cleanly into GitHub test summaries, GitLab, and Buildkite while clarifying how Faultline complements Testcontainers |
| 7 | **OpenAPI spec auto-discovery (`faultline discover`)** | High / Medium | $0 (local HTTP `/openapi.json`) | Lowers onboarding friction by generating candidate fault/concurrency configs directly from an app's API specification |
| 8 | **DDL migration & lock-safety gate (`migrate` chaos scenario)** | Med–High / Medium | $0 (Docker PG 18) | Runs migration SQL alongside live traffic while measuring `pg_locks` waits, `ACCESS EXCLUSIVE` stalls, failed in-flight ops, and expand-and-contract safety |
| 9 | **MCP / LLM tool-call fault proxy profile (JSON-RPC chaos)** | Med–High / Medium | $0 (local proxy) | Injects timeouts, 429s, malformed JSON, and stale responses into JSON-RPC tool calls to test agent idempotency and persistent-data invariants |
| 10 | **Optional eBPF syscall/TC fault mode (`EIO`/`ENOMEM`, packet loss)** | High credibility / High | $0 Linux CI only (breaks rootless/`gVisor`/`cap_drop: ALL`) | Adds deep kernel fault signal, strictly as an opt-in privileged-worker profile rather than the default sandbox |

---

## 4. Recommended `v1.2.0` Quick Wins (Planned)

1. **Drop-in `action.yml` + `--format sarif`** (estimated 1–2 days, $0) — instant reusable open-source CI workflow (`uses: pratyush122/faultline-backend-reliability@v1.2`) with native GitHub PR and Code Scanning annotations.
2. **Side-by-side "Correct vs. Buggy" swimlane diff + shareable URL permalinks** (estimated 1–2 days, $0) — powered by the existing 20 real CI-captured traces with zero backend infrastructure.
3. **`pgproxy` deterministic interleaving gate lite** (estimated 2–4 days, $0) — extends the PG 18 wire proxy to deterministically gate and permute 2-session `READ COMMITTED` transaction interleavings with exact replay, directly closing the gap vs. `PgLoom`. *(Alternative AI-UX runner-up: read-only `faultline mcp` over `stdio`.)*

---

## 5. Deliberate Non-Goals (Under $0 Positioning)

Faultline intentionally avoids building or requiring:
- Managed SaaS Kubernetes clusters or always-on cloud runners
- Custom deterministic hypervisors (Antithesis-class infrastructure)
- Kafka, Redis, or microservices dependencies for the control plane itself
