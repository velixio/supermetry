-- Who already has an email that may be tried again, and for whom it failed: SHA-256
-- of the row, the channel, the address and which of the two. Older versions ignore
-- these columns.
ALTER TABLE alert_delivery_log
    ADD COLUMN sent_to bytea[],
    ADD COLUMN recipients_failed integer CHECK (recipients_failed >= 0),
    ADD COLUMN recipients_total integer CHECK (recipients_total >= 0);
ALTER TABLE app_issue_webhook_outbox
    ADD COLUMN sent_to bytea[],
    ADD COLUMN email_heard_at timestamptz;
-- email_tried_at: when an email of the alert was last tried; the next run starts with
-- the oldest. email_heard_at, also above: when the mail server last got as far as a
-- recipient; a waiting email is given up only when that has not happened for long.
ALTER TABLE alerts
    ADD COLUMN email_tried_at timestamptz,
    ADD COLUMN email_heard_at timestamptz;
