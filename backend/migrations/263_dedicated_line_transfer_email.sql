ALTER TABLE dedicated_line_transfers
    ADD COLUMN IF NOT EXISTS admin_notification_claimed_at TIMESTAMPTZ,
    ADD COLUMN IF NOT EXISTS admin_notified_at TIMESTAMPTZ;

-- Re-notify still-pending requests on upgrade. Closed requests need no notice.
UPDATE dedicated_line_transfers
SET admin_notified_at = NOW()
WHERE admin_notified_at IS NULL AND status <> 'pending';

CREATE INDEX IF NOT EXISTS dedicated_line_transfer_notification_due
    ON dedicated_line_transfers (id)
    WHERE status = 'pending' AND admin_notified_at IS NULL;
