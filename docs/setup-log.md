# Faultline — Environment & Setup Log

This document records **every step taken, command executed, verified output, environment change, and pending action** so any developer, IDE, or coding agent opening `d:\projects\swe project` has complete context without guessing.

> **Status:** Phase 0 and Phase 1 **complete, pushed, and CI-verified green** (`ci.yml` + `demo-integration.yml` against real PostgreSQL 18 and Docker Compose). Public GitHub repo live at `https://github.com/pratyush122/faultline-backend-reliability` with sole contributor `pratyush122` (`Pratyush Mishra`). Ready for Phase 2 approval.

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

---

## 4. Next Steps (Starting Phase 2 When Approved)

1. Implement **Phase 2 — Basic Runner & Read-Only Invariant Checker** (`internal/sandbox`, `internal/runner`, `internal/invariants`, `internal/reports`, `faultline run`, Docker Engine Go SDK with `internal: true` network, `cap_drop: ["ALL"]`, `no-new-privileges:true`, `pids_limit`, bounded `tmpfs`, label-based janitor `faultline.managed=true`, template DB reset, `PASS`/`FAIL`/`INCONCLUSIVE`/`ERROR`/`SKIPPED` outcomes, terminal/JSON/HTML reports).
2. Verify Phase 2 end-to-end against real Docker containers + PostgreSQL 18 in GitHub Actions (Option A — `$0`, zero extra local disk).
