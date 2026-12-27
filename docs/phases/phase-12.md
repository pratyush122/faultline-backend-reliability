# Phase 12 — Production Hardening & Portfolio Polish (`v1.0.0`)

## Scope

Final hardening, fuzz testing, supply-chain verification, cross-platform release automation, and portfolio polish — bringing Faultline to **`v1.0.0`**.

## Deliverables

1. **Control-Plane Hardening (`1.0.0`):**
   - `migrations/00003_audit_logs.sql`: append-only `audit_logs` table with indexes on `(created_at DESC)` and `(target_type, target_id)`.
   - `internal/queue/audit.go`: `RecordAudit` and `ListAuditLogs` (never stores plaintext secrets).
   - `internal/api/ratelimit.go`: bounded-memory per-IP token-bucket rate limiter (`maxRateLimitClients = 4096`, `429 Too Many Requests` + `Retry-After: 1`, `/health/live` & `/health/ready` exempt). Uses `net.SplitHostPort(r.RemoteAddr)` directly (does not trust spoofable `X-Forwarded-For`).
   - Hardened response headers on `internal/api/server.go`: `X-Content-Type-Options: nosniff`, `Referrer-Policy: no-referrer`, `Cache-Control: no-store`.
   - `GET /api/v1/audit-logs` (`requireAPIToken`) + audit calls on project, scenario, run, replay, cancel, GitHub installation, and webhook run/cancel mutations.
   - `cmd/api` and `cmd/faultline` bumped to `1.0.0`; `-rate-limit-rps` / `FAULTLINE_RATE_LIMIT_RPS` defaults to `20` (burst `40`).
2. **Go Fuzz Tests (all 4 untrusted parser packages):**
   - `internal/proxy/postgres/fuzz_test.go`: `FuzzReadStartupFrame`, `FuzzReadTypedFrame`, `FuzzClassifySQLDetailed`.
   - `internal/config/fuzz_test.go`: `FuzzParseAndValidate`.
   - `internal/replay/fuzz_test.go`: `FuzzLoadYAML`.
   - `internal/github/fuzz_test.go`: `FuzzParseWebhookEvent`, `FuzzRenderMarkdownReport` (asserts exact single `CommentMarker` invariant).
3. **Security & Release Workflows:**
   - `.github/workflows/security.yml`: full `go test -race -count=1 ./...`, 5s fuzz smoke run per fuzz target, automated check verifying **every** `uses:` line across `.github/workflows/*.yml` is pinned to a 40-hex commit SHA and zero `pull_request_target` exists, plus secret grep.
   - `.github/workflows/release.yml`: reproducible `CGO_ENABLED=0 -trimpath` builds for `linux/amd64`, `linux/arm64`, `windows/amd64` (`faultline`, `api`, `worker`, `httpproxy`, `pgproxy`; `netrelay` is a container-only sidecar image), runs `go test -count=1 ./...` before packaging, generates SHA-256 `checksums.txt`, and publishes a GitHub Release via `gh release create` (`GH_REPO` set explicitly) on `v*` tags only.
4. **Portfolio Polish:**
   - [docs/demo.md](../demo.md) — 5-minute interview demo script (`$0` browser demo + local Docker run).
   - Updated [README.md](../../README.md) with live dashboard link, badges, architecture diagram, comparison table, roadmap (`12/12 Done`), and accurate limitations.

## Verification

- Local: `gofmt -l cmd internal` clean, `go vet ./...` clean, `go test -count=1 ./...` all passed, all 7 Go fuzz targets ran 2s smoke locally (~470k total executions, 0 crashes/panics), all 5 release binaries built, `UNPINNED_COUNT=0`, `PRT_COUNT=0`, `AI_HITS=0`.
- Independent read-only security review: fixed 1 Critical (`GH_REPO` in `release.yml`), 5 Importants (context-propagated validated `X-Request-Id` in `s.audit`, `NaN`/`+Inf`/overflow guards in `ratelimit.go`/`envFloat`, rune-safe UTF-8 truncation + nil-pool guard + action check in `audit.go`, doc alignment, broadened `security.yml` checks), and targeted Minors (IPv4-unmapped `clientIP`, dynamic `Retry-After`, audit calls on update/sync routes, `request_id` SQL `CHECK`, `(created_at DESC, id DESC)` index, `go test` before release packaging).
- GitHub Actions verified green:
  - On `5e7a8c7`: `CI` (`52083334414`, 33s), `Phase 2` (`52083334456`, 93s), `Phase 3` (`52083334454`, 105s), `Phase 4` (`52083334391`, 95s), `Phase 5` (`52083334401`, 101s), `Phase 6` (`52083334569`, 146s), `Phase 7` (`52083334408`, 272s), `Phase 8` (`52083334478`, 111s), `Phase 9` (`52083334427`, 45s), `Phase 11` (`52083334435`, 46s).
  - On `29a3f3c`: `CI` (`52084118992`, 35s), `Security & Fuzz` (`52084118908`, 101s — full `-race ./...`, 7 fuzz smoke runs, 40-hex SHA-pin audit, `pull_request_target` check, token/key + non-loopback DSN secret scan).
- Sole contributor verified on GitHub: `pratyush122`.

## Known Limitations

- Local Docker Compose is intended for trusted local/CI runs; running arbitrary untrusted third-party code in a public multi-tenant hosted service requires microVM/disposable-VM isolation beyond container namespaces.
- Rate limiting is in-memory per API process (sufficient for single-node control plane; multi-replica deployments would require shared state or edge rate limiting).
- Audit writes log a warning without aborting the primary request if the DB insert fails after commit.
- Optional AI-assisted invariant suggestions and retry-storm stress testing remain explicitly out of v1.0.0 scope.
