-- A user may have multiple current dedicated line bindings.
ALTER TABLE dedicated_lines DROP CONSTRAINT IF EXISTS dedicated_lines_user_id_key;
CREATE INDEX IF NOT EXISTS dedicated_lines_user_id_idx ON dedicated_lines (user_id, id);

-- Providers may reuse request IDs across independent dedicated lines. Preserve
-- duplicate protection across batches of the same line, including existing data.
ALTER TABLE dedicated_line_usage_batches
    ADD CONSTRAINT dedicated_line_usage_batch_line UNIQUE (id, line_id);
ALTER TABLE dedicated_line_usage_records ADD COLUMN line_id BIGINT;
UPDATE dedicated_line_usage_records r SET line_id = b.line_id
    FROM dedicated_line_usage_batches b WHERE b.id = r.batch_id;
ALTER TABLE dedicated_line_usage_records ALTER COLUMN line_id SET NOT NULL;
ALTER TABLE dedicated_line_usage_records
    DROP CONSTRAINT dedicated_line_usage_records_batch_id_fkey,
    DROP CONSTRAINT dedicated_line_usage_records_pkey,
    ADD CONSTRAINT dedicated_line_usage_records_pkey PRIMARY KEY (line_id, request_id),
    ADD CONSTRAINT dedicated_line_usage_records_batch_line_fkey
        FOREIGN KEY (batch_id, line_id) REFERENCES dedicated_line_usage_batches (id, line_id) ON DELETE CASCADE;
