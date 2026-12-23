-- Existing bindings and bills continue to use quota conversion.
ALTER TABLE dedicated_lines
    ADD COLUMN settlement_method VARCHAR(16) NOT NULL DEFAULT 'quota'
        CHECK (settlement_method = 'quota' OR (settlement_method = 'records' AND billing_mode = 'runpay')),
    ADD COLUMN model_prices JSONB NOT NULL DEFAULT '[]' CHECK (jsonb_typeof(model_prices) = 'array');

-- Each model item snapshots the price at the time its usage was confirmed.
-- The existing per-key period constraint also serializes subsequent imports.
ALTER TABLE dedicated_line_bills
    ADD COLUMN settlement_method VARCHAR(16) NOT NULL DEFAULT 'quota'
        CHECK (settlement_method IN ('quota', 'records')),
    ADD COLUMN model_items JSONB NOT NULL DEFAULT '[]' CHECK (jsonb_typeof(model_items) = 'array'),
    ADD COLUMN last_usage_import_at TIMESTAMPTZ,
    ADD COLUMN usage_count BIGINT NOT NULL DEFAULT 0 CHECK (usage_count >= 0);
