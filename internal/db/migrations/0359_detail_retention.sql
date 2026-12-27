-- detail_retention says what a project keeps of days that are older than its retention period:
-- 'keep' leaves their single visits, 'totals' lets the job of detail_removal_day delete them.
-- The default is 'keep', so existing projects and those that an older server creates keep them.
--
-- detail_removal_since is when 'totals' was chosen, or when the retention period was last made
-- shorter with it. Nothing is deleted in the 7 days after it. It is null for a project that has
-- had 'totals' from the start. A trigger sets it, so that it does not matter which server or
-- program changes the row. A demo project always keeps everything.
ALTER TABLE sites
    ADD COLUMN detail_retention text NOT NULL DEFAULT 'keep',
    ADD COLUMN detail_removal_since timestamptz,
    ADD CONSTRAINT sites_detail_retention_check CHECK (detail_retention IN ('keep', 'totals')),
    ADD CONSTRAINT sites_detail_retention_demo_check CHECK (NOT is_demo OR detail_retention = 'keep');

CREATE FUNCTION sites_detail_removal_since() RETURNS trigger
LANGUAGE plpgsql AS $$
BEGIN
    -- Older servers can shorten the period without asking about visit details.
    IF OLD.detail_retention = 'totals' AND NEW.detail_retention = 'totals'
       AND current_setting('supermetry.detail_removal_confirmed', true) IS DISTINCT FROM 'yes' THEN
        NEW.detail_retention := 'keep';
    ELSE
        NEW.detail_removal_since := clock_timestamp();
    END IF;
    RETURN NEW;
END;
$$;

-- A retention_class of 0 means that raw events are kept for ever, so any other one is shorter.
CREATE TRIGGER sites_detail_removal_since BEFORE UPDATE ON sites
FOR EACH ROW WHEN (NEW.detail_retention <> 'keep' AND (
    NEW.detail_retention IS DISTINCT FROM OLD.detail_retention
    OR NEW.retention_class <> 0 AND (OLD.retention_class = 0 OR NEW.retention_class < OLD.retention_class)))
EXECUTE FUNCTION sites_detail_removal_since();
