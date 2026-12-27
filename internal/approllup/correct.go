package approllup

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/db"
)

// CorrectActiveDay counts the given installs of a site-local day again after some of
// their events were deleted. The recomputes alone never lower the counts of a day whose
// raw data may have expired. An install with events left gets their numbers. One without
// is removed, unless it has another visit on that day whose events have expired: then
// its numbers stay, because nothing is left to count.
//
// The counts of a day whose single visits are removed (day_close.detail_removed_at) are
// final, so it changes nothing there. An install that was active on such a day stays on the
// next one too: its visit may have gone on after midnight.
//
// Limit: an install that had a purged visit, one whose events have expired and one with
// events left on the same day keeps only the numbers of the last. It is still counted
// once, but its screens, events, visits and time on that day are too low.
func CorrectActiveDay(ctx context.Context, pool *pgxpool.Pool, siteID int32, day time.Time, loc *time.Location, installs []int64) error {
	if len(installs) == 0 {
		return nil
	}
	start, end := DayBounds(day, loc)
	date := time.Date(day.Year(), day.Month(), day.Day(), 0, 0, 0, 0, time.UTC)
	if err := db.EnsureAppActiveDayPartitions(ctx, pool, date, date.AddDate(0, 0, 1)); err != nil {
		return err
	}
	return pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if err := LockSite(ctx, tx, siteID); err != nil {
			return err
		}
		var final, finalBefore bool
		if err := tx.QueryRow(ctx, `
select coalesce(bool_or(day = $2::date), false), coalesce(bool_or(day = $2::date - 1), false) from day_close
where site_id = $1 and day between $2::date - 1 and $2::date and detail_removed_at is not null`, siteID, date).Scan(&final, &finalBefore); err != nil {
			return fmt.Errorf("find days with final totals: %w", err)
		}
		if final {
			return nil
		}
		if _, err := tx.Exec(ctx, `
insert into app_active_day (site_id, day, visitor_id, release, platform, country, os_id, device, events, screens, sessions, engagement_ms)
select $1, $2::date, a.* from (`+ActiveDaySelect+`) a where a.visitor_id = any($5::bigint[])
on conflict (site_id, day, visitor_id) do update set
  release = excluded.release, platform = excluded.platform, country = excluded.country,
  os_id = excluded.os_id, device = excluded.device, events = excluded.events,
  screens = excluded.screens, sessions = excluded.sessions, engagement_ms = excluded.engagement_ms`,
			siteID, date, start, end, installs); err != nil {
			return fmt.Errorf("count active installs again: %w", err)
		}
		// A visit that began before the day matters for up to a day, as with the closed
		// visits. An older start needs no look: raw data expires by age, so the events of
		// this day would still be there and the first condition would find them.
		if _, err := tx.Exec(ctx, `
delete from app_active_day d
where d.site_id = $1 and d.day = $2::date and d.visitor_id = any($5::bigint[])
  and not exists (select 1 from events e where e.site_id = $1 and e.ts >= $3 and e.ts < $4
                  and e.kind in (0, 1) and e.visitor_id = d.visitor_id)
  and not exists (select 1 from sessions s where s.site_id = $1 and s.visitor_id = d.visitor_id
                  and s.start >= $3::timestamptz - interval '1 day' and s.start < $4 and s.last >= $3)
  and not exists (select 1 from sessions_closed c where c.site_id = $1 and c.visitor_id = d.visitor_id
                  and (c.day = $2::date or c.day = $2::date - 1
                       and c.started_at + make_interval(secs => c.duration_ms / 1000.0) >= $3))
  and not ($6 and exists (select 1 from app_active_day b where b.site_id = $1 and b.day = $2::date - 1
                          and b.visitor_id = d.visitor_id))`,
			siteID, date, start, end, installs, finalBefore); err != nil {
			return fmt.Errorf("remove active installs without a visit: %w", err)
		}
		return nil
	})
}
