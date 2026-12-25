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
	location := site.TZ
	if location == nil {
		location = time.UTC
	}
	local := now.In(location)
	weekAgo := sameClockTime(civilDate(local).AddDate(0, 0, -7), local)
	first := civilDate(weekAgo.Add(-24 * time.Hour).In(location))
	if err := e.requireRawRange(ctx, site, first); err != nil {
		return 0, 0, err
	}
	imported, err := e.importedDaysExist(ctx, Normalized{SiteID: site.ID, From: first, To: civilDate(local)})
	if err != nil {
		return 0, 0, err
	}
	if imported {
		return 0, 0, &api.RawRangeError{AvailableFrom: civilDate(local).AddDate(0, 0, 1)}
	}
	classes, err := e.rawClasses(ctx, site)
	if err != nil {
		return 0, 0, err
	}
	err = e.read(ctx, func(tx pgx.Tx) error {
		for _, period := range []struct {
			to    time.Time
			count *float64
		}{{now, &last}, {weekAgo, &before}} {
			builder := &sqlBuilder{classes: classes}
			// A visitor counts once a day, as in the reports.
			query := `select count(distinct (s.local_day,s.visitor_id))::float8 from sessions s where s.site_id=` + builder.arg(site.ID) + ` and ` + builder.inClasses("s") +
				` and s.start>=` + builder.arg(period.to.Add(-24*time.Hour)) + ` and s.start<` + builder.arg(period.to)
			if err := tx.QueryRow(ctx, query, builder.args...).Scan(period.count); err != nil {
				return err
			}
		}
		return nil
	})
	return last, before, err
}
