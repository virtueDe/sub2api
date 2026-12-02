ALTER TABLE usage_settlements
    ADD COLUMN request_group_id bigint,
    ADD COLUMN upstream_account_id bigint,
    ADD COLUMN freeze_review_at timestamptz,
    ADD COLUMN manual_release_by bigint,
    ADD COLUMN manual_release_reason text,
    ADD COLUMN manual_released_at timestamptz,
    ADD CONSTRAINT usage_settlements_manual_release_fields CHECK (
        (manual_release_by IS NULL AND manual_release_reason IS NULL AND manual_released_at IS NULL)
        OR (
            manual_release_by IS NOT NULL
            AND manual_release_by > 0
            AND manual_release_reason IS NOT NULL
            AND char_length(manual_release_reason) BETWEEN 1 AND 500
            AND (
                (state = 'release_pending' AND manual_released_at IS NULL)
                OR (state = 'released' AND manual_released_at IS NOT NULL)
            )
        )
    );

CREATE INDEX usage_settlements_freeze_review_list ON usage_settlements (created_at DESC, id DESC)
    WHERE reserved_amount > 0 AND (
        state = 'needs_review'
        OR (freeze_review_at IS NOT NULL AND state IN ('release_pending', 'released'))
    );
