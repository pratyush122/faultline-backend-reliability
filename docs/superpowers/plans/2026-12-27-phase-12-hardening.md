# Phase 12 — Production Hardening & Portfolio Polish

## Objective

Harden Faultline's control plane and parsers for v1.0.0 portfolio readiness: bounded per-IP rate limiting, hardened HTTP headers, immutable PostgreSQL audit logs, Go fuzz tests across all untrusted input parsers, automated `security.yml` and `release.yml` workflows, and final README/demo documentation.

## Deliverables

1. **Migration `migrations/00003_audit_logs.sql`:**
   - Append-only `audit_logs` table with indexes on `(created_at DESC)` and `(target_type, target_id)`.
2. **Control-Plane Hardening (`internal/api/`, `internal/queue/audit.go`, `cmd/api/main.go`):**
   - Bounded-memory per-IP token-bucket rate limiter (`maxRateLimitClients = 4096`, `429 Too Many Requests` + `Retry-After: 1`, `/health/live` and `/health/ready` exempt).
   - Security headers: `X-Content-Type-Options: nosniff`, `Referrer-Policy: no-referrer`, `Cache-Control: no-store`.
   - `GET /api/v1/audit-logs` + secret-free audit recording on project/scenario/run/GitHub mutations.
   - Version bumped to **`1.0.0`** across `cmd/api` and `cmd/faultline`.
3. **Go Fuzz Tests:**
   - `internal/proxy/postgres/fuzz_test.go`: `FuzzReadStartupFrame`, `FuzzReadTypedFrame`, `FuzzClassifySQLDetailed`.
   - `internal/config/fuzz_test.go`: `FuzzParseAndValidate`.
   - `internal/replay/fuzz_test.go`: `FuzzLoadYAML`.
   - `internal/github/fuzz_test.go`: `FuzzParseWebhookEvent`, `FuzzRenderMarkdownReport` (enforces exact single `CommentMarker` invariant).
4. **CI & Release Workflows:**
   - `.github/workflows/security.yml`: full `-race` test sweep, 5s fuzz smoke across all 4 packages, 40-hex SHA-pin verification across every workflow, zero `pull_request_target` check, and secret/attribution grep.
   - `.github/workflows/release.yml`: reproducible `CGO_ENABLED=0 -trimpath` builds for `linux/amd64`, `linux/arm64`, `windows/amd64` with SHA-256 `checksums.txt`.
5. **Portfolio Polish:**
   - `docs/demo.md`: 5-minute interview demo script using real commands and live GitHub Pages URL.
   - `docs/phases/phase-12.md`, `docs/api.md`, `README.md`, `docs/setup-log.md`.
