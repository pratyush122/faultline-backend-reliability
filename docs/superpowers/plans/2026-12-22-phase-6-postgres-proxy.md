# Phase 6 — PostgreSQL 18 / Protocol 3.2 Wire Proxy Implementation Plan

> **For agentic workers:** Follow strict TDD (RED → GREEN), keep changes minimal and well-factored, and stop cleanly at the Phase 6 milestone boundary after CI verification and independent code review.

**Goal:** Implement a protocol-aware PostgreSQL 18 (Protocol 3.0 & 3.2) wire proxy (`internal/proxy/postgres`, `cmd/pgproxy`) that accurately tracks simple & extended query pipelines, distinguishes `before_commit` (`C05`) from `after_commit_before_ack` (`C06`), integrates with Faultline's isolated sandbox and crash controller (no `docker.sock` in proxy), and proves real `buggy-commit` failure vs `correct` recovery plus `psycopg` v3 and `asyncpg` compatibility against `postgres:18-alpine`.

**Architecture:**
- `internal/proxy/postgres/sqllex.go`: PostgreSQL SQL lexer & statement classifier handling `'...'` (`''`), `E'...'` escapes, `"..."` identifiers, `$$...$$`/`$tag$...$tag$`, `--` comments, nested `/* ... */` comments, and `;` multi-statement splitting.
- `internal/proxy/postgres/framing.go`: Bounded TCP frame reader/writer enforcing `MaxStartupBytes` (`10 KiB`) and `MaxMessageBytes` (`16 MiB`) before `pgproto3` decoding; handles fragmented reads and pipelined combined reads via `bufio.Reader`.
- `internal/proxy/postgres/proxy.go`: Transparent forwarding proxy supporting Protocol 3.0 & 3.2 (`StartupMessage`, `NegotiateProtocolVersion`, `BackendKeyData` variable-length secret key, `CancelRequest` verbatim forward with redacted telemetry), `SSLRequest`/`GSSEncRequest` → `'N'`, auth passthrough without logging credentials, `syncEpoch`-tagged FIFO pipeline tracking for `Query`/`Parse`/`Bind`/`Execute`/`Close`/`Sync`/`CommandComplete`/`ErrorResponse`/`ReadyForQuery`, explicit fail-closed rejection of unsupported modes (`FunctionCall`, `CopyIn`/`CopyOut`/`CopyBoth`), `armed` gate (`/arm` & `/disarm`) so startup migrations/readiness checks don't consume `occurrence: 1`, `hold_for_trigger` FIFO queue compatible with `internal/faults.Controller`, and Bearer-authenticated control API bound to `mgmt`.
- `cmd/pgproxy`: Static `FROM scratch` binary (UID `10001`), `-control-bind-mgmt`, `-start-disarmed`.
- `internal/sandbox` + `internal/runner` + `cmd/faultline` (`0.6.0-phase6`): Wire `postgres_proxy` container on `internal: true` (keeping invariant checker directly on `postgres:5432`!), arm proxy strictly after `WaitReady` + `SnapshotInventory`, watch whichever proxy owns a lifecycle fault, and merge events from all active proxies.

## Global Constraints
- Never use naive SQL substring matching for transaction/commit boundaries.
- Never log, record, or emit database passwords, SCRAM/auth payloads, or `CancelRequest` `SecretKey` bytes.
- Never mount `docker.sock` into `pgproxy`, `httpproxy`, `netrelay`, or target app.
- Keep `CheckoutROURL` / `PaymentROURL` connected directly to `postgres:5432` (never through the fault proxy).
- Fail explicitly on oversized/malformed frames and unsupported protocol modes (`COPY`, `FunctionCall`).
- Commit solely as `Pratyush Mishra <135117986+pratyush122@users.noreply.github.com>` with zero AI attribution.
- Keep all local toolchains/caches on `D:`; run real Docker + PG 18 E2E on `ubuntu-latest` GitHub Actions (`$0`).

## Review Focus
1. Fragmented TCP reads and multiple pipelined messages in a single read.
2. Protocol 3.2 `BackendKeyData` / `CancelRequest` (up to 256-byte secret key) forwarded faithfully and redacted in telemetry.
3. SQL lexer immunity to `'COMMIT'`, `"COMMIT"`, `$$BEGIN; COMMIT;$$`, `-- COMMIT`, nested `/* /* COMMIT */ */`, `E'it\'s; COMMIT'`, and `ROLLBACK TO SAVEPOINT`.
4. Extended-query pipelining (`Parse`/`Bind`/`Execute`/`Sync`) + `ErrorResponse` epoch skipping so FIFO state never desyncs.
5. `C05` (`before_commit`) leaves zero committed rows; `C06` (`after_commit_before_ack`) allows PG to commit before suppressing `CommandComplete("COMMIT")` and `ReadyForQuery`.
6. `/arm` gate ensures startup migrations/readiness checks do not consume `occurrence: 1`.
7. Control port `:19002` unreachable from `internal: true` network and protected by per-run constant-time Bearer token.
8. Zero leaked goroutines/connections on disconnect, fault trigger, or `Shutdown`.

## Tasks
1. Write failing unit tests for `sqllex`, `framing`, and `proxy` (RED).
2. Implement `internal/proxy/postgres/{sqllex,framing,proxy}.go` (GREEN).
3. Implement `cmd/pgproxy/{main.go,Dockerfile}` and wire `internal/sandbox/docker.go`.
4. Wire `internal/runner/runner.go`, `cmd/faultline/main.go` (`0.6.0-phase6`), and add `configs/examples/{commit-ack-dropped,before-commit-dropped}.yaml`.
5. Add `.github/workflows/phase6-e2e.yml` testing `psycopg` v3 + `asyncpg` compatibility, Protocol 3.2 cancel/pipeline, `C06` (`buggy-commit` FAIL vs `correct` PASS for both `kill_application` and `close_connection`), `C05` rollback check, `:19002` isolation, and zero leaked Docker resources.
6. Verify locally + CI green, run independent Phase 6 code review, resolve findings, update docs, and stop at milestone boundary.
