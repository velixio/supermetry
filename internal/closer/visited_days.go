package closer

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
)

// visitedDaysSQL selects site_id and day of every closed day with visits, from
// day $1 up to day $2; null leaves that end open. It reads the closed visits of
// those months once. Asking for each closed day whether it has visits looks
// cheaper, but where one site has most of the visits PostgreSQL answers by
// reading the month from its start, and a day without visits reads all of it.
const visitedDaysSQL = `
with visited as materialized (
  select distinct site_id, day from sessions_closed
  where day between coalesce($1::date, '-infinity') and coalesce($2::date, 'infinity')
  union
  select distinct site_id, day from verified_page_sessions
  where day between coalesce($1::date, '-infinity') and coalesce($2::date, 'infinity')
)
select closed.site_id, closed.day
from day_close closed join visited using (site_id, day)
where closed.status = 'done' and closed.detail_removed_at is null`

type siteDay struct {
	siteID int32
	day    time.Time
}

// visitedDays returns the closed days with visits after the site-day after and
// up to the site-day through, oldest first. Nil leaves that end open.
func visitedDays(ctx context.Context, q interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
}, after, through *siteDay) ([]siteDay, error) {
	var fromDay, toDay *time.Time
	var fromSite, toSite *int32
	if after != nil {
		fromDay, fromSite = &after.day, &after.siteID
	}
	if through != nil {
		toDay, toSite = &through.day, &through.siteID
	}
	rows, err := q.Query(ctx, `
select site_id, day from (`+visitedDaysSQL+`) days
where ($1::date is null or (day, site_id) > ($1::date, $3::int))
  and ($2::date is null or (day, site_id) <= ($2::date, $4::int))
order by day, site_id`, fromDay, toDay, fromSite, toSite)
	if err != nil {
		return nil, fmt.Errorf("load closed days with visits: %w", err)
	}
	days, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (siteDay, error) {
		var item siteDay
		err := row.Scan(&item.siteID, &item.day)
		return item, err
	})
	if err != nil {
		return nil, fmt.Errorf("load closed days with visits: %w", err)
	}
	return days, nil
}
