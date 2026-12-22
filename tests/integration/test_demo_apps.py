from __future__ import annotations

import concurrent.futures
import os
import signal
import socket
import subprocess
import sys
import time
import uuid
from pathlib import Path

import httpx
import psycopg
import pytest

REPO_ROOT = Path(__file__).resolve().parents[2]
PAYMENT_DIR = REPO_ROOT / "demo" / "payment-provider"
CHECKOUT_DIR = REPO_ROOT / "demo" / "checkout"

CHECKOUT_DB_URL = os.getenv(
    "TEST_CHECKOUT_DB_URL",
    "postgresql://checkout_app:checkout_local_dev_only@127.0.0.1:5432/checkout_db",
)
PAYMENT_DB_URL = os.getenv(
    "TEST_PAYMENT_DB_URL",
    "postgresql://payment_app:payment_local_dev_only@127.0.0.1:5432/payment_db",
)
RO_DB_URL = os.getenv(
    "TEST_CHECKOUT_RO_DB_URL",
    "postgresql://faultline_ro:faultline_ro_local_dev_only@127.0.0.1:5432/checkout_db",
)


def free_port() -> int:
    with socket.socket(socket.AF_INET, socket.SOCK_STREAM) as s:
        s.bind(("127.0.0.1", 0))
        return int(s.getsockname()[1])


def wait_ready(url: str, timeout: float = 15.0) -> None:
    deadline = time.monotonic() + timeout
    last_err: Exception | None = None
    while time.monotonic() < deadline:
        try:
            r = httpx.get(f"{url}/ready", timeout=1.0)
            if r.status_code == 200:
                return
        except Exception as exc:  # pragma: no cover - startup polling
            last_err = exc
        time.sleep(0.1)
    raise RuntimeError(f"service at {url} did not become ready within {timeout}s: {last_err}")


def start_uvicorn(cwd: Path, port: int, env_extra: dict[str, str]) -> subprocess.Popen[bytes]:
    env = os.environ.copy()
    env.update(env_extra)
    proc = subprocess.Popen(
        [sys.executable, "-m", "uvicorn", "app.main:app", "--host", "127.0.0.1", "--port", str(port), "--log-level", "warning"],
        cwd=str(cwd),
        env=env,
        stdout=subprocess.PIPE,
        stderr=subprocess.STDOUT,
    )
    return proc


def stop_proc(proc: subprocess.Popen[bytes]) -> int:
    if proc.poll() is not None:
        return int(proc.returncode)
    proc.terminate()
    try:
        return int(proc.wait(timeout=5))
    except subprocess.TimeoutExpired:
        proc.kill()
        return int(proc.wait(timeout=5))


@pytest.fixture(scope="module")
def payment_service() -> tuple[str, subprocess.Popen[bytes]]:
    port = free_port()
    url = f"http://127.0.0.1:{port}"
    proc = start_uvicorn(
        PAYMENT_DIR,
        port,
        {
            "PAYMENT_DATABASE_URL": PAYMENT_DB_URL,
            "FAULTLINE_DEMO_MODE": "true",
        },
    )
    try:
        wait_ready(url)
        yield url, proc
    finally:
        stop_proc(proc)


def launch_checkout(variant: str, payment_url: str, demo_mode: bool = True) -> tuple[str, subprocess.Popen[bytes]]:
    port = free_port()
    url = f"http://127.0.0.1:{port}"
    proc = start_uvicorn(
        CHECKOUT_DIR,
        port,
        {
            "DATABASE_URL": CHECKOUT_DB_URL,
            "PAYMENT_API_URL": payment_url,
            "CHECKOUT_VARIANT": variant,
            "FAULTLINE_DEMO_MODE": "true" if demo_mode else "false",
        },
    )
    wait_ready(url)
    return url, proc


def reset_both(checkout_url: str, payment_url: str) -> None:
    assert httpx.post(f"{checkout_url}/admin/reset", timeout=5).status_code == 200
    assert httpx.post(f"{payment_url}/admin/reset", timeout=5).status_code == 200


def base_payload(product_id: str = "product-001", amount_minor: int = 50000) -> dict[str, object]:
    return {
        "customer_id": "customer-001",
        "product_id": product_id,
        "quantity": 1,
        "amount_minor": amount_minor,
        "currency": "INR",
    }


def stock_of(checkout_url: str, product_id: str) -> int:
    rows = httpx.get(f"{checkout_url}/inventory", timeout=5).json()
    for row in rows:
        if row["product_id"] == product_id:
            return int(row["stock"])
    raise KeyError(product_id)


def test_payment_provider_idempotency_conflict_and_refund_cap(payment_service: tuple[str, subprocess.Popen[bytes]]) -> None:
    pay_url, _ = payment_service
    assert httpx.post(f"{pay_url}/admin/reset", timeout=5).status_code == 200

    key = f"pay-{uuid.uuid4()}"
    body = {"reference_id": "ord-1", "customer_id": "c-1", "amount_minor": 50000, "currency": "INR"}

    r1 = httpx.post(f"{pay_url}/charges", json=body, headers={"Idempotency-Key": key}, timeout=5)
    assert r1.status_code == 201
    charge_id = r1.json()["id"]

    # Exact replay returns 200 with the same charge ID.
    r2 = httpx.post(f"{pay_url}/charges", json=body, headers={"Idempotency-Key": key}, timeout=5)
    assert r2.status_code == 200
    assert r2.headers.get("X-Idempotent-Replay") == "true"
    assert r2.json()["id"] == charge_id

    # Same key with different payload returns 409 Conflict.
    bad_body = dict(body, amount_minor=99999)
    r3 = httpx.post(f"{pay_url}/charges", json=bad_body, headers={"Idempotency-Key": key}, timeout=5)
    assert r3.status_code == 409

    # Controlled outage and rate-limit do not create charges.
    assert httpx.post(f"{pay_url}/charges", json=body, headers={"Idempotency-Key": "k-rl", "X-Fake-Behavior": "rate_limit"}, timeout=5).status_code == 429
    assert httpx.post(f"{pay_url}/charges", json=body, headers={"Idempotency-Key": "k-out", "X-Fake-Behavior": "outage"}, timeout=5).status_code == 503
    assert len(httpx.get(f"{pay_url}/charges", timeout=5).json()) == 1

    # Refund cap enforced transactionally, and concurrent duplicate refund keys replay cleanly.
    def send_refund(_: int) -> int:
        return httpx.post(pay_url + "/refunds", json={"charge_id": charge_id, "amount_minor": 30000}, headers={"Idempotency-Key": "rf-1"}, timeout=5).status_code
    with concurrent.futures.ThreadPoolExecutor(max_workers=5) as ex:
        rf_statuses = list(ex.map(send_refund, range(5)))
    assert rf_statuses.count(201) == 1, rf_statuses
    assert rf_statuses.count(200) == 4, rf_statuses
    rf2 = httpx.post(f"{pay_url}/refunds", json={"charge_id": charge_id, "amount_minor": 25000}, headers={"Idempotency-Key": "rf-2"}, timeout=5)
    assert rf2.status_code == 422


def test_correct_variant_survives_retry_conflict_concurrency_and_recovery(payment_service: tuple[str, subprocess.Popen[bytes]]) -> None:
    pay_url, _ = payment_service
    checkout_url, proc = launch_checkout("correct", pay_url)
    try:
        reset_both(checkout_url, pay_url)

        # 1. Normal checkout + idempotent retry.
        key = "chk-normal-1"
        r1 = httpx.post(f"{checkout_url}/checkout", json=base_payload(), headers={"Idempotency-Key": key}, timeout=5)
        r2 = httpx.post(f"{checkout_url}/checkout", json=base_payload(), headers={"Idempotency-Key": key}, timeout=5)
        assert r1.status_code == 201
        assert r2.status_code == 200
        assert r1.json()["id"] == r2.json()["id"]
        assert len(httpx.get(f"{checkout_url}/orders", timeout=5).json()) == 1
        assert len(httpx.get(f"{pay_url}/charges", timeout=5).json()) == 1
        assert stock_of(checkout_url, "product-001") == 9

        # 2. Same key, different payload => 409 Conflict.
        r_conflict = httpx.post(
            f"{checkout_url}/checkout",
            json=base_payload(amount_minor=75000),
            headers={"Idempotency-Key": key},
            timeout=5,
        )
        assert r_conflict.status_code == 409

        # 3. Declined payment releases reserved inventory cleanly.
        reset_both(checkout_url, pay_url)
        r_dec = httpx.post(
            f"{checkout_url}/checkout",
            json=base_payload(),
            headers={"Idempotency-Key": "chk-decline", "X-Fake-Behavior": "decline"},
            timeout=5,
        )
        assert r_dec.status_code == 402
        assert stock_of(checkout_url, "product-001") == 10
        assert len(httpx.get(f"{checkout_url}/orders", timeout=5).json()) == 0

        # 4. 10 concurrent identical requests => 1 order, 1 charge, stock 9.
        reset_both(checkout_url, pay_url)
        def send_dup(_: int) -> int:
            resp = httpx.post(f"{checkout_url}/checkout", json=base_payload(), headers={"Idempotency-Key": "chk-dup-10"}, timeout=10)
            return resp.status_code
        with concurrent.futures.ThreadPoolExecutor(max_workers=10) as ex:
            statuses = list(ex.map(send_dup, range(10)))
        assert all(s in {200, 201, 409} for s in statuses), statuses
        assert len(httpx.get(f"{checkout_url}/orders", timeout=5).json()) == 1
        assert len(httpx.get(f"{pay_url}/charges", timeout=5).json()) == 1
        assert stock_of(checkout_url, "product-001") == 9

        # 5. 10 concurrent distinct buyers for last item (stock=1) => 1 order, 1 charge, stock 0.
        reset_both(checkout_url, pay_url)
        def buy_last(i: int) -> int:
            resp = httpx.post(
                f"{checkout_url}/checkout",
                json=base_payload(product_id="product-last-item"),
                headers={"Idempotency-Key": f"chk-last-{i}"},
                timeout=10,
            )
            return resp.status_code
        with concurrent.futures.ThreadPoolExecutor(max_workers=10) as ex:
            last_statuses = list(ex.map(buy_last, range(10)))
        assert last_statuses.count(201) == 1, last_statuses
        assert last_statuses.count(409) == 9, last_statuses
        assert stock_of(checkout_url, "product-last-item") == 0
        assert len(httpx.get(f"{pay_url}/charges", timeout=5).json()) == 1

        # 6. Crash recovery: provider already charged while checkout stuck in PAYMENT_PENDING.
        reset_both(checkout_url, pay_url)
        rec_key = "chk-recover-1"
        pay_key = f"pay-{rec_key}"
        pre_charge = httpx.post(
            f"{pay_url}/charges",
            json={"reference_id": rec_key, "customer_id": "customer-001", "amount_minor": 50000, "currency": "INR"},
            headers={"Idempotency-Key": pay_key},
            timeout=5,
        )
        assert pre_charge.status_code == 201
        with psycopg.connect(CHECKOUT_DB_URL) as conn:
            with conn.transaction():
                # Mimic pre-crash reservation + pending request row.
                import hashlib, json
                ph = hashlib.sha256(json.dumps(base_payload(), sort_keys=True, separators=(",", ":")).encode()).hexdigest()
                conn.execute("UPDATE inventory SET stock = 9 WHERE product_id = 'product-001'")
                conn.execute(
                    """
                    INSERT INTO checkout_requests (
                        idempotency_key, payload_hash, provider_idempotency_key, status,
                        customer_id, product_id, quantity, amount_minor, currency,
                        reserved_inventory, processing_lease_until
                    )
                    VALUES (%s, %s, %s, 'PAYMENT_PENDING', 'customer-001', 'product-001', 1, 50000, 'INR', TRUE, NULL)
                    """,
                    (rec_key, ph, pay_key),
                )
        r_rec = httpx.post(f"{checkout_url}/checkout", json=base_payload(), headers={"Idempotency-Key": rec_key}, timeout=5)
        assert r_rec.status_code == 201
        assert len(httpx.get(f"{checkout_url}/orders", timeout=5).json()) == 1
        assert len(httpx.get(f"{pay_url}/charges", timeout=5).json()) == 1
        assert stock_of(checkout_url, "product-001") == 9
    finally:
        stop_proc(proc)


def test_admin_reset_blocked_outside_demo_mode(payment_service: tuple[str, subprocess.Popen[bytes]]) -> None:
    pay_url, _ = payment_service
    checkout_url, proc = launch_checkout("correct", pay_url, demo_mode=False)
    try:
        assert httpx.post(f"{checkout_url}/admin/reset", timeout=5).status_code == 403
    finally:
        stop_proc(proc)


def test_readonly_invariant_role_cannot_mutate(payment_service: tuple[str, subprocess.Popen[bytes]]) -> None:
    pay_url, _ = payment_service
    checkout_url, proc = launch_checkout("correct", pay_url)
    try:
        with psycopg.connect(RO_DB_URL) as conn:
            row = conn.execute("SELECT COUNT(*) FROM orders").fetchone()
            assert row is not None
            with pytest.raises(psycopg.errors.ReadOnlySqlTransaction):
                conn.execute("DELETE FROM orders")
    finally:
        stop_proc(proc)


def test_buggy_variants_reproduce_intended_defects(payment_service: tuple[str, subprocess.Popen[bytes]]) -> None:
    pay_url, _ = payment_service

    # buggy-payment: repeated request produces 2 charges & 2 orders.
    url, proc = launch_checkout("buggy-payment", pay_url)
    try:
        reset_both(url, pay_url)
        for _ in range(2):
            assert httpx.post(f"{url}/checkout", json=base_payload(), headers={"Idempotency-Key": "bp-1"}, timeout=5).status_code == 201
        assert len(httpx.get(f"{pay_url}/charges", timeout=5).json()) == 2
        assert len(httpx.get(f"{url}/orders", timeout=5).json()) == 2
    finally:
        stop_proc(proc)

    # buggy-idempotency: missing header still succeeds and duplicates orders/charges.
    url, proc = launch_checkout("buggy-idempotency", pay_url)
    try:
        reset_both(url, pay_url)
        for _ in range(2):
            assert httpx.post(f"{url}/checkout", json=base_payload(), timeout=5).status_code == 201
        assert len(httpx.get(f"{pay_url}/charges", timeout=5).json()) == 2
    finally:
        stop_proc(proc)

    # buggy-key-conflict: same key with different amount returns cached 200 instead of 409.
    url, proc = launch_checkout("buggy-key-conflict", pay_url)
    try:
        reset_both(url, pay_url)
        r1 = httpx.post(f"{url}/checkout", json=base_payload(amount_minor=50000), headers={"Idempotency-Key": "bkc-1"}, timeout=5)
        r2 = httpx.post(f"{url}/checkout", json=base_payload(amount_minor=99900), headers={"Idempotency-Key": "bkc-1"}, timeout=5)
        assert r1.status_code == 201
        assert r2.status_code == 200
        assert r2.json()["amount_minor"] == 50000
    finally:
        stop_proc(proc)

    # buggy-race: concurrent identical requests create >1 order and >1 charge.
    url, proc = launch_checkout("buggy-race", pay_url)
    try:
        reset_both(url, pay_url)
        with concurrent.futures.ThreadPoolExecutor(max_workers=5) as ex:
            statuses = list(ex.map(lambda _: httpx.post(f"{url}/checkout", json=base_payload(), headers={"Idempotency-Key": "br-1"}, timeout=10).status_code, range(5)))
        assert statuses.count(201) > 1, statuses
        assert len(httpx.get(f"{pay_url}/charges", timeout=5).json()) > 1
    finally:
        stop_proc(proc)

    # buggy-inventory: concurrent distinct buyers oversell product-last-item (stock=1).
    url, proc = launch_checkout("buggy-inventory", pay_url)
    try:
        reset_both(url, pay_url)
        with concurrent.futures.ThreadPoolExecutor(max_workers=5) as ex:
            statuses = list(ex.map(lambda i: httpx.post(f"{url}/checkout", json=base_payload(product_id="product-last-item"), headers={"Idempotency-Key": f"bi-{i}"}, timeout=10).status_code, range(5)))
        assert statuses.count(201) > 1, statuses
        assert len(httpx.get(f"{url}/orders", timeout=5).json()) > 1
    finally:
        stop_proc(proc)

    # buggy-retry: single checkout records 2 charges due to unstable retry key.
    url, proc = launch_checkout("buggy-retry", pay_url)
    try:
        reset_both(url, pay_url)
        assert httpx.post(f"{url}/checkout", json=base_payload(), headers={"Idempotency-Key": "bret-1"}, timeout=5).status_code == 201
        assert len(httpx.get(f"{pay_url}/charges", timeout=5).json()) == 2
    finally:
        stop_proc(proc)

    # buggy-commit: simulated post-commit ack loss creates duplicate charge & order.
    url, proc = launch_checkout("buggy-commit", pay_url)
    try:
        reset_both(url, pay_url)
        r = httpx.post(
            f"{url}/checkout",
            json=base_payload(),
            headers={"Idempotency-Key": "bc-1", "X-Simulate-Post-Commit-Error": "true"},
            timeout=5,
        )
        assert r.status_code == 201
        assert len(httpx.get(f"{pay_url}/charges", timeout=5).json()) == 2
        assert len(httpx.get(f"{url}/orders", timeout=5).json()) == 2
    finally:
        stop_proc(proc)

    # buggy-shutdown: immediate hard-exit on SIGTERM (exit code 1).
    _, proc = launch_checkout("buggy-shutdown", pay_url)
    proc.send_signal(signal.SIGTERM)
    exit_code = proc.wait(timeout=5)
    assert exit_code == 1
