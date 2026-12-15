-- One current binding per user. A revision identifies the exact terms confirmed
-- by the user, including across a completed transfer and subsequent top-ups.
CREATE TABLE IF NOT EXISTS dedicated_lines (
    id BIGSERIAL PRIMARY KEY,
    user_id BIGINT NOT NULL UNIQUE REFERENCES users(id),
    name VARCHAR(80) NOT NULL,
    endpoint TEXT NOT NULL,
    encrypted_key TEXT NOT NULL,
    key_digest VARCHAR(64) NOT NULL UNIQUE,
    key_tail VARCHAR(4) NOT NULL,
    model VARCHAR(128) NOT NULL,
    cost_price NUMERIC(20,8) NOT NULL CHECK (cost_price > 0),
    sale_price NUMERIC(20,8) NOT NULL CHECK (sale_price > 0),
    enabled BOOLEAN NOT NULL DEFAULT TRUE,
    revision BIGINT NOT NULL DEFAULT 1,
    granted BIGINT,
    used BIGINT,
    available BIGINT,
    unlimited BOOLEAN NOT NULL DEFAULT FALSE,
    checked_at TIMESTAMPTZ,
    attempted_at TIMESTAMPTZ,
    query_failed BOOLEAN NOT NULL DEFAULT FALSE,
    exhausted_at TIMESTAMPTZ,
    alert_claimed_at TIMESTAMPTZ,
    alerted_at TIMESTAMPTZ,
    updated_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);

CREATE TABLE IF NOT EXISTS dedicated_line_transfers (
    id BIGSERIAL PRIMARY KEY,
    line_id BIGINT NOT NULL REFERENCES dedicated_lines(id),
    user_id BIGINT NOT NULL REFERENCES users(id),
    amount NUMERIC(20,8) NOT NULL CHECK (amount > 0),
    cost_units BIGINT NOT NULL CHECK (cost_units > 0),
    key_tail VARCHAR(4) NOT NULL,
    status VARCHAR(16) NOT NULL DEFAULT 'pending' CHECK (status IN ('pending','completed','returned')),
    created_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    processed_at TIMESTAMPTZ,
    processed_by BIGINT REFERENCES users(id),
    CHECK ((status = 'pending' AND processed_at IS NULL AND processed_by IS NULL)
        OR (status <> 'pending' AND processed_at IS NOT NULL AND processed_by IS NOT NULL))
);
CREATE UNIQUE INDEX IF NOT EXISTS dedicated_line_pending_user ON dedicated_line_transfers (user_id) WHERE status = 'pending';
CREATE INDEX IF NOT EXISTS dedicated_line_transfer_latest ON dedicated_line_transfers (line_id, id DESC);
