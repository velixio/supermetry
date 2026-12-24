-- What alert rules report about cron monitors: one row when a monitor starts
-- failing (error, missed, timeout), when it works again (ok) and when a failing
-- one is disabled or deleted (disabled). at is when that was noticed, which can
-- be long after the run started. The rows of a monitor are in the order of id.
-- monitor_id is not a foreign key: the last row outlives a deleted monitor.
CREATE TABLE app_monitor_events (
    id          bigint GENERATED ALWAYS AS IDENTITY PRIMARY KEY,
    site_id     integer     NOT NULL REFERENCES sites(id) ON DELETE CASCADE,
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
-- which are no longer written. A failure has the time of its row there, so a
-- recovery during a long run looks later than the time-out of that run. If the
-- monitor is failing now, its newest failure came last.
INSERT INTO app_monitor_events (site_id, monitor_id, slug, environment, status, at, expected_at, release, old_at)
SELECT site_id, monitor_id, slug, environment, status, at, expected_at, release, old_at FROM (
    SELECT c.site_id, c.monitor_id, m.slug, m.environment, c.failure_status AS status, c.expected_at, c.release, c.ts AS old_at,
        CASE WHEN m.status IN ('error', 'missed', 'timeout') AND c.ts = max(c.ts) FILTER (WHERE c.failure_status IS NOT NULL) OVER w
            THEN greatest(c.ts, max(c.recovery_at) OVER w + interval '1 microsecond') ELSE c.ts END AS at
    FROM app_checkins c JOIN app_monitors m ON m.id = c.monitor_id
    WHERE c.ts >= now() - interval '4 days' AND (c.failure_status IS NOT NULL OR c.recovery_at IS NOT NULL)
    WINDOW w AS (PARTITION BY c.monitor_id)
    UNION ALL
    SELECT c.site_id, c.monitor_id, m.slug, m.environment, 'ok', c.expected_at, c.release, c.recovery_at, c.recovery_at
    FROM app_checkins c JOIN app_monitors m ON m.id = c.monitor_id
    WHERE c.ts >= now() - interval '4 days' AND c.recovery_at IS NOT NULL
) e WHERE status IS NOT NULL ORDER BY at, status = 'ok';
