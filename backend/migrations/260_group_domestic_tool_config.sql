ALTER TABLE groups
    ADD COLUMN IF NOT EXISTS domestic_tool_config JSONB NOT NULL DEFAULT '{}'::jsonb;
