CREATE TABLE IF NOT EXISTS inventory (
    product_id TEXT PRIMARY KEY,
    name TEXT NOT NULL,
    stock INTEGER NOT NULL,
    unit_price_minor BIGINT NOT NULL CHECK (unit_price_minor > 0),
    currency TEXT NOT NULL CHECK (char_length(currency) = 3),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- Durable checkout state machine & idempotency guard (used by correct and key-conflict variants).
CREATE TABLE IF NOT EXISTS checkout_requests (
    idempotency_key TEXT PRIMARY KEY,
    payload_hash TEXT NOT NULL,
    provider_idempotency_key TEXT NOT NULL UNIQUE,
    status TEXT NOT NULL CHECK (
        status IN (
            'NEW',
            'PAYMENT_PENDING',
            'PAYMENT_CONFIRMED',
            'PAYMENT_FAILED',
            'RECONCILIATION_REQUIRED',
            'RECOVERY_PENDING',
            'ORDER_COMPLETED'
        )
    ),
    order_id UUID,
    charge_id UUID,
    customer_id TEXT NOT NULL,
    product_id TEXT NOT NULL,
    quantity INTEGER NOT NULL CHECK (quantity > 0),
    amount_minor BIGINT NOT NULL CHECK (amount_minor > 0),
    currency TEXT NOT NULL CHECK (char_length(currency) = 3),
    reserved_inventory BOOLEAN NOT NULL DEFAULT FALSE,
    last_error TEXT,
    processing_lease_until TIMESTAMPTZ,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- Orders table intentionally allows duplicate idempotency_key values so buggy-* variants
-- can visibly reproduce real duplicate-order failures against PostgreSQL.
CREATE TABLE IF NOT EXISTS orders (
    id UUID PRIMARY KEY,
    idempotency_key TEXT,
    customer_id TEXT NOT NULL,
    product_id TEXT NOT NULL,
    quantity INTEGER NOT NULL CHECK (quantity > 0),
    amount_minor BIGINT NOT NULL CHECK (amount_minor > 0),
    currency TEXT NOT NULL CHECK (char_length(currency) = 3),
    charge_id UUID,
    status TEXT NOT NULL,
    created_at TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX IF NOT EXISTS idx_orders_idempotency_key ON orders (idempotency_key) WHERE idempotency_key IS NOT NULL;
CREATE INDEX IF NOT EXISTS idx_orders_customer_id ON orders (customer_id);

INSERT INTO inventory (product_id, name, stock, unit_price_minor, currency)
VALUES
    ('product-001', 'Faultline Pro Widget', 10, 50000, 'INR'),
    ('product-last-item', 'Limited Edition Item', 1, 50000, 'INR')
ON CONFLICT (product_id) DO NOTHING;
