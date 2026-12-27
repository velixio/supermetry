package siteexport

import (
	"context"
	"encoding/csv"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"

	"supermetry/internal/apprelease"
	"supermetry/internal/csvsafe"
	"supermetry/internal/localday"
)

// utc renders a timestamptz column as an RFC 3339 UTC string (” when null).
func utc(column string) string {
	return fmt.Sprintf(`coalesce(to_char(%s at time zone 'UTC','YYYY-MM-DD"T"HH24:MI:SS.MS"Z"'),'')`, column)
}

// writeApp adds the App Monitoring files for sites of kind app. It never
// selects user_hash, install or session hashes, event bodies or any IP data:
// each query names its columns explicitly, so a new sensitive column cannot
// leak by default.
func (e *Exporter) writeApp(ctx context.Context, archive *archive, siteID int32, from, to time.Time) error {
	var kind, tz string
	var orgID int64
	err := e.pool.QueryRow(ctx, `select kind,org_id,timezone from sites where id=$1`, siteID).Scan(&kind, &orgID, &tz)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("load site: %w", err)
	}
	if kind != "app" {
		return nil
	}
	// Window in the site's time zone, as a half-open timestamptz range.
	loc, err := time.LoadLocation(tz)
	if err != nil {
		loc = time.UTC
	}
	start, end := localday.Range(from, to, loc)
	const win = `>= $2::timestamptz and %s < $3::timestamptz`
	inWindow := func(col string) string { return col + " " + fmt.Sprintf(win, col) }
	f, t := date(from), date(to)

	issues := `
select i.id,i.title,i.culprit,i.level,i.status,i.kind,i.error_type,` + utc("i.first_seen") + `,` + utc("i.last_seen") + `,
 i.event_count,i.first_release,i.last_release,coalesce(i.resolved_in_release,''),
 i.priority,coalesce(i.assignee_user_id::text,''),coalesce(i.github_url,''),coalesce(i.merged_into::text,'')
from app_issues i
where i.site_id=$1 and i.last_seen >= $2::timestamptz
  and i.first_seen < $3::timestamptz
order by i.id`
	if err := e.writeRows(ctx, archive, "app_issues.csv", []string{
		"issue_id", "title", "culprit", "level", "status", "kind", "error_type", "first_seen", "last_seen",
		"occurrences", "first_release", "last_release", "resolved_in_release", "priority", "assignee_id", "github_url", "merged_into",
	}, issues, siteID, start, end); err != nil {
		return err
	}

	// Activity and comments are team content, exported as written; actors are
	// organisation user ids.
	activity := `
select a.id,a.issue_id,` + utc("a.at") + `,a.kind,coalesce(a.actor_user_id::text,''),a.data::text
from app_issue_activity a
where a.site_id=$1 and ` + inWindow("a.at") + `
order by a.at,a.id`
	if err := e.writeRows(ctx, archive, "app_issue_activity.csv",
		[]string{"activity_id", "issue_id", "at", "kind", "actor_id", "data"}, activity, siteID, start, end); err != nil {
		return err
	}
	comments := `
select c.id,c.issue_id,coalesce(c.author_user_id::text,''),` + utc("c.created_at") + `,coalesce(` + utc("c.edited_at") + `,''),c.body
from app_issue_comments c
where c.site_id=$1 and c.deleted_at is null and ` + inWindow("c.created_at") + `
order by c.created_at,c.id`
	if err := e.writeRows(ctx, archive, "app_issue_comments.csv",
		[]string{"comment_id", "issue_id", "author_id", "created", "edited", "text"}, comments, siteID, start, end); err != nil {
		return err
	}

	// Rules are project configuration: exported whole, in evaluation order.
	if err := e.writeRows(ctx, archive, "app_ownership_rules.csv",
		[]string{"position", "matcher", "value", "owner_id"},
		`select position,matcher,value,owner_user_id from app_ownership_rules where site_id=$1 order by position,id`, siteID); err != nil {
		return err
	}
	if err := e.writeRows(ctx, archive, "app_grouping_rules.csv",
		[]string{"position", "matcher", "value", "fingerprint"},
		`select position,matcher,value,fingerprint from app_grouping_rules where site_id=$1 order by position,id`, siteID); err != nil {
		return err
	}
	// Shared saved searches are team content; private ones stay personal.
	views := `
select v.id,v.name,v.query,coalesce(v.owner_user_id::text,''),` + utc("v.created_at") + `
from app_saved_views v
where v.site_id=$1 and v.shared
order by v.id`
	if err := e.writeRows(ctx, archive, "app_saved_views.csv",
		[]string{"view_id", "name", "query", "owner_id", "created"}, views, siteID); err != nil {
		return err
	}

	// Without source_site_id: it names another project.
	events := `
select v.event_id,` + utc("v.ts") + `,coalesce(v.issue_id::text,''),v.kind,v.level,v.release,v.dist,v.environment,
 v.platform,v.sdk_name,v.sdk_version,v.os_version,v.arch,v.device_class,v.runtime,v.symbolication,v.occurrences
from app_events v
where v.site_id=$1 and ` + inWindow("v.ts") + `
order by v.ts,v.event_id`
	if err := e.writeRows(ctx, archive, "app_events.csv", []string{
		"event_id", "timestamp", "issue_id", "kind", "level", "release", "dist", "environment",
		"platform", "sdk_name", "sdk_version", "os_version", "arch", "device_class", "runtime",
		"symbolication", "occurrences",
	}, events, siteID, start, end); err != nil {
		return err
	}

	// Daily release-health counts; distinct-user counts only, never hashes.
	sessionsDaily := `
select d.day::text,d.release,d.environment,d.platform,d.sessions,d.errored,d.crashed,d.abnormal,d.users,d.crashed_users
from app_session_daily d
where d.site_id=$1 and d.day between $2::date and $3::date
order by d.day,d.release,d.environment,d.platform`
	if err := e.writeRows(ctx, archive, "app_sessions_daily.csv", []string{
		"day", "release", "environment", "platform", "sessions", "errored", "crashed", "abnormal", "users", "crashed_users",
	}, sessionsDaily, siteID, f, t); err != nil {
		return err
	}

	// Releases and deploys belong to the organisation; apprelease says which ones
	// count for the project.
	releases := `
select r.id,r.version,r.url,` + utc("r.date_created") + `,` + utc("r.date_released") + `
from app_releases r
where r.org_id=$4 and r.id = ` + apprelease.SiteRow("r.org_id", "r.version", "$1::int") + ` and ` + inWindow("r.date_created") + `
order by r.id`
	if err := e.writeRows(ctx, archive, "app_releases.csv",
		[]string{"release_id", "version", "url", "created", "released"},
		releases, siteID, start, end, orgID); err != nil {
		return err
	}

	// User content. The reporter's email is stored only as a hash and is not
	// exported; has_contact says whether one was given.
	// The hashes of the email and of the user are left out.
	feedback := `
select f.id,coalesce(f.issue_id::text,''),coalesce(f.event_id,''),` + utc("f.at") + `,(f.email_hash is not null)::text,f.message,coalesce(f.url,'')
from app_feedback f
where f.site_id=$1 and ` + inWindow("f.at") + `
order by f.at,f.id`
	if err := e.writeRows(ctx, archive, "app_feedback.csv",
		[]string{"feedback_id", "issue_id", "event_id", "at", "has_contact", "text", "page"}, feedback, siteID, start, end); err != nil {
		return err
	}

	// Cron monitors are configuration, exported whole; check-ins follow the window.
	monitors := `
select m.id,m.slug,m.environment,m.schedule_type,m.schedule,m.tz,m.checkin_margin_minutes,m.max_runtime_minutes,
 m.failure_threshold,m.recovery_threshold,m.status,` + utc("m.last_checkin_at") + `,` + utc("m.next_expected_at") + `
from app_monitors m
where m.site_id=$1
order by m.id`
	if err := e.writeRows(ctx, archive, "app_monitors.csv", []string{
		"monitor_id", "slug", "environment", "schedule_type", "schedule", "timezone", "checkin_margin_minutes",
		"max_runtime_minutes", "failure_threshold", "recovery_threshold", "status", "last_checkin", "next_expected",
	}, monitors, siteID); err != nil {
		return err
	}
	checkins := `
select c.monitor_id,c.checkin_id::text,` + utc("c.ts") + `,c.status,` + utc("c.expected_at") + `,coalesce(c.duration_ms::text,''),coalesce(c.release,'')
from app_checkins c
where c.site_id=$1 and ` + inWindow("c.ts") + `
order by c.ts,c.checkin_id`
	if err := e.writeRows(ctx, archive, "app_checkins.csv", []string{
		"monitor_id", "checkin_id", "timestamp", "status", "expected_at", "duration_ms", "release",
	}, checkins, siteID, start, end); err != nil {
		return err
	}

	deploys := `
select d.id,r.version,d.environment,d.name,d.url,` + utc("d.date_started") + `,` + utc("d.date_finished") + `,` + utc("d.date_created") + `
from app_deploys d join app_releases r on r.id=d.release_id
where d.org_id=$4 and ` + apprelease.DeployApplies("$1::int") + ` and ` + inWindow("d.date_created") + `
order by d.id`
	if err := e.writeRows(ctx, archive, "app_deploys.csv",
		[]string{"deploy_id", "release", "environment", "name", "url", "started", "finished", "created"},
		deploys, siteID, start, end, orgID); err != nil {
		return err
	}

	// Commits of the site's releases (author email is customer-supplied
	// developer metadata; exported, never shown over MCP). A commit shared by
	// two releases appears once per release.
	commits := `
select r.version,p.name,c.sha,c.message,c.author_name,c.author_email,` + utc("c.committed_at") + `
from app_releases r
join app_release_commits rc on rc.release_id=r.id
join app_commits c on c.id=rc.commit_id
join app_repositories p on p.id=c.repository_id
where r.org_id=$4 and r.id = ` + apprelease.SiteRow("r.org_id", "r.version", "$1::int") + ` and ` + inWindow("r.date_created") + `
order by r.id,rc.position`
	if err := e.writeRows(ctx, archive, "app_commits.csv",
		[]string{"release", "repository", "sha", "message", "author_name", "author_email", "committed_at"},
		commits, siteID, start, end, orgID); err != nil {
		return err
	}

	// Daily counts of events the SDKs report they discarded; no event data.
	reports := `
select c.day::text,c.reason,c.category,c.quantity
from app_client_reports c
where c.site_id=$1 and c.day between $2::date and $3::date and c.category <> 'sentry/server'
order by c.day,c.reason,c.category`
	if err := e.writeRows(ctx, archive, "app_client_reports.csv",
		[]string{"day", "reason", "category", "quantity"},
		reports, siteID, f, t); err != nil {
		return err
	}

	// Metric series registry: names, kinds, units, histogram bounds and
	// (privacy-filtered) attributes. The hourly rollups follow; raw points are
	// not exported (like raw spans: high volume, short retention).
	series := `
select s.id,s.name,s.kind,s.unit,s.attrs::text,` + utc("s.first_seen") + `,` + utc("s.last_seen") + `,coalesce(array_to_string(s.bounds,' '),'')
from metric_series s
where s.site_id=$1 and s.last_seen >= $2::timestamptz
  and s.first_seen < $3::timestamptz
order by s.id`
	if err := e.writeRows(ctx, archive, "metric_series.csv",
		[]string{"series_id", "name", "kind", "unit", "attributes", "first_seen", "last_seen", "bounds"},
		series, siteID, start, end); err != nil {
		return err
	}
	// Hourly metric rollups in the site's local hours; floats as text so they
	// round-trip exactly. bucket_counts pairs with the series bounds.
	metricHourly := `
select h.series_id,to_char(h.hour,'YYYY-MM-DD"T"HH24:MI'),h.samples,coalesce(h.value_sum::text,''),coalesce(h.value_min::text,''),
 coalesce(h.value_max::text,''),coalesce(h.value_last::text,''),coalesce(h.count::text,''),coalesce(h.sum::text,''),
 coalesce(array_to_string(h.bucket_counts,' '),'')
from metric_hourly h
where h.site_id=$1 and h.hour >= $2::date and h.hour < ($3::date)+1
order by h.hour,h.series_id`
	if err := e.writeRows(ctx, archive, "metric_hourly.csv", []string{
		"series_id", "local_hour", "samples", "value_sum", "value_min", "value_max", "value_last", "count", "sum", "bucket_counts",
	}, metricHourly, siteID, f, t); err != nil {
		return err
	}

	// Active installs per day: counts only, never install ids or their hashes.
	active := `
select g.day::text,
 (select count(*) from app_active_day a where a.site_id=$1 and a.day=g.day),
 (select count(distinct a.visitor_id) from app_active_day a where a.site_id=$1 and a.day between g.day-6 and g.day),
 (select count(distinct a.visitor_id) from app_active_day a where a.site_id=$1 and a.day between g.day-29 and g.day),
 (select count(*) from app_active_day a where a.site_id=$1 and a.day=g.day
    and not exists (select 1 from app_active_day p where p.site_id=$1 and p.visitor_id=a.visitor_id and p.day<a.day))
from (select d::date as day from generate_series($2::date,$3::date,interval '1 day') d) g
where exists (select 1 from app_active_day a where a.site_id=$1 and a.day=g.day)
order by g.day`
	if err := e.writeRows(ctx, archive, "app_active_users.csv",
		[]string{"day", "dau", "wau", "mau", "new_installs"}, active, siteID, f, t); err != nil {
		return err
	}

	// Hourly transaction rollups in the site's local hours. p50 and p95 are
	// nearest-rank estimates over the stored duration histogram (bucket b is
	// worth 1.1^(b+0.5) microseconds); counts only, no trace or user data.
	pct := func(p string) string {
		return `(select round((power(1.1::float8, x.b + 0.5) / 1000)::numeric, 3)
  from (select u.b, sum(u.c) over (order by u.b) as cum from unnest(h.buckets, h.bucket_counts) as u(b, c)) x
  where x.cum >= ceil(` + p + `::float8 * h.count::float8) order by x.b limit 1)`
	}
	transactions := `
select to_char(h.local_hour,'YYYY-MM-DD"T"HH24:MI'),h.name,h.op,h.release,h.environment,h.platform,h.count,h.errors,
 coalesce(` + pct("0.5") + `::text,''),coalesce(` + pct("0.95") + `::text,'')
from span_hourly h
where h.site_id=$1 and h.is_segment and h.local_hour >= $2::date and h.local_hour < ($3::date)+1
order by h.local_hour,h.name,h.op,h.release,h.environment,h.platform`
	if err := e.writeRows(ctx, archive, "app_transactions_hourly.csv", []string{
		"local_hour", "name", "op", "release", "environment", "platform", "count", "errors", "p50_ms", "p95_ms",
	}, transactions, siteID, f, t); err != nil {
		return err
	}
	// Child span groups: operation and parameterised description only.
	groups := `
select g.group_hash,g.op,g.description,` + utc("g.first_seen") + `
from span_groups g
where g.site_id=$1
order by g.group_hash`
	if err := e.writeRows(ctx, archive, "app_span_groups.csv",
		[]string{"group_id", "op", "label", "first_seen"}, groups, siteID); err != nil {
		return err
	}

	// Attachments of stored events (scrubbed at ingest; the stored bytes are
	// exactly what was kept). Listing first, then the bytes under a stable path.
	attachments := `
select a.event_id,a.idx,a.name,a.content_type,a.size,` + utc("a.ts") + `
from app_event_attachments a
where a.site_id=$1 and ` + inWindow("a.ts") + `
order by a.ts,a.event_id,a.idx`
	if err := e.writeAttachmentList(ctx, archive, attachments, siteID, start, end); err != nil {
		return err
	}
	if err := e.writeAttachmentFiles(ctx, archive, `
select a.event_id,a.idx,a.name,a.data from app_event_attachments a
where a.site_id=$1 and `+inWindow("a.ts")+`
order by a.ts,a.event_id,a.idx`, siteID, start, end); err != nil {
		return err
	}

	// Metadata only: never blob keys, file URLs or contents.
	artifacts := `
select b.id,b.release,b.dist,b.state,
 coalesce((select string_agg(distinct x.debug_id::text,' ' order by x.debug_id::text) from app_artifact_files x
           where x.bundle_id=b.id and x.debug_id is not null),''),
 (select count(*) from app_artifact_files x where x.bundle_id=b.id),b.size,` + utc("b.created_at") + `
from app_artifact_bundles b
where b.org_id=$4 and (b.site_ids='{}' or $1=any(b.site_ids)) and ` + inWindow("b.created_at") + `
order by b.id`
	if err := e.writeRows(ctx, archive, "app_artifacts.csv",
		[]string{"bundle_id", "release", "dist", "state", "debug_ids", "file_count", "size_bytes", "created"},
		artifacts, siteID, start, end, orgID); err != nil {
		return err
	}

	// Uploaded debug files: metadata only, never blob keys or contents.
	debugFiles := `
select d.id,d.kind,d.debug_id,d.code_id,d.arch,d.object_name,array_to_string(d.features,' '),d.cache_state,u.size,` + utc("d.created_at") + `
from app_debug_files d
join app_dif_uploads u on u.id=d.upload_id
where d.org_id=$4 and (d.site_id is null or d.site_id=$1) and ` + inWindow("d.created_at") + `
order by d.id`
	if err := e.writeRows(ctx, archive, "app_debug_files.csv",
		[]string{"file_id", "kind", "debug_id", "code_id", "arch", "object_name", "features", "cache_state", "size_bytes", "created"},
		debugFiles, siteID, start, end, orgID); err != nil {
		return err
	}

	// Logs: inside the window and inside the site's own log retention
	// (partitions are shared by all projects, so older rows can still exist).
	// Never user_hash, span ids or the source.
	var hasLogs bool
	if err := e.pool.QueryRow(ctx, `select to_regclass('logs') is not null`).Scan(&hasLogs); err != nil {
		return fmt.Errorf("check logs: %w", err)
	}
	if !hasLogs {
		return nil
	}
	logs := `
select ` + utc("l.ts") + `,l.severity,l.service,l.environment,l.release,coalesce(encode(l.trace_id,'hex'),''),l.body,l.attributes::text
from logs l
where l.site_id=$1 and ` + inWindow("l.ts") + `
  and l.ts >= $4::timestamptz - make_interval(days => coalesce(nullif((select settings->'app'->>'log_retention_days' from sites where id=$1)::int,0),7))
order by l.ts,l.rid`
	return e.writeRows(ctx, archive, "logs.csv", []string{
		"timestamp", "severity", "service", "environment", "release", "trace_id", "body", "attributes",
	}, logs, siteID, start, end, e.clock())
}

var unsafePathChars = regexp.MustCompile(`[^A-Za-z0-9._-]`)

// attachmentPath is the stable archive path of one attachment. Event ids and
// names come from SDKs, so both are reduced to a safe character set.
func attachmentPath(eventID string, idx int16, name string) string {
	clean := func(v string) string { return unsafePathChars.ReplaceAllString(v, "_") }
	return fmt.Sprintf("app_attachments/%s/%d-%s", clean(eventID), idx, clean(name))
}

func (e *Exporter) writeAttachmentList(ctx context.Context, archive *archive, query string, args ...any) error {
	entry, err := archive.Create("app_event_attachments.csv")
	if err != nil {
		return fmt.Errorf("create app_event_attachments.csv: %w", err)
	}
	entry.header = []string{"event_id", "index", "name", "content_type", "size_bytes", "created", "file"}
	w := csv.NewWriter(entry)
	if err := w.Write([]string{"event_id", "index", "name", "content_type", "size_bytes", "created", "file"}); err != nil {
		return err
	}
	rows, err := e.pool.Query(ctx, query, args...)
	if err != nil {
		return fmt.Errorf("query attachments: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var eventID, name, contentType, created string
		var idx int16
		var size int32
		if err := rows.Scan(&eventID, &idx, &name, &contentType, &size, &created); err != nil {
			return fmt.Errorf("read attachments: %w", err)
		}
		if err := w.Write([]string{csvsafe.Cell(eventID), strconv.Itoa(int(idx)), csvsafe.Cell(name), csvsafe.Cell(contentType),
			strconv.Itoa(int(size)), created, attachmentPath(eventID, idx, name)}); err != nil {
			return err
		}
		entry.rows++
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate attachments: %w", err)
	}
	w.Flush()
	return w.Error()
}

func (e *Exporter) writeAttachmentFiles(ctx context.Context, archive *archive, query string, args ...any) error {
	rows, err := e.pool.Query(ctx, query, args...)
	if err != nil {
		return fmt.Errorf("query attachment bytes: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var eventID, name string
		var idx int16
		var data []byte
		if err := rows.Scan(&eventID, &idx, &name, &data); err != nil {
			return fmt.Errorf("read attachment bytes: %w", err)
		}
		entry, err := archive.Create(attachmentPath(eventID, idx, name))
		if err != nil {
			return err
		}
		if _, err := entry.Write(data); err != nil {
			return err
		}
	}
	return rows.Err()
}
