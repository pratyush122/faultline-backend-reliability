# Deterministic Multi-Session PostgreSQL Interleaving (`pgproxy`)

Faultline's PostgreSQL wire proxy (`pgproxy`) includes an optional deterministic multi-session interleaving gate ("PgLoom-lite") for reproducing concurrency bugs such as lost updates, write skew, and check-then-act races across 2 to 4 concurrent client sessions.

When no interleave plan is configured, the gate is a single atomic pointer check (`nil`) with zero lock overhead and unchanged proxy behavior.

## Architecture

1. **Session slot registration:** Each client connection dialing `pgproxy` while a plan is armed receives the lowest free slot index in `[0, sessions)`. Extra connections (for example health checks) do not consume slots and pass through unblocked.
2. **Statement classification & filtering:** Client simple queries (`'Q'`) and extended-protocol executions (`'E'`) are classified with the PostgreSQL lexical classifier (`sqllex.go`) and optionally filtered by `match_kinds` (`read`, `write`, `begin`, `commit`, `rollback`) and case-insensitive `match_sql_contains`. Raw SQL text is inspected only in memory and never stored, logged, or returned in events or status responses.
3. **Wire-level turn barrier:** When a matching statement arrives out of schedule order, `InterleaveController` parks the client pump goroutine on a close-and-replace broadcast channel with a bounded `barrier_timeout` (`default 5s`, `max 30s`).
4. **Completion-gated handoff:** Inside `pgproxy`, the active turn stays held until upstream PostgreSQL acknowledges the statement (`ReadyForQuery` for simple query `'Q'`, or `CommandComplete` / `ErrorResponse` / `EmptyQueryResponse` / `PortalSuspended` / `ReadyForQuery` for extended query `'E'`). This guarantees strict execution ordering across separate TCP sockets even on fast loopback links.
5. **Deadlock freedom:** Waiting sessions wake immediately on:
   - turn completion by the active session,
   - sibling session disconnect (slot unregistration wakes all waiters),
   - plan reset or replacement (`generation` bump),
   - client context cancellation or proxy shutdown,
   - bounded `barrier_timeout` expiry (`fail_on_timeout: false` releases safely; `fail_on_timeout: true` closes the client socket cleanly).

## Example: Serial vs. Lost-Update Interleaving

Given two sessions that each run `SELECT balance FROM accounts WHERE id = 1` followed by `UPDATE accounts SET balance = <balance - 10> WHERE id = 1` starting from balance `100`:

| Schedule | Execution Order | Final Balance | Outcome |
| --- | --- | --- | --- |
| `[0, 0, 1, 1]` | `s0 READ -> s0 WRITE(90) -> s1 READ(90) -> s1 WRITE(80)` | `80` | Serial baseline |
| `[0, 1, 0, 1]` | `s0 READ(100) -> s1 READ(100) -> s0 WRITE(90) -> s1 WRITE(90)` | `90` | Deterministic lost update |

`GenerateSchedules(2, 2, maxSchedules)` enumerates all 6 lexicographical 2x2 schedules:

```text
[0, 0, 1, 1]
[0, 1, 0, 1]
[0, 1, 1, 0]
[1, 0, 0, 1]
[1, 0, 1, 0]
[1, 1, 0, 0]
```

`maxSchedules` caps output so larger session/step counts cannot trigger combinatorial explosion.

## CLI Flag

Pass a strict JSON `InterleavePlan` at startup (unknown fields and trailing JSON are rejected):

```bash
pgproxy \
  -listen :5432 \
  -control :19002 \
  -upstream postgres:5432 \
  -interleave-plan '{"id":"lost-update-2x2","sessions":2,"match_kinds":["read","write"],"schedule":[0,1,0,1],"barrier_timeout":"5s","fail_on_timeout":false}'
```

## Control API

All interleaving endpoints sit on the management control server (`:19002`) behind the existing constant-time `Authorization: Bearer <FAULTLINE_CONTROL_TOKEN>` middleware. Request bodies use `DisallowUnknownFields`, a 64 KiB cap, and trailing-data rejection.

| Endpoint | Method | Description |
| --- | --- | --- |
| `/interleave/plan` | `POST` | Validates and arms a new `InterleavePlan` (empty/`nil` body returns `400`). |
| `/interleave/reset` | `POST` | Resets execution progress for the active plan (empty/`nil` body), or validates and installs `{"plan": {...}}` (`{"plan": null}` disarms). |
| `/interleave/status` | `GET` | Returns `armed`, redacted `plan` (`match_sql_contains` masked as `[REDACTED]`), `next_step`, `executed`, `timed_out`, `completed`, and `registered_sessions`. |

Example:

```bash
curl -sS -X POST "http://127.0.0.1:19002/interleave/plan" \
  -H "Authorization: Bearer ${FAULTLINE_CONTROL_TOKEN}" \
  -H "Content-Type: application/json" \
  -d '{
    "id": "lost-update-interleaved",
    "sessions": 2,
    "match_kinds": ["read", "write"],
    "match_sql_contains": "accounts",
    "schedule": [0, 1, 0, 1],
    "barrier_timeout": "5s",
    "fail_on_timeout": false
  }'
```

## Emitted Events (Redacted)

| Event | Fields |
| --- | --- |
| `interleave_plan_armed` | `plan_id`, `sessions`, `schedule_len`, `fail_on_timeout` |
| `interleave_barrier_hit` | `conn_id`, `plan_id`, `slot`, `step`, `kind` |
| `interleave_released` | `conn_id`, `plan_id`, `slot`, `step`, `kind`, optional `reason` (`peer_disconnected` / `plan_reset`) |
| `interleave_schedule_completed` | `conn_id`, `plan_id`, `slot`, `step`, `kind`, `steps_executed` |
| `interleave_timeout` | `conn_id`, `plan_id`, `slot`, `step`, `kind`, `fail_on_timeout` |

No raw SQL statements, literals, `match_sql_contains` filters, passwords, or CancelRequest secret keys are ever emitted.

## Bounds & Safety Limits

- `sessions`: `2..4`
- `schedule`: `1..64` entries, each in `[0, sessions)`
- `match_kinds`: subset of `"read"`, `"write"`, `"begin"`, `"commit"`, `"rollback"` (empty matches all five)
- `barrier_timeout`: `(0, 30s]` (default `5s`)
- `id`: `<= 128` bytes; `match_sql_contains`: `<= 256` bytes

## Comparison with PgLoom

| Capability | PgLoom (`Voskan/pgloom`) | Faultline `pgproxy` interleaving gate |
| --- | --- | --- |
| Goal | Systematic PostgreSQL wire-protocol interleaving exploration | Lightweight deterministic schedule replay ("PgLoom-lite") |
| Schedule discovery | Dedicated exploration engine across protocol states | Deterministic bounded lexicographical enumeration (`GenerateSchedules`) |
| Session scope | PostgreSQL sessions only | 2..4 PostgreSQL sessions inside Faultline's sandbox |
| HTTP/payment fault proxy, crashes, deploy shutdown, replay/minimization, ledger invariants | No | Yes (Faultline platform) |

Use PgLoom when you need deep systematic exploration of PostgreSQL transaction interleavings; use Faultline's `pgproxy` interleaving gate when you want reproducible schedule replay wired into end-to-end backend reliability tests and cross-system data invariants.

Copyright 2026 Pratyush Mishra.
