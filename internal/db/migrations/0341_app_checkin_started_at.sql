-- When a run started, if its row is older: a run that starts late takes over the
-- row of the missed check-in. Null: it started at ts. Earlier releases ignore it.
ALTER TABLE app_checkins ADD COLUMN started_at timestamptz;

-- Such runs that are going on now. The start was the last thing that happened to
-- the monitor, unless there is a newer row.
UPDATE app_checkins c SET started_at = m.last_checkin_at
FROM app_monitors m
WHERE c.status = 'in_progress' AND c.ts >= now() - interval '49 hours'
  AND m.id = c.monitor_id AND m.last_checkin_at > c.ts
  AND NOT EXISTS (SELECT 1 FROM app_checkins n WHERE n.monitor_id = c.monitor_id AND n.ts > c.ts);

-- Runs older than that never got a time-out. From now on they do, but not those
-- of long ago.
UPDATE app_checkins SET status = 'timeout' WHERE status = 'in_progress' AND ts < now() - interval '49 hours';
