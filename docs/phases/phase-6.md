# Phase 6 — PostgreSQL 18 / Protocol 3.2 Wire Proxy

## Scope

- `internal/proxy/postgres/sqllex.go`: PostgreSQL SQL lexer and statement classifier handling single-quoted strings (`''`), `E'...'` escape strings, double-quoted identifiers, dollar-quoted strings (`$$...$$`, `$tag$...$tag$`), `--` line comments, nested `/* ... */` block comments, semicolon multi-statement splitting, and `ROLLBACK TO [SAVEPOINT]` (distinguished from transaction `ROLLBACK`).
- `internal/proxy/postgres/framing.go`: Strict bounded wire frame readers (`DefaultMaxStartupBytes = 10 KiB`, `DefaultMaxMessageBytes = 16 MiB`) using `bufio.Reader` + `io.ReadFull` to handle fragmented TCP reads and pipelined combined packets safely before `pgproto3` decoding.
- `internal/proxy/postgres/proxy.go`: Protocol 3.0 & 3.2 wire proxy (`StartupMessage`, `NegotiateProtocolVersion`, `BackendKeyData` up to 256-byte secret keys, `CancelRequest` verbatim forward with redacted metadata, `SSLRequest`/`GSSEncRequest` → `'N'`, pass-through auth without logging secrets, `syncEpoch`-tagged FIFO pipeline tracking for Simple & Extended Query flows with `ErrorResponse` resync, explicit fail-closed rejection of `COPY` and `FunctionCall`, `/arm` & `/disarm` startup gate, `hold_for_trigger` FIFO queue compatible with `internal/faults.Controller`, and constant-time Bearer-authenticated control API).
- `cmd/pgproxy/`: Static `FROM scratch` binary (UID `10001`), `-control-bind-mgmt` restricting `:19002` to the `mgmt` interface, `-start-disarmed`.
- `internal/sandbox/docker.go` & `internal/runner/runner.go` (`0.6.0-phase6`): Intercepts only target-app DB traffic through `postgres-proxy:5432` while keeping `CheckoutROURL`/`PaymentROURL` connected directly to `postgres:5432`; arms proxy strictly after startup migrations and `/ready`; merges events from both proxies.
- Example configs: `configs/examples/commit-ack-dropped.yaml` (`C06`) and `configs/examples/before-commit-dropped.yaml` (`C05`).
- `tests/protocol/test_pgproxy_compat.py` & `.github/workflows/phase6-e2e.yml`: Real `postgres:18-alpine` tests verifying `psycopg` v3 (prepared statements, pipelining, savepoints, Protocol 3.2 `CancelRequest`), `asyncpg` (prepared statements, transactions, `C06` commit survival), `C06` (`buggy-commit` `FAIL` vs `correct` `PASS` for `kill_application` and `close_connection`), `C05` rollback (`total_orders == 0`), `:19002` isolation, and zero leaked Docker resources.

## Known Limitations

- `COPY` (`CopyInResponse`/`CopyOutResponse`/`CopyBothResponse`) and legacy `FunctionCall` (`'F'`) fail closed explicitly with `unsupported_protocol_mode`.
- `SSLRequest` and `GSSEncRequest` are declined with `'N'` inside the isolated `internal: true` Docker network (TLS termination inside the proxy is deferred).
- Running both `payment_proxy` and `postgres_proxy` simultaneously in one scenario is not yet expressible in the single-fault v1 config schema.
