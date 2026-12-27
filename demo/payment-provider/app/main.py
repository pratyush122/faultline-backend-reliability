from __future__ import annotations

import hashlib
import json
import os
import time
import uuid
from contextlib import asynccontextmanager
from pathlib import Path
from typing import Any

import psycopg
from fastapi import FastAPI, Header, HTTPException, Query, Response
from psycopg.rows import dict_row
from psycopg_pool import ConnectionPool
from pydantic import BaseModel, Field, field_validator

SERVICE_VERSION = "0.1.0"
MIGRATION_PATH = Path(__file__).resolve().parent.parent / "migrations" / "001_init.sql"
MAX_SIMULATED_DELAY_MS = 5000


def env_bool(name: str, default: bool = False) -> bool:
    raw = os.getenv(name)
    if raw is None:
        return default
    return raw.strip().lower() in {"1", "true", "yes", "on"}


def canonical_hash(payload: dict[str, Any]) -> str:
    encoded = json.dumps(payload, sort_keys=True, separators=(",", ":")).encode("utf-8")
    return hashlib.sha256(encoded).hexdigest()


class ChargeRequest(BaseModel):
    reference_id: str | None = Field(default=None, max_length=128)
    customer_id: str = Field(min_length=1, max_length=128)
    amount_minor: int = Field(gt=0, le=100_000_000_000)
    currency: str = Field(min_length=3, max_length=3)

    @field_validator("currency")
    @classmethod
    def normalize_currency(cls, value: str) -> str:
        upper = value.strip().upper()
        if len(upper) != 3 or not upper.isalpha():
            raise ValueError("currency must be a 3-letter ISO code")
        return upper


class RefundRequest(BaseModel):
    charge_id: uuid.UUID
    amount_minor: int = Field(gt=0, le=100_000_000_000)


DATABASE_URL = os.getenv(
    "PAYMENT_DATABASE_URL",
    "postgresql://payment_app:payment_local_dev_only@127.0.0.1:5432/payment_db",
)
DEMO_MODE = env_bool("FAULTLINE_DEMO_MODE", False)

pool: ConnectionPool | None = None


def get_pool() -> ConnectionPool:
    if pool is None:
        raise HTTPException(status_code=503, detail="database pool not initialized")
    return pool


def run_migrations(conn_pool: ConnectionPool) -> None:
    sql = MIGRATION_PATH.read_text(encoding="utf-8")
    with conn_pool.connection() as conn:
        with conn.transaction():
            conn.execute("SELECT pg_advisory_xact_lock(7421002)")
            conn.execute(sql)


def serialize_row(row: dict[str, Any]) -> dict[str, Any]:
    out = dict(row)
    for k, v in out.items():
        if isinstance(v, uuid.UUID):
            out[k] = str(v)
        elif hasattr(v, "isoformat"):
            out[k] = v.isoformat()
    return out


@asynccontextmanager
async def lifespan(_: FastAPI):
    global pool
    pool = ConnectionPool(conninfo=DATABASE_URL, min_size=1, max_size=10, open=True, kwargs={"row_factory": dict_row})
    run_migrations(pool)
    try:
        yield
    finally:
        pool.close()
        pool = None


app = FastAPI(title="Faultline Fake Payment Provider", version=SERVICE_VERSION, lifespan=lifespan)


@app.get("/health")
def health() -> dict[str, str]:
    return {"status": "ok"}


@app.get("/ready")
def ready() -> dict[str, str]:
    try:
        with get_pool().connection() as conn:
            conn.execute("SELECT 1").fetchone()
    except psycopg.Error as exc:
        raise HTTPException(status_code=503, detail=f"database unavailable: {type(exc).__name__}") from exc
    return {"status": "ready"}


@app.get("/version")
def version() -> dict[str, str]:
    return {"service": "payment-provider", "version": SERVICE_VERSION, "db_driver": f"psycopg-{psycopg.__version__}"}


@app.post("/charges")
def create_charge(
    req: ChargeRequest,
    response: Response,
    idempotency_key: str | None = Header(default=None, alias="Idempotency-Key"),
    fake_behavior: str | None = Header(default=None, alias="X-Fake-Behavior"),
) -> dict[str, Any]:
    if not idempotency_key or not idempotency_key.strip():
        raise HTTPException(status_code=400, detail="Idempotency-Key header is required")
    key = idempotency_key.strip()
    if len(key) > 256:
        raise HTTPException(status_code=400, detail="Idempotency-Key exceeds maximum length of 256")

    behavior = (fake_behavior or "").strip().lower() if DEMO_MODE else ""
    if behavior == "rate_limit":
        raise HTTPException(status_code=429, detail="provider rate limit exceeded")
    if behavior == "outage":
        raise HTTPException(status_code=503, detail="provider temporarily unavailable")
    if behavior.startswith("slow:"):
        raw_ms = behavior.split(":", 1)[1]
        try:
            delay_ms = int(raw_ms)
        except ValueError as exc:
            raise HTTPException(status_code=400, detail="invalid slow delay value") from exc
        if delay_ms < 0 or delay_ms > MAX_SIMULATED_DELAY_MS:
            raise HTTPException(status_code=400, detail=f"slow delay must be between 0 and {MAX_SIMULATED_DELAY_MS}ms")
        time.sleep(delay_ms / 1000.0)

    status = "declined" if behavior == "decline" else "succeeded"
    payload_hash = canonical_hash(req.model_dump())

    with get_pool().connection() as conn:
        with conn.transaction():
            inserted = conn.execute(
                """
                INSERT INTO charges (id, idempotency_key, payload_hash, reference_id, customer_id, amount_minor, currency, status)
                VALUES (%s, %s, %s, %s, %s, %s, %s, %s)
                ON CONFLICT (idempotency_key) DO NOTHING
                RETURNING id, idempotency_key, reference_id, customer_id, amount_minor, currency, status, created_at
                """,
                (
                    uuid.uuid4(),
                    key,
                    payload_hash,
                    req.reference_id,
                    req.customer_id,
                    req.amount_minor,
                    req.currency,
                    status,
                ),
            ).fetchone()

            if inserted is not None:
                body = serialize_row(inserted)
                if status == "declined":
                    response.status_code = 402
                else:
                    response.status_code = 201
                return body

            existing = conn.execute(
                """
                SELECT id, idempotency_key, payload_hash, reference_id, customer_id, amount_minor, currency, status, created_at
                FROM charges
                WHERE idempotency_key = %s
                """,
                (key,),
            ).fetchone()

    if existing is None:
        raise HTTPException(status_code=500, detail="failed to load existing charge")
    if existing["payload_hash"] != payload_hash:
        raise HTTPException(status_code=409, detail="Idempotency-Key reused with different charge payload")

    existing.pop("payload_hash", None)
    response.headers["X-Idempotent-Replay"] = "true"
    response.status_code = 402 if existing["status"] == "declined" else 200
    return serialize_row(existing)


@app.get("/charges/{charge_id}")
def get_charge(charge_id: uuid.UUID) -> dict[str, Any]:
    with get_pool().connection() as conn:
        row = conn.execute(
            """
            SELECT id, idempotency_key, reference_id, customer_id, amount_minor, currency, status, created_at
            FROM charges WHERE id = %s
            """,
            (charge_id,),
        ).fetchone()
    if row is None:
        raise HTTPException(status_code=404, detail="charge not found")
    return serialize_row(row)


@app.get("/charges")
def list_charges(
    idempotency_key: str | None = Query(default=None),
    reference_id: str | None = Query(default=None),
    customer_id: str | None = Query(default=None),
) -> list[dict[str, Any]]:
    clauses: list[str] = []
    params: list[Any] = []
    if idempotency_key is not None:
        clauses.append("idempotency_key = %s")
        params.append(idempotency_key)
    if reference_id is not None:
        clauses.append("reference_id = %s")
        params.append(reference_id)
    if customer_id is not None:
        clauses.append("customer_id = %s")
        params.append(customer_id)

    sql = "SELECT id, idempotency_key, reference_id, customer_id, amount_minor, currency, status, created_at FROM charges"
    if clauses:
        sql += " WHERE " + " AND ".join(clauses)
    sql += " ORDER BY created_at ASC"

    with get_pool().connection() as conn:
        rows = conn.execute(sql, params).fetchall()
    return [serialize_row(r) for r in rows]


@app.post("/refunds")
def create_refund(
    req: RefundRequest,
    response: Response,
    idempotency_key: str | None = Header(default=None, alias="Idempotency-Key"),
) -> dict[str, Any]:
    if not idempotency_key or not idempotency_key.strip():
        raise HTTPException(status_code=400, detail="Idempotency-Key header is required")
    key = idempotency_key.strip()
    if len(key) > 256:
        raise HTTPException(status_code=400, detail="Idempotency-Key exceeds maximum length of 256")

    with get_pool().connection() as conn:
        with conn.transaction():
            # Lock the parent charge row first so concurrent duplicate refund keys serialize cleanly.
            charge = conn.execute(
                "SELECT id, amount_minor, status FROM charges WHERE id = %s FOR UPDATE",
                (req.charge_id,),
            ).fetchone()
            if charge is None:
                raise HTTPException(status_code=404, detail="charge not found")

            existing = conn.execute(
                "SELECT id, charge_id, idempotency_key, amount_minor, status, created_at FROM refunds WHERE idempotency_key = %s",
                (key,),
            ).fetchone()
            if existing is not None:
                if existing["charge_id"] != req.charge_id or existing["amount_minor"] != req.amount_minor:
                    raise HTTPException(status_code=409, detail="Idempotency-Key reused with different refund payload")
                response.headers["X-Idempotent-Replay"] = "true"
                response.status_code = 200
                return serialize_row(existing)

            if charge["status"] != "succeeded":
                raise HTTPException(status_code=422, detail="cannot refund a non-succeeded charge")

            refunded_row = conn.execute(
                "SELECT COALESCE(SUM(amount_minor), 0) AS total FROM refunds WHERE charge_id = %s",
                (req.charge_id,),
            ).fetchone()
            refunded_total = int(refunded_row["total"]) if refunded_row else 0
            if refunded_total + req.amount_minor > int(charge["amount_minor"]):
                raise HTTPException(status_code=422, detail="refund total exceeds captured amount")

            inserted = conn.execute(
                """
                INSERT INTO refunds (id, charge_id, idempotency_key, amount_minor, status)
                VALUES (%s, %s, %s, %s, 'succeeded')
                RETURNING id, charge_id, idempotency_key, amount_minor, status, created_at
                """,
                (uuid.uuid4(), req.charge_id, key, req.amount_minor),
            ).fetchone()

    response.status_code = 201
    return serialize_row(inserted)


@app.post("/admin/reset")
def admin_reset() -> dict[str, str]:
    if not DEMO_MODE:
        raise HTTPException(status_code=403, detail="admin reset disabled outside demo mode")
    with get_pool().connection() as conn:
        with conn.transaction():
            conn.execute("TRUNCATE TABLE refunds, charges")
    return {"status": "reset"}
