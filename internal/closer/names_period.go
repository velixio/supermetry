package closer

import (
	"context"
	"fmt"
	"time"
)

// namesThroughSQL is the last day of the retention period of site $1 that begins with day $2, as
// far as days are closed. The visits of these days decide which names the totals of the day keep.
const namesThroughSQL = `select greatest($2::date, least(
  (select $2::date+retention_class::int-1 from sites where id=$1 and retention_class>0),
  (select max(day) from day_close where site_id=$1 and status='done')))`

// NamesThrough returns the last day whose visits count for the names of a day.
func NamesThrough(ctx context.Context, db rowQuerier, siteID int32, day time.Time) (through time.Time, err error) {
	if err := db.QueryRow(ctx, namesThroughSQL, siteID, date(day)).Scan(&through); err != nil {
		return time.Time{}, fmt.Errorf("find the days that count for names: %w", err)
	}
	return through, nil
}

// NamesPeriod is the same as long as no visit of the days changes that count for the names of a
// day: none is closed again or waits for it, and the visits of none are being deleted. With
// another one the names that share a row can differ, which is no fault of the day.
func NamesPeriod(ctx context.Context, db rowQuerier, siteID int32, day time.Time) (state string, err error) {
	if err := db.QueryRow(ctx, `with period as (select (`+namesThroughSQL+`) as through)
select through::text||':'||coalesce((select md5(string_agg(d.day||'/'||d.version||'/'||d.status||'/'||(r.began_at is not null)::text||'/'||(w.day is not null)::text,',' order by d.day))
  from day_close d left join detail_removal_day r using (site_id,day)
  left join (select distinct site_id, day from dirty_day) w using (site_id,day)
  where d.site_id=$1 and d.day between $2::date and through),'') from period`, siteID, date(day)).Scan(&state); err != nil {
		return "", fmt.Errorf("read the days that count for names: %w", err)
	}
	return state, nil
}
