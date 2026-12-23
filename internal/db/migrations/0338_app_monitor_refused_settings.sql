-- Which setting of the last monitor_config an existing monitor did not take:
-- its check-in is stored and the monitor keeps the old value. Null: none.
ALTER TABLE app_monitors
    ADD COLUMN refused_settings text NULL CHECK (refused_settings IN ('timezone', 'schedule'));
