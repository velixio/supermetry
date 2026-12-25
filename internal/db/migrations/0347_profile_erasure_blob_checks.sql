-- A file of a finished request is looked for again later: a server can upload a
-- recording that it still had on its own disk. deletions counts how often the file
-- was deleted since it was listed, and next_at is when the next look is due.
-- deleted_at is set after the last one.
ALTER TABLE profile_erasure_blobs
    ADD COLUMN deletions smallint NOT NULL DEFAULT 0,
    ADD COLUMN next_at timestamptz NOT NULL DEFAULT now();

CREATE INDEX profile_erasure_blobs_open_idx
    ON profile_erasure_blobs (next_at) WHERE deleted_at IS NULL;
