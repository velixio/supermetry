// Package visitdays tells which days of a site still have their single visits and events.
// day_close.detail_removed_at marks the closed days that have only totals.
package visitdays

import (
	"context"
	"fmt"
	"time"

	"supermetry/internal/querylimit"
)

// From is the first day from which on every visit of the site is there, or zero when no day
// of the range lacks its visits. A report asks after it has read the visits, in the same
// transaction: a day is marked before its visits are deleted, so what is missing is noticed.
func From(ctx context.Context, db querylimit.DB, siteID int32, from, to time.Time) (time.Time, error) {
	var available *time.Time
	if err := db.QueryRow(ctx, `
select (
  select max(day)+1 from day_close
  where site_id=$1 and status='done' and detail_removed_at is not null
  having bool_or(day between $2::date and $3::date)
)`, siteID, from.Format(time.DateOnly), to.Format(time.DateOnly)).Scan(&available); err != nil {
		return time.Time{}, fmt.Errorf("find days without single visits: %w", err)
	}
	if available == nil {
		return time.Time{}, nil
	}
	return *available, nil
}

// VisibleSQL uses the stored day even when the project has since changed time zones.
// With a site parameter PostgreSQL can hash the site's marked days once per query.
func VisibleSQL(site, day string) string {
	return day + " not in (select d.day from day_close d where d.site_id=" + site + " and d.detail_removed_at is not null)"
}

// EventDaySQL uses the same fallback for old rows as the removal job.
func EventDaySQL(alias string) string {
	return "coalesce(" + alias + ".local_day,(" + alias + ".ts at time zone 'UTC')::date)"
}
