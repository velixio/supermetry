// Package rehydrate rebuilds the live-session cache from durable state after
// a process restart.
package rehydrate

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/enrich"
	"supermetry/internal/session"
)

// Run restores sessions active within the idle window before the later of
// now and the newest durable visit activity. Durable events rebuild the session shape;
// a newer sessions row supplies counts or activity not yet reflected there.
func Run(ctx context.Context, pool *pgxpool.Pool, store session.Store, now time.Time) (restored int, err error) {
	var reference time.Time
	if err := pool.QueryRow(ctx, `
SELECT coalesce(max(e.ts), $1::timestamptz)
FROM events e WHERE e.ts > $1 AND `+session.VisitEventSQL, now).Scan(&reference); err != nil {
		return 0, fmt.Errorf("find durable event watermark: %w", err)
	}
	cutoff := reference.Add(-session.IdleTimeout)

	// Every read below is bounded from the oldest moment a live session can have started, so
	// Postgres can skip the older partitions of events and sessions. Without the bound, each
	// live session scanned every partition: about 75 ms per session with 300 partitions, which
	// made startup take 10 seconds for 140 sessions and minutes for a busy instance.
	//
	// A live session started no earlier than the oldest start among session rows touched since
	// cutoff-IdleTimeout (the margin covers rows flushed a moment before the cutoff, since the
	// writer flushes within seconds). A live session with no row yet was flushed less than one
	// flush interval ago, so it started after the cutoff.
	var oldestLive time.Time
	if err := pool.QueryRow(ctx, `SELECT coalesce(min(start), $1::timestamptz) FROM sessions WHERE last >= $2`,
		cutoff, cutoff.Add(-session.IdleTimeout)).Scan(&oldestLive); err != nil {
		return 0, fmt.Errorf("find oldest live session start: %w", err)
	}
	lower := cutoff
	if oldestLive.Before(lower) {
		lower = oldestLive
	}

	// Events that follow a change of the site's retention have the new class. The visit
	// keeps the one that it began with.
	rows, err := pool.Query(ctx, `
WITH candidates AS MATERIALIZED (
    SELECT site_id, session_id
    FROM events
    WHERE ts >= $1
    UNION
    SELECT site_id, session_id
    FROM sessions
    WHERE last >= $1
), event_state AS (
    SELECT
        e.site_id,
        (array_agg(e.retention_class ORDER BY e.ts, e.tableoid, e.ctid))[1] AS retention_class,
        e.session_id,
        (array_agg(e.visitor_id ORDER BY e.ts, e.tableoid, e.ctid))[1] AS visitor_id,
        min(e.ts) AS start,
        max(e.ts) AS event_last,
        (array_agg(coalesce(e.local_day, e.ts::date) ORDER BY e.ts, e.tableoid, e.ctid))[1] AS local_day,
        coalesce((array_agg(e.path_id ORDER BY e.ts, e.tableoid, e.ctid)
            FILTER (WHERE e.kind = 0))[1], 0) AS entry_path,
        coalesce((array_agg(e.path_id ORDER BY e.ts DESC, e.tableoid DESC, e.ctid DESC)
            FILTER (WHERE e.kind = 0))[1], 0) AS exit_path,
        count(*) FILTER (WHERE e.kind = 0) AS pageviews,
        count(*) FILTER (WHERE e.kind = 1) AS events,
        coalesce(sum(e.engagement_ms), 0) AS engagement_ms,
        (array_agg(e.source_id ORDER BY e.ts, e.tableoid, e.ctid))[1] AS source_id,
        (array_agg(e.utm_source_id ORDER BY e.ts, e.tableoid, e.ctid))[1] AS utm_source_id,
        (array_agg(e.utm_medium_id ORDER BY e.ts, e.tableoid, e.ctid))[1] AS utm_medium_id,
        (array_agg(e.medium_id ORDER BY e.ts, e.tableoid, e.ctid))[1] AS medium_id,
        (array_agg(e.campaign_id ORDER BY e.ts, e.tableoid, e.ctid))[1] AS campaign_id,
        (array_agg(e.utm_content_id ORDER BY e.ts, e.tableoid, e.ctid))[1] AS utm_content_id,
        (array_agg(e.utm_term_id ORDER BY e.ts, e.tableoid, e.ctid))[1] AS utm_term_id,
        (array_agg(e.country ORDER BY e.ts, e.tableoid, e.ctid))[1] AS country,
        (array_agg(e.region_id ORDER BY e.ts, e.tableoid, e.ctid))[1] AS region_id,
        (array_agg(e.city_id ORDER BY e.ts, e.tableoid, e.ctid))[1] AS city_id,
        (array_agg(e.browser_id ORDER BY e.ts, e.tableoid, e.ctid))[1] AS browser_id,
        (array_agg(e.os_id ORDER BY e.ts, e.tableoid, e.ctid))[1] AS os_id,
		(array_agg(e.browser_ver_id ORDER BY e.ts, e.tableoid, e.ctid))[1] AS browser_ver_id,
		(array_agg(e.os_ver_id ORDER BY e.ts, e.tableoid, e.ctid))[1] AS os_ver_id,
		(array_agg(e.language_id ORDER BY e.ts, e.tableoid, e.ctid))[1] AS language_id,
		(array_agg(e.hostname_id ORDER BY e.ts, e.tableoid, e.ctid))[1] AS hostname_id,
		(array_agg(e.screen ORDER BY e.ts, e.tableoid, e.ctid))[1] AS screen,
		(array_agg(e.device ORDER BY e.ts, e.tableoid, e.ctid))[1] AS device
    FROM events AS e
    JOIN candidates AS c USING (site_id, session_id)
    WHERE e.ts >= $2 AND `+session.VisitEventSQL+`
    GROUP BY e.site_id, e.session_id
)
SELECT
    e.site_id,
    e.retention_class,
    e.session_id,
    e.visitor_id,
    coalesce(s.start, e.start),
    greatest(e.event_last, s.last),
    e.local_day,
    coalesce(nullif(s.entry_path, 0), e.entry_path),
    s.start is null
      or (s.entry_path = 0 and e.entry_path <> 0)
      or e.event_last > s.last
      or e.pageviews > s.pageviews
      or e.events > s.events
      or least(e.engagement_ms, 2147483647) > s.engagement_ms,
    case when s.pageviews >= e.pageviews and s.exit_path <> 0 then s.exit_path else e.exit_path end,
    greatest(e.pageviews, coalesce(s.pageviews, 0))::integer,
    greatest(e.events, coalesce(s.events, 0))::integer,
    least(greatest(e.engagement_ms, coalesce(s.engagement_ms, 0)), 2147483647)::integer,
    e.source_id,
    e.utm_source_id,
    e.utm_medium_id,
    e.medium_id,
    e.campaign_id,
    e.utm_content_id,
    e.utm_term_id,
    e.country,
    e.region_id,
    e.city_id,
    e.browser_id,
    e.os_id,
	e.browser_ver_id,
	e.os_ver_id,
	e.language_id,
	e.hostname_id,
	e.screen,
    e.device
FROM event_state AS e
LEFT JOIN LATERAL (
    SELECT start, last, entry_path, exit_path, pageviews, events, engagement_ms
    FROM sessions
    WHERE site_id = e.site_id
      AND retention_class = e.retention_class
      AND session_id = e.session_id
      AND start >= $2
    ORDER BY last DESC
    LIMIT 1
) AS s ON true
WHERE greatest(e.event_last, s.last) >= $1
ORDER BY e.site_id, e.session_id`, cutoff, lower)
	if err != nil {
		return 0, fmt.Errorf("load open sessions: %w", err)
	}
	defer rows.Close()

	snapshots := make([]session.Snapshot, 0)
	for rows.Next() {
		var snapshot session.Snapshot
		var screen int16
		if err := rows.Scan(
			&snapshot.SiteID,
			&snapshot.Retention,
			&snapshot.SessionID,
			&snapshot.VisitorID,
			&snapshot.Start,
			&snapshot.Last,
			&snapshot.LocalDay,
			&snapshot.Entry,
			&snapshot.NeedsFlush,
			&snapshot.Exit,
			&snapshot.Pageviews,
			&snapshot.Events,
			&snapshot.EngagementMS,
			&snapshot.Source,
			&snapshot.UTMSource,
			&snapshot.UTMMedium,
			&snapshot.Medium,
			&snapshot.Campaign,
			&snapshot.UTMContent,
			&snapshot.UTMTerm,
			&snapshot.Country,
			&snapshot.Region,
			&snapshot.City,
			&snapshot.Browser,
			&snapshot.OS,
			&snapshot.BrowserVer,
			&snapshot.OSVer,
			&snapshot.Language,
			&snapshot.Hostname,
			&screen,
			&snapshot.Device,
		); err != nil {
			return 0, fmt.Errorf("scan open session: %w", err)
		}
		snapshot.Bounce = snapshot.Pageviews == 1 && snapshot.Events == 0
		snapshot.ScreenBucket = enrich.ScreenBucket(int(screen))
		snapshots = append(snapshots, snapshot)
	}
	if err := rows.Err(); err != nil {
		return 0, fmt.Errorf("iterate open sessions: %w", err)
	}

	if recorder, ok := store.(session.ActivityRecorder); ok {
		if err := restoreActivity(ctx, pool, recorder, now); err != nil {
			return 0, err
		}
	}
	store.Restore(snapshots)
	return len(snapshots), nil
}

// Minute totals cannot tell whether two minutes shared a visitor. Replay the
// accepted activity in time order so the bounded feed keeps the newest rows.
func restoreActivity(ctx context.Context, pool *pgxpool.Pool, recorder session.ActivityRecorder, now time.Time) error {
	rows, err := pool.Query(ctx, `
SELECT site_id, ts, visitor_id, kind, path_id, name_id, country, city_id, device, browser_id, source_id
FROM events e
WHERE ts BETWEEN $1 AND $2 AND kind IN (0, 1) AND `+session.VisitEventSQL+`
ORDER BY ts`, now.Add(-session.IdleTimeout), now.Add(5*time.Minute))
	if err != nil {
		return fmt.Errorf("load realtime activity: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var a session.Activity
		if err := rows.Scan(&a.SiteID, &a.Timestamp, &a.VisitorID, &a.Kind, &a.PathID, &a.NameID,
			&a.Country, &a.CityID, &a.Device, &a.BrowserID, &a.SourceID); err != nil {
			return fmt.Errorf("scan realtime activity: %w", err)
		}
		recorder.RecordActivity(a)
	}
	return rows.Err()
}
