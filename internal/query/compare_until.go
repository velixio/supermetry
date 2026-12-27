package query

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"supermetry/internal/api"
	"supermetry/internal/session"
	"supermetry/internal/sites"
)

// compareUntilStep keeps the comparison the same for a while, so that several
// readers of a dashboard share its cached answer.
const compareUntilStep = 5 * time.Minute

// compareUntilProblem says why req cannot have compare_until. Only totals can be
// cut: a breakdown would need the cut in every other source of its rows as well.
func compareUntilProblem(req api.QueryRequest, dimensions []string) *api.Problem {
	switch {
	case req.CompareUntil == nil:
		return nil
	case !req.CompareUntil.Valid():
		return badQuery(fmt.Sprintf("unknown compare_until %q", *req.CompareUntil))
	case req.Compare == nil:
		return badQuery("compare_until requires compare")
	case len(dimensions) != 0:
		return badQuery("compare_until cannot be combined with dimensions")
	case hasRevenueMetric(req.Metrics):
		return badQuery("compare_until cannot be combined with revenue metrics")
	}
	return nil
}

// comparisonCut is the moment up to which the last day of the comparison counts,
// or zero when all of it does: only a range that ends today is still running.
func comparisonCut(req Normalized, site sites.Site, comparisonTo, now time.Time) time.Time {
	location := site.TZ // the days of a report are those of the site
	if location == nil {
		location = time.UTC
	}
	local := now.In(location)
	if !req.CompareUntilNow || !req.To.Equal(civilDate(local)) {
		return time.Time{}
	}
	return sameClockTime(comparisonTo, now.Truncate(compareUntilStep).In(location))
}

// sameClockTime is the moment of day at which the clock shows the time of clock.
// Where the clocks go back, that is the first of the two; where they go forward
// and skip the time, it is the moment of the change.
func sameClockTime(day, clock time.Time) time.Time {
	location := clock.Location()
	label := time.Date(day.Year(), day.Month(), day.Day(), clock.Hour(), clock.Minute(), clock.Second(), 0, time.UTC)
	// No offset is more than a day, so these two are before and after any change
	// near the label. The larger offset gives the earlier moment.
	_, before := label.Add(-24 * time.Hour).In(location).Zone()
	_, after := label.Add(24 * time.Hour).In(location).Zone()
	early := label.Add(-time.Duration(max(before, after)) * time.Second).In(location)
	late := label.Add(-time.Duration(min(before, after)) * time.Second).In(location)
	for _, moment := range []time.Time{early, late} {
		if _, offset := moment.Zone(); moment.Add(time.Duration(offset) * time.Second).Equal(label) {
			return moment
		}
	}
	_, change := early.ZoneBounds()
	return change
}

// cutLastDay makes parts read the last day of req only until the cut. The closed
// tables know whole visits and days, so that day comes from the raw rows.
func cutLastDay(req Normalized, parts []Part) []Part {
	if req.cut.IsZero() || len(parts) == 0 {
		return parts
	}
	last := parts[len(parts)-1]
	parts = parts[:len(parts)-1]
	if last.From.Before(last.To) {
		parts = append(parts, Part{Route: last.Route, From: last.From, To: last.To.AddDate(0, 0, -1)})
	}
	return append(parts, Part{Route: RouteHot, From: req.To, To: req.To, Until: req.cut, Since: req.cutSince})
}

// requireCutDay refuses a cut when the raw rows of its day are gone, or when the
// day has only imported numbers, which are for the whole day.
func (e *Engine) requireCutDay(ctx context.Context, req Normalized, site sites.Site) error {
	if err := e.requireRawRange(ctx, site, req.To); err != nil {
		return err
	}
	day := req
	day.From = req.To
	if !importedQueryEligible(day) {
		return nil
	}
	exists, err := e.importedDaysExist(ctx, day)
	if err != nil || !exists {
		return err
	}
	_, used, err := e.queryImported(ctx, day, nil, true)
	if err != nil {
		return err
	}
	if used {
		return &api.RawRangeError{AvailableFrom: req.To.AddDate(0, 0, 1)}
	}
	return nil
}

// firstEventOf is a time that no event of the visits on the cut day is before, or
// zero when the day has no visits. Local midnight will not do: the stored days are
// those of the time zone the site had then.
func (e *Engine) firstEventOf(ctx context.Context, req Normalized) (time.Time, error) {
	builder := &sqlBuilder{classes: req.classes}
	query := `select min(v.start) from sessions v where v.site_id=` + builder.arg(req.SiteID) + ` and ` + builder.inClasses("v") +
		` and v.local_day=` + builder.arg(dateParam(req.To)) + `::date and v.start>=` + builder.arg(req.To.AddDate(0, 0, -1)) + ` and v.start<` + builder.arg(req.cut)
	var first *time.Time
	err := e.read(ctx, func(tx pgx.Tx) error { return tx.QueryRow(ctx, query, builder.args...).Scan(&first) })
	if err != nil || first == nil {
		return time.Time{}, err
	}
	// An event that arrived late may be this much older than its visit.
	return first.Add(-session.IdleTimeout), nil
}

// visitColumns are the columns of a visit that no later event changes.
var visitColumns = strings.Fields(`site_id retention_class session_id visitor_id start local_day
	source_id medium_id campaign_id utm_source_id utm_medium_id utm_content_id utm_term_id
	country region_id city_id browser_id browser_ver_id os_id os_ver_id device screen_bucket language_id hostname_id`)

// cutSessionsSQL has the visits of part as they were at part.Until: those that
// had begun, with only their events up to then. The rules for the numbers are
// those of internal/session.
func cutSessionsSQL(builder *sqlBuilder, siteArg string, part Part) string {
	startArg, untilArg := hotEventRangeArgs(builder, part)
	return `cut_events as (
  select e.session_id, max(e.ts) as last,
         count(*) filter (where e.kind=0)::int8 as pageviews,
         count(*) filter (where e.kind not in (0,2))::int8 as events,
         coalesce(sum(e.engagement_ms) filter (where e.kind=2),0)::int8 as engagement_ms,
         (array_agg(e.path_id order by e.ts desc) filter (where e.kind=0))[1] as exit_path
  from events e
  where e.site_id=` + siteArg + ` and ` + builder.inClasses("e") + ` and e.ts>=` + startArg + ` and e.ts<` + untilArg + `
    and ` + session.VisitEventSQL + `
  group by e.session_id
), cut_sessions as (
  select v.` + strings.Join(visitColumns, ", v.") + `,
         case when ce.pageviews>0 then v.entry_path else 0 end as entry_path, coalesce(ce.exit_path,0) as exit_path,
         greatest(v.start,ce.last) as last, ce.pageviews, ce.events, ce.engagement_ms,
         (ce.pageviews=1 and ce.events=0) as bounce
  from sessions v join cut_events ce on ce.session_id=v.session_id
  where v.site_id=` + siteArg + ` and ` + builder.inClasses("v") + ` and v.start<` + untilArg + `
    and v.local_day between ` + builder.arg(dateParam(part.From)) + `::date and ` + builder.arg(dateParam(part.To)) + `::date
)`
}
