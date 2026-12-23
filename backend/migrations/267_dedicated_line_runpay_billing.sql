ALTER TABLE dedicated_lines
    ADD COLUMN IF NOT EXISTS billing_mode VARCHAR(16) NOT NULL DEFAULT 'quota',
    ADD COLUMN IF NOT EXISTS settlement_cycle VARCHAR(16) NOT NULL DEFAULT 'daily',
    ADD COLUMN IF NOT EXISTS billing_period_start TIMESTAMPTZ,
    ADD COLUMN IF NOT EXISTS billing_period_used BIGINT NOT NULL DEFAULT 0,
    ADD COLUMN IF NOT EXISTS billing_cost_price NUMERIC(20,8),
    ADD COLUMN IF NOT EXISTS billing_sale_price NUMERIC(20,8);

ALTER TABLE dedicated_lines
    ADD CONSTRAINT dedicated_lines_billing_mode_check
        CHECK (billing_mode IN ('quota', 'runpay')),
    ADD CONSTRAINT dedicated_lines_settlement_cycle_check
        CHECK (settlement_cycle IN ('daily', 'weekly')),
    ADD CONSTRAINT dedicated_lines_billing_period_used_check
        CHECK (billing_period_used >= 0),
    ADD CONSTRAINT dedicated_lines_runpay_state_check
        CHECK (billing_mode <> 'runpay' OR
               (billing_period_start IS NOT NULL AND billing_cost_price IS NOT NULL AND billing_cost_price > 0
                AND billing_sale_price IS NOT NULL AND billing_sale_price > 0));

CREATE TABLE IF NOT EXISTS dedicated_line_bills (
    id BIGSERIAL PRIMARY KEY,
    line_id BIGINT NOT NULL REFERENCES dedicated_lines(id),
    user_id BIGINT NOT NULL REFERENCES users(id),
    key_digest VARCHAR(64) NOT NULL,
    line_name VARCHAR(80) NOT NULL,
    key_tail VARCHAR(4) NOT NULL,
    settlement_cycle VARCHAR(16) NOT NULL CHECK (settlement_cycle IN ('daily', 'weekly')),
    period_start TIMESTAMPTZ NOT NULL,
    period_end TIMESTAMPTZ NOT NULL,
    used_units BIGINT NOT NULL CHECK (used_units >= 0),
    cost_price NUMERIC(20,8) NOT NULL CHECK (cost_price > 0),
    sale_price NUMERIC(20,8) NOT NULL CHECK (sale_price > 0),
    amount NUMERIC(20,8) NOT NULL CHECK (amount >= 0),
    status VARCHAR(16) NOT NULL DEFAULT 'unpaid' CHECK (status IN ('unpaid', 'paid')),
    review_required BOOLEAN NOT NULL DEFAULT FALSE,
    generated_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    settled_at TIMESTAMPTZ,
    settled_by BIGINT REFERENCES users(id),
    user_notification_claimed_at TIMESTAMPTZ,
    user_notified_at TIMESTAMPTZ,
    admin_notification_claimed_at TIMESTAMPTZ,
    admin_notified_at TIMESTAMPTZ,
    CONSTRAINT dedicated_line_bills_period_check CHECK (period_end > period_start),
    CONSTRAINT dedicated_line_bills_settlement_check CHECK (
        (status = 'unpaid' AND settled_at IS NULL AND settled_by IS NULL) OR
        (status = 'paid' AND settled_at IS NOT NULL AND settled_by IS NOT NULL)
    ),
    CONSTRAINT dedicated_line_bills_unique_period UNIQUE (line_id, key_digest, period_start, period_end)
);

CREATE INDEX IF NOT EXISTS dedicated_line_bills_user_status_period
    ON dedicated_line_bills (user_id, status, period_end DESC, id DESC);
CREATE INDEX IF NOT EXISTS dedicated_line_bills_notification_due
    ON dedicated_line_bills (generated_at)
    WHERE user_notified_at IS NULL OR admin_notified_at IS NULL;

COMMENT ON TABLE dedicated_line_bills IS 'Per-key runpay settlement bills generated from total_used counter deltas.';
