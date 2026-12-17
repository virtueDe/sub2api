-- One current low-balance episode per inbox. A new exhaustion timestamp
-- escalates that episode even if it has already received a low-balance email.
-- The delivery ID prevents a late SMTP result from completing a newer episode.
CREATE TABLE IF NOT EXISTS dedicated_line_user_alerts (
    id BIGSERIAL PRIMARY KEY,
    line_id BIGINT NOT NULL REFERENCES dedicated_lines(id) ON DELETE CASCADE,
    key_digest VARCHAR(64) NOT NULL,
    recipient_hash VARCHAR(64) NOT NULL,
    exhausted_at TIMESTAMPTZ,
    threshold NUMERIC NOT NULL CHECK (threshold > 0),
    claimed_at TIMESTAMPTZ NOT NULL DEFAULT NOW(),
    notified_at TIMESTAMPTZ,
    UNIQUE (line_id, recipient_hash)
);
