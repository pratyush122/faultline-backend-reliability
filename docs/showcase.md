# Faultline — Portfolio, Resume & Interview Showcase Kit

Quick links to put at the top of your resume, GitHub profile, and LinkedIn:

- **Live Dashboard (\$0, 24/7):** https://pratyush122.github.io/faultline-backend-reliability/
- **GitHub Repository:** https://github.com/pratyush122/faultline-backend-reliability
- **Release (`v1.1.0`, 16 cross-platform binaries):** https://github.com/pratyush122/faultline-backend-reliability/releases/tag/v1.1.0
- **Demo Video & GIF:** [docs/media/faultline-demo.mp4](media/faultline-demo.mp4) · [docs/media/faultline-demo.gif](media/faultline-demo.gif)

---

## 1. Resume Bullets (Copy-Paste Ready)

**Faultline — Backend Reliability Testing Platform** | *Go, PostgreSQL 18, Docker, FastAPI, React/TS, OpenTelemetry*
[Live Demo](https://pratyush122.github.io/faultline-backend-reliability/) · [GitHub](https://github.com/pratyush122/faultline-backend-reliability) · [v1.1.0](https://github.com/pratyush122/faultline-backend-reliability/releases/tag/v1.1.0)

- Built a language-independent reliability testing platform that injects HTTP/payment response drops, process crashes, concurrent duplicates, `SIGTERM`/`SIGKILL` shutdowns, and PostgreSQL 18 ambiguous commits inside isolated `internal: true` Docker sandboxes, verifying persistent business invariants across a read-only DB role and independent payment ledger.
- Engineered a PostgreSQL 18 / Protocol 3.2 wire proxy (`pgproto3`, strict SQL lexer, extended-query pipeline tracking) that reproduces `C05`/`C06` commit-ack suppression, plus digest-pinned replay and causal-preserving delta debugging (`ddmin`) that shrinks failing concurrent traces (10 → 2 requests).
- Implemented a control-plane REST API and `FOR UPDATE SKIP LOCKED` job queue with monotonic `BIGINT` fence tokens, lease expiry recovery, per-IP rate limiting, immutable audit logs, OIDC JWT RBAC (`RS*`/`ES*`), GitHub App RS256 JWT auto-rotation, fail-closed `gVisor`/`Kata`/`Firecracker` runtime selection, and opt-in OpenTelemetry trace export (Tempo/Prometheus/Grafana).
- Shipped a React/TypeScript investigation dashboard with monotonic SVG swimlane timelines (deployed free on GitHub Pages from 20 real CI-captured runs), human-approved read-only SQL invariant suggestions, 7 Go fuzz targets, Playwright E2E checks, and 14/14 passing GitHub Actions workflows.

---

## 2. LinkedIn Post Draft

> Most backend tests check whether an HTTP handler returns `200`. They rarely check what happened to your database when the payment succeeded, the app crashed before persisting the order, and the client retried.
>
> I built **Faultline** (`v1.1.0`) — an open-source, language-independent backend reliability testing platform in Go, PostgreSQL 18, Docker, FastAPI, and React/TypeScript.
>
> What it does:
> - Runs target apps inside isolated `internal: true` Docker sandboxes (with fail-closed `gVisor` / `Kata` / `Firecracker` runtime support for untrusted workloads).
> - Injects HTTP/payment drops, crashes, barrier-synchronized duplicate requests, `SIGTERM`/`SIGKILL` deploy interruptions, and PostgreSQL 18 `C05`/`C06` commit-ack suppression.
> - Verifies business-data invariants (orders, payments, inventory, cross-system ledger reconciliation) via a read-only DB role instead of trusting HTTP status codes.
> - Produces digest-pinned replay artifacts and minimizes failing sequences with `ddmin` (e.g., 10 concurrent requests → 2).
> - Includes a React timeline dashboard, OpenTelemetry trace export (`--profile observability` with Tempo/Prometheus/Grafana), human-approved read-only SQL invariant suggestions, OIDC JWT RBAC, and GitHub App JWT auto-rotation.
>
> Live interactive dashboard (loaded from real CI-captured traces, zero mock data):
> https://pratyush122.github.io/faultline-backend-reliability/
>
> Source & `v1.1.0` binaries (`linux/amd64`, `linux/arm64`, `windows/amd64`, `darwin/*`):
> https://github.com/pratyush122/faultline-backend-reliability
>
> Happy to share notes on building the PostgreSQL 18 wire proxy, fencing tokens, or keeping the whole demo running at $0 on GitHub Actions + Pages.

---

## 3. 60-Second Codespaces Terminal Walkthrough

Open the repo in **GitHub Codespaces** (`.devcontainer/devcontainer.json`), then run:

```bash
# Build CLI and demo images
go build -o bin/faultline ./cmd/faultline
docker build -t faultline/payment-provider:local ./demo/payment-provider
docker build -t faultline/checkout:correct ./demo/checkout
docker build -t faultline/checkout:buggy-payment --build-arg CHECKOUT_VARIANT=buggy-payment ./demo/checkout
docker build -f cmd/netrelay/Dockerfile -t faultline/netrelay:local .
docker build -f cmd/httpproxy/Dockerfile -t faultline/httpproxy:local .

# Buggy checkout charges twice after post-payment crash -> exit 1
./bin/faultline run --demo-mode --out artifacts/crash-buggy configs/examples/crash-after-payment.yaml
echo "buggy exit code: $?"

# Correct durable state machine recovers cleanly -> exit 0
./bin/faultline run --demo-mode --out artifacts/crash-correct --image faultline/checkout:correct configs/examples/crash-after-payment.yaml
echo "correct exit code: $?"

# Clean up Faultline-managed containers/networks
./bin/faultline cleanup
```

Optional live observability stack inside Codespaces:

```bash
docker compose --profile observability up -d postgres tempo prometheus grafana
```
