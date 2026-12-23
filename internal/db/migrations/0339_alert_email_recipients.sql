-- Who already has an email that may be tried again: SHA-256 of the row, the
-- channel and the address. Older versions ignore these columns.
ALTER TABLE alert_delivery_log
    ADD COLUMN sent_to bytea[],
    ADD COLUMN recipients_failed integer CHECK (recipients_failed >= 0),
    ADD COLUMN recipients_total integer CHECK (recipients_total >= 0);
ALTER TABLE app_issue_webhook_outbox ADD COLUMN sent_to bytea[];
