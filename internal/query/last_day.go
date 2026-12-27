package query

import (
	"context"
	"time"

	"github.com/jackc/pgx/v5"

	"supermetry/internal/api"
	"supermetry/internal/sites"
)

// LastDayVisitors counts the visitors whose visits began in the 24 hours before now,
// and those of the 24 hours that ended a week earlier at the same time of day. Stored
// days are whole, so both come from the raw rows: when those of a week ago are gone,
// or a day has imported numbers, the error is an api.RawRangeError.
func (e *Engine) LastDayVisitors(ctx context.Context, site sites.Site, now time.Time) (last, before float64, err error) {
	local := localClock(site, now)
	counts, err := e.visitorWindows(ctx, site, local, weeksEarlier(local, 1))
	if err != nil {
		return 0, 0, err
	}
	return counts[0], counts[1], nil
}

// EarlierDayVisitors counts just the requested 24 hours. Missing raw visits
// between this window and the present have no bearing on the count.
func (e *Engine) EarlierDayVisitors(ctx context.Context, site sites.Site, now time.Time, weeks int) (float64, error) {
	counts, err := e.visitorWindows(ctx, site, weeksEarlier(localClock(site, now), weeks))
	if err != nil {
		return 0, err
	}
	return counts[0], nil
}

func localClock(site sites.Site, now time.Time) time.Time {
	if site.TZ == nil {
		return now.UTC()
	}
	return now.In(site.TZ)
}

func weeksEarlier(local time.Time, weeks int) time.Time {
	return sameClockTime(civilDate(local).AddDate(0, 0, -7*weeks), local)
}

// Ends are in local time, newest first.
func (e *Engine) visitorWindows(ctx context.Context, site sites.Site, ends ...time.Time) ([]float64, error) {
	first := civilDate(ends[len(ends)-1].Add(-24 * time.Hour))
	last := civilDate(ends[0])
	if err := e.requireRawRange(ctx, site, first); err != nil {
		return nil, err
	}
	imported, err := e.importedDaysExist(ctx, Normalized{SiteID: site.ID, From: first, To: last})
	if err != nil {
		return nil, err
	}
	if imported {
		return nil, &api.RawRangeError{AvailableFrom: last.AddDate(0, 0, 1)}
	}
	classes, err := e.rawClasses(ctx, site)
	if err != nil {
		return nil, err
	}
	counts := make([]float64, len(ends))
	err = e.read(ctx, func(tx pgx.Tx) error {
		for i, to := range ends {
			builder := &sqlBuilder{classes: classes}
			// A visitor counts once a day, as in the reports.
			query := `select count(distinct (s.local_day,s.visitor_id))::float8 from sessions s where s.site_id=` + builder.site(site.ID) + ` and ` + builder.inClasses("s") +
				` and s.start>=` + builder.arg(to.Add(-24*time.Hour)) + ` and s.start<` + builder.arg(to)
			if err := tx.QueryRow(ctx, query, builder.args...).Scan(&counts[i]); err != nil {
				return err
			}
		}
		return nil
	})
	return counts, err
}
