-- What a finished profile erasure could not match to one person. NULL means
-- not known: the request is not done, or was done before these columns.
ALTER TABLE profile_erasure_requests
    ADD COLUMN custom_events_kept bigint CHECK (custom_events_kept >= 0),
    ADD COLUMN shared_sessions_kept bigint CHECK (shared_sessions_kept >= 0);

-- The erased profile's part was removed from this session; the rest of it
-- belongs to someone else.
ALTER TABLE profile_erasure_sessions
    ADD COLUMN trimmed boolean NOT NULL DEFAULT false;

-- Finished requests used to keep their work list, which names the erased
-- visitor's sessions and times. The worker now clears it itself.
DELETE FROM profile_erasure_sessions work
USING profile_erasure_requests request
WHERE request.id = work.request_id AND request.status = 'done';
