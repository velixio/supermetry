-- detail_removed_at marks a closed day whose totals are final: the rows of its single visits
-- are gone or are being deleted. Nothing sets it yet. Only a day that had visits may be
-- marked: it then has a row in rollup_day, so imported numbers never stand in for it.
--
-- Closing a marked day again would count the rows that are left, down to none. Every rebuild
-- also raises the version in its transaction, so refusing that undoes the rebuild, also one
-- of an older server that does not know the column.
ALTER TABLE day_close ADD COLUMN detail_removed_at timestamptz;

CREATE FUNCTION day_close_keep_totals() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    RAISE EXCEPTION 'the totals of day % of site % are final, because its single visits are removed', OLD.day, OLD.site_id;
END;
$$;

CREATE TRIGGER day_close_keep_totals BEFORE UPDATE ON day_close
FOR EACH ROW WHEN (OLD.detail_removed_at IS NOT NULL AND NEW.version IS DISTINCT FROM OLD.version)
EXECUTE FUNCTION day_close_keep_totals();

-- A marked day is not put on the list of days to close again.
CREATE FUNCTION dirty_day_skip_final() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    IF EXISTS (
        SELECT 1 FROM day_close
        WHERE site_id = NEW.site_id AND day = NEW.day AND detail_removed_at IS NOT NULL
    ) THEN
        RETURN NULL;
    END IF;
    RETURN NEW;
END;
$$;

CREATE TRIGGER dirty_day_skip_final BEFORE INSERT ON dirty_day
FOR EACH ROW EXECUTE FUNCTION dirty_day_skip_final();
