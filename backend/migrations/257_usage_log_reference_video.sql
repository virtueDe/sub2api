ALTER TABLE usage_logs
    ADD COLUMN IF NOT EXISTS reference_video_duration_ms BIGINT,
    ADD COLUMN IF NOT EXISTS reference_video_cost NUMERIC(20, 10);
