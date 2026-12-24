// Package retention expires hot-tier partitions and erases removed sites.
package retention

import (
	"context"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/db"
)

// HeatmapDays is how long heatmap clicks are kept at least, whatever the site's retention.
const HeatmapDays = 90

var eraseTables = []string{
	"site_bot_rule_daily",
	"site_drop_daily",
	"heatmap_cells",
	"app_events",
	"app_event_bodies",
	"app_event_attachments",
	"app_issue_daily",
	"app_issue_hourly",
	"app_issue_tags",
	"span_hourly",
	"span_hour_state",
	"span_groups",
	"app_saved_views",
	"app_release_daily",
	"app_active_day",
	"app_sessions",
	"app_checkins",
	"app_monitors",
	"app_monitor_events",
	"app_session_daily",
	"app_issue_webhook_outbox",
	"app_issue_webhooks",
	"app_feedback",
	"app_issue_activity",
	"app_issue_comments",
	"app_ownership_rules",
	"app_grouping_rules",
	"user_notification_prefs",
	"app_issues",
	"app_hash_secrets",
	"app_erasure_requests",
	"app_artifact_files",
	"app_debug_files",
	"app_missing_debug_files",
	"app_client_reports",
	"spans",
	"logs",
	"metric_points",
	"metric_hourly",
	"events",
	"sessions",
	"profiles",
	"profile_tombstones",
	"sessions_closed",
	"verified_page_sessions",
	"verified_page_day",
	"custom_closed",
	"cube_day",
	"visitor_day",
	"rollup_day",
	"rollup_day_dim",
	"rollup_month_dim",
	"rollup_month_done",
	"rollup_block_dim",
	"rollup_block_done",
	"day_close",
	"dirty_day",
}

// HeatmapStart is the first UTC day whose clicks are certain to be kept. Clicks
// are dropped by whole months, as soon as a month has nothing newer than
// HeatmapDays.
func HeatmapStart(now time.Time) time.Time {
	now = now.UTC()
	cutoff := time.Date(now.Year(), now.Month(), now.Day(), 0, 0, 0, 0, time.UTC).AddDate(0, 0, -HeatmapDays)
	return cutoff.AddDate(0, 0, 1-cutoff.Day())
}

// RawExpired says whether Run drops a partition that ends at to. The class must
// not be db.RetForever.
func RawExpired(class db.RetentionClass, to, now time.Time) bool {
	return to.Before(now.AddDate(0, 0, -int(class)-1))
}

// Run drops expired hot-tier leaf partitions. A retention class keeps its
// configured number of days plus one day of closing slack.
func Run(ctx context.Context, pool *pgxpool.Pool, now time.Time) ([]string, error) {
	if err := deleteExpiredDropStats(ctx, pool, now); err != nil {
		return nil, err
	}
	if err := deleteExpiredPixelViews(ctx, pool, now); err != nil {
		return nil, err
	}
	if err := deleteExpiredHourlyImpressions(ctx, pool, now); err != nil {
		return nil, err
	}
	if err := deleteExpiredAppRollups(ctx, pool, now); err != nil {
		return nil, err
	}
	// Missing-symbols rows are transient hints, not site data: a fixed 30 days
	// of silence ends them whatever the retention class.
	if _, err := pool.Exec(ctx, "delete from app_missing_debug_files where last_seen < $1", now.AddDate(0, 0, -30)); err != nil {
		return nil, fmt.Errorf("delete stale missing debug files: %w", err)
	}
	// Alert rules look back one day; 30 days is also how long they know what they sent.
	if _, err := pool.Exec(ctx, "delete from app_monitor_events where at < $1", now.AddDate(0, 0, -30)); err != nil {
		return nil, fmt.Errorf("delete old monitor events: %w", err)
	}
	var expired []db.Partition
	for _, table := range []string{"events", "sessions"} {
		partitions, err := db.ListPartitions(ctx, pool, table)
		if err != nil {
			return nil, fmt.Errorf("list %s retention partitions: %w", table, err)
		}
		for _, partition := range partitions {
			if partition.Class == db.RetForever {
				continue
			}
			if RawExpired(partition.Class, partition.To, now) {
				expired = append(expired, partition)
			}
		}
	}
	heatmapPartitions, err := db.ListMonthlyPartitions(ctx, pool, "heatmap_cells")
	if err != nil {
		return nil, fmt.Errorf("list heatmap retention partitions: %w", err)
	}
	utcNow := now.UTC()
	heatmapStart := HeatmapStart(now)
	for _, partition := range heatmapPartitions {
		if !partition.To.After(heatmapStart) {
			expired = append(expired, partition)
		}
	}
	replayPartitions, err := db.ListMonthlyPartitions(ctx, pool, "replay_sessions")
	if err != nil {
		return nil, fmt.Errorf("list replay retention partitions: %w", err)
	}
	currentMonth := time.Date(utcNow.Year(), utcNow.Month(), 1, 0, 0, 0, 0, time.UTC)
	for _, partition := range replayPartitions {
		if partition.To.After(currentMonth) {
			continue
		}
		var empty bool
		query := fmt.Sprintf("select not exists(select 1 from %s limit 1)", pgx.Identifier{partition.Name}.Sanitize())
		if err := pool.QueryRow(ctx, query).Scan(&empty); err != nil {
			return nil, fmt.Errorf("check replay retention partition %s: %w", partition.Name, err)
		}
		if empty {
			expired = append(expired, partition)
		}
	}
	for _, table := range []string{"app_events", "app_sessions"} {
		appPartitions, err := expiredAppEventPartitions(ctx, pool, table, now)
		if err != nil {
			return nil, err
		}
		expired = append(expired, appPartitions...)
	}
	for _, table := range []string{"app_event_bodies", "app_event_attachments"} {
		bodyPartitions, err := expiredAppEventBodyPartitions(ctx, pool, now, table, appEventBodyRetentionDays)
		if err != nil {
			return nil, err
		}
		expired = append(expired, bodyPartitions...)
	}
	checkinPartitions, err := expiredAppEventBodyPartitions(ctx, pool, now, "app_checkins", appCheckinRetentionDays)
	if err != nil {
		return nil, err
	}
	expired = append(expired, checkinPartitions...)
	spanPartitions, err := expiredSpanPartitions(ctx, pool, now)
	if err != nil {
		return nil, err
	}
	expired = append(expired, spanPartitions...)
	logPartitions, err := expiredLogPartitions(ctx, pool, now)
	if err != nil {
		return nil, err
	}
	expired = append(expired, logPartitions...)
	metricPartitions, err := expiredMetricPartitions(ctx, pool, now)
	if err != nil {
		return nil, err
	}
	expired = append(expired, metricPartitions...)
	hourlyPartitions, err := expiredMetricHourlyPartitions(ctx, pool, now)
	if err != nil {
		return nil, err
	}
	expired = append(expired, hourlyPartitions...)
	sort.Slice(expired, func(i, j int) bool { return expired[i].Name < expired[j].Name })

	dropped := make([]string, 0, len(expired))
	for _, partition := range expired {
		parent := partitionParent(partition.Name)
		if _, err := pool.Exec(ctx, fmt.Sprintf(
			"ALTER TABLE %s DETACH PARTITION %s CONCURRENTLY",
			pgx.Identifier{parent}.Sanitize(),
			pgx.Identifier{partition.Name}.Sanitize(),
		)); err != nil {
			return dropped, fmt.Errorf("detach expired partition %s: %w", partition.Name, err)
		}
		if _, err := pool.Exec(ctx, "DROP TABLE "+pgx.Identifier{partition.Name}.Sanitize()); err != nil {
			return dropped, fmt.Errorf("drop expired partition %s: %w", partition.Name, err)
		}
		dropped = append(dropped, partition.Name)
	}
	return dropped, nil
}

// Erase removes a site's analytics rows in bounded batches across every tier.
func Erase(ctx context.Context, pool *pgxpool.Pool, siteID int32, batch int, pause time.Duration) error {
	if batch <= 0 {
		return fmt.Errorf("erase batch must be positive")
	}
	for {
		tag, err := pool.Exec(ctx, `delete from pixel_views_daily
			where ctid in (
				select v.ctid from pixel_views_daily v join pixels p on p.id=v.pixel_id
				where p.site_id=$1 limit $2
			)`, siteID, batch)
		if err != nil {
			return fmt.Errorf("erase site %d from pixel_views_daily: %w", siteID, err)
		}
		if tag.RowsAffected() < int64(batch) {
			break
		}
		if err := wait(ctx, pause); err != nil {
			return err
		}
	}
	for _, table := range eraseTables {
		identifier := pgx.Identifier{table}.Sanitize()
		query := fmt.Sprintf(`DELETE FROM %s
WHERE (tableoid, ctid) IN (
  SELECT tableoid, ctid FROM %s WHERE site_id = $1 LIMIT $2
)`, identifier, identifier)
		for {
			tag, err := pool.Exec(ctx, query, siteID, batch)
			if err != nil {
				return fmt.Errorf("erase site %d from %s: %w", siteID, table, err)
			}
			if tag.RowsAffected() < int64(batch) {
				break
			}
			if err := wait(ctx, pause); err != nil {
				return err
			}
		}
	}
	return nil
}

// pixelSiteZone is a pixel project's id, retention class and time zone.
type pixelSiteZone struct {
	id        int32
	retention int
	timezone  string
}

// listPixelSites returns every site that can hold pixel data. Local cutoffs are
// computed in Go, not SQL: a database built without every tz alias (for example
// Asia/Calcutta) rejects zone names that Go accepts, and one such site must not
// stop retention for all of them. An unknown zone name falls back to UTC.
func listPixelSites(ctx context.Context, pool *pgxpool.Pool) ([]pixelSiteZone, error) {
	rows, err := pool.Query(ctx, "select id, retention_class, timezone from sites")
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var sites []pixelSiteZone
	for rows.Next() {
		var site pixelSiteZone
		if err := rows.Scan(&site.id, &site.retention, &site.timezone); err != nil {
			return nil, err
		}
		sites = append(sites, site)
	}
	return sites, rows.Err()
}

// localTime is now in the site's zone, or UTC when the name is unknown.
func (s pixelSiteZone) localTime(now time.Time) time.Time {
	location, err := time.LoadLocation(s.timezone)
	if err != nil {
		location = time.UTC
	}
	return now.In(location)
}

// deleteExpiredPixelViews applies each pixel project's retention class to its
// small, unpartitioned daily table, in the project's time zone.
func deleteExpiredPixelViews(ctx context.Context, pool *pgxpool.Pool, now time.Time) error {
	sites, err := listPixelSites(ctx, pool)
	if err != nil {
		return fmt.Errorf("list sites for pixel view retention: %w", err)
	}
	for _, site := range sites {
		if site.retention == 0 {
			continue
		}
		local := site.localTime(now)
		cutoff := time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, time.UTC).AddDate(0, 0, -site.retention-1)
		if _, err := pool.Exec(ctx, `
			delete from pixel_views_daily v using pixels p
			where v.pixel_id = p.id and p.site_id = $1 and v.day < $2`, site.id, cutoff); err != nil {
			return fmt.Errorf("delete expired pixel views: %w", err)
		}
	}
	return nil
}

// deleteExpiredAppRollups applies each app project's retention class to its
// rollup tables: daily rows older than the class plus one day of closing slack
// in the site's local day (the same slack as the raw tiers), hourly rows older
// than the class on the UTC clock. Forever (0) keeps everything.
func deleteExpiredAppRollups(ctx context.Context, pool *pgxpool.Pool, now time.Time) error {
	rows, err := pool.Query(ctx, "select id, retention_class, timezone from sites where kind = 'app'")
	if err != nil {
		return fmt.Errorf("list sites for app rollup retention: %w", err)
	}
	var sites []pixelSiteZone
	for rows.Next() {
		var site pixelSiteZone
		if err := rows.Scan(&site.id, &site.retention, &site.timezone); err != nil {
			rows.Close()
			return fmt.Errorf("scan site for app rollup retention: %w", err)
		}
		sites = append(sites, site)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return fmt.Errorf("list sites for app rollup retention: %w", err)
	}
	for _, site := range sites {
		if site.retention == 0 {
			continue
		}
		local := site.localTime(now)
		day := time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, time.UTC).AddDate(0, 0, -site.retention-1)
		hour := now.UTC().AddDate(0, 0, -site.retention-1)
		for _, q := range []struct {
			table, column string
			cutoff        time.Time
		}{
			{"app_issue_daily", "day", day},
			{"app_release_daily", "day", day},
			{"app_active_day", "day", day},
			{"app_session_daily", "day", day},
			{"app_client_reports", "day", day},
			{"app_issue_hourly", "hour", hour},
			{"app_issue_tags", "last_seen", hour},
			{"span_hourly", "local_hour", hour},
			{"span_hour_state", "local_hour", hour},
		} {
			if _, err := pool.Exec(ctx, "delete from "+q.table+" where site_id = $1 and "+q.column+" < $2", site.id, q.cutoff); err != nil {
				return fmt.Errorf("delete expired %s rows: %w", q.table, err)
			}
		}
	}
	return nil
}

// hourlyImpressionDays is how long the tracking-pixel hourly chart data lives,
// whatever the site's retention; the daily table keeps the long history.
const hourlyImpressionDays = 30

// deleteExpiredHourlyImpressions drops hourly pixel counts older than
// hourlyImpressionDays, measured in each site's local wall-clock time.
func deleteExpiredHourlyImpressions(ctx context.Context, pool *pgxpool.Pool, now time.Time) error {
	sites, err := listPixelSites(ctx, pool)
	if err != nil {
		return fmt.Errorf("list sites for hourly impression retention: %w", err)
	}
	for _, site := range sites {
		local := site.localTime(now)
		cutoff := time.Date(local.Year(), local.Month(), local.Day(), local.Hour(), 0, 0, 0, time.UTC).AddDate(0, 0, -hourlyImpressionDays)
		if _, err := pool.Exec(ctx, `delete from pixel_impressions_hourly where site_id = $1 and hour < $2`, site.id, cutoff); err != nil {
			return fmt.Errorf("delete expired hourly pixel impressions: %w", err)
		}
	}
	return nil
}

func partitionParent(name string) string {
	return name[:strings.LastIndexByte(name, '_')]
}

func wait(ctx context.Context, pause time.Duration) error {
	if pause <= 0 {
		return nil
	}
	timer := time.NewTimer(pause)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

// deleteExpiredDropStats removes drop-count rows older than 90 days of each
// site's own local day. The local day is computed here, not in SQL: a database
// built without every tz alias (for example Asia/Calcutta) rejects zone names
// that Go accepts, and one such site must not stop retention for all of them.
// An unknown zone name falls back to UTC.
func deleteExpiredDropStats(ctx context.Context, pool *pgxpool.Pool, now time.Time) error {
	rows, err := pool.Query(ctx, "select id, timezone from sites")
	if err != nil {
		return fmt.Errorf("list sites for drop-stat retention: %w", err)
	}
	type siteZone struct {
		id       int32
		timezone string
	}
	var sites []siteZone
	for rows.Next() {
		var site siteZone
		if err := rows.Scan(&site.id, &site.timezone); err != nil {
			rows.Close()
			return fmt.Errorf("scan site for drop-stat retention: %w", err)
		}
		sites = append(sites, site)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return fmt.Errorf("list sites for drop-stat retention: %w", err)
	}
	for _, site := range sites {
		location, err := time.LoadLocation(site.timezone)
		if err != nil {
			location = time.UTC
		}
		local := now.In(location)
		cutoff := time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, time.UTC).AddDate(0, 0, -90)
		for _, table := range []string{"site_bot_rule_daily", "site_drop_daily"} {
			if _, err := pool.Exec(ctx, "delete from "+table+" where site_id=$1 and day < $2", site.id, cutoff); err != nil {
				return fmt.Errorf("delete expired %s rows: %w", table, err)
			}
		}
	}
	return nil
}

// appEventsDefaultRetentionDays applies when no app project exists.
const appEventsDefaultRetentionDays = 365

// expiredAppEventPartitions returns the monthly partitions of an app raw table
// (app_events or app_sessions) that lie
// wholly before the longest retention of any live app project, plus one day of
// closing slack. A project that keeps data forever keeps every partition:
// months are shared by all projects, so the longest retention decides.
func expiredAppEventPartitions(ctx context.Context, pool *pgxpool.Pool, table string, now time.Time) ([]db.Partition, error) {
	var apps int
	var forever bool
	var longest int
	if err := pool.QueryRow(ctx, `
		select count(*), coalesce(bool_or(retention_class = 0), false), coalesce(max(retention_class), 0)
		from sites where kind = 'app' and deleted_at is null`).Scan(&apps, &forever, &longest); err != nil {
		return nil, fmt.Errorf("read app retention classes: %w", err)
	}
	if forever {
		return nil, nil
	}
	if apps == 0 {
		longest = appEventsDefaultRetentionDays
	}
	partitions, err := db.ListMonthlyPartitions(ctx, pool, table)
	if err != nil {
		return nil, fmt.Errorf("list %s retention partitions: %w", table, err)
	}
	cutoff := now.AddDate(0, 0, -longest-1)
	var expired []db.Partition
	for _, partition := range partitions {
		if !partition.To.After(cutoff) {
			expired = append(expired, partition)
		}
	}
	return expired, nil
}

// appEventBodyRetentionDays is the fixed life of scrubbed event bodies.
const appEventBodyRetentionDays = 30

// appCheckinRetentionDays is the fixed life of cron check-ins.
const appCheckinRetentionDays = 90

// expiredAppEventBodyPartitions returns the monthly partitions of table
// (app_event_bodies or app_event_attachments) that lie wholly before the body
// retention, plus one day of slack.
func expiredAppEventBodyPartitions(ctx context.Context, pool *pgxpool.Pool, now time.Time, table string, days int) ([]db.Partition, error) {
	partitions, err := db.ListMonthlyPartitions(ctx, pool, table)
	if err != nil {
		return nil, fmt.Errorf("list %s partitions: %w", table, err)
	}
	cutoff := now.AddDate(0, 0, -days-1)
	var expired []db.Partition
	for _, partition := range partitions {
		if !partition.To.After(cutoff) {
			expired = append(expired, partition)
		}
	}
	return expired, nil
}

// logDefaultRetentionDays is the raw log life when no app project sets one.
const logDefaultRetentionDays = 7

// expiredLogPartitions returns the daily logs partitions that lie wholly
// before the longest log_retention_days of any live app project (default 7),
// plus one day of closing slack. Days are shared by all projects, so the
// longest value decides; queries hide rows older than a site's own retention.
func expiredLogPartitions(ctx context.Context, pool *pgxpool.Pool, now time.Time) ([]db.Partition, error) {
	var exists bool
	if err := pool.QueryRow(ctx, `select to_regclass('logs') is not null`).Scan(&exists); err != nil {
		return nil, fmt.Errorf("check logs: %w", err)
	}
	if !exists {
		return nil, nil
	}
	var longest int
	if err := pool.QueryRow(ctx, `
		select coalesce(max(coalesce(nullif((settings->'app'->>'log_retention_days')::int, 0), $1)), $1)
		from sites where kind = 'app' and deleted_at is null`, logDefaultRetentionDays).Scan(&longest); err != nil {
		return nil, fmt.Errorf("read log retention: %w", err)
	}
	partitions, err := db.ListMonthlyPartitions(ctx, pool, "logs")
	if err != nil {
		return nil, fmt.Errorf("list log partitions: %w", err)
	}
	cutoff := now.AddDate(0, 0, -longest-1)
	var expired []db.Partition
	for _, partition := range partitions {
		if !partition.To.After(cutoff) {
			expired = append(expired, partition)
		}
	}
	return expired, nil
}

// spanDefaultRetentionDays is the raw span life when no app project sets one.
const spanDefaultRetentionDays = 14

// expiredSpanPartitions returns the daily spans partitions that lie wholly
// before the longest span_retention_days of any live app project (default 14),
// plus one day of closing slack. Days are shared by all projects, so the
// longest value decides.
func expiredSpanPartitions(ctx context.Context, pool *pgxpool.Pool, now time.Time) ([]db.Partition, error) {
	var exists bool
	if err := pool.QueryRow(ctx, `select to_regclass('spans') is not null`).Scan(&exists); err != nil {
		return nil, fmt.Errorf("check spans: %w", err)
	}
	if !exists {
		return nil, nil
	}
	var longest int
	if err := pool.QueryRow(ctx, `
		select coalesce(max(coalesce(nullif((settings->'app'->>'span_retention_days')::int, 0), $1)), $1)
		from sites where kind = 'app' and deleted_at is null`, spanDefaultRetentionDays).Scan(&longest); err != nil {
		return nil, fmt.Errorf("read span retention: %w", err)
	}
	partitions, err := db.ListMonthlyPartitions(ctx, pool, "spans")
	if err != nil {
		return nil, fmt.Errorf("list span partitions: %w", err)
	}
	cutoff := now.AddDate(0, 0, -longest-1)
	var expired []db.Partition
	for _, partition := range partitions {
		if !partition.To.After(cutoff) {
			expired = append(expired, partition)
		}
	}
	return expired, nil
}

// metricPointRetentionDays is the raw metric point life.
const metricPointRetentionDays = 14

// expiredMetricPartitions returns the daily metric_points partitions that lie
// wholly before the 14-day retention, plus one day of closing slack.
func expiredMetricPartitions(ctx context.Context, pool *pgxpool.Pool, now time.Time) ([]db.Partition, error) {
	var exists bool
	if err := pool.QueryRow(ctx, `select to_regclass('metric_points') is not null`).Scan(&exists); err != nil {
		return nil, fmt.Errorf("check metric_points: %w", err)
	}
	if !exists {
		return nil, nil
	}
	partitions, err := db.ListMonthlyPartitions(ctx, pool, "metric_points")
	if err != nil {
		return nil, fmt.Errorf("list metric partitions: %w", err)
	}
	cutoff := now.AddDate(0, 0, -metricPointRetentionDays-1)
	var expired []db.Partition
	for _, partition := range partitions {
		if !partition.To.After(cutoff) {
			expired = append(expired, partition)
		}
	}
	return expired, nil
}

// metricHourlyRetentionDays is the life of hourly metric rollups.
const metricHourlyRetentionDays = 90

// expiredMetricHourlyPartitions returns the monthly metric_hourly partitions
// that lie wholly before the 90-day retention, plus one day of closing slack.
func expiredMetricHourlyPartitions(ctx context.Context, pool *pgxpool.Pool, now time.Time) ([]db.Partition, error) {
	var exists bool
	if err := pool.QueryRow(ctx, `select to_regclass('metric_hourly') is not null`).Scan(&exists); err != nil {
		return nil, fmt.Errorf("check metric_hourly: %w", err)
	}
	if !exists {
		return nil, nil
	}
	partitions, err := db.ListMonthlyPartitions(ctx, pool, "metric_hourly")
	if err != nil {
		return nil, fmt.Errorf("list metric hourly partitions: %w", err)
	}
	cutoff := now.AddDate(0, 0, -metricHourlyRetentionDays-1)
	var expired []db.Partition
	for _, partition := range partitions {
		if !partition.To.After(cutoff) {
			expired = append(expired, partition)
		}
	}
	return expired, nil
}
