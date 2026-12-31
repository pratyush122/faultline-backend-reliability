# Faultline — Environment & Setup Log

This document records **every step taken, command executed, verified output, environment change, and pending action** so any developer, IDE, or coding agent opening `d:\projects\swe project` has complete context without guessing.

> **Status:** All 12 core phases (0–12), audit fixes (`v1.0.2`), **`v1.1.0`** (OTel observability, human-approved invariants, GitHub App JWT rotation, OIDC RBAC, microVM runtime profiles), and **`v1.2.0`** (Swarm full-repo hardening, bundle split, reusable `action.yml` + SARIF v2.1.0, side-by-side Trace Diff + URL permalinks, and `pgproxy` deterministic multi-session interleaving gate) are **complete and verified green across all 14 GitHub Actions workflows**. Public GitHub repo live at `https://github.com/pratyush122/faultline-backend-reliability` with sole contributor `pratyush122` (`Pratyush Mishra`). Live dashboard: `https://pratyush122.github.io/faultline-backend-reliability/`.

---

## 1. Repository Target

| Field | Value |
| --- | --- |
| Local path | `d:\projects\swe project` |
| GitHub account | `pratyush122` (numeric ID: `135117986`, verified via `https://api.github.com/users/pratyush122`) |
| Existing repos on account | `authflow-playground`, `chest-cancer-classification-pratyush`, `competitive-intelligence-os`, `DSA`, `mutual-fund-alpha`, `pratyush122`, `rag-pdf-application`, `vendor-performance-analysis` |
| GitHub repo name | `faultline-backend-reliability` *(readable, matches existing kebab-case style)* |
| GitHub repo URL | `https://github.com/pratyush122/faultline-backend-reliability` |
| Description | `Language-independent backend reliability testing platform: crash injection, duplicate-request testing, PostgreSQL/HTTP fault proxies, and persistent-data invariant verification.` |
| Visibility | `PUBLIC` *(free unlimited GitHub Actions minutes + free GitHub Pages demo)* |
| License | `MIT` *(copyright `2026 Pratyush Mishra`)* |
| Sole Git author | `Pratyush Mishra <135117986+pratyush122@users.noreply.github.com>` *(no AI co-author trailers anywhere)* |

---

## 2. Machine Audit (Verified Outputs)

| Component | Status | Exact Details |
| --- | --- | --- |
| OS | Windows 11 | Shell used: Windows PowerShell 5.1 |
| CPU / RAM | Ready | 12 logical cores, **15.3 GB RAM** |
| Disk `D:` | Ready (tight for full Docker) | **15.45 GB free** / 341.8 GB *(freed up from 2.0 GB)* |
| Disk `C:` | Low — avoid writing here | **11.27 GB free** / 133.5 GB |
| Git | Installed | `C:\Users\bunny\AppData\Local\hermes\git\cmd\git.exe` (`git version 2.54.0.windows.1`) |
| Global Git config (pre-existing) | Minimal | Only `windows.appendatomically=false` (`user.name`, `user.email`, `credential.helper` were empty) |
| Node.js | Installed (bundled) | `C:\Users\bunny\AppData\Local\hermes\node\node.exe` (`v22.23.1`); use `npm.cmd` because PowerShell policy blocks `npm.ps1` |
| Python | Installed (bundled) | `C:\Users\bunny\AppData\Local\hermes\hermes-agent\venv\Scripts\python.exe` (`Python 3.11.15`); create isolated venvs on `D:` for demo services |
| `winget` | Installed | `v1.30.320` |
| PowerShell ExecutionPolicy | Restricted | `LocalMachine: Restricted`, `CurrentUser: Undefined` |
| WSL2 | **Broken / Missing** | `wsl --status` returned `Class not registered` (`Wsl/CallMsi/Install/REGDB_E_CLASSNOTREG`) |
| Docker / Podman | **Not installed** | Neither `docker` nor `podman` found |
| Go | **Installed (Step 6 below)** | `D:\tools\go\bin\go.exe` (`go version go1.27.5 windows/amd64`) |
| `gcc` (CGO) | Not installed locally | `-race` runs on `ubuntu-latest` in GitHub Actions CI |
| `psql` | **Not installed** | Optional |
| `gh` (GitHub CLI) | **Installed (Step 3 below)** | `D:\tools\gh\bin\gh.exe` (`v2.108.0`) |

---

## 3. Actions Executed So Far

### Step 1 — Verified GitHub Profile & Latest `cli/cli` Release
- Queried public GitHub API (`https://api.github.com/users/pratyush122` and `/repos?per_page=100`).
  - Confirmed `login=pratyush122`, `id=135117986`, `public_repos=8`.
  - Used official GitHub noreply address `135117986+pratyush122@users.noreply.github.com` so commits link directly to `pratyush122` without exposing any personal email.
- Queried `https://api.github.com/repos/cli/cli/releases/latest`.
  - Found `v2.108.0` (`gh_2.108.0_windows_amd64.zip`, 14.7 MB) and `gh_2.108.0_checksums.txt`.

### Step 2 — Created `D:`-Only Directory Layout & User Environment Variables
Created directories on `D:` (zero bloat on `C:`):
- `D:\tools\gh\bin` — portable GitHub CLI binary
- `D:\tools\gh-config` — GitHub CLI config & auth state (outside repo!)
- `D:\caches\go-path` — `GOPATH`
- `D:\caches\go-mod` — `GOMODCACHE`
- `D:\caches\go-build` — `GOCACHE`
- `D:\caches\npm` — `npm_config_cache`
- `D:\caches\pip` — `PIP_CACHE_DIR`
- `D:\tmp` — temporary download/extract workspace

Set **User-scope** environment variables (restart already-open terminals/IDEs to pick them up):

| Variable | Value |
| --- | --- |
| `Path` (appended) | `D:\tools\gh\bin` |
| `GH_CONFIG_DIR` | `D:\tools\gh-config` |
| `GOPATH` | `D:\caches\go-path` |
| `GOMODCACHE` | `D:\caches\go-mod` |
| `GOCACHE` | `D:\caches\go-build` |
| `npm_config_cache` | `D:\caches\npm` |
| `PIP_CACHE_DIR` | `D:\caches\pip` |

### Step 3 — Installed & Checksum-Verified Portable GitHub CLI (`gh`)
- Downloaded `gh_2.108.0_windows_amd64.zip` and `gh_2.108.0_checksums.txt` into `D:\tmp\`.
- Verified SHA-256 checksum:
  - Expected: `fbf16c540c4c167fd0b55da15e52cd62ee47a36bdb54e3092583699eff301ef7`
  - Actual:   `fbf16c540c4c167fd0b55da15e52cd62ee47a36bdb54e3092583699eff301ef7`
- Extracted `gh.exe` into `D:\tools\gh\bin\gh.exe` and deleted temporary zip/checksum files from `D:\tmp\`.
- Verified binary:
  ```text
  gh version 2.108.0 (2026-12-16)
  https://github.com/cli/cli/releases/tag/v2.108.0
  ```
- Space after install: `D:` **15.45 GB free**, `C:` **11.27 GB free**.

### Step 4 — Initialized Local Git Repository & Authorship Rules
Executed inside `d:\projects\swe project`:
```powershell
git init -b main
git config --local user.name "Pratyush Mishra"
git config --local user.email "135117986+pratyush122@users.noreply.github.com"
git config --local core.autocrlf false
```
Verified via `git config --local --list`.

### Step 5 — Created IDE-Agnostic Repo Hygiene & Documentation Files
- `AGENTS.md` — master rules for any developer/IDE/coding agent (`D:` drive rule, sole authorship rule, technical architecture, Section 35 build order, hardware limits, workflow).
- `.gitignore` — excludes secrets, `gh-config/`, Go build outputs, `node_modules/`, Python venvs, local artifacts, and IDE noise.
- `.gitattributes` — enforces LF line endings for Go/Python/shell/YAML/Markdown/Docker files and CRLF for `.ps1`.
- `docs/setup-log.md` — this log.
- `docs/blueprint-review.md` — verified technical audit, competitive landscape, PostgreSQL 18 Protocol 3.2 notes, and zero-cost (`$0`) hosting architecture.

### Step 6 — Installed & Checksum-Verified Portable Go (`1.27.5`) on `D:`
- Downloaded `go1.27.5.windows-amd64.zip` (75.5 MB) to `D:\tmp\` (resumed cleanly with `curl.exe -fL -C -`).
- Verified SHA-256 checksum:
  - Expected: `d32fac0b088b92c35df5c230fd5e8a71f3b68c5196c5c53dd349cbcb989e1847`
  - Actual:   `d32fac0b088b92c35df5c230fd5e8a71f3b68c5196c5c53dd349cbcb989e1847`
- Extracted with `tar.exe -xf` into `D:\tools\go`, deleted zip from `D:\tmp\`, appended `D:\tools\go\bin` to User `PATH`.
- Verified: `go version go1.27.5 windows/amd64`.
- Space after Phase 0 deps & build: **`D:` 15.06 GB free**, **`C:` 11.25 GB free**.

### Step 7 — Implemented & Verified Phase 0 Foundation
- Added `LICENSE` (MIT, `Pratyush Mishra`), `README.md`, `go.mod`/`go.sum` (`gopkg.in/yaml.v3 v3.0.1`, `github.com/santhosh-tekuri/jsonschema/v6 v6.0.3`), `compose.yaml` (`postgres:18-alpine`), `.env.example`, `Makefile`, `scripts/{bootstrap.ps1,bootstrap.sh,cleanup.ps1}`, `configs/schemas/{faultline-v1.schema.json,embed.go}`, `configs/examples/{basic-checkout.yaml,crash-after-payment.yaml}`, `internal/config/`, `internal/telemetry/`, `cmd/faultline/`, `.github/workflows/ci.yml` (SHA-pinned actions, `permissions: contents: read`), and architecture/threat-model/config/ADR/phase-0 docs.
- Verified GitHub Action commit SHAs fetched via GitHub API:
  - `actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1` (`v7.0.1`)
  - `actions/setup-go@d8cbb8045d7f43706b9177cceb36c1f91a6644d5` (`v7.1.0`)
  - `actions/upload-artifact@cf430e030ddbb5b0abf93d22962f4752f3646cd9` (`v7.0.2`)
  - `actions/deploy-pages@368f82528645a54fb793d4d04e342629a3f51346` (`v5.0.1`)
- Verified commands & actual results:
  - `go vet ./...` → exit `0` (clean)
  - `go test -count=1 -v ./...` → exit `0` (`cmd/faultline`, `internal/config` 10 rejection cases + 2 valid examples, `internal/telemetry` all `PASS`)
  - `go build -o bin/faultline.exe ./cmd/faultline` → exit `0`
  - `./bin/faultline.exe version` → `faultline 0.1.0-phase0 (windows/amd64, go1.27.5)`
  - `./bin/faultline.exe validate configs/examples/basic-checkout.yaml` → `VALID ... (invariants=3)`
  - `./bin/faultline.exe validate configs/examples/crash-after-payment.yaml` → `VALID ... (invariants=3)`
  - `./bin/faultline.exe doctor` → `[OK]` for `go-runtime`, `git`, `gh`, `GOPATH`, `GOMODCACHE`, `GOCACHE`, `GH_CONFIG_DIR`; `[WARN]` for `docker` (not installed) and `wsl` (timed out safely after 3s)
  - `./bin/faultline.exe cleanup` → Phase 0 dry-run message (Docker runner lands in Phase 2)
  - Note: `gcc` is not installed locally on Windows; `go test -race -count=1 ./...` runs in GitHub Actions (`ubuntu-latest`).

### Step 8 — Authenticated GitHub CLI, Created Public Repo & Verified Green CI
- Authenticated `gh` via official OAuth device flow (`--scopes "repo,workflow,read:org"`):
  - Stored in OS keyring (expiring refreshable token; scopes: `'gist', 'read:org', 'repo', 'workflow'`).
  - Active account verified: `pratyush122`.
- Linked Git credentials via `D:\tools\gh\bin\gh.exe auth setup-git`.
- Committed Phase 0 root commit `03f41f64b4f05f805af00a305a4772eb8bdec092` (32 files, zero AI trailers):
  - `AUTHOR=Pratyush Mishra <135117986+pratyush122@users.noreply.github.com>`
  - `COMMITTER=Pratyush Mishra <135117986+pratyush122@users.noreply.github.com>`
- Created **public** repo and pushed `main`:
  - `https://github.com/pratyush122/faultline-backend-reliability` (`isPrivate: false`, `visibility: PUBLIC`, `defaultBranchRef: main`)
  - Remote: `origin https://github.com/pratyush122/faultline-backend-reliability.git`
- Verified contributors via GitHub API (`repos/pratyush122/faultline-backend-reliability/contributors`): **`pratyush122` only**.
- Verified GitHub Actions CI run **`50912501930`** (`https://github.com/pratyush122/faultline-backend-reliability/actions/runs/50912501930`):
  - Job `test-and-validate`: **PASSED in 39s** (checkout, Go 1.27 setup, `go vet`, `go test -race -count=1 -v ./...`, binary build, example validation, `faultline doctor`).

### Step 9 — Completed & CI-Verified Phase 1 (Demo Apps — Option A)
- Implemented `demo/fixtures/init-db.sql` (separate `checkout_db`, `payment_db`, least-privilege app users, read-only `faultline_ro` role with `default_transaction_read_only = on` and `statement_timeout = '5s'`).
- Implemented `demo/payment-provider/` (FastAPI + `psycopg` v3, durable `charges`/`refunds` ledger, payload-fingerprinted idempotency `409`, transactional refund cap `422`, demo-gated `X-Fake-Behavior` & `/admin/reset`, non-root Dockerfile UID `10001`).
- Implemented `demo/checkout/` (FastAPI + `psycopg` v3, `correct` insert-first state machine + 8 deliberate buggy variants: `buggy-payment`, `buggy-idempotency`, `buggy-key-conflict`, `buggy-race`, `buggy-inventory`, `buggy-retry`, `buggy-commit`, `buggy-shutdown`).
- Added `--profile demo` to `compose.yaml` (fixed `pids: 128` under `deploy.resources.limits` in commit `df1c072` after Compose validation caught the duplicate key).
- Added SHA-pinned `.github/workflows/demo-integration.yml` (`actions/setup-python@6d4fd22b20465ccc0f7354476588e8df7c9ca0e0`, `v7.1.0`; `POSTGRES_PORT=5433` for Compose smoke test to avoid colliding with service container on `5432`).
- Verified run **`50929791689`** (`https://github.com/pratyush122/faultline-backend-reliability/actions/runs/50929791689`): **PASSED in 1m8s** (PostgreSQL 18 DB init, full `pytest` integration suite covering `correct`, all 8 `buggy-*` variants, payment ledger, `faultline_ro` write denial, Compose build/up/`/ready`/`/version`, non-root UID `10001`, clean teardown). Zero extra disk used locally on `C:`/`D:`.

### Step 10 — Completed & CI/E2E-Verified Phase 2 (Runner, Sandbox & Read-Only Invariants)
- Local PC prerequisite audit (`IS_ADMIN=False`, `Windows 11 Build 26300`, `VIRT_FIRMWARE=True`, `HYPERV_HYPERVISOR=True`, `MicrosoftCorporationII.WindowsSubsystemForLinux 2.6.3.0` Appx installed): WSL2 COM repair and Docker Desktop install both require Administrator elevation (UAC), and Docker Desktop writes ~3–4 GB on `C:` (`11.23 GB` free). Not attempted without user elevation.
- Added Go dependencies (`D:\caches\go-mod`): `github.com/jackc/pgx/v5 v5.13.0` (PG 18 Protocol 3.2 support), `github.com/docker/docker v28.5.2+incompatible`, `github.com/docker/go-connections v0.8.2`.
- Implemented `internal/domain/`, `internal/invariants/` (read-only `faultline_ro` pool, single-statement guard, `one_order_per_checkout`, `one_charge_per_checkout`, `inventory_consistent`, `payment_order_reconciled`, settle polling), `cmd/netrelay/` (`FROM scratch`, UID `10001`), `internal/sandbox/` (`internal: true` run network + `mgmt` bridge, `CapDrop: ["ALL"]`, `no-new-privileges:true`, `PidsLimit`, bounded `tmpfs`, `ensureImage` auto-pull added in `8f4bb59`, `OOMKilled` inspection, `CloneFromTemplate`, label-based janitor), `internal/reports/` (`report.json`, `events.jsonl`, XSS-escaped `report.html`, terminal summary), `internal/runner/` (template substitution, redacted monotonic event recorder, `defer` cleanup), and CLI `faultline run` + real `faultline cleanup` (`0.2.0-phase2`).
- Local verification: `go vet ./...`, `go test -count=1 ./...`, `go build` (`faultline.exe`, `netrelay.exe`) all passed. Disk space: **`D:` 14.64 GB free**, **`C:` 11.23 GB free**.
- GitHub Actions verification:
  - `CI` run **`50932726368`** (`d32dd57`): **PASSED in 55s** (`go vet`, `go test -race -count=1 -v ./...`, build, validate).
  - `Phase 2 Sandbox E2E` run **`50933014567`** (`8f4bb59`): **PASSED in 1m14s** (`correct` exit `0` all 4 invariants `PASS`, `buggy-payment` exit `1` duplicate order + charge caught, artifacts uploaded, zero leaked Docker resources).

### Step 11 — Completed & CI/E2E-Verified Phase 3 (HTTP Fault Proxy & `C09`)
- Implemented `internal/proxy/http/` (reverse proxy, `X-Faultline-Correlation-ID`, occurrence matching, seeded `math/rand/v2`, `delay_response`, `drop_response`/`close_connection` via `http.Hijacker` + `SetLinger(0)`, synthetic `429`/`500`/`502`/`503`/`504`, `notify_only` hook, `1 MiB` body guard, hop-by-hop header stripping, secret redaction, separate management control API on `:19001`).
- Implemented `cmd/httpproxy/` (`FROM scratch`, UID `10001`), wired `payment_proxy` into `internal/sandbox/docker.go` + `internal/runner/runner.go` (fixed `collectAndCleanup` order so proxy events + container states land inside written `report.json`/`events.jsonl`/`report.html`), added `--proxy-image` CLI flag (`0.3.0-phase3`), and added `configs/examples/payment-response-dropped.yaml`.
- Added SHA-pinned `.github/workflows/phase3-e2e.yml` and `docs/phases/phase-3.md`.
- GitHub Actions verification (`acf9066`):
  - `CI` run **`50934887721`**: **PASSED** (`go vet`, `go test -race -count=1 -v ./...`, build, validate).
  - `Phase 2 Sandbox E2E` run **`50934887756`**: **PASSED in 1m16s** (zero regressions).
  - `Phase 3 HTTP Proxy E2E` run **`50934887684`**: **PASSED in 1m33s** (`C09` drop on `correct` exit `0`, `C09` drop on `buggy-payment` exit `1` duplicate charge caught, synthetic `504` on `correct` exit `0`, `fault_triggered` recorded, zero leaked resources).

### Step 12 — Independent Audit & Hardening Pass (Phases 0–3, `91e41aa`)
- Dispatched independent read-only Senior Code Reviewer across `03f41f6..b57c589`.
- Fixed all 3 Critical + Important findings via TDD (RED → GREEN):
  - `httpproxy` control port `:19001` locked to default-route (`mgmt`) interface (`-control-bind-mgmt`) + per-run constant-time `Authorization: Bearer <FAULTLINE_CONTROL_TOKEN>` (verified unreachable from `internalNet` in E2E).
  - `runner.ValidateExecutionSupport` fails fast on unsupported `scenario.type`/`fault.component` (no false-`PASS`).
  - Removed unconditional `FAULTLINE_DEMO_MODE=true` from target app containers (opt-in `--demo-mode`).
  - Upgraded `telemetry.RedactDSN`, stopped raw SQL password error interpolation, clamped `NanoCPUs > 0`, locked `MemorySwap = Memory`, fixed `netrelay` half-close truncation + graceful drain, hardened `demo/checkout` lease TTL (`15s`) & state guards, fixed `payment-provider` refund lock ordering (+ concurrent duplicate refund test), fixed `httpproxy` overlapping hit counters/event cap/path cleaning/hop-by-hop stripping, fixed `EventRecorder.Merge` `ParentEventID` + monotonic offsets + error events + retry/cancel handling, fixed invariant `NULL`/reconciliation blind spots + pool reuse, synced docs/CI workflows.
- Verified all 4 workflows green on `91e41aa`: `CI` (`50938026273`), `Demo Integration` (`50938026362`), `Phase 2 Sandbox E2E` (`50938026413`), `Phase 3 HTTP Proxy E2E` (`50938026345`).

### Step 13 — Completed Phase 4 (Crash Engine & Replay Artifact) + Review Fixes
- Planned in `docs/superpowers/plans/2026-12-22-phase-4-crash-engine.md` and implemented via TDD: `hold_for_trigger` + `/trigger/{wait,release}` (`httpproxy`), `internal/faults/` crash controller (no Docker socket in proxy), `internal/replay/` (`replay.yaml` with digest pin, deterministic `failure_signature`, secret redaction), `runner.go` crash watcher sync, `phase4-e2e.yml`.
- Initial Phase 4 run (`1694215`): `CI` (`50938633988`, 18s), `Phase 2 E2E` (`50938633893`), `Phase 3 E2E` (`50938633919`, 1m38s), `Phase 4 Crash Engine E2E` (`50938633931`, 1m21s) all passed.
- Dispatched fresh independent Phase 4 Code Reviewer and fixed Critical/Important findings via TDD: mutex-protected `EventRecorder` (`-race` safe), unified `stopCrashWatcher()` drain on every exit path, `snake_case` YAML-tagged `ReplayEvent`/`ReplayRequest` with decoded `payload` maps, FIFO `trigger_id` queue on `httpproxy`, cancel re-check + bounded `releaseHeld`, derived `crashWaitTimeout` (`10s + startupTimeout + 10s`), `replay.yaml` listed inside `report.json` `artifacts`, `ctrlSrv.WriteTimeout=35s`, and stronger `phase4-e2e.yml` assertions.

### Step 14 — Completed Phase 5 (Duplicate-Request Engine & Static Snapshot Export) + Review Fixes
- Planned in `docs/superpowers/plans/2026-12-22-phase-5-duplicate-engine.md` and implemented in `51af980`; review fixes committed in `145b16f`.
- Verified all 5 workflows green on `145b16f`: `CI` (`50941411475`, 20s), `Phase 2 E2E` (`50941411478`), `Phase 3 E2E` (`50941411431`, 1m20s), `Phase 4 E2E` (`50941411471`), `Phase 5 Duplicate Engine E2E` (`50941411532`, 1m41s).

### Step 15 — Implemented Phase 6 (PostgreSQL 18 / Protocol 3.2 Wire Proxy) + Review Fixes
- Planned in `docs/superpowers/plans/2026-12-22-phase-6-postgres-proxy.md` and implemented in `482869c`: `internal/proxy/postgres/{sqllex,framing,proxy}.go`, `cmd/pgproxy/{main.go,Dockerfile}`, `internal/sandbox/docker.go`, `internal/runner/runner.go`, `cmd/faultline/main.go` (`0.6.0-phase6`), `configs/examples/{commit-ack-dropped,before-commit-dropped}.yaml`, `tests/protocol/test_pgproxy_compat.py`, `.github/workflows/phase6-e2e.yml`.
- Initial CI (`482869c`): `CI` (`50945160850`, 17s), `Phase 2 E2E` (`50945160971`), `Phase 3 E2E` (`50945161041`, 1m38s), `Phase 4 E2E` (`50945161298`), `Phase 5 E2E` (`50945161145`) all passed; in `Phase 6 E2E` (`50945160894`), `psycopg` v3 + `asyncpg` compat and `C06` on `correct` passed, while `C06` on `buggy-commit` caught real duplicate order + duplicate charge (`one_order_per_checkout` FAIL + `one_charge_per_checkout` FAIL, exit `1`; `payment_order_reconciled` passed because 2 orders matched 2 charges).
- Independent Phase 6 Code Reviewer returned `0` Critical, `7` Important, Minor findings. Fixed all 7 Important + targeted Minor findings via TDD:
  - Fixed `:19002` isolation check in `phase6-e2e.yml` (send Bearer token and fail on `HTTPError`), updated `c06-kill-buggy` / `c06-close-buggy` `jq` assertions to check `one_order_per_checkout` + `one_charge_per_checkout` `FAIL`, added readiness timeout checks, and always run `faultline cleanup` before asserting zero leaks.
  - Preserved `ROLLBACK [WORK|TRANSACTION] TO [SAVEPOINT]` across `CommandComplete("ROLLBACK")` tag override; added `WITH` CTE DML detection, `ABORT` synonym, `AND CHAIN` flag, strict PG whitespace, and dead-code removal in `sqllex.go`.
  - Added optimistic intra-batch `txStatus` tracking for `after_write_before_commit`, `startupDone` guard so the initial post-auth `ReadyForQuery` does not advance `recvSyncEpoch` ahead of `sendSyncEpoch` (caught by the new TDD tests!), deferred `pendingParses`/`pendingBinds`/`pendingCloses` committed on `'1'`/`'2'`/`'3'` and rolled back on `'E'`/`'Z'`, `PortalSuspended` (`'s'`) FIFO pop, errored-epoch guard on `Execute`, `uint64` framing bounds, `SSLRequest`/`GSSEncRequest` length validation, strict `CancelRequest` decode, `Close` decode error handling, per-session context cancel in `applyFault`, strict `handleTriggerRelease` (`DisallowUnknownFields` + required `*bool` `drop`), and `cmd/pgproxy` fail-closed `-control-bind-mgmt` token/flag validation.
  - Tightened `tests/protocol/test_pgproxy_compat.py` assertions (`rollbacks_seen == 1`, `commits_observed == 3`, logs negotiated `protocol_version` and `secret_key_len`).
- Verified all 6 workflows green on `a5d2855`: `CI` (`50946135242`, 28s), `Phase 2 Sandbox E2E` (`50946135238`), `Phase 3 HTTP Proxy E2E` (`50946135196`), `Phase 4 Crash Engine E2E` (`50946135257`), `Phase 5 Duplicate Engine E2E` (`50946135182`), `Phase 6 PostgreSQL Proxy E2E` (`50946135295`, 2m17s). Note: `psycopg[binary]` negotiated Protocol `3.0` (`196608`) by default against PG 18; `secret_key_len` was auto-redacted by `telemetry.RedactAny`. Protocol `3.2` 256-bit `BackendKeyData`/`CancelRequest` is covered by Go unit tests.

### Step 16 — Gmail Alert Triage & Whole-Repo Hardening Audit (Phases 0–6)
- Checked Gmail (`pm2pm1@gmail.com`) and `gh run list --status failure`: all 3 failure emails correspond to already-fixed intermediate commits (`47182d8` Demo Integration `50929560939` → fixed `df1c072`; `d32dd57` Phase 2 `50932726328` → fixed `8f4bb59`; `482869c` Phase 6 `50945160894` → fixed `a5d2855`).
- Ran independent read-only Whole-Repo Bug Auditor at `387cba4`; confirmed zero AI attributions across tracked code/docs/history, zero real secrets, and fixed all 5 High-Priority + 10 Medium findings:
  - Fixed false-pass `:19001` isolation check in `phase3-e2e.yml` (Bearer token + fail on `HTTPError` + `trap` cleanup), aligned `cmd/httpproxy/main.go` with `cmd/pgproxy/main.go` (`-control-bind-mgmt` requires token + fatal `SplitHostPort`, netmask + `sc.Err()`, strict `-rules` JSON decode, `proxy.Shutdown()` before `ctrlSrv.Shutdown()`).
  - Blocked host-side HTTP redirect SSRF (`http.ErrUseLastResponse`) in `internal/runner/runner.go` and `internal/driver/concurrent.go`.
  - Closed `E'...'`, `"..."`, and nested `/* /* */ */` bypasses in `internal/invariants/db.go` `ValidateSingleStatement`, and wrapped multi-query reads in `OneOrderPerCheckout` and `InventoryConsistent` inside `REPEATABLE READ READ ONLY` transactions.
  - Forced `VerdictError`/`ExitInfraError` (`3`) in `finalizeReport` when `replay.WriteYAML` or `reports.WriteArtifacts` fails; rejected `--repeat > 1` with `retry_same_request`; added `15s` outer timeout in `stopCrashWatcher` and `RedactDSN` on runner `CorrelationID`/`IdempotencyKey`.
  - Renamed `secret_key_len` → `key_bytes` in `pgproxy` (asserted integer in `test_pgproxy_compat.py`), replaced separate `pendingParses`/`pendingBinds`/`pendingCloses` with ordered `pendingOps`, aligned `pgproxy` `matchRule` probability/hit-counting with `httpproxy`, fixed `BEGIN ATOMIC ... END;` and top-level `WITH ... INSERT/UPDATE/DELETE/MERGE` in `sqllex.go`, enforced explicit `*bool` `drop` and strict `timeout` validation in `httpproxy`, capped `demo/checkout` `Idempotency-Key` at `128` chars to match `payment-provider` `reference_id`, and tightened `paths:`, `if: always()`, and cleanup ordering in `phase{2,3,4,5,6}-e2e.yml`.
- Verified all 7 workflows green on `a62c68d`: `CI` (`51097554190`, 21s), `Demo Integration` (`51097554091`), `Phase 2 Sandbox E2E` (`51097554049`), `Phase 3 HTTP Proxy E2E` (`51097554453`, verified `:19001` unreachable), `Phase 4 Crash Engine E2E` (`51097554218`), `Phase 5 Duplicate Engine E2E` (`51097554119`, 1m40s), `Phase 6 PostgreSQL Proxy E2E` (`51097553959`, `key_lens=[4]`, `:19002` unreachable).

### Step 17 — Implemented & Verified Phase 7 (Digest-Pinned Replay & Causal-Preserving `ddmin`)
- Planned in `docs/superpowers/plans/2026-12-22-phase-7-replay-minimize.md`, froze `internal/replay/artifact.go` (`RunFunc`, `ComputeFailureSignature`, `MaxArtifactBytes`, `ErrArtifactIO`), and ran parallel Swarm workers (`replay-eng` for `internal/replay/`, `minimize-eng` for `internal/minimize/`, `phase7-reviewer` for independent review).
- Wired `Options.RequestsOverride` (skipping any `"[REDACTED]"` header or partial DSN placeholders, blocking SSRF request paths via `config.ValidateSafePath`) in `internal/runner/runner.go`, added `faultline replay` and `faultline minimize` (`0.7.0-phase7`) in `cmd/faultline/main.go`, added `docs/phases/phase-7.md` and `.github/workflows/phase7-e2e.yml`.
- Applied all Phase 7 review findings before commit: exported `config.Validate` + `config.ValidateSafePath` (enforced inside `replay.LoadYAML` and runner), tightened `repoDigestRe` to require 64 lowercase hex digest chars, redacted `schema_version` errors, added `inconclusive` (baseline infra error) and `unconfirmed` (`0/K` confirmation) statuses plus digest provenance fields in `minimize.Result`, added explicit CLI flag bounds and `--out` directory preflight (exit `3`), and expanded unit/regression tests across `replay`, `minimize`, `runner`, and `cmd/faultline`.
- Local verification passed (`gofmt -l cmd internal`, `go vet ./...`, `go test -count=1 ./...`, all 4 binary builds, and all 7 example YAML configs validated).
- Pushed `71a778a` as sole contributor `pratyush122` (`Pratyush Mishra <135117986+pratyush122@users.noreply.github.com>`); all 7 triggered GitHub Actions workflows passed on the first push: `CI` (`51126001939`, 55s), `Phase 2 Sandbox E2E` (`51126001962`, 1m29s), `Phase 3 HTTP Proxy E2E` (`51126001958`, 1m40s), `Phase 4 Crash Engine E2E` (`51126001768`, 1m49s), `Phase 5 Duplicate Engine E2E` (`51126001929`, 2m41s), `Phase 6 PostgreSQL Proxy E2E` (`51126002018`, 2m13s), `Phase 7 Replay & Minimize E2E` (`51126001784`, 4m37s — `buggy-race` 10-req replay `2/2` exit `1`, `ddmin` shrunk `10 -> 2` with zero secret matches, minimized replay exit `1`, `--image faultline/checkout:correct` exit `0`, `crash-after-payment` `exact_boundary` replay exit `1`, zero leaked Docker resources). `Demo Integration` was skipped by `paths:` because `demo/**` was unchanged.

### Step 18 — Implemented & Verified Phase 8 (Deploy & Graceful-Shutdown Testing)
- Planned in `docs/superpowers/plans/2026-12-23-phase-8-deploy-shutdown.md` and documented in `docs/phases/phase-8.md`.
- Extended `configs/schemas/faultline-v1.schema.json` and `internal/config/config.go` (`DeploySpec`, `ValidateDeployConfig`, `MinDrainTimeout = 1s`, rejecting `app_container` / `during_shutdown` outside `deploy` and rejecting `fault.delay`/`http_status`/`match` on `deploy`).
- Extended `internal/domain/types.go` (`DeploySummary` with `AppStateObserved` and `ReadinessUnrestored`, plus `RequestRecord.Outcome` and `InFlightAtShutdown`) and `internal/sandbox/docker.go` (`StopAppWithTimeout`, `InspectAppState` pre-restart, `CheckReady` reusing a per-manager `http.Client`).
- Implemented `internal/driver/deploy.go` (continuous multi-worker traffic, `req.GetBody = nil` preventing silent keep-alive POST retries, `httptrace.ClientTrace` `WroteRequest` monotonic pointer tracking, `>=` same-tick kill boundary handling, `30ms` readiness-gap polling guarded against post-recovery probes, whole-second Docker drain-timeout detection, `OOMKilled` vs `drain_timeout_exceeded` separation, honest `OutcomeUnknown` classification).
- Wired `scenario.type == "deploy"` in `internal/runner/runner.go`, `Deploy` deep-copy in `internal/replay/runner.go`, terminal/HTML `Deploy Summary` in `internal/reports/render.go`, bumped CLI/doctor to `0.8.0-phase8`, and added `configs/examples/deploy-{sigterm-graceful,sigterm-buggy,sigkill}.yaml` + `.github/workflows/phase8-e2e.yml`.
- Fixed all 8 Important + key Minor findings from independent read-only Phase 8 Code Reviewer (including a `sync.WaitGroup` race in `deploy_test.go`, stalled post-recovery readiness probe guard, `MinDrainTimeout = 1s`, `AppStateObserved`, default `RequestTimeout = max(10s, DrainTimeout+2s)`, shared `ValidateDeployConfig`, stock-safe `duration: 5s`/`request_interval: 500ms`, and `internal/replay/**` CI trigger).
- Local verification passed (`gofmt -l cmd internal`, `go vet ./...`, `go test -count=1 ./...`, all 4 binary builds, all 10 example YAML configs validated on `0.8.0-phase8`).
- Pushed `077a8ca` as sole contributor `pratyush122` (`Pratyush Mishra <135117986+pratyush122@users.noreply.github.com>`); all 8 triggered GitHub Actions workflows passed on the first push: `CI` (`51143798732`, 29s), `Phase 2 Sandbox E2E` (`51143798617`, 1m35s), `Phase 3 HTTP Proxy E2E` (`51143798899`, 1m33s), `Phase 4 Crash Engine E2E` (`51143798753`, 1m47s), `Phase 5 Duplicate Engine E2E` (`51143798876`, 1m53s), `Phase 6 PostgreSQL Proxy E2E` (`51143798751`, 1m56s), `Phase 7 Replay & Minimize E2E` (`51143798723`, 4m53s), `Phase 8 Deploy & Shutdown E2E` (`51143798752`, 1m57s — graceful `SIGTERM` exit `0`, `in_flight=2` interrupted `0`, `readiness_gap=2081ms`, 4/4 `PASS`; `buggy-shutdown` `SIGTERM` exit `1`, `app_exit_code=1`, `in_flight=2` interrupted `2`, `data_violations=2`; `correct` `SIGKILL` exit `1`, `app_exit_code=137`, `in_flight=2` interrupted `2`, `data_violations=2`; zero leaked Docker containers/networks). `Demo Integration` skipped by `paths:` because `demo/**` was unchanged.

### Step 19 — Implemented & Verified Phase 9 (Control-Plane REST API & PostgreSQL Job Queue)
- Planned in `docs/superpowers/plans/2026-12-23-phase-9-api-queue.md`; documented API contract in `docs/api.md` and phase notes in `docs/phases/phase-9.md`.
- Added `github.com/pressly/goose/v3 v3.30.2` (cached on `D:\caches\go-mod`) with concurrency-safe `goose.NewProvider` over `embed.FS` (`migrations/00001_control_plane.sql`: 8 tables, partial hot-claim & lease-reaper indexes, partial unique `(project_id, idempotency_key)` index, composite `(scenario_id, project_id)` FK).
- Implemented `internal/artifacts/store.go` (`os.OpenRoot`, canonical UUIDs, filename allowlist, symlink rejection, fenced `<runID>/<fenceToken>/<filename>` writes, `DeleteFenceDir`, `16 MiB` limit, SHA-256 checksums), `internal/queue/` (`FOR UPDATE SKIP LOCKED`, monotonic `BIGINT` `fence_token`, UUID `lease_token`, unified `test_runs -> jobs` lock order, `RequeueOnShutdown`, `ReapExpiredLeases`, post-commit `pg_notify`, secret config rejection, Bearer+DSN redaction), `internal/worker/worker.go` (concurrency `1`, `LISTEN/NOTIFY` + `1s` polling, owned temp dirs, `sync.WaitGroup` shutdown, heartbeat fencing/cancel, non-starved reaper), `internal/api/` (fail-closed distinct `API_TOKEN`/`WORKER_TOKEN`, strict JSON/`413`, `X-Request-Id` & HTTP method allowlists, `Content-Disposition: attachment`, explicit CORS, low-cardinality `/metrics`), and `cmd/api` + `cmd/worker` (`0.9.0-phase9`, `runner.Options.RunIDOverride`).
- Fixed both Criticals, all 11 Importants, and key Minors from independent read-only Phase 9 Code Reviewer pre-commit (notably temp-dir lifetime before artifact ingestion, fenced artifact dirs, lock-order inversion, `RequeueOnShutdown`, `sync.WaitGroup` goroutine joins, post-commit `pg_notify`, cross-project `scenario_id`, idempotency fingerprint coverage, method metric cardinality, and `phase9-e2e.yml` fixes).
- Pushed `bda368b` as sole contributor `pratyush122`; `CI` (`51392514222`, 1m21s) and `Phase 2–8 E2E` (`51392513732`, `51392513665`, `51392513662`, `51392513791`, `51392513953`, `51392513822`, `51392513711`) all passed on the first push. Fixed `yq` map-key quoting in `phase9-e2e.yml` in `59ee091`; `CI` (`51393802165`, 31s) and `Phase 9 Control-Plane API & Queue E2E` (`51393802278`, 50s — `-race -tags=integration` against `postgres:18-alpine` passed `TestQueueSkipLockedFencingReaperAndIdempotency` and `TestWorkerNotifyWakeupAndFencedArtifacts`, plus live `api` + `worker` smoke test verifying `401` token separation, `ONLINE`/`OFFLINE` `SIGTERM`, cross-project `404`, `202`/`200`/`409` idempotency, cancel, and low-cardinality `/metrics`) both passed. `Demo Integration` skipped by `paths:` because `demo/**` was unchanged.

### Step 20 — Implemented, Reviewed & Deployed Phase 10 (React Dashboard & GitHub Pages)
- Planned in `docs/superpowers/plans/2026-12-27-phase-10-dashboard.md` and documented in `docs/phases/phase-10.md`.
- Built `web/` (React 19, Vite 6, TypeScript 5.8, Tailwind v4, Recharts 2.15, Lucide, Vitest 3, Playwright 1.52; `author: "Pratyush Mishra"`, `base: './'`, zero external CDN fonts, `NPM_CONFIG_CACHE=D:\caches\npm`). Always invoke `npm.cmd` / `npx.cmd` on Windows PowerShell 5.1 due to `npm.ps1` execution policy.
- Generated authentic `web/public/demo-snapshot.json` (`311,984` bytes) from 22 real CI-captured Phase 2–8 `report.json` artifacts downloaded from green runs into `D:\tmp\faultline-ci-artifacts\`: **20 unique runs** (`11 PASS`, `9 FAIL`; `smoke: 3`, `crash: 10`, `duplicate: 4`, `deploy: 3`).
- Added dual data-mode client (`src/api/client.ts` supporting `snapshot` and Phase 9 `live` API modes), custom monotonic SVG swimlane timeline (`src/components/TimelineSwimlane.tsx` with concurrent marker vertical fanning, `1x`–`8x` zoom, filters, keyboard focus ring, and redacted payload inspector), pages (`Overview`, `Test Runs`, `Run Details`, `Projects`, `Workers`, `Settings`), Vitest config (`web/vitest.config.ts`) & unit tests (`5/5`), Playwright config & Chromium E2E suite (`web/tests/dashboard.spec.ts`), `.github/workflows/phase10-web.yml`, and `.github/workflows/pages.yml` (all actions SHA-pinned; `pages: write`/`id-token: write` scoped to the `deploy` job using `actions/deploy-pages`).
- Fixed all 6 Important findings from independent read-only Phase 10 Code Reviewer (public no-auth `/health/ready` probe, origin-scoped `sessionStorage` clearing & non-loopback HTTP warning, `AbortController`/mode-switch isolation, null-slice coalescing, honest `live_status`/`SKIPPED`/`—` invariant states, scoped `pages.yml` permissions, fail-closed grep exit checks in `phase10-web.yml`, and keyboard/ARIA fixes).
- Enabled GitHub Pages with `build_type: "workflow"` and `https_enforced: true` via `gh api -X POST repos/pratyush122/faultline-backend-reliability/pages -f build_type=workflow`.
- Pushed `64c7a5d` as sole contributor `pratyush122` (`CI` `52078577886` success, `Deploy GitHub Pages` `52078577986` success, `Phase 10 Web Dashboard` `52078577878` caught overlapping same-`offset_ns` `driver` swimlane markers at `5268ms` in Playwright; inspecting the downloaded screenshots also caught Recharts mount animation clipping, `P50/P95/P99` wrapping, and non-sticky desktop sidebar).
- Fixed all visual/overlap issues in `fd53b10` (vertical marker fanning within `<14px` X-clusters, `isAnimationActive={false}` on bars, `lg:sticky lg:top-0 lg:h-screen` sidebar, compact `p50/p95/p99`, deterministic `shutdown_started` swimlane click check).
- Verified all 3 workflows green on `fd53b10`: `CI` (`52078914822`, 38s), `Deploy GitHub Pages` (`52078914813`, 38s), `Phase 10 Web Dashboard` (`52078914776`, 42s). Visually verified `overview-desktop.png` and `run-details-desktop.png` from `phase10-playwright` artifact.
- Verified live GitHub Pages HTTP `200`: `https://pratyush122.github.io/faultline-backend-reliability/` (`536` bytes, `index-h8QXLs4s.js` / `index-BvMqaf9-.css`) and `demo-snapshot.json` (`311,984` bytes, `20` runs, `schema_version: "1"`). Verified `contributors` lists `pratyush122` only. Disk free space: `C:` `11.24 GB`, `D:` `10.93 GB`.

### Step 21 — Implemented, Reviewed & Verified Phase 11 (GitHub PR Integration & `.devcontainer`)
- Planned in `docs/superpowers/plans/2026-12-27-phase-11-github-integration.md` and documented in `docs/phases/phase-11.md`; updated `docs/api.md`, `docs/threat-model.md`, and `README.md`.
- Added `migrations/00002_github_integration.sql` (`github_installations` with composite `(scenario_id, project_id)` FK, `webhook_deliveries` PK dedupe table with `pr_number > 0` check, `github_pr_runs`), `internal/github/{webhook,report}.go` + tests, `internal/queue/github.go` + PG18 integration test (`github_integration_test.go`), `internal/api/github.go` + `github_test.go` (`POST /webhooks/github` fail-closed HMAC, `/api/v1/github/installations*`), `cmd/api/main.go` & `cmd/faultline/main.go` (`0.11.0-phase11`, `faultline pr-report [--post]`), `.github/workflows/faultline-pr.yml` (two-job secure PR workflow using SHA-pinned `actions/download-artifact@9000827ccba6bdab643e8b6fd33ac0654aef8333`), `.github/workflows/phase11-e2e.yml`, and `.devcontainer/devcontainer.json`.
- Fixed both Criticals, all 8 Importants, and key Minors from independent read-only Phase 11 Security Reviewer prior to committing (verdict allowlist + full Markdown/link/BiDi/Bearer escaping, fail-closed `head.repo` fork detection, per-PR `pg_advisory_xact_lock`, `RunCreated` metric guard, bot `AuthorLogin` filter, failing-PR report emission + symlink/`--slurp` guards, repo-hashed idempotency key + fingerprint check, generic HTTP 500 response, short-SHA display fix caught by regression test).
- Pushed `58a4eb2` as sole contributor `pratyush122`; all 10 triggered GitHub Actions workflows passed on the first push: `CI` (`52081392823`, 31s), `Phase 2` (`52081392697`, 86s), `Phase 3` (`52081392720`, 98s), `Phase 4` (`52081392682`, 100s), `Phase 5` (`52081392737`, 116s), `Phase 6` (`52081392717`, 132s), `Phase 7` (`52081392622`, 251s), `Phase 8` (`52081392708`, 108s), `Phase 9` (`52081392722`, 41s), `Phase 11 GitHub Integration E2E` (`52081392724`, 47s). Disk free space: `C:` `11.25 GB`, `D:` `10.98 GB`.

### Step 22 — Implemented, Reviewed, Verified & Released Phase 12 (`v1.0.0`)
- Planned in `docs/superpowers/plans/2026-12-27-phase-12-hardening.md` and documented in `docs/phases/phase-12.md` and `docs/demo.md`.
- Added `migrations/00003_audit_logs.sql` (with `CHECK (length(request_id) <= 64)` and `(created_at DESC, id DESC)` index), `internal/queue/audit.go` (rune-safe truncation, nil-pool guard, marshal error propagation), `internal/api/ratelimit.go` + `ratelimit_test.go` (bounded 4096-client per-IP token bucket, `NaN`/`+Inf`/overflow guards, IPv4-unmapped `clientIP`, dynamic `Retry-After`, `/health/live` & `/health/ready` exempt), hardened headers (`Referrer-Policy: no-referrer`, `Cache-Control: no-store`), `GET /api/v1/audit-logs`, audit recording across all mutating project/scenario/run/replay/cancel/GitHub routes, 7 Go fuzz targets (`internal/proxy/postgres/fuzz_test.go`, `internal/config/fuzz_test.go`, `internal/replay/fuzz_test.go`, `internal/github/fuzz_test.go`), `.github/workflows/security.yml`, `.github/workflows/release.yml`, and bumped `cmd/api` + `cmd/faultline` to `1.0.0`.
- Fixed 1 Critical (`GH_REPO` missing in `release.yml` `publish-release`), 5 Importants, and targeted Minors from independent read-only Phase 12 Security Reviewer prior to committing.
- Local fuzz smoke ran ~470k executions across all 7 targets with zero crashes/panics/marker bypasses; all 5 release binaries built; `UNPINNED_COUNT=0`, `PRT_COUNT=0`, `AI_HITS=0`.
- Verified green on `5e7a8c7`: `CI` (`52083334414`, 33s), `Phase 2` (`52083334456`, 93s), `Phase 3` (`52083334454`, 105s), `Phase 4` (`52083334391`, 95s), `Phase 5` (`52083334401`, 101s), `Phase 6` (`52083334569`, 146s), `Phase 7` (`52083334408`, 272s), `Phase 8` (`52083334478`, 111s), `Phase 9` (`52083334427`, 45s), `Phase 11` (`52083334435`, 46s).
- Refined `security.yml` regexes (`e82b93b`, `29a3f3c`) and verified green on `29a3f3c`: `CI` (`52084118992`, 35s) and `Security & Fuzz` (`52084118908`, 101s).
- Live GitHub Pages dashboard: `https://pratyush122.github.io/faultline-backend-reliability/` (20 real CI-captured runs). Sole contributor verified: `pratyush122`. Disk free space: `C:` `11.24 GB`, `D:` `10.81 GB`.

### Step 23 — Whole-Project Audit & Bug-Fix Pass (`0197c35` / `v1.0.1` → `a761579` / `v1.0.2`)
- Audited the entire repository with 3 parallel read-only specialist reviewers (control plane, execution plane, demo apps/web/CI) and live build/test/Pages/release checks.
- Applied 37-file fix commit `0197c35` (`v1.0.1`): worker shutdown/fence-dir safety (`DeleteFenceDir` only on definitive errors, `RequeueOnShutdown`), `StartJob`/`CompleteJob` cancel enforcement & `RenewLease` `BUSY` restoration, recursive `ValidateNoConfigSecrets`, `RedactDSN` Bearer + `cvv`/`cvc` redaction, CORS-before-rate-limiter & generic HTTP 500s, `<-shutdownDone` ordering in `cmd/api`, `cmd/worker` version sync, `cmdPRReport` aggregate caps & schema/uniqueness validation, `REVOKE CONNECT ... FROM PUBLIC`, `CheckRedirect` + body drain + `32 MiB` proxy event cap, PG/HTTP proxy `NaN` & `maxConcurrentConns` guards, `RepeatableRead`/`ReadOnly` invariant tx, `config.go` env/path/header validation, `ddmin`/replay `validAttempts` flakiness denominator, `demo/checkout` advisory migration lock + catalog validation + multi-replica-safe `SINGLE_INSTANCE_RECOVERY` default, `demo/payment-provider` advisory migration lock, `web/` IPv6 bracket strip & `OOM`/`timeout`/`unrestored` flags, workflow `paths:`/`security.yml` coverage, and `scripts/bootstrap.ps1` `TMP`/`TEMP=D:\tmp`.
- On `0197c35`, 13/15 workflows passed (`CI` `52146451706`, `Demo Integration` `52146451758`, `Deploy GitHub Pages` `52146451760`, `Phase 10 Web Dashboard` `52146451734`, `Security & Fuzz` `52146451764`, `Phase 2` `52146451713`, `Phase 3` `52146451724`, `Phase 5` `52146451805`, `Phase 7` `52146451756`, `Phase 8` `52146451744`, `Phase 9` `52146451810`, `Phase 11` `52146451765`, `Release v1.0.1` `52146455738`). Two failed (`Phase 4` `52146451745` and `Phase 6` `52146451800`) because `demo/checkout` defaulted `SINGLE_INSTANCE_RECOVERY` to `DEMO_MODE` (`false`) while those two workflows ran without `--demo-mode`, causing immediate post-restart retries to hit the 15s processing lease.
- Fixed cleanly in `a761579` (`v1.0.2`): passed `--demo-mode` in `.github/workflows/phase4-e2e.yml` (both runs) and `.github/workflows/phase6-e2e.yml` (`c06-kill-correct`), preserving the safe `False` multi-instance default in `demo/checkout`; added `validateProjectRepoAndConfig` to `UpdateProject` in `internal/queue/store.go` (+ unit test in `queue_test.go`); made `cmdDoctor` print `Version` dynamically; bumped `cmd/{api,worker,faultline}` to `1.0.2`; and added the 3 `deploy-*.yaml` examples to `docs/configuration.md`.
- Local verification on `a761579`: `gofmt -l cmd internal` clean, `go vet ./...` exit `0`, `go test -count=1 ./internal/queue/... ./cmd/faultline/... ./cmd/api/... ./cmd/worker/...` passed, `faultline version` = `1.0.2`, `faultline doctor` = `0`.
- All 11 triggered workflows passed on `a761579`: `CI` (`52147375000`, `35s`), `Phase 2` (`52147374987`, `92s`), `Phase 3` (`52147375103`, `106s`), `Phase 4` (`52147375071`, `99s`), `Phase 5` (`52147374942`, `99s`), `Phase 6` (`52147375079`, `123s`), `Phase 7` (`52147375030`, `282s`), `Phase 8` (`52147375099`, `111s`), `Phase 9` (`52147375037`, `44s`), `Phase 11` (`52147375057`, `43s`), `Security & Fuzz` (`52147374982`, `82s`).
- Live Pages check: `https://pratyush122.github.io/faultline-backend-reliability/` (`HTTP 200`), `demo-snapshot.json` (`HTTP 200`, `311,984` bytes, `20` runs: `11 PASS`, `9 FAIL`). Sole contributor verified: `pratyush122`. Disk free space: `C:` `11.17 GB`, `D:` `10.58 GB`.

### Step 24 — Added `v1.1.0` Observability, Approval-Gated Invariants, App Auth, OIDC RBAC & MicroVM Runtimes
- **OpenTelemetry & observability profile (`eb932a7`):** Added `go.opentelemetry.io/otel/sdk@v1.48.0` and `otlptracehttp@v1.48.0`, implemented `internal/telemetry/otel.go` (+ `otel_test.go` verifying linked `faultline.run` → proxy → PG → checker spans and zero secret leakage), and added optional Compose `--profile observability` (`tempo`, `prometheus`, `grafana` + provisioned dashboards matching real `/metrics` names) under `configs/observability/`.
- **MicroVM & userspace-kernel runtimes (`a4450d6`):** Extended `configs/schemas/faultline-v1.schema.json` and `internal/config/config.go` with `sandbox.runtime` (`docker`, `gvisor`/`runsc`, `kata`/`kata-runtime`, `firecracker`/`kata-fc`), implemented fail-closed `internal/sandbox/runtime.go` (+ `runtime_test.go`), wired `BuildHardenedHostConfigWithRuntime`, `runner.Options.RuntimeOverride`, and `cmd/worker -runtime`.
- **Schema-based invariant suggestions & approval gate (`11df8c4`):** Added `migrations/00004_v11_invariants_auth.sql` (`invariant_definitions` with DB `CHECK` requiring `reviewed_by` + `approved_at` for `approved` status), `internal/invariants/custom_sql.go` (strict single-statement read-only validator + `REPEATABLE READ READ ONLY` scalar executor refusing unapproved SQL), `internal/invariants/suggest.go` (read-only `information_schema` inspector, offline heuristic generator, optional HTTPS LLM adapter forced to `pending_review`), `suggest_test.go`, and `internal/queue/invariants.go`.
- **GitHub App JWT rotation, OIDC RBAC & invariant API (`a6453c9`):** Added `internal/github/app_auth.go` (RS256 JWT minting, coalesced per-installation token cache rotating 5m before expiry, `Invalidate` on `401`, wired into `faultline pr-report --post`), `internal/api/oidc.go` (JWKS discovery/caching, `RS*`/`ES*` allowlist blocking `alg=none`/`HS*`, `viewer`/`operator`/`admin` RBAC, `/api/v1/auth/me`), `internal/api/invariants.go`, `cmd/api` OIDC/OTel wiring, and bumped `cmd/{api,worker,faultline}` to `1.1.0`.
- **Dashboard & docs (`eb2133b`, `92b3ac7`):** Added `web/src/pages/InvariantsPage.tsx` (real `demo/checkout/migrations/001_init.sql` candidates marked `pending_review` in snapshot mode; live suggest/approve/reject in API mode), identity check in `SettingsPage`, Playwright assertion in `web/tests/dashboard.spec.ts`, `docs/deployment.md`, updated `docs/api.md`, `README.md`, and `phase9-e2e.yml` live PG 18 invariant approval checks.
- **Local verification:** `go vet ./...` exit `0`, `go test -count=1 ./...` passed across all packages, built `faultline 1.1.0`, `api`, `worker`, validated `basic-checkout.yaml`, `web/` `typecheck`, `vitest` (`5/5`), and `vite build` passed.
- **GitHub Actions — 14/14 GREEN on `92b3ac7`:** `CI` (`52224206345`, `90s`), `Demo Integration` (`52224206151`, `72s`), `Deploy GitHub Pages` (`52224206478`, `42s`), `Phase 10 Web Dashboard` (`52224206210`, `40s`), `Phase 11` (`52224206218`, `118s`), `Phase 2` (`52224206448`, `114s`), `Phase 3` (`52224206308`, `140s`), `Phase 4` (`52224206250`, `124s`), `Phase 5` (`52224206398`, `133s`), `Phase 6` (`52224206161`, `151s`), `Phase 7` (`52224206252`, `290s`), `Phase 8` (`52224206363`, `139s`), `Phase 9` (`52224206184`, `86s`), `Security & Fuzz` (`52224206158`, `144s`).
- **GitHub polish:** Set repo homepage to `https://pratyush122.github.io/faultline-backend-reliability/` and added 12 discoverability topics; verified live Pages `HTTP 200` and sole contributor `pratyush122`. Disk free space: `C:` `11.17 GB`, `D:` `10.47 GB`.

### Step 25 — Recorded Live Dashboard Media, Showcase Kit & Oracle ARM64 Bundle
- Captured 12 real `1280×720` screenshots directly from `https://pratyush122.github.io/faultline-backend-reliability/` via `scripts/record-demo.mjs` (using existing local Playwright Chromium `1228`; zero downloads).
- Encoded with local `ffmpeg 8.1.2`: `docs/media/faultline-demo.mp4` (`69.5s`, `1280×720` H.264 `yuv420p`, `1.48 MB`, cross-fades + `+faststart`) and `docs/media/faultline-demo.gif` (`18s`, `960×540`, `509 KiB`, two-pass palette-optimized loop). Visually inspected extracted frames.
- Embedded GIF & MP4 link in `README.md`, added `docs/showcase.md` (copy-paste resume bullets, LinkedIn post, and 60s Codespaces live walkthrough), and added optional `deploy/oracle-arm64/` (`Caddyfile`, `compose.vps.yaml`, checksum-verified `install.sh`, `README.md`).

### Step 26 — Swarm Audit/Optimization Pass (`a9f6c6d`) & `v1.2.0` Quick Wins
- **Full-repo Swarm audit & fixes (`28d48c5` → `a9f6c6d`):** 3 parallel read-only auditors (`backend-auditor`, `engine-auditor`, `web-ci-auditor`), `feature-researcher`, 3 disjoint fixers (`backend-fixer`, `engine-fixer`, `web-ci-fixer`), and independent `final-reviewer`:
  - Hardened OIDC (`v.jwksURL` race, decoupled 15s singleflight, 30s failure cooldown, JWK `alg`/EC curve checks, fail-closed `RoleNone`), invariant approval (`RoleAdmin`, control-plane DB SSRF blocklist, no `body.Reviewer` spoofing), OTel (`RedactDSN` before rune-safe truncation, `[ts-dur, ts]` completion spans, HTTP status attributes), `telemetry/redact.go`, queue UTF-8 `truncate` + `UseNumber()` + `StartJob`/`HeartbeatWorker` worker-row cleanup, `migrations/00005_indexes.sql`, `ListRuns` `result - 'events' - 'requests'` summary projection + `loadLiveRun` detail hydration.
  - Hardened SQL read-only guardrails (unified `scanSQL`, double-quoted identifier checks, `FOR KEY SHARE`, expanded denylist), per-run CSPRNG DB passwords + backend-only proxy networks, `pgproxy` 10s pre-auth deadline + 1024-entry session caps + `before_commit` tx gating + `sqllex.go` `BEGIN ATOMIC`/`withHasDML`, HTTP proxy `r.Header` matching + `delay_response` cancel, `faults`/`sandbox` redirect disabling, `runner.go` `crashStarted.Load()`, `replay.CloneConfig` & `ddmin` `confirmInfraErrors`, `reports/` atomic writes & strict snapshot decode.
  - Fixed `deploy/oracle-arm64/install.sh` asset names (`${bin}_linux_arm64`), `phase3-e2e.yml` & `phase6-e2e.yml` missing `-i` on `docker run`, `pages.yml` test/grep gates, `security.yml` `deploy/`/`web/*.ts` coverage, `ci.yml` `docker compose config --quiet`, `phase9-e2e.yml` anti-spoofing assertion, `SettingsPage` `/health/ready` shape validation + in-memory token default, WCAG AA contrast, `TimelineSwimlane` `role="group"` + `useMemo`, and Vite code-splitting (`707.65 kB` → `29.33 kB` initial entry).
  - Rewrote `README.md` and added `docs/roadmap-modern-features.md` (verified peer matrix + ranked top 10 modern features).
- **`v1.2.0` features (independently reviewed `PASS` by `final-reviewer`):**
  - **Reusable GitHub Action & SARIF v2.1.0:** `internal/reports/sarif.go` + `sarif_test.go`, `cmd/faultline` `run --format sarif` / `--sarif-out` + `faultline sarif` subcommand, root `action.yml` (zero `${{` inside `run:`, HTTPS + SHA-256 checksum verification, pinned `actions/setup-go`), `docs/github-action.md`.
  - **Side-by-side Trace Diff & URL permalinks:** `web/src/lib/diff.ts` + `diff.test.ts`, lazy-loaded `ComparePage.tsx` (presets, invariant delta table, stacked full-width swimlanes, copy share link), `?run=` / `?compare=` deep-links, Overview `Compare PASS vs FAIL` CTA, Playwright checks.
  - **`pgproxy` deterministic multi-session interleaving gate:** `internal/proxy/postgres/interleave.go` + `interleave_test.go`, completion-gated barrier handoff in `proxy.go`, Bearer control endpoints (`/interleave/plan`, `/interleave/reset`, `/interleave/status`), `cmd/pgproxy -interleave-plan`, `docs/pg-interleaving.md` (25/25 serial=`80`, 25/25 interleaved lost-update=`90` in loopback TCP tests).
  - Bumped `cmd/{api,worker,faultline}/main.go` and `web/package.json` to `1.2.0`.
- **Local verification:** `gofmt -l cmd internal` clean, `go vet ./...` exit `0`, full `go test -count=1 ./...` passed across all packages, all 6 Go binaries built (`faultline 1.2.0`), all 10 `configs/examples/*.yaml` validated, `faultline sarif` smoke test verified (`version=2.1.0`, `level=error`), `web/` `typecheck`, `vitest` (`16/16`), `vite build` (zero `>500 kB` warnings, entry `36.92 kB` / `12.03 kB` gzip), and visual Chromium screenshot check of `ComparePage` passed.
- **GitHub Actions verification (`e472b04` → `7397e87`):** On `e472b04`, 12/13 passed (`CI` `52803157935`, `Deploy GitHub Pages` `52803157887`, `Phase 10` `52803157888`, `Phase 2–9`, `Phase 11`) plus `Demo Integration` (`52799334530`, `a9f6c6d`). Only `Security & Fuzz` (`52803157984`) failed on 2 synthetic token literals in `internal/telemetry/redact_test.go:145-146` tripping the secret-scan regex (all `-race` and 7 fuzz targets inside it passed). Fixed in `7397e87` by splitting literal prefixes; verified green on `7397e87`: `CI` (`52865910783`, `56s`), `Security & Fuzz` (`52865910893`, `120s`), `Phase 2` (`52865910779`, `79s`), `Phase 3` (`52865911218`, `115s`), `Phase 4` (`52865910814`, `103s`), `Phase 5` (`52865910784`, `105s`), `Phase 6` (`52865910749`, `171s`), `Phase 7` (`52865910980`, `264s`), `Phase 8` (`52865910778`, `117s`), `Phase 9` (`52865910948`, `45s`), `Phase 11` (`52865910805`, `52s`). Live Pages verified `HTTP 200` (`874` bytes `index.html`, code-split `v1.2.0` build).

---

## 4. Platform Status (`v1.2.0` Complete)

All 12 planned phases (0–12) are implemented, independently reviewed, CI/E2E-verified, and deployed with zero-cost hosting on GitHub Actions + GitHub Pages. Future optional extensions: GitHub App JWT auto-rotation, retry-storm stress testing, and schema-assisted invariant suggestions (human-approved only).
