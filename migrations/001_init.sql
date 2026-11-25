-- PayFlow initial schema
-- Amounts are stored as integers in the smallest currency unit (paise).

CREATE TABLE payments (
    id               TEXT PRIMARY KEY,                       -- e.g. pay_3b7e90
    reference_id     TEXT        NOT NULL,                   -- caller's booking_id / order_id
    amount           BIGINT      NOT NULL CHECK (amount > 0),
    currency         CHAR(3)     NOT NULL DEFAULT 'INR',
    status           TEXT        NOT NULL CHECK (status IN (
                        'CREATED', 'PENDING', 'SUCCESS', 'FAILED',
                        'PARTIALLY_REFUNDED', 'REFUNDED')),
    gateway_order_id TEXT UNIQUE,                            -- set after the gateway call
    callback_url     TEXT,
    refunded_amount  BIGINT      NOT NULL DEFAULT 0,
    created_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
    updated_at       TIMESTAMPTZ NOT NULL DEFAULT now(),
    -- the DB itself refuses to refund more than was paid
    CONSTRAINT refunded_within_amount CHECK (refunded_amount >= 0 AND refunded_amount <= amount)
);

CREATE INDEX idx_payments_reference_id ON payments (reference_id);

-- Idempotency: the unique primary key on "key" is what stops concurrent duplicates.
CREATE TABLE idempotency_keys (
    key           TEXT PRIMARY KEY,
    request_hash  TEXT        NOT NULL,                      -- hash of the request body
    payment_id    TEXT REFERENCES payments (id),
    response_code INT,
    response_body JSONB,
    created_at    TIMESTAMPTZ NOT NULL DEFAULT now()
);

-- Append-only ledger: insert only, never update or delete.
CREATE TABLE payment_events (
    id               BIGSERIAL PRIMARY KEY,
    payment_id       TEXT        NOT NULL REFERENCES payments (id),
    from_status      TEXT,
    to_status        TEXT        NOT NULL,
    source           TEXT        NOT NULL CHECK (source IN ('api', 'webhook', 'system')),
    gateway_event_id TEXT,
    metadata         JSONB,
    created_at       TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX idx_payment_events_payment_id ON payment_events (payment_id);

-- Webhook deduplication: the gateway event ID is the primary key.
CREATE TABLE webhook_events (
    gateway_event_id TEXT PRIMARY KEY,
    event_type       TEXT        NOT NULL,
    payload          JSONB       NOT NULL,
    received_at      TIMESTAMPTZ NOT NULL DEFAULT now(),
    processed_at     TIMESTAMPTZ
);

CREATE TABLE refunds (
    id                TEXT PRIMARY KEY,                      -- e.g. ref_81c2d4
    payment_id        TEXT        NOT NULL REFERENCES payments (id),
    amount            BIGINT      NOT NULL CHECK (amount > 0),
    status            TEXT        NOT NULL CHECK (status IN ('PENDING', 'SUCCESS', 'FAILED')),
    gateway_refund_id TEXT,
    reason            TEXT,
    created_at        TIMESTAMPTZ NOT NULL DEFAULT now()
);

CREATE INDEX idx_refunds_payment_id ON refunds (payment_id);
