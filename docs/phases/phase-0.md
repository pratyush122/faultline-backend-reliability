# Phase 0 — Foundation

## Scope

- Repository layout, MIT `LICENSE` (sole copyright: Pratyush Mishra), `README.md`, `AGENTS.md`, setup log, blueprint review, architecture, threat model, config reference, ADR-0001.
- Go module (`github.com/pratyush122/faultline-backend-reliability`).
- Embedded JSON Schema Draft 2020-12 config schema + `internal/config` loader & semantic security checks.
- `internal/telemetry` structured `slog` logger + recursive secret/DSN redaction.
- `cmd/faultline` CLI skeleton (`version`, `init`, `validate`, `doctor`, `cleanup`).
- `compose.yaml` (`postgres:18-alpine`) and `.env.example`.
- Windows (`D:`-first) and POSIX bootstrap/cleanup scripts.
- SHA-pinned GitHub Actions CI workflow (`.github/workflows/ci.yml`).

## Acceptance Criteria

- [x] `go vet ./...` passes cleanly.
- [x] `go test -count=1 ./...` passes locally (all config, redaction, and CLI tests); `go test -race -count=1 ./...` **passed in GitHub Actions CI** (run `50912501930`, 39s on `ubuntu-latest`).
- [x] `faultline version` prints version and Go runtime.
- [x] `faultline doctor` inspects prerequisites without hanging (`3s` probe timeout catches `wsl` hang) and respects exit codes.
- [x] `faultline validate` accepts both example configs and rejects unsafe configs (privileged, host network, excessive memory, path traversal, forbidden env vars, multi-document YAML).
- [x] No hardcoded production secrets, no AI co-author trailers, zero unnecessary `C:` disk usage (`D:` 15.06 GB free, `C:` 11.25 GB free).

## Out of Scope (Starts in Phase 1+)

- FastAPI checkout demo & fake payment ledger (Phase 1)
- Docker SDK sandbox runner & PostgreSQL invariant checker (Phase 2)
