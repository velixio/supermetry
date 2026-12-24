-- What alert rules report about cron monitors: one row when a monitor starts
-- failing (error, missed, timeout), when it works again (ok) and when a failing
-- one is disabled or deleted (disabled). at is when that was noticed, which can
-- be long after the run started. The rows of a monitor are in the order of id.
-- monitor_id is not a foreign key: the last row outlives a deleted monitor.
CREATE TABLE app_monitor_events (
    id          bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    site_id     integer     NOT NULL,
    monitor_id  bigint      NOT NULL,
    slug        text        NOT NULL,
    environment text        NOT NULL,
    status      text        NOT NULL CHECK (status IN ('error', 'missed', 'timeout', 'ok', 'disabled')),
    at          timestamptz NOT NULL,
    expected_at timestamptz,
    release     text,
    -- The time that earlier releases gave the event: it is in the key of an alert they sent.
    old_at      timestamptz
);
CREATE INDEX app_monitor_events_site_idx ON app_monitor_events (site_id, at);

-- Earlier releases kept this in failure_status and recovery_at of app_checkins,
-- which are no longer written. A failure has the time of its row there, which is
-- the start of the run. Runs can overlap, so the failure with the latest row need
-- not be the last one. Only the failure that a monitor is in now matters: it came
-- after the last recovery. The others keep the time of their row.
-- known is the latest time that a failure is known to have existed: a time-out
-- comes after the maximum runtime, and an alert after the failure it reports.
-- If no failure is known to be later than the last recovery, the status decides.
WITH crossings AS (
    SELECT c.*, m.slug, m.environment, m.status AS now_status,
        max(c.recovery_at) OVER (PARTITION BY c.monitor_id) AS recovered,
        CASE WHEN m.status IN ('error', 'missed', 'timeout') AND c.failure_status IS NOT NULL THEN greatest(
            CASE WHEN c.failure_status = 'timeout' THEN least(c.ts + m.max_runtime_minutes * interval '1 minute', now()) ELSE c.ts END,
            (SELECT max(f.fired_at) FROM alerts a JOIN app_alert_fired f ON f.alert_id = a.id AND f.fired_at >= c.ts AND f.dedup_key IN (
                'monitor:' || c.monitor_id || ':' || (extract(epoch FROM c.ts) * 1000000)::bigint || ':' || c.failure_status,
                'monitor:' || c.monitor_id || ':' || extract(epoch FROM coalesce(c.expected_at, c.ts))::bigint || ':' || c.failure_status)
             WHERE a.site_id = c.site_id)) END AS known
    FROM app_checkins c JOIN app_monitors m ON m.id = c.monitor_id
    WHERE c.ts >= now() - interval '4 days' AND (c.failure_status IS NOT NULL OR c.recovery_at IS NOT NULL)
), ranked AS (
    SELECT *, known IS NOT NULL AND 1 = row_number() OVER (PARTITION BY monitor_id
        ORDER BY known IS NULL, coalesce(known > recovered, true) DESC, failure_status = now_status DESC, known DESC, ts DESC) AS is_last
    FROM crossings
)
INSERT INTO app_monitor_events (site_id, monitor_id, slug, environment, status, at, expected_at, release, old_at)
SELECT site_id, monitor_id, slug, environment, status, at, expected_at, release, old_at FROM (
    SELECT site_id, monitor_id, slug, environment, failure_status AS status, expected_at, release, ts AS old_at,
        CASE WHEN is_last THEN greatest(known, recovered + interval '1 microsecond', max(ts) OVER (PARTITION BY monitor_id)) ELSE ts END AS at, is_last
    FROM ranked WHERE failure_status IS NOT NULL
    UNION ALL
    SELECT site_id, monitor_id, slug, environment, 'ok', expected_at, release, recovery_at, recovery_at, false
    FROM ranked WHERE recovery_at IS NOT NULL
) e ORDER BY is_last, at, status = 'ok';

-- Last, because it keeps other writes to sites waiting until the migration ends.
ALTER TABLE app_monitor_events ADD CONSTRAINT app_monitor_events_site_id_fkey FOREIGN KEY (site_id) REFERENCES sites(id) ON DELETE CASCADE;
