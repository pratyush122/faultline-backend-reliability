# Phase 11 — GitHub PR Integration & `.devcontainer` Implementation Plan

## Objective

Integrate Faultline with GitHub Pull Requests cleanly and securely without ever exposing privileged tokens or secrets to untrusted PR code, plus provide a free GitHub Codespaces environment (`.devcontainer/`).

## Deliverables

1. **Migration (`migrations/00002_github_integration.sql`):**
   - `github_installations` (repo `owner/repo` -> `project_id`, optional composite-FK `scenario_id`, status `active`/`suspended`).
   - `webhook_deliveries` (`delivery_id` PK for exact idempotent deduplication, `payload_sha256`, `status`, optional `run_id`).
   - `github_pr_runs` (`run_id` PK, `repository`, `pr_number`, 40-char `commit_sha`, index on `(repository, pr_number)` for obsolete-run cancellation).
2. **`internal/github/` package + unit tests:**
   - `webhook.go`: fail-closed HMAC-SHA256 `X-Hub-Signature-256` verification (`hmac.Equal`), delivery ID / repo / commit SHA validation, `ping` & `pull_request` (`opened`/`synchronize`/`reopened`/`closed`) parser with fork detection (`IsFork`).
   - `report.go`: `CommentMarker = "<!-- faultline-reliability-report -->"`, injection-safe Markdown PR comment renderer (escapes pipes, newlines, HTML angle brackets, and spoofed markers in untrusted report fields), and `UpsertPRComment` REST client (bounded timeouts, redirects blocked via `http.ErrUseLastResponse`, single-comment PATCH/POST upsert, zero token leaks).
3. **Control-plane queue & API wiring:**
   - `internal/queue/github.go` + PG18 integration tests (`//go:build integration`).
   - Atomic `ProcessGitHubWebhook` (dedupe `delivery_id`, ignore forks fail-closed, cancel obsolete PR runs on `synchronize`/`closed`, enqueue immutable-SHA run pinned to `github_pr_runs`, post-commit `pg_notify`).
   - `internal/api/github.go` + `internal/api/server.go` + `cmd/api/main.go` (`0.11.0-phase11`):
     - `POST /webhooks/github` (fail-closed HMAC: `503` if secret unset, `401` on invalid signature, `413` on >1 MiB body).
     - `POST /api/v1/github/installations`, `GET /api/v1/github/installations`, `POST /api/v1/github/installations/{id}/sync` (API token protected).
4. **CLI (`cmd/faultline/main.go`, `0.11.0-phase11`):**
   - `faultline pr-report [--out file] [--repo owner/repo] [--pr num] [--commit sha] [--post] <report1.json> [...]` (`GITHUB_TOKEN` read strictly from env).
5. **Two-job secure PR workflow & CI:**
   - `.github/workflows/faultline-pr.yml`: untrusted `faultline-test` job (`permissions: contents: read`, zero write tokens) produces `pr-comment.md` artifact; separate `pr-comment` job (same-repo PRs only, `permissions: { contents: read, pull-requests: write }`, executes zero PR code/binaries!) upserts one PR comment via built-in `gh api`.
   - `.github/workflows/phase11-e2e.yml`: runs `internal/github` unit tests, PG18 `internal/queue` integration tests with `-race`, and live `cmd/api` webhook HMAC/dedupe/sync/cancel smoke tests.
6. **Codespaces (`.devcontainer/devcontainer.json`) & docs:**
   - Pre-configured Go + Docker-in-Docker + Node 22 + Python 3 devcontainer for free browser-based runs.
   - `docs/phases/phase-11.md`, `docs/api.md`, `docs/threat-model.md`, `README.md`, `docs/setup-log.md`.

## Security Guardrails

- Never use `pull_request_target` with untrusted PR checkout.
- Never execute PR code or PR-built binaries inside a job holding `pull-requests: write`.
- Fail-closed HMAC webhook verification (`503` when unconfigured, `401` on mismatch).
- Default-deny auto-execution for fork PRs in webhook processing.
- Zero AI attributions, sole authorship `Pratyush Mishra`, SHA-pinned GitHub Actions.
