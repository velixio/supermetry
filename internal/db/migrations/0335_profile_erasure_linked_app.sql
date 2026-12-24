-- Deleting a profile also covers the app project its website sends diagnostic
-- reports to. The app and the person's keyed hash there are recorded with the
-- request, because the profile row is gone before the request is done; the hash
-- is cleared when it is. All NULL: no linked app, or a request from before.
ALTER TABLE profile_erasure_requests
    ADD COLUMN linked_app_id integer,
    ADD COLUMN linked_app_hash bytea CHECK (octet_length(linked_app_hash) = 32),
    ADD COLUMN linked_app_events_anonymized bigint CHECK (linked_app_events_anonymized >= 0),
    ADD COLUMN linked_app_records_kept bigint CHECK (linked_app_records_kept >= 0);
