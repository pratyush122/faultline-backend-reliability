"""Real PostgreSQL 18 / Protocol 3.2 compatibility tests for pgproxy (psycopg v3 + asyncpg)."""

from __future__ import annotations

import asyncio
import json
import os
import threading
import time
import urllib.request

import asyncpg
import psycopg


DIRECT_DSN = os.environ["DIRECT_PG_DSN"]
PROXY_DSN = os.environ["PROXY_PG_DSN"]
PROXY_CTRL = os.environ["PROXY_CTRL_URL"].rstrip("/")
PROXY_TOKEN = os.environ["PROXY_CTRL_TOKEN"]
C06_PROXY_DSN = os.environ["C06_PROXY_DSN"]


def _ctrl_get(path: str) -> dict | list:
    req = urllib.request.Request(
        f"{PROXY_CTRL}{path}",
        headers={"Authorization": f"Bearer {PROXY_TOKEN}"},
    )
    with urllib.request.urlopen(req, timeout=5) as resp:
        return json.loads(resp.read().decode("utf-8"))


def _setup_schema() -> None:
    with psycopg.connect(DIRECT_DSN, autocommit=True) as conn:
        conn.execute("DROP TABLE IF EXISTS pgproxy_compat")
        conn.execute("CREATE TABLE pgproxy_compat (id TEXT PRIMARY KEY, note TEXT NOT NULL)")


def run_psycopg_tests() -> None:
    # 1. Explicit tx + savepoint rollback + comments/literals containing COMMIT.
    with psycopg.connect(PROXY_DSN, autocommit=False) as conn:
        with conn.transaction():
            conn.execute("SELECT 'COMMIT'; /* nested /* COMMIT */ comment */")
            conn.execute("INSERT INTO pgproxy_compat (id, note) VALUES (%s, %s)", ("p1", "initial"), prepare=True)
            try:
                with conn.transaction():
                    conn.execute("INSERT INTO pgproxy_compat (id, note) VALUES (%s, %s)", ("p-sp", "rolled-back"))
                    raise RuntimeError("force savepoint rollback")
            except RuntimeError:
                pass

    # 2. Extended-query pipelining + intentional error resync.
    with psycopg.connect(PROXY_DSN, autocommit=False) as conn:
        with conn.pipeline():
            conn.execute("INSERT INTO pgproxy_compat (id, note) VALUES (%s, %s)", ("pipe-1", "a"))
            conn.execute("INSERT INTO pgproxy_compat (id, note) VALUES (%s, %s)", ("pipe-2", "b"))
        conn.commit()

        # Deliberate error inside pipeline followed by fresh commit.
        try:
            with conn.pipeline():
                conn.execute("INSERT INTO nonexistent_table_xyz VALUES (1)")
        except psycopg.Error:
            pass
        conn.rollback()
        with conn.transaction():
            conn.execute("INSERT INTO pgproxy_compat (id, note) VALUES (%s, %s)", ("pipe-3", "after-err"))

    # 3. Protocol 3.2 CancelRequest via conn.cancel() on a real PG 18 backend.
    with psycopg.connect(PROXY_DSN, autocommit=True) as conn:
        def _cancel_soon() -> None:
            time.sleep(0.4)
            conn.cancel()

        t = threading.Thread(target=_cancel_soon, daemon=True)
        t.start()
        cancelled = False
        try:
            conn.execute("SELECT pg_sleep(5)")
        except psycopg.errors.QueryCanceled:
            cancelled = True
        t.join(timeout=3)
        assert cancelled, "expected real PG 18 QueryCanceled via pgproxy CancelRequest forwarding"

    # Verify DB state directly (bypassing proxy).
    with psycopg.connect(DIRECT_DSN, autocommit=True) as conn:
        ids = {row[0] for row in conn.execute("SELECT id FROM pgproxy_compat").fetchall()}
    assert ids == {"p1", "pipe-1", "pipe-2", "pipe-3"}, f"unexpected psycopg rows: {ids}"

    # Verify secrets/passwords and CancelRequest secret key never appeared in proxy events.
    events = _ctrl_get("/events")
    events_json = json.dumps(events)
    assert "super_pw_check" not in events_json and "password" not in events_json.lower(), events_json
    proto_versions = sorted({e.get("payload", {}).get("protocol_version") for e in events if e.get("type") == "connection_opened"})
    key_lens = sorted({e.get("payload", {}).get("key_bytes") for e in events if e.get("type") == "backend_key_received"})
    assert key_lens and all(isinstance(k, int) and k >= 4 for k in key_lens), f"expected integer key_bytes in events, got {key_lens!r}"
    stats = _ctrl_get("/stats")
    assert stats["cancel_requests"] >= 1, f"expected cancel_requests >= 1, got {stats}"
    assert stats["commits_observed"] == 3, f"expected commits_observed == 3, got {stats}"
    assert stats["rollbacks_seen"] == 1, f"expected rollbacks_seen == 1 (savepoint must not count), got {stats}"
    print(f"PASS psycopg v3 compat (proto={proto_versions}, key_lens={key_lens}, stats={stats})")


async def run_asyncpg_tests() -> None:
    # 1. Transparent prepared statements + transactions through proxy.
    conn = await asyncpg.connect(PROXY_DSN)
    try:
        stmt = await conn.prepare("INSERT INTO pgproxy_compat (id, note) VALUES ($1, $2)")
        async with conn.transaction():
            await stmt.fetch("apg-1", "from-asyncpg")
            await conn.fetchval("SELECT 'BEGIN; COMMIT;'")
        row = await conn.fetchrow("SELECT id, note FROM pgproxy_compat WHERE id = $1", "apg-1")
        assert row is not None and row["note"] == "from-asyncpg", f"unexpected asyncpg row: {row}"
    finally:
        await conn.close()

    # 2. C06 after_commit_before_ack through asyncpg: proxy drops COMMIT ack AFTER PG 18 commits!
    c06_conn = await asyncpg.connect(C06_PROXY_DSN)
    dropped = False
    try:
        try:
            async with c06_conn.transaction():
                await c06_conn.execute("INSERT INTO pgproxy_compat (id, note) VALUES ($1, $2)", "apg-c06", "survived")
        except (asyncpg.PostgresError, OSError, ConnectionError, asyncio.TimeoutError):
            dropped = True
    finally:
        if not c06_conn.is_closed():
            await c06_conn.close()
    assert dropped, "expected asyncpg transaction exit to fail when C06 suppresses COMMIT ack"

    # Independent direct DB verification proves PG 18 actually committed apg-c06!
    direct = await asyncpg.connect(DIRECT_DSN)
    try:
        persisted = await direct.fetchval("SELECT note FROM pgproxy_compat WHERE id = $1", "apg-c06")
    finally:
        await direct.close()
    assert persisted == "survived", f"expected C06 committed row to survive in PG 18, got {persisted!r}"
    print("PASS asyncpg compat + C06 commit-ack suppression verified against PG 18")


def main() -> None:
    _setup_schema()
    run_psycopg_tests()
    asyncio.run(run_asyncpg_tests())


if __name__ == "__main__":
    main()
