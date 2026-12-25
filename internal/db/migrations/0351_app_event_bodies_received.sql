-- When the event of a body arrived. Its ts is the time of the device, which can be days
-- before that. It is null for bodies from before this migration, and for those that an
-- older server stores while it still runs.
ALTER TABLE app_event_bodies ADD COLUMN received_at timestamptz;
