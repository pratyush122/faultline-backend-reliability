# Faultline — Deployment Guide

Faultline supports deployment profiles ranging from **$0 public demos** to **hardware-isolated multi-tenant production clusters**.

## 1. Zero-Cost Public Demo ($0, Already Live)

- **Host:** GitHub Pages (`actions/deploy-pages` via `.github/workflows/pages.yml`, HTTPS enforced).
- **Data:** Real CI-captured `report.json` runs exported with `faultline snapshot`.
- **CI:** GitHub Actions standard Linux runners execute Docker sandboxes, fuzzing, Playwright UI checks, and cross-platform releases (`linux/amd64`, `linux/arm64`, `windows/amd64`).

## 2. Interactive Browser Workspace ($0 Free Tier)

Open the repo in **GitHub Codespaces** (`.devcontainer/devcontainer.json`) to run Go tests, the CLI, and Docker sandboxes without local setup.

## 3. Local Stack + Observability (`--profile observability`)

Start PostgreSQL 18, Tempo (OTLP HTTP `:4318`, query `:3200`), Prometheus (`:9090`), and pre-provisioned Grafana (`:3000`):

```powershell
docker compose --profile observability up -d postgres tempo prometheus grafana
```

Point Faultline binaries at Tempo and run the API + worker:

```powershell
$env:OTEL_EXPORTER_OTLP_ENDPOINT="http://127.0.0.1:4318"
$env:OTEL_EXPORTER_OTLP_INSECURE="true"
$env:DATABASE_URL="postgresql://faultline:faultline_local_dev_only@127.0.0.1:5432/faultline_control"
$env:FAULTLINE_API_TOKEN="<strong-api-token>"
$env:FAULTLINE_WORKER_TOKEN="<distinct-worker-token>"
go run ./cmd/api -cors-origins http://127.0.0.1:5173
```

Exported spans link each `faultline.run` root span to `driver.request_sent` HTTP calls, `payment_proxy` / `postgres_proxy` faults (`C05`/`C06`), `fault-engine` crash/recovery events, and `checker` invariant evaluations — without giving sandboxed target containers outbound network egress.

> **Linux Prometheus scrape note:** `configs/observability/prometheus.yml` scrapes `host.docker.internal:8080`. On Docker Desktop (Windows/macOS) this reaches host loopback, but on **Linux Docker Engine** `host.docker.internal` resolves to the Docker bridge gateway (typically `172.17.0.1`), not `127.0.0.1`. On Linux, either bind `cmd/api` to a firewalled internal interface (`-listen 172.17.0.1:8080`) or run the API container on the same Docker network as Prometheus and update the scrape target accordingly.

For temporary live interview demos over HTTPS, tunnel `api` + `web` with `cloudflared` quick tunnels (use polling/WebSockets instead of SSE).

## 4. Self-Hosted Single-Node VPS ($0 – $7/mo)

Use an ARM64 VM (e.g., Oracle Cloud Always Free A1) or low-cost Linux VPS with the published `linux/arm64` / `linux/amd64` release binaries:

- Terminate TLS with Caddy or Nginx in front of `cmd/api` (never expose PostgreSQL `:5432` or worker ports publicly).
- Enable **OIDC JWT RBAC**:
  - `FAULTLINE_OIDC_ISSUER=https://your-idp.example.com`
  - `FAULTLINE_OIDC_AUDIENCE=faultline-api`
  - `FAULTLINE_OIDC_ADMIN_ROLES=platform-admin`
  - `FAULTLINE_OIDC_OPERATOR_ROLES=sre,developer`
  - `FAULTLINE_OIDC_VIEWER_ROLES=readonly`
  - Allowed algorithms: `RS256`, `RS384`, `RS512`, `ES256`, `ES384` (`none` and `HS*` rejected).
- Enable **GitHub App JWT auto-rotation** for PR reporting:
  - `GITHUB_APP_ID=<numeric-id>`
  - `GITHUB_APP_INSTALLATION_ID=<installation-id>`
  - `GITHUB_APP_PRIVATE_KEY_PATH=/etc/faultline/app-key.pem` *(regular non-symlink file, `chmod 600`)*
  - Tokens rotate automatically 5 minutes before expiry and refresh on `401`.
- Optional human-approved invariant LLM suggestions:
  - Deterministic schema-heuristic suggestions work offline at **$0** by default.
  - Set `FAULTLINE_SUGGEST_LLM_URL` (`https://...`) + `FAULTLINE_SUGGEST_LLM_MODEL` + optional `FAULTLINE_SUGGEST_LLM_API_KEY` to propose extra read-only SQL checks. All suggestions are strictly validated and saved as `pending_review` — PostgreSQL enforces reviewer identity and timestamp before any invariant can execute.

## 5. Multi-Tenant Production Architecture (Untrusted Third-Party Code)

Standard Docker containers share the host kernel and are **not** a sufficient boundary for arbitrary third-party PR code.

- **Control Plane:** Managed PostgreSQL, stateless `cmd/api` replicas behind TLS/WAF/rate limiting, CDN-hosted `web/`, S3/R2 artifact storage.
- **Execution Workers:** Dedicated ephemeral nodes running **one** of Faultline's fail-closed isolation runtimes:
  - `gvisor` (`runsc` userspace kernel, no KVM required): `faultline-worker -runtime gvisor`
  - `kata` (`kata-runtime` lightweight VM, requires Linux KVM): `faultline-worker -runtime kata`
  - `firecracker` (`kata-fc` microVM, requires Linux KVM): `faultline-worker -runtime firecracker`
- If a non-default runtime is configured and not registered in Docker `Info.Runtimes`, Faultline **fails closed** instead of silently falling back to `runc`.
- Keep GitHub credentials, OIDC secrets, and control-plane database credentials strictly outside target sandboxes.
