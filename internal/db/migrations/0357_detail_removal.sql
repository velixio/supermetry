-- The job that removes the single visits of old days keeps its state here.
--
-- detail_removal_day has one row for each day that was marked, see day_close.detail_removed_at,
-- for as long as the project exists. Nothing is deleted before due_at. began_at is set before
-- the first deletion: from then on the stored totals are the only copy, and the mark cannot be
-- taken back. finished_at is set when no row of a single visit is left. checksum covers all
-- totals of the day as they were when it was marked, and marked_with counts what the day had
-- then, to see whether a visit was deleted since. own_day says that the day had a visit, an event
-- or a raw row that kept imported numbers away from it: they stay away. Without one, and without
-- a row in rollup_day, they show as before the mark. own_until_finished says that only raw rows
-- without a page view or event did so. Those would have expired, so own_day ends with them. rows
-- counts by table what was deleted, with the recordings, and came_back those that were found and
-- deleted after finished_at.
CREATE TABLE detail_removal_day (
    site_id integer NOT NULL,
    day date NOT NULL,
    marked_at timestamptz NOT NULL,
    marked_by text NOT NULL,
    due_at timestamptz NOT NULL,
    began_at timestamptz,
    finished_at timestamptz,
    version integer NOT NULL,
    program text NOT NULL,
    checksum text NOT NULL,
    marked_with jsonb NOT NULL,
    own_day boolean NOT NULL,
    own_until_finished boolean NOT NULL DEFAULT false,
    rows jsonb NOT NULL DEFAULT '{}',
    checked_at timestamptz,
    came_back jsonb,
    came_back_at timestamptz,
    PRIMARY KEY (site_id, day),
    -- In hours, because the length of days depends on the time zone of the session.
    CHECK (due_at >= marked_at + interval '168 hours'),
    CHECK (finished_at IS NULL OR began_at IS NOT NULL)
);

CREATE INDEX detail_removal_day_left ON detail_removal_day (site_id, day) WHERE finished_at IS NULL;

-- detail_removal_counted proves for raw rows that are still there that they were counted. A visit
-- over midnight is counted on the day it began, and its raw rows are part of both days. Before the
-- visits of visit_day are deleted, each raw row of them on another day leaves the SHA-256 of what
-- it is, and how many such rows there are. One more row has the hash of the visit and the milliseconds
-- of its engagement on that day. They go when that day is finished or has no raw events left. A hash leads to
-- nobody: it takes the random number of the visit and a time to the microsecond to find it again.
CREATE TABLE detail_removal_counted (
    site_id integer NOT NULL,
    day date NOT NULL,
    visit_day date NOT NULL,
    proof bytea NOT NULL,
    rows integer NOT NULL,
    PRIMARY KEY (site_id, day, visit_day, proof)
);

-- detail_removal is what the job last found for a project. reason is a code, or null if nothing
-- holds the project up, and since is when that reason began. days_kept counts the days that are
-- old enough and still have their visits. worked_at is when a run last did something for the
-- project: the one that has waited longest is the first in the next run. It is a table of its own,
-- so that the job does not write to sites.
CREATE TABLE detail_removal (
    site_id integer PRIMARY KEY,
    checked_at timestamptz,
    reason text,
    since timestamptz,
    days_kept integer NOT NULL DEFAULT 0,
    worked_at timestamptz,
    paused_at timestamptz,
    paused_by text,
    CHECK ((reason IS NULL) = (since IS NULL)),
    CHECK ((paused_at IS NULL) = (paused_by IS NULL))
);

-- detail_removal_day_kept says for a day that keeps its visits what the last look at it found.
-- version is that of the day then: with the same one the day is not looked at again for a day. If
-- its totals differ from the visits, checksum covers what was compared. With accepted_by a person
-- has decided for the totals as they were then: that counts as long as version, checksum and found
-- are the same.
CREATE TABLE detail_removal_day_kept (
    site_id integer NOT NULL,
    day date NOT NULL,
    reason text NOT NULL,
    found text NOT NULL DEFAULT '',
    checked_at timestamptz NOT NULL,
    version integer,
    checksum text,
    accepted_by text,
    PRIMARY KEY (site_id, day)
);

-- detail_removal_state is about all projects. last_run_at is by the clock of the database: after
-- a long time without a run nothing is deleted before waits_until. In a database that was restored
-- the job is paused. reason is why the last run did nothing.
-- identity is what tells this database from a copy of it.
CREATE TABLE detail_removal_state (
    singleton boolean PRIMARY KEY DEFAULT true CHECK (singleton),
    last_run_at timestamptz,
    waits_until timestamptz,
    identity text,
    reason text,
    paused_at timestamptz,
    paused_by text,
    pause_reason text,
    CHECK ((paused_at IS NULL) = (paused_by IS NULL))
);
INSERT INTO detail_removal_state DEFAULT VALUES;

-- The mark of a day can be taken back as long as nothing was deleted. This also raises the
-- version. Every other change of the version or of the mark is still refused.
CREATE OR REPLACE FUNCTION day_close_keep_totals() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    IF NEW.detail_removed_at IS NULL AND NEW.version = OLD.version + 1 AND NEW.status = OLD.status
       AND NOT EXISTS (
        SELECT 1 FROM detail_removal_day
        WHERE site_id = OLD.site_id AND day = OLD.day AND began_at IS NOT NULL
    ) THEN
        RETURN NEW;
    END IF;
    RAISE EXCEPTION 'the totals of day % of site % are final, because its single visits are removed', OLD.day, OLD.site_id;
END;
$$;

DROP TRIGGER day_close_keep_totals ON day_close;
CREATE TRIGGER day_close_keep_totals BEFORE UPDATE ON day_close
FOR EACH ROW WHEN (OLD.detail_removed_at IS NOT NULL
    AND (NEW.version IS DISTINCT FROM OLD.version OR NEW.detail_removed_at IS DISTINCT FROM OLD.detail_removed_at))
EXECUTE FUNCTION day_close_keep_totals();
