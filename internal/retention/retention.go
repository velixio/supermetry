// Package retention expires hot-tier partitions and erases removed sites.
package retention

import (
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"log/slog"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/db"
	"supermetry/internal/feedbackcopy"
	"supermetry/internal/spanrollup"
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
	"sessions_closed", // before the profiles: their delete would change its rows first
	"profiles",
	"profile_tombstones",
	"day_close", // before the totals: see lockClosed in internal/closer and waitForTotals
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
	"detail_totals_day",
	"detail_removal",
	"detail_removal_day",
	"detail_removal_day_kept",
	"detail_removal_counted",
	"dirty_day",
}

// siteRows selects the rows of a table that belong to the projects, or organizations, $1:
// directly, or by their parent. With set, they are changed and not deleted.
type siteRows struct {
	table, where, set string
	// moving is set for rows that others may change meanwhile. A changed row has a new
	// place, where the batch that waited for it does not find it.
	moving bool
}

func ofSite(table string) siteRows { return siteRows{table: table, where: `site_id = any($1)`} }

func ofParent(table, key, parent string) siteRows {
	return siteRows{table: table, where: key + ` in (select id from ` + parent + ` where site_id = any($1))`}
}

// eraseFirst are the rows that give access to other services or to the project. The
// server stops using them before anything else is erased. What refers to a row comes
// before it, so that no delete cascades to many rows.
var eraseFirst = []siteRows{
	ofSite("integration_connections"),
	ofSite("integration_oauth_states"),
	ofSite("import_ga4_states"),
	ofParent("import_pulls", "import_id", "imports"),
	ofSite("app_ingest_keys"),
	ofSite("shared_links"),
	ofSite("stripe_webhook_events"),
	ofSite("stripe_customers"),
	ofSite("stripe_refunds"),
	ofSite("stripe_connections"),
	ofSite("export_runs"),
	ofSite("export_schedule_progress"),
	ofSite("export_schedules"),
}

// eraseLast are the settings of a project and the figures that are not in eraseTables.
var eraseLast = []siteRows{
	ofSite("search_console_rows"),
	ofSite("report_subscriptions"),
	ofSite("alert_delivery_log"),
	ofParent("data_purge_sessions", "request_id", "data_purge_requests"),
	ofSite("data_purge_requests"),
	ofParent("profile_erasure_sessions", "request_id", "profile_erasure_requests"),
	ofParent("profile_erasure_blobs", "request_id", "profile_erasure_requests"),
	ofSite("profile_erasure_requests"),
	ofSite("imported_day"),
	ofSite("imported_day_dim"),
	ofSite("imports"),
	ofParent("link_clicks_daily", "link_id", "links"),
	ofSite("links"),
	ofParent("pixel_views_daily", "pixel_id", "pixels"),
	ofSite("pixels"),
	ofSite("tracking_pixels"),
	ofSite("pixel_impressions_daily"),
	ofSite("pixel_impressions_hourly"),
	ofSite("visitors_per_minute"),
	ofSite("site_last_event"),
	ofSite("obs_ingest_daily"),
	ofSite("metric_series"),
	ofParent("app_alert_fired", "alert_id", "alerts"),
	ofSite("alert_incidents"),
	ofSite("alert_silences"),
	ofSite("alerts"),
	ofSite("annotations"),
	ofSite("app_feature_sets"),
	ofSite("cohorts"),
	ofSite("dashboards"),
	ofSite("funnels"),
	ofSite("goals"),
	ofSite("segments"),
	{table: "deletion_notice_sends", where: `target_type = 'site' and target_id = any($1)`},
}

// eraseData are the figures of a project.
func eraseData() []siteRows {
	tables := []siteRows{
		ofParent("pixel_views_daily", "pixel_id", "pixels"),
		// By the index of the series. The table has none for projects, so the second look
		// at it, for points without a series, reads all of it.
		ofParent("metric_points", "series_id", "metric_series"),
		// An issue can be merged into one that an earlier batch deletes.
		{table: "app_issues", where: `site_id = any($1) and merged_into is not null`, set: `merged_into = null`},
	}
	for _, table := range eraseTables {
		rows := ofSite(table)
		rows.moving = table == "day_close"
		tables = append(tables, rows)
	}
	return tables
}

// EraseVersion names what EraseProjects erases. It changes with the lists of tables, so
// that projects erased by an earlier release are erased again.
var EraseVersion = func() string {
	h := fnv.New64a()
	for _, rows := range slices.Concat(eraseFirst, eraseData(), eraseLast) {
		fmt.Fprintln(h, rows.table, rows.where, rows.set)
	}
	return strconv.FormatUint(h.Sum64(), 16)
}()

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

// recordingsMonth is the name that the server gives a partition of recordings. Its month is
// that of the database's time zone, so From in UTC can be a day of another month.
var recordingsMonth = regexp.MustCompile(`^replay_sessions_[0-9]{6}$`)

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
	cutoffs, err := appCutoffs(ctx, pool, now)
	if err != nil {
		return nil, err
	}
	if err := deleteExpiredAppRollups(ctx, pool, now, cutoffs["spans"]); err != nil {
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
	pending, err := detachedPartitions(ctx, pool)
	if err != nil {
		return nil, fmt.Errorf("list detached partitions: %w", err)
	}
	var expired []db.Partition
	for _, table := range []string{"events", "sessions"} {
		partitions, err := db.ListPartitions(ctx, pool, table)
		if err != nil {
			return nil, fmt.Errorf("list %s retention partitions: %w", table, err)
		}
		for _, partition := range append(partitions, pending[table]...) {
			if partition.Class == db.RetForever {
				continue
			}
			if RawExpired(partition.Class, partition.To, now) {
				expired = append(expired, partition)
			}
		}
	}
	utcNow := now.UTC()
	cutoffs["heatmap_cells"] = HeatmapStart(now)
	cutoffs["replay_sessions"] = time.Date(utcNow.Year(), utcNow.Month(), 1, 0, 0, 0, 0, time.UTC)
	for table, cutoff := range cutoffs {
		partitions, err := db.ListMonthlyPartitions(ctx, pool, table)
		if err != nil {
			return nil, fmt.Errorf("list %s partitions: %w", table, err)
		}
		for _, partition := range append(partitions, pending[table]...) {
			if !partition.To.After(cutoff) && (table != "replay_sessions" || recordingsMonth.MatchString(partition.Name)) {
				expired = append(expired, partition)
			}
		}
	}
	expired, early := keepForFeedbackCopy(ctx, pool, expired, now)
	sort.Slice(expired, func(i, j int) bool { return expired[i].Name < expired[j].Name })

	dropped, err := removePartitions(ctx, pool, expired, pending)
	if err != nil {
		return dropped, err
	}
	if early > 0 {
		slog.WarnContext(ctx, "expired app events were dropped before the users of stored feedback were copied", "partitions", early)
	}
	return dropped, nil
}

// EraseProjects removes everything of deleted projects in bounded batches: their access to
// other services first, then their data, then their settings. Only the rows of the projects
// themselves stay, and what the organization keeps (its audit log and who has access). A
// table that cannot be erased does not hold up the others; the error names it.
//
// Not every large table has an index for projects. Give all projects at once, so that
// these tables are read once.
func EraseProjects(ctx context.Context, pool *pgxpool.Pool, siteIDs []int32, batch int, pause time.Duration) error {
	return eraseRows(ctx, pool, slices.Concat(eraseFirst, eraseData(), eraseLast), siteIDs, batch, pause)
}

// Erase removes a site's analytics rows in bounded batches across every tier. The
// project keeps its settings: the demo is filled again after it.
func Erase(ctx context.Context, pool *pgxpool.Pool, siteID int32, batch int, pause time.Duration) error {
	return eraseRows(ctx, pool, eraseData(), []int32{siteID}, batch, pause)
}

// eraseRows changes or deletes the rows of each table that belong to ids.
func eraseRows(ctx context.Context, pool *pgxpool.Pool, tables []siteRows, ids any, batch int, pause time.Duration) error {
	if batch <= 0 {
		return fmt.Errorf("erase batch must be positive")
	}
	partitions, err := leafTables(ctx, pool, tables)
	if err != nil {
		return err
	}
	var failed error
	for _, rows := range tables {
		if sites, ok := ids.([]int32); ok && rows.table == "detail_totals_day" {
			if err := waitForTotals(ctx, pool, sites); err != nil {
				failed = errors.Join(failed, fmt.Errorf("wait for the totals of days: %w", err))
				continue
			}
		}
		for _, partition := range partitions[rows.table] {
			err := eraseFrom(ctx, pool, partition, rows, ids, batch, pause)
			if ctx.Err() != nil {
				return errors.Join(failed, fmt.Errorf("erase from %s: %w", rows.table, ctx.Err()))
			}
			if err != nil {
				failed = errors.Join(failed, fmt.Errorf("erase from %s: %w", rows.table, err))
				break
			}
		}
	}
	return failed
}

// TotalsLockClass is an advisory lock with the project as its key. Who writes the
// detail_totals_day rows of a project holds it, and who marks a day or deletes such rows.
const TotalsLockClass = 7469009

// waitForTotals ends when nobody still writes totals of the projects with what day_close said
// before its rows were erased. Who begins later finds no closed day.
func waitForTotals(ctx context.Context, pool *pgxpool.Pool, siteIDs []int32) error {
	_, err := pool.Exec(ctx, `select pg_advisory_xact_lock($1, site) from unnest($2::int[]) site order by site`, TotalsLockClass, siteIDs)
	return err
}

// eraseFrom works on one table or partition: only there can a batch go straight to its
// rows, by their place. On a partitioned table it would read all partitions each time.
func eraseFrom(ctx context.Context, pool *pgxpool.Pool, partition string, rows siteRows, ids any, batch int, pause time.Duration) error {
	change := "DELETE FROM " + partition
	if rows.set != "" {
		change = "UPDATE " + partition + " SET " + rows.set
	}
	query := change + " WHERE ctid = ANY (ARRAY(SELECT ctid FROM " + partition + " WHERE " + rows.where + " LIMIT $2))"
	for {
		tag, err := pool.Exec(ctx, query, ids, batch)
		var gone *pgconn.PgError
		if errors.As(err, &gone) && gone.Code == "42P01" && partition != rows.table {
			return nil // the retention dropped the partition
		}
		if err != nil {
			return err
		}
		if tag.RowsAffected() < int64(batch) {
			left := false
			if rows.moving {
				if err := pool.QueryRow(ctx, "SELECT EXISTS (SELECT 1 FROM "+partition+" WHERE "+rows.where+")", ids).Scan(&left); err != nil {
					return err
				}
			}
			if !left {
				return nil
			}
		}
		if err := wait(ctx, pause); err != nil {
			return err
		}
	}
}

// leafTables lists the partitions of each table, or the table itself if it has none. The
// names are ready for a statement.
func leafTables(ctx context.Context, pool *pgxpool.Pool, tables []siteRows) (map[string][]string, error) {
	var names []string
	for _, rows := range tables {
		names = append(names, rows.table)
	}
	rows, err := pool.Query(ctx, `select t.name, coalesce(p.relid::regclass::text, quote_ident(t.name))
		from (select distinct unnest($1::text[]) as name) t
		left join lateral (select relid from pg_partition_tree(t.name::regclass) where isleaf and relid <> t.name::regclass) p on true
		order by 1, 2`, names)
	if err != nil {
		return nil, fmt.Errorf("list partitions for an erase: %w", err)
	}
	out := map[string][]string{}
	var name, partition string
	if _, err := pgx.ForEachRow(rows, []any{&name, &partition}, func() error {
		out[name] = append(out[name], partition)
		return nil
	}); err != nil {
		return nil, fmt.Errorf("list partitions for an erase: %w", err)
	}
	return out, nil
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
func deleteExpiredAppRollups(ctx context.Context, pool *pgxpool.Pool, now, spanCutoff time.Time) error {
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
	for _, site := range sites {
		if err := spanrollup.BeforeExpiry(ctx, pool, site.id, site.localTime(now).Location(), spanCutoff); err != nil {
			return fmt.Errorf("roll up expiring spans: %w", err)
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
	i := strings.LastIndexByte(name, '_')
	if i < 0 {
		return ""
	}
	return name[:i]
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

// keepForFeedbackCopy takes the partitions of app events out of the list while the server
// still copies from them, see feedbackcopy.Job. That takes minutes. If it is not done after
// feedbackcopy.MaxWait, they go all the same: that expired details are deleted counts more
// than a hash for old feedback. early is how many of the list go before the copy is done.
// An error only keeps the app events until the next run.
func keepForFeedbackCopy(ctx context.Context, pool *pgxpool.Pool, expired []db.Partition, now time.Time) (drop []db.Partition, early int) {
	needed := func(p db.Partition) bool {
		parent := p.Parent
		if parent == "" {
			parent = partitionParent(p.Name)
		}
		return parent == "app_events" || parent == "app_event_bodies"
	}
	waiting := 0
	for _, partition := range expired {
		if needed(partition) {
			waiting++
		}
	}
	if waiting == 0 {
		return expired, 0
	}
	open, started, err := feedbackcopy.Open(ctx, pool, now)
	if err != nil {
		slog.ErrorContext(ctx, "expired app events are kept until the next run", "partitions", waiting, "error", err)
		return slices.DeleteFunc(expired, needed), 0
	}
	if !open {
		return expired, 0
	}
	if now.Sub(started) >= feedbackcopy.MaxWait {
		return expired, waiting
	}
	slog.WarnContext(ctx, "expired app events are kept until the users of stored feedback are copied", "partitions", waiting, "until", started.Add(feedbackcopy.MaxWait))
	return slices.DeleteFunc(expired, needed), 0
}

// appEventBodyRetentionDays is the fixed life of scrubbed event bodies.
const appEventBodyRetentionDays = 30

// appCheckinRetentionDays is the fixed life of cron check-ins.
const appCheckinRetentionDays = 90

const (
	logDefaultRetentionDays   = 7
	spanDefaultRetentionDays  = 14
	metricPointRetentionDays  = 14
	metricHourlyRetentionDays = 90
)

// Attached and detached tables use the same cutoffs. Shared tables follow the
// longest retention of any live app, with one more day for closing.
func appCutoffs(ctx context.Context, pool *pgxpool.Pool, now time.Time) (map[string]time.Time, error) {
	var forever bool
	var longest, logs, spans int
	if err := pool.QueryRow(ctx, `
		select coalesce(bool_or(retention_class = 0), false), coalesce(max(retention_class), $1::int),
		       coalesce(max(coalesce(nullif((settings->'app'->>'log_retention_days')::int, 0), $2::int)), $2),
		       coalesce(max(coalesce(nullif((settings->'app'->>'span_retention_days')::int, 0), $3::int)), $3)
		from sites where kind = 'app' and deleted_at is null`, appEventsDefaultRetentionDays, logDefaultRetentionDays, spanDefaultRetentionDays).Scan(&forever, &longest, &logs, &spans); err != nil {
		return nil, fmt.Errorf("read app retention classes: %w", err)
	}
	cutoff := func(days int) time.Time { return now.AddDate(0, 0, -days-1) }
	cutoffs := map[string]time.Time{
		"app_event_bodies":      cutoff(appEventBodyRetentionDays),
		"app_event_attachments": cutoff(appEventBodyRetentionDays),
		"app_checkins":          cutoff(appCheckinRetentionDays),
		"logs":                  cutoff(logs),
		"spans":                 cutoff(spans),
		"metric_points":         cutoff(metricPointRetentionDays),
		"metric_hourly":         cutoff(metricHourlyRetentionDays),
	}
	if !forever {
		cutoffs["app_events"], cutoffs["app_sessions"] = cutoff(longest), cutoff(longest)
	}
	return cutoffs, nil
}
