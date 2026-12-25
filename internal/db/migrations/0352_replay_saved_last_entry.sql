-- A recording can have several entries, and they are merged into one. The marks of the
-- people who saved it go with its last entry, not with the first one that is deleted.
-- Most recordings are not saved, and then there is nothing to look for. The lock on the
-- marks lets two deletions of one recording look one after the other: the second one sees
-- what the first one has deleted.
CREATE OR REPLACE FUNCTION delete_replay_saved_marker() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    IF NOT EXISTS (
        SELECT 1 FROM replay_saved
        WHERE site_id = OLD.site_id AND session_id = OLD.session_id
    ) THEN
        RETURN OLD;
    END IF;
    PERFORM 1 FROM replay_saved
    WHERE site_id = OLD.site_id AND session_id = OLD.session_id
    ORDER BY user_id FOR UPDATE;
    IF NOT EXISTS (
        SELECT 1 FROM replay_sessions
        WHERE site_id = OLD.site_id AND session_id = OLD.session_id
    ) THEN
        DELETE FROM replay_saved
        WHERE site_id = OLD.site_id AND session_id = OLD.session_id;
    END IF;
    RETURN OLD;
END;
$$;
