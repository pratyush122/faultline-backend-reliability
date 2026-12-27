# Phase 11 — GitHub PR Integration & `.devcontainer`

## Scope

Integrate Faultline cleanly with GitHub pull requests while strictly isolating untrusted PR code from privileged tokens, and add a zero-cost GitHub Codespaces environment (`.devcontainer/`).

## Deliverables

1. **Migration `migrations/00002_github_integration.sql` (`goose` v3 embedded):**
   - `github_installations`: maps normalized `owner/repo` -> `project_id` + optional composite-FK `scenario_id` (`active`/`suspended`).
   - `webhook_deliveries`: `delivery_id` primary key for exact atomic deduplication, storing `payload_sha256`, `status`, and optional `run_id`.
   - `github_pr_runs`: links PR `(repository, pr_number, commit_sha)` to `test_runs.id` for deterministic obsolete-run cancellation.
2. **Package `internal/github/`:**
   - `webhook.go`: constant-time HMAC-SHA256 `X-Hub-Signature-256` verification (fail-closed when secret unset), strict delivery ID / event / `owner/repo` (max 201 chars) / 40-hex commit SHA validation, `ping` and `pull_request` (`opened`/`synchronize`/`reopened`/`closed`) parser with fail-closed fork detection (only treats PR as same-repo when `head.repo` is non-null, `fork == false`, and normalized `full_name` matches target repo).
   - `report.go`: deterministic `<!-- faultline-reliability-report -->` Markdown PR comment renderer (allowlists verdicts, escapes `\`, `|`, `[`, `]`, `(`, `)`, `!`, `<`, `>`, backticks, newlines, BiDi/control runes, DSNs, Bearer tokens, and spoofed markers; rune-safe truncation) and `UpsertPRComment` client (bounded timeouts, `10 MiB` cap, optional `AuthorLogin` filter, redirects blocked via `http.ErrUseLastResponse`, single-comment PATCH/POST upsert, HTTPS enforced except loopback).
3. **Control-Plane API & Queue Wiring (`0.11.0-phase11`):**
   - `internal/queue/github.go`: atomic `ProcessGitHubWebhook` (dedupe `delivery_id`, per-`(repository, pr_number)` `pg_advisory_xact_lock`, ignore forks by default, cancel obsolete runs in Phase 9 `test_runs -> jobs` lock order on `opened`/`synchronize`/`reopened`/`closed`, enqueue immutable-SHA run with repo-hashed idempotency key + fingerprint verification + post-commit `pg_notify`), plus `UpsertGitHubInstallation`, `ListGitHubInstallations`, `SyncGitHubInstallation`.
   - `internal/api/github.go`: `POST /webhooks/github` (`503` if `GITHUB_WEBHOOK_SECRET` unset, `401` on invalid HMAC, `413` on >1 MiB body, `400` on invalid headers/payload) and API-token-protected `/api/v1/github/installations` endpoints.
4. **CLI (`cmd/faultline/main.go`, `0.11.0-phase11`):**
   - `faultline pr-report [--out file] [--repo owner/repo] [--pr num] [--commit sha] [--post] <report1.json> [...]` (reads `GITHUB_TOKEN` strictly from environment; returns exit `0` even when a summarized report has verdict `FAIL`, separating reporting status from test verdict).
5. **Two-Job Secure PR Workflow (`.github/workflows/faultline-pr.yml`):**
   - Never uses `pull_request_target` with untrusted checkout.
   - `faultline-test` runs untrusted build & sandbox tests with `permissions: contents: read` and zero write tokens, emitting `reports/pr-comment.md`.
   - `pr-comment` runs only on same-repo PRs with job-scoped `permissions: { contents: read, pull-requests: write }`, performs **no checkout**, executes **zero PR code or binaries**, rejects symlinks (`test ! -L`), validates the marker and size cap, matches only `github-actions[bot]` comments with strict error propagation, and updates one PR comment via `gh api`.
6. **Codespaces (`.devcontainer/devcontainer.json`) & E2E CI (`.github/workflows/phase11-e2e.yml`):**
   - Devcontainer provisions Go, Docker-in-Docker, Node 22, and Python 3.12 with pre-forwarded API/dashboard/PG ports.
   - `phase11-e2e.yml` runs `internal/github`, `internal/api`, `cmd/faultline` unit tests with `-race`, PG18 integration tests (`TestGitHubWebhookDedupForkAndCancel`), and a live `cmd/api` HMAC/dedupe/cancel/fork/secret-leak smoke test.

## Known Limitations

- Optional full GitHub App JWT/installation-token exchange (private-key rotation) is not yet automated; `faultline pr-report --post` and `faultline-pr.yml` use `GITHUB_TOKEN`.
- Webhook processing defaults to ignoring fork PRs (`IsFork: true`) for safety; operator opt-in for isolated fork testing is deferred to Phase 12 hosted hardening.
- `github_installations` supports one default `scenario_id` per repository mapping; multi-scenario suite matrices are planned separately.
- `faultline-pr.yml` verifies `basic-checkout` and `crash-after-payment` against `faultline/checkout:correct` so healthy PRs stay green; buggy-variant regression checks continue running in Phases 2–8 E2E workflows.
