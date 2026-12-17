-- Export timestamps are local wall times (UTC+08:00). They carry no offset.
-- Keep imported history independent of billing and native usage statistics.
CREATE TABLE IF NOT EXISTS dedicated_line_usage_batches (
    id BIGSERIAL PRIMARY KEY,
    line_id BIGINT NOT NULL REFERENCES dedicated_lines(id) ON DELETE CASCADE,
    key_digest VARCHAR(64) NOT NULL,
    token_name VARCHAR(255) NOT NULL,
    period_start TIMESTAMP NOT NULL,
    period_end TIMESTAMP NOT NULL CHECK (period_end >= period_start),
    record_count INTEGER NOT NULL CHECK (record_count > 0),
    imported_by BIGINT NOT NULL REFERENCES users(id),
    imported_at TIMESTAMPTZ NOT NULL DEFAULT NOW()
);
CREATE INDEX IF NOT EXISTS dedicated_line_usage_periods
    ON dedicated_line_usage_batches (line_id, key_digest, period_end DESC, id DESC);

CREATE TABLE IF NOT EXISTS dedicated_line_usage_records (
    batch_id BIGINT NOT NULL REFERENCES dedicated_line_usage_batches(id) ON DELETE CASCADE,
    request_id VARCHAR(160) PRIMARY KEY,
    used_at TIMESTAMP NOT NULL,
    usage_type VARCHAR(64) NOT NULL,
    group_name VARCHAR(255) NOT NULL,
    model VARCHAR(255) NOT NULL,
    stream BOOLEAN NOT NULL,
    input_tokens BIGINT NOT NULL CHECK (input_tokens >= 0),
    output_tokens BIGINT NOT NULL CHECK (output_tokens >= 0),
    cache_read BIGINT NOT NULL CHECK (cache_read >= 0),
    cache_write BIGINT NOT NULL CHECK (cache_write >= 0),
    duration VARCHAR(64) NOT NULL,
    client_ip VARCHAR(64) NOT NULL,
    details TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS dedicated_line_usage_history
    ON dedicated_line_usage_records (batch_id, used_at DESC, request_id DESC);
