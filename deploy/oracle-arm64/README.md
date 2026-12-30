# Oracle Cloud Always Free ARM64 Deployment (Optional Live Backend)

Use this bundle only if you later want a live hosted control plane + Grafana/Tempo stack running the published **`linux/arm64`** `v1.1.0` release binaries.

> **Important notes**
> - Oracle Cloud Always Free requires a credit/debit card for identity verification, even though the `VM.Standard.A1.Flex` tier is `$0`.
> - Run **only your own trusted demo repositories** on a single Docker host. Do **not** execute arbitrary third-party PR code without `gVisor` (`runsc`), `Kata`, or `Firecracker` microVM isolation.

## Files

- [`Caddyfile`](Caddyfile) — automatic HTTPS reverse proxy in front of `faultline-api` (`:8080`)
- [`compose.vps.yaml`](compose.vps.yaml) — PostgreSQL 18 + Tempo + Prometheus + Grafana bound to `127.0.0.1`
- [`install.sh`](install.sh) — downloads & SHA-256-verifies `v1.1.0` `linux/arm64` binaries (`faultline`, `faultline-api`, `faultline-worker`, `faultline-httpproxy`, `faultline-pgproxy`) into `/opt/faultline`

## Quick Start (Ubuntu 24.04 ARM64 VM)

```bash
# 1. Open ports 80 and 443 in your VCN security list (keep 5432, 8080, 3000, 3200, 4318, 9090 private).
# 2. Install binaries (checksum-verified from GitHub Releases)
chmod +x install.sh && sudo ./install.sh v1.1.0

# 3. Configure /etc/faultline/faultline.env with strong random tokens (never commit it)
sudo mkdir -p /etc/faultline
sudo tee /etc/faultline/faultline.env >/dev/null <<'EOF'
DATABASE_URL=postgresql://faultline:CHANGE_ME@127.0.0.1:5432/faultline_control?sslmode=disable
FAULTLINE_API_TOKEN=CHANGE_ME_API_TOKEN_32_BYTES
FAULTLINE_WORKER_TOKEN=CHANGE_ME_DISTINCT_WORKER_TOKEN_32_BYTES
FAULTLINE_CORS_ORIGINS=https://pratyush122.github.io
OTEL_EXPORTER_OTLP_ENDPOINT=http://127.0.0.1:4318
OTEL_EXPORTER_OTLP_INSECURE=true
# Optional OIDC RBAC:
# FAULTLINE_OIDC_ISSUER=https://your-idp.example.com
# FAULTLINE_OIDC_AUDIENCE=faultline-api
# FAULTLINE_OIDC_ADMIN_ROLES=platform-admin
# FAULTLINE_OIDC_OPERATOR_ROLES=sre
# FAULTLINE_OIDC_VIEWER_ROLES=readonly
# Optional GitHub App JWT auto-rotation:
# GITHUB_APP_ID=123456
# GITHUB_APP_INSTALLATION_ID=98765432
# GITHUB_APP_PRIVATE_KEY_PATH=/etc/faultline/app-key.pem
EOF
sudo chmod 600 /etc/faultline/faultline.env

# 4. Start PostgreSQL 18 + observability stack on loopback
docker compose -f compose.vps.yaml up -d

# 5. Run API + worker (or register as systemd units)
# Note: Prometheus in Docker on Linux resolves host.docker.internal to the bridge gateway (typically 172.17.0.1),
# not 127.0.0.1. To scrape /metrics from Prometheus, bind a firewalled internal interface (e.g. 172.17.0.1:8080)
# or run faultline-api on the Compose Docker network.
set -a && source /etc/faultline/faultline.env && set +a
/opt/faultline/faultline-api -listen 127.0.0.1:8080 -artifact-dir /var/lib/faultline/artifacts &
/opt/faultline/faultline-worker -id oci-arm64-worker -artifact-dir /var/lib/faultline/artifacts -runtime docker &

# 6. Replace faultline-api.example.com in Caddyfile with your domain and start Caddy for automatic TLS
sudo caddy run --config ./Caddyfile
```

Then open `https://pratyush122.github.io/faultline-backend-reliability/` → **Settings** → **Live Control-Plane API**, enter `https://<your-domain>` and your API token or OIDC JWT, and click **Test /health/ready**.
