from __future__ import annotations

import hashlib
import json
import os
import signal
import time
import uuid
from contextlib import asynccontextmanager
from pathlib import Path
from typing import Any

import httpx
import psycopg
from fastapi import FastAPI, Header, HTTPException, Response
from psycopg.rows import dict_row
from psycopg_pool import ConnectionPool
from pydantic import BaseModel, Field, field_validator

SERVICE_VERSION = "0.1.0"
MIGRATION_PATH = Path(__file__).resolve().parent.parent / "migrations" / "001_init.sql"

VALID_VARIANTS = {
    "correct",
    "buggy-payment",
    "buggy-idempotency",
    "buggy-key-conflict",
    "buggy-race",
    "buggy-inventory",
    "buggy-retry",
    "buggy-shutdown",
    "buggy-commit",
}


def env_bool(name: str, default: bool = False) -> bool:
    raw = os.getenv(name)
    if raw is None:
        return default
    return raw.strip().lower() in {"1", "true", "yes", "on"}


def canonical_hash(payload: dict[str, Any]) -> str:
    encoded = json.dumps(payload, sort_keys=True, separators=(",", ":")).encode("utf-8")
    return hashlib.sha256(encoded).hexdigest()


def serialize_row(row: dict[str, Any]) -> dict[str, Any]:
    out = dict(row)
    for k, v in out.items():
        if isinstance(v, uuid.UUID):
            out[k] = str(v)
        elif hasattr(v, "isoformat"):
            out[k] = v.isoformat()
    return out


class CheckoutRequest(BaseModel):
    customer_id: str = Field(min_length=1, max_length=128)
    product_id: str = Field(min_length=1, max_length=128)
    quantity: int = Field(gt=0, le=1000)
    amount_minor: int = Field(gt=0, le=100_000_000_000)
    currency: str = Field(min_length=3, max_length=3)

    @field_validator("currency")
    @classmethod
    def normalize_currency(cls, value: str) -> str:
        upper = value.strip().upper()
        if len(upper) != 3 or not upper.isalpha():
            raise ValueError("currency must be a 3-letter ISO code")
        return upper


DATABASE_URL = os.getenv(
    "DATABASE_URL",
    "postgresql://checkout_app:checkout_local_dev_only@127.0.0.1:5432/checkout_db",
)
PAYMENT_API_URL = os.getenv("PAYMENT_API_URL", "http://127.0.0.1:8001").rstrip("/")
CHECKOUT_VARIANT = os.getenv("CHECKOUT_VARIANT", "correct").strip().lower()
DEMO_MODE = env_bool("FAULTLINE_DEMO_MODE", False)
PAYMENT_TIMEOUT_SEC = float(os.getenv("PAYMENT_TIMEOUT_SEC", "5.0"))

if CHECKOUT_VARIANT not in VALID_VARIANTS:
    raise RuntimeError(f"unsupported CHECKOUT_VARIANT={CHECKOUT_VARIANT!r}; expected one of {sorted(VALID_VARIANTS)}")

pool: ConnectionPool | None = None
http_client: httpx.Client | None = None


def get_pool() -> ConnectionPool:
    if pool is None:
        raise HTTPException(status_code=503, detail="database pool not initialized")
    return pool


def get_http() -> httpx.Client:
    if http_client is None:
        raise HTTPException(status_code=503, detail="payment client not initialized")
    return http_client


def run_migrations(conn_pool: ConnectionPool) -> None:
    sql = MIGRATION_PATH.read_text(encoding="utf-8")
    with conn_pool.connection() as conn:
        with conn.transaction():
            conn.execute("SELECT pg_advisory_xact_lock(7421001)")
            conn.execute(sql)


def _charge_provider(
    req: CheckoutRequest,
    provider_key: str,
    reference_id: str | None = None,
    fake_behavior: str | None = None,
) -> httpx.Response:
    headers = {"Idempotency-Key": provider_key}
    if DEMO_MODE and fake_behavior:
        headers["X-Fake-Behavior"] = fake_behavior
    body = {
        "reference_id": reference_id,
        "customer_id": req.customer_id,
        "amount_minor": req.amount_minor,
        "currency": req.currency,
    }
    return get_http().post(f"{PAYMENT_API_URL}/charges", json=body, headers=headers)


def _valid_charge_payload(obj: Any) -> bool:
    if not isinstance(obj, dict):
        return False
    status = obj.get("status")
    cid = obj.get("id")
    if status not in {"succeeded", "declined"} or not isinstance(cid, str):
        return False
    try:
        uuid.UUID(cid)
    except ValueError:
        return False
    return True


def _lookup_provider_charge(provider_key: str) -> dict[str, Any] | None:
    resp = get_http().get(f"{PAYMENT_API_URL}/charges", params={"idempotency_key": provider_key})
    if resp.status_code != 200:
        return None
    try:
        items = resp.json()
    except ValueError:
        return None
    if isinstance(items, list) and len(items) > 0 and _valid_charge_payload(items[0]):
        return items[0]
    return None


def _clear_lease_if_owned(conn_pool: ConnectionPool, idem_key: str, lease_until: Any, last_error: str) -> None:
    with conn_pool.connection() as conn:
        with conn.transaction():
            conn.execute(
                """
                UPDATE checkout_requests
                SET status = 'RECONCILIATION_REQUIRED', last_error = %s,
                    processing_lease_until = NULL, updated_at = now()
                WHERE idempotency_key = %s
                  AND status IN ('PAYMENT_PENDING', 'RECONCILIATION_REQUIRED')
                  AND processing_lease_until IS NOT DISTINCT FROM %s
                """,
                (last_error, idem_key, lease_until),
            )


def _reconcile_and_finish(
    conn_pool: ConnectionPool,
    idem_key: str,
    row: dict[str, Any],
    req: CheckoutRequest,
    response: Response,
    fake_behavior: str | None,
) -> dict[str, Any]:
    provider_key = row["provider_idempotency_key"]
    status = row["status"]
    charge_id = row["charge_id"]
    lease_until = row.get("processing_lease_until")

    if status in {"PAYMENT_PENDING", "RECONCILIATION_REQUIRED"}:
        # Step A: Check whether the provider already recorded the charge before charging again.
        existing_charge = None
        try:
            existing_charge = _lookup_provider_charge(provider_key)
        except httpx.HTTPError:
            existing_charge = None

        if existing_charge is None:
            try:
                pay_resp = _charge_provider(req, provider_key, reference_id=idem_key, fake_behavior=fake_behavior)
            except httpx.HTTPError as exc:
                _clear_lease_if_owned(conn_pool, idem_key, lease_until, type(exc).__name__)
                raise HTTPException(status_code=502, detail="payment outcome uncertain; retry safely") from exc

            if pay_resp.status_code == 402:
                _fail_payment_and_release_stock(conn_pool, idem_key, row["product_id"], row["quantity"])
                raise HTTPException(status_code=402, detail="payment declined")
            if pay_resp.status_code not in {200, 201}:
                _clear_lease_if_owned(conn_pool, idem_key, lease_until, f"http_{pay_resp.status_code}")
                raise HTTPException(status_code=502, detail="payment provider error; retry safely")
            try:
                existing_charge = pay_resp.json()
            except ValueError as exc:
                _clear_lease_if_owned(conn_pool, idem_key, lease_until, "invalid_json")
                raise HTTPException(status_code=502, detail="invalid payment provider response; retry safely") from exc
            if not _valid_charge_payload(existing_charge):
                _clear_lease_if_owned(conn_pool, idem_key, lease_until, "invalid_charge_payload")
                raise HTTPException(status_code=502, detail="invalid payment provider payload; retry safely")

        if existing_charge["status"] == "declined":
            _fail_payment_and_release_stock(conn_pool, idem_key, row["product_id"], row["quantity"])
            raise HTTPException(status_code=402, detail="payment declined")

        charge_id = uuid.UUID(existing_charge["id"])
        with conn_pool.connection() as conn:
            with conn.transaction():
                conn.execute(
                    """
                    UPDATE checkout_requests
                    SET status = 'PAYMENT_CONFIRMED', charge_id = %s, last_error = NULL, updated_at = now()
                    WHERE idempotency_key = %s AND status IN ('PAYMENT_PENDING', 'RECONCILIATION_REQUIRED')
                    """,
                    (charge_id, idem_key),
                )
        status = "PAYMENT_CONFIRMED"

    if status in {"PAYMENT_CONFIRMED", "RECOVERY_PENDING"}:
        with conn_pool.connection() as conn:
            with conn.transaction():
                locked = conn.execute(
                    "SELECT status, order_id, charge_id FROM checkout_requests WHERE idempotency_key = %s FOR UPDATE",
                    (idem_key,),
                ).fetchone()
                if locked is None:
                    raise HTTPException(status_code=500, detail="checkout request disappeared")
                if locked["status"] == "ORDER_COMPLETED" and locked["order_id"] is not None:
                    order_row = conn.execute("SELECT * FROM orders WHERE id = %s", (locked["order_id"],)).fetchone()
                    if order_row is None:
                        raise HTTPException(status_code=500, detail="completed order row missing")
                    response.headers["X-Idempotent-Replay"] = "true"
                    response.status_code = 200
                    return serialize_row(order_row)
                if locked["status"] not in {"PAYMENT_CONFIRMED", "RECOVERY_PENDING"}:
                    raise HTTPException(status_code=409, detail=f"checkout cannot complete from state: {locked['status']}")

                order_id = uuid.uuid4()
                order_row = conn.execute(
                    """
                    INSERT INTO orders (id, idempotency_key, customer_id, product_id, quantity, amount_minor, currency, charge_id, status)
                    VALUES (%s, %s, %s, %s, %s, %s, %s, %s, 'COMPLETED')
                    RETURNING *
                    """,
                    (
                        order_id,
                        idem_key,
                        req.customer_id,
                        req.product_id,
                        req.quantity,
                        req.amount_minor,
                        req.currency,
                        locked["charge_id"] or charge_id,
                    ),
                ).fetchone()
                conn.execute(
                    """
                    UPDATE checkout_requests
                    SET status = 'ORDER_COMPLETED', order_id = %s, processing_lease_until = NULL, updated_at = now()
                    WHERE idempotency_key = %s
                    """,
                    (order_id, idem_key),
                )
        response.status_code = 201
        return serialize_row(order_row)

    raise HTTPException(status_code=409, detail=f"checkout in unexpected state: {status}")


def _fail_payment_and_release_stock(conn_pool: ConnectionPool, idem_key: str, product_id: str, quantity: int) -> None:
    with conn_pool.connection() as conn:
        with conn.transaction():
            locked = conn.execute(
                "SELECT status, reserved_inventory FROM checkout_requests WHERE idempotency_key = %s FOR UPDATE",
                (idem_key,),
            ).fetchone()
            if locked is None or locked["status"] not in {"PAYMENT_PENDING", "RECONCILIATION_REQUIRED"}:
                return
            if locked["reserved_inventory"]:
                conn.execute(
                    "UPDATE inventory SET stock = stock + %s, updated_at = now() WHERE product_id = %s",
                    (quantity, product_id),
                )
            conn.execute(
                """
                UPDATE checkout_requests
                SET status = 'PAYMENT_FAILED', reserved_inventory = FALSE,
                    processing_lease_until = NULL, updated_at = now()
                WHERE idempotency_key = %s
                """,
                (idem_key,),
            )


def _handle_correct(
    req: CheckoutRequest,
    idem_key: str,
    response: Response,
    fake_behavior: str | None,
) -> dict[str, Any]:
    conn_pool = get_pool()
    payload_hash = canonical_hash(req.model_dump())
    provider_key = f"pay-{idem_key}"

    with conn_pool.connection() as conn:
        with conn.transaction():
            # Insert-first guarantees serialization even when two identical requests arrive
            # simultaneously with no pre-existing row (SELECT ... FOR UPDATE locks zero rows).
            inserted = conn.execute(
                """
                INSERT INTO checkout_requests (
                    idempotency_key, payload_hash, provider_idempotency_key, status,
                    customer_id, product_id, quantity, amount_minor, currency,
                    reserved_inventory, processing_lease_until
                )
                VALUES (%s, %s, %s, 'NEW', %s, %s, %s, %s, %s, FALSE, now() + interval '15 seconds')
                ON CONFLICT (idempotency_key) DO NOTHING
                RETURNING *
                """,
                (
                    idem_key,
                    payload_hash,
                    provider_key,
                    req.customer_id,
                    req.product_id,
                    req.quantity,
                    req.amount_minor,
                    req.currency,
                ),
            ).fetchone()

            if inserted is not None:
                inv_row = conn.execute(
                    """
                    SELECT unit_price_minor, currency, stock
                    FROM inventory
                    WHERE product_id = %s
                    FOR UPDATE
                    """,
                    (req.product_id,),
                ).fetchone()
                if inv_row is None:
                    raise HTTPException(status_code=404, detail="product not found")
                expected_amount = inv_row["unit_price_minor"] * req.quantity
                if req.amount_minor != expected_amount or req.currency != inv_row["currency"]:
                    raise HTTPException(status_code=422, detail="amount_minor or currency does not match catalog price")
                if inv_row["stock"] < req.quantity:
                    raise HTTPException(status_code=409, detail="insufficient inventory")
                conn.execute(
                    """
                    UPDATE inventory
                    SET stock = stock - %s, updated_at = now()
                    WHERE product_id = %s
                    """,
                    (req.quantity, req.product_id),
                )

                row = conn.execute(
                    """
                    UPDATE checkout_requests
                    SET status = 'PAYMENT_PENDING', reserved_inventory = TRUE, updated_at = now()
                    WHERE idempotency_key = %s
                    RETURNING *
                    """,
                    (idem_key,),
                ).fetchone()
            else:
                existing = conn.execute(
                    "SELECT * FROM checkout_requests WHERE idempotency_key = %s FOR UPDATE",
                    (idem_key,),
                ).fetchone()
                if existing is None:
                    raise HTTPException(status_code=409, detail="checkout state changed; retry")
                if existing["payload_hash"] != payload_hash:
                    raise HTTPException(status_code=409, detail="Idempotency-Key reused with different payload")
                if existing["status"] == "ORDER_COMPLETED" and existing["order_id"] is not None:
                    order_row = conn.execute("SELECT * FROM orders WHERE id = %s", (existing["order_id"],)).fetchone()
                    if order_row is None:
                        raise HTTPException(status_code=500, detail="completed order row missing")
                    response.headers["X-Idempotent-Replay"] = "true"
                    response.status_code = 200
                    return serialize_row(order_row)
                if existing["status"] == "PAYMENT_FAILED":
                    raise HTTPException(status_code=402, detail="payment declined")

                # Prevent simultaneous execution of the same in-flight checkout request.
                in_flight = conn.execute(
                    """
                    UPDATE checkout_requests
                    SET processing_lease_until = now() + interval '15 seconds', updated_at = now()
                    WHERE idempotency_key = %s
                      AND (processing_lease_until IS NULL OR processing_lease_until <= now())
                    RETURNING *
                    """,
                    (idem_key,),
                ).fetchone()
                if in_flight is None:
                    response.headers["Retry-After"] = "1"
                    raise HTTPException(status_code=409, detail="checkout already in progress")
                row = in_flight

    # External payment call and reconciliation run strictly OUTSIDE any DB transaction.
    return _reconcile_and_finish(conn_pool, idem_key, row, req, response, fake_behavior)


def _handle_buggy_payment(req: CheckoutRequest, idem_key: str, response: Response, fake_behavior: str | None) -> dict[str, Any]:
    # Defect: charges payment with a fresh random key BEFORE persisting recoverable state.
    pay_resp = _charge_provider(req, f"rand-{uuid.uuid4()}", reference_id=idem_key, fake_behavior=fake_behavior)
    if pay_resp.status_code not in {200, 201}:
        raise HTTPException(status_code=502, detail="payment failed")
    charge_id = uuid.UUID(pay_resp.json()["id"])

    with get_pool().connection() as conn:
        with conn.transaction():
            conn.execute(
                "UPDATE inventory SET stock = stock - %s, updated_at = now() WHERE product_id = %s AND stock >= %s",
                (req.quantity, req.product_id, req.quantity),
            )
            order = conn.execute(
                """
                INSERT INTO orders (id, idempotency_key, customer_id, product_id, quantity, amount_minor, currency, charge_id, status)
                VALUES (%s, %s, %s, %s, %s, %s, %s, %s, 'COMPLETED')
                RETURNING *
                """,
                (uuid.uuid4(), idem_key, req.customer_id, req.product_id, req.quantity, req.amount_minor, req.currency, charge_id),
            ).fetchone()
    response.status_code = 201
    return serialize_row(order)


def _handle_buggy_idempotency(req: CheckoutRequest, response: Response, fake_behavior: str | None) -> dict[str, Any]:
    # Defect: completely ignores caller Idempotency-Key header.
    return _handle_buggy_payment(req, f"ignored-{uuid.uuid4()}", response, fake_behavior)


def _handle_buggy_key_conflict(req: CheckoutRequest, idem_key: str, response: Response, fake_behavior: str | None) -> dict[str, Any]:
    # Defect: enforces key uniqueness, but skips payload fingerprinting on replay.
    with get_pool().connection() as conn:
        existing = conn.execute("SELECT * FROM orders WHERE idempotency_key = %s ORDER BY created_at ASC LIMIT 1", (idem_key,)).fetchone()
    if existing is not None:
        response.headers["X-Idempotent-Replay"] = "true"
        response.status_code = 200
        return serialize_row(existing)
    return _handle_buggy_payment(req, idem_key, response, fake_behavior)


def _handle_buggy_race(req: CheckoutRequest, idem_key: str, response: Response, fake_behavior: str | None) -> dict[str, Any]:
    # Defect: non-atomic check-then-insert without unique protection or row lock.
    with get_pool().connection() as conn:
        existing = conn.execute("SELECT * FROM orders WHERE idempotency_key = %s LIMIT 1", (idem_key,)).fetchone()
    if existing is not None:
        response.status_code = 200
        return serialize_row(existing)
    time.sleep(0.05)  # Widens race window for concurrent duplicate tests.
    return _handle_buggy_payment(req, idem_key, response, fake_behavior)


def _handle_buggy_inventory(req: CheckoutRequest, idem_key: str, response: Response, fake_behavior: str | None) -> dict[str, Any]:
    # Defect: reads stock in Python, sleeps/calls payment, then overwrites stock blindly.
    with get_pool().connection() as conn:
        inv = conn.execute("SELECT stock FROM inventory WHERE product_id = %s", (req.product_id,)).fetchone()
    if inv is None or int(inv["stock"]) < req.quantity:
        raise HTTPException(status_code=409, detail="insufficient inventory")
    observed_stock = int(inv["stock"])
    time.sleep(0.05)
    pay_resp = _charge_provider(req, f"inv-{uuid.uuid4()}", reference_id=idem_key, fake_behavior=fake_behavior)
    if pay_resp.status_code not in {200, 201}:
        raise HTTPException(status_code=502, detail="payment failed")
    charge_id = uuid.UUID(pay_resp.json()["id"])

    with get_pool().connection() as conn:
        with conn.transaction():
            conn.execute(
                "UPDATE inventory SET stock = %s, updated_at = now() WHERE product_id = %s",
                (observed_stock - req.quantity, req.product_id),
            )
            order = conn.execute(
                """
                INSERT INTO orders (id, idempotency_key, customer_id, product_id, quantity, amount_minor, currency, charge_id, status)
                VALUES (%s, %s, %s, %s, %s, %s, %s, %s, 'COMPLETED')
                RETURNING *
                """,
                (uuid.uuid4(), idem_key, req.customer_id, req.product_id, req.quantity, req.amount_minor, req.currency, charge_id),
            ).fetchone()
    response.status_code = 201
    return serialize_row(order)


def _handle_buggy_retry(req: CheckoutRequest, idem_key: str, response: Response, fake_behavior: str | None) -> dict[str, Any]:
    # Defect: retries payment with a brand-new idempotency key on transient failure/timeout.
    last_resp = None
    for attempt in range(2):
        key = f"retry-{attempt}-{uuid.uuid4()}"
        last_resp = _charge_provider(req, key, reference_id=idem_key, fake_behavior=fake_behavior)
        if last_resp.status_code in {200, 201} and attempt == 1:
            break
    if last_resp is None or last_resp.status_code not in {200, 201}:
        raise HTTPException(status_code=502, detail="payment failed after retry")
    charge_id = uuid.UUID(last_resp.json()["id"])
    with get_pool().connection() as conn:
        with conn.transaction():
            conn.execute(
                "UPDATE inventory SET stock = stock - %s, updated_at = now() WHERE product_id = %s AND stock >= %s",
                (req.quantity, req.product_id, req.quantity),
            )
            order = conn.execute(
                """
                INSERT INTO orders (id, idempotency_key, customer_id, product_id, quantity, amount_minor, currency, charge_id, status)
                VALUES (%s, %s, %s, %s, %s, %s, %s, %s, 'COMPLETED')
                RETURNING *
                """,
                (uuid.uuid4(), idem_key, req.customer_id, req.product_id, req.quantity, req.amount_minor, req.currency, charge_id),
            ).fetchone()
    response.status_code = 201
    return serialize_row(order)


def _handle_buggy_commit(
    req: CheckoutRequest,
    idem_key: str,
    response: Response,
    fake_behavior: str | None,
    simulate_post_commit_error: bool,
) -> dict[str, Any]:
    # Defect: commits order first, and on post-commit ambiguity/error blindly re-charges & re-inserts.
    pay_resp = _charge_provider(req, f"commit-{uuid.uuid4()}", reference_id=idem_key, fake_behavior=fake_behavior)
    if pay_resp.status_code not in {200, 201}:
        raise HTTPException(status_code=502, detail="payment failed")
    charge_id = uuid.UUID(pay_resp.json()["id"])

    with get_pool().connection() as conn:
        with conn.transaction():
            conn.execute(
                "UPDATE inventory SET stock = stock - %s, updated_at = now() WHERE product_id = %s AND stock >= %s",
                (req.quantity, req.product_id, req.quantity),
            )
            order = conn.execute(
                """
                INSERT INTO orders (id, idempotency_key, customer_id, product_id, quantity, amount_minor, currency, charge_id, status)
                VALUES (%s, %s, %s, %s, %s, %s, %s, %s, 'COMPLETED')
                RETURNING *
                """,
                (uuid.uuid4(), idem_key, req.customer_id, req.product_id, req.quantity, req.amount_minor, req.currency, charge_id),
            ).fetchone()

    if DEMO_MODE and simulate_post_commit_error:
        # Simulate app failing to see commit ack and naively executing checkout again.
        return _handle_buggy_payment(req, idem_key, response, fake_behavior)

    response.status_code = 201
    return serialize_row(order)


@asynccontextmanager
async def lifespan(_: FastAPI):
    global pool, http_client
    pool = ConnectionPool(conninfo=DATABASE_URL, min_size=1, max_size=12, open=True, kwargs={"row_factory": dict_row})
    http_client = httpx.Client(timeout=PAYMENT_TIMEOUT_SEC)
    run_migrations(pool)
    if CHECKOUT_VARIANT in {"correct", "buggy-shutdown"} and env_bool("SINGLE_INSTANCE_RECOVERY", DEMO_MODE):
        # Single-instance demo optimization: clear stale leases immediately after process restart.
        # Multi-instance deployments rely on lease expiration instead.
        with pool.connection() as conn:
            with conn.transaction():
                conn.execute(
                    """
                    UPDATE checkout_requests
                    SET processing_lease_until = NULL
                    WHERE status IN ('PAYMENT_PENDING', 'RECONCILIATION_REQUIRED', 'PAYMENT_CONFIRMED', 'RECOVERY_PENDING')
                    """
                )
    if CHECKOUT_VARIANT == "buggy-shutdown":
        # Defect: immediately hard-exits on SIGTERM without draining active requests.
        signal.signal(signal.SIGTERM, lambda _sig, _frame: os._exit(1))
    try:
        yield
    finally:
        http_client.close()
        http_client = None
        pool.close()
        pool = None


app = FastAPI(title=f"Faultline Demo Checkout ({CHECKOUT_VARIANT})", version=SERVICE_VERSION, lifespan=lifespan)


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
    return {
        "service": "checkout",
        "variant": CHECKOUT_VARIANT,
        "version": SERVICE_VERSION,
        "db_driver": f"psycopg-{psycopg.__version__}",
    }


@app.post("/checkout")
def checkout(
    req: CheckoutRequest,
    response: Response,
    idempotency_key: str | None = Header(default=None, alias="Idempotency-Key"),
    fake_behavior: str | None = Header(default=None, alias="X-Fake-Behavior"),
    simulate_post_commit_error: str | None = Header(default=None, alias="X-Simulate-Post-Commit-Error"),
) -> dict[str, Any]:
    idem_key = (idempotency_key or "").strip()
    if CHECKOUT_VARIANT != "buggy-idempotency" and not idem_key:
        raise HTTPException(status_code=400, detail="Idempotency-Key header is required")
    if len(idem_key) > 128:
        raise HTTPException(status_code=400, detail="Idempotency-Key exceeds maximum length of 128")

    if CHECKOUT_VARIANT == "correct" or CHECKOUT_VARIANT == "buggy-shutdown":
        return _handle_correct(req, idem_key, response, fake_behavior)
    if CHECKOUT_VARIANT == "buggy-payment":
        return _handle_buggy_payment(req, idem_key, response, fake_behavior)
    if CHECKOUT_VARIANT == "buggy-idempotency":
        return _handle_buggy_idempotency(req, response, fake_behavior)
    if CHECKOUT_VARIANT == "buggy-key-conflict":
        return _handle_buggy_key_conflict(req, idem_key, response, fake_behavior)
    if CHECKOUT_VARIANT == "buggy-race":
        return _handle_buggy_race(req, idem_key, response, fake_behavior)
    if CHECKOUT_VARIANT == "buggy-inventory":
        return _handle_buggy_inventory(req, idem_key, response, fake_behavior)
    if CHECKOUT_VARIANT == "buggy-retry":
        return _handle_buggy_retry(req, idem_key, response, fake_behavior)
    if CHECKOUT_VARIANT == "buggy-commit":
        sim = (simulate_post_commit_error or "").strip().lower() == "true"
        return _handle_buggy_commit(req, idem_key, response, fake_behavior, sim)
    raise HTTPException(status_code=500, detail="unsupported variant")


@app.get("/orders/{order_id}")
def get_order(order_id: uuid.UUID) -> dict[str, Any]:
    with get_pool().connection() as conn:
        row = conn.execute("SELECT * FROM orders WHERE id = %s", (order_id,)).fetchone()
    if row is None:
        raise HTTPException(status_code=404, detail="order not found")
    return serialize_row(row)


@app.get("/orders")
def list_orders() -> list[dict[str, Any]]:
    with get_pool().connection() as conn:
        rows = conn.execute("SELECT * FROM orders ORDER BY created_at ASC").fetchall()
    return [serialize_row(r) for r in rows]


@app.get("/inventory")
def list_inventory() -> list[dict[str, Any]]:
    with get_pool().connection() as conn:
        rows = conn.execute("SELECT * FROM inventory ORDER BY product_id ASC").fetchall()
    return [serialize_row(r) for r in rows]


@app.post("/admin/reset")
def admin_reset() -> dict[str, str]:
    if not DEMO_MODE:
        raise HTTPException(status_code=403, detail="admin reset disabled outside demo mode")
    with get_pool().connection() as conn:
        with conn.transaction():
            conn.execute("TRUNCATE TABLE orders, checkout_requests")
            conn.execute(
                """
                INSERT INTO inventory (product_id, name, stock, unit_price_minor, currency)
                VALUES
                    ('product-001', 'Faultline Pro Widget', 10, 50000, 'INR'),
                    ('product-last-item', 'Limited Edition Item', 1, 50000, 'INR')
                ON CONFLICT (product_id) DO UPDATE
                SET stock = EXCLUDED.stock, unit_price_minor = EXCLUDED.unit_price_minor,
                    currency = EXCLUDED.currency, updated_at = now()
                """
            )
    return {"status": "reset"}
