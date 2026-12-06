ALTER TABLE usage_logs
    ADD COLUMN IF NOT EXISTS domestic_tool_usage JSONB;
