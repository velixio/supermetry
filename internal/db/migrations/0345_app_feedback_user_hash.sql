-- The keyed hash of the ID of the user who wrote the feedback, the same as in
-- app_events.user_hash, so that the erasure of a user finds it also without its event.
-- It is null when nothing says who wrote it. Pages, API and exports do not show it.
ALTER TABLE app_feedback ADD COLUMN user_hash bytea NULL;
CREATE INDEX app_feedback_user_idx ON app_feedback (site_id, user_hash) WHERE user_hash IS NOT NULL;

-- Stored feedback gets the hash of its event from the running server, see
-- internal/feedbackcopy. This is its position; without the key there is nothing to do.
UPDATE instance_settings SET settings = settings || '{"app_feedback_user_copy": {"after": 0}}'
WHERE EXISTS (SELECT 1 FROM app_feedback);
