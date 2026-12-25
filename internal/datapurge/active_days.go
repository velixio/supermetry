package datapurge

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	"supermetry/internal/approllup"
)

// correctActiveDays counts the installs of the deleted visits of an app project again,
// on the days of those visits. Then it does the same for purges of the project that
// failed for good after they had deleted visits: nothing else knows these visits any
// more. An error there is only logged; the next purge tries it again.
func (w *Worker) correctActiveDays(ctx context.Context, request claimed) error {
	var zone string
	err := w.pool.QueryRow(ctx, `select timezone from sites where id=$1 and kind='app'`, request.siteID).Scan(&zone)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("load purge project: %w", err)
	}
	loc, err := time.LoadLocation(zone)
	if err != nil {
		loc = time.UTC
	}
	if err := w.correctDaysOf(ctx, request, request.id, loc); err != nil {
		return err
	}
	if err := w.correctFailedPurges(ctx, request, loc); err != nil {
		slog.ErrorContext(ctx, "active installs of an earlier failed data purge are not corrected", "purge_id", request.id, "site_id", request.siteID, "error", err)
	}
	return nil
}

func (w *Worker) correctFailedPurges(ctx context.Context, request claimed, loc *time.Location) error {
	rows, err := w.pool.Query(ctx, `
		select id from data_purge_requests r
		where site_id=$1 and id<>$2 and status='failed' and settle_after is not null
		  and exists (select 1 from data_purge_sessions k where k.request_id=r.id)
		order by id`, request.siteID, request.id)
	if err != nil {
		return fmt.Errorf("load failed purges: %w", err)
	}
	purges, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		return fmt.Errorf("load failed purges: %w", err)
	}
	var failed error
	for _, id := range purges {
		if err := w.correctDaysOf(ctx, request, id, loc); err != nil {
			failed = errors.Join(failed, fmt.Errorf("purge %d: %w", id, err))
			continue
		}
		// Once is enough: when more raw data has expired, a later purge would find less.
		if _, err := w.pool.Exec(ctx, `delete from data_purge_sessions where request_id=$1`, id); err != nil {
			failed = errors.Join(failed, fmt.Errorf("forget the visits of purge %d: %w", id, err))
		}
	}
	return failed
}

// correctDaysOf corrects the days of the visits of one purge. running is the one that
// the worker carries out.
func (w *Worker) correctDaysOf(ctx context.Context, running claimed, purgeID int64, loc *time.Location) error {
	// A visit can go on after midnight, and its day can come from an earlier time zone.
	rows, err := w.pool.Query(ctx, `
		select distinct k.local_day+n from data_purge_sessions k, generate_series(-1,1) n
		where k.request_id=$1 order by 1`, purgeID)
	if err != nil {
		return fmt.Errorf("load purge days: %w", err)
	}
	days, err := pgx.CollectRows(rows, pgx.RowTo[time.Time])
	if err != nil {
		return fmt.Errorf("load purge days: %w", err)
	}
	for _, day := range days {
		start, end := approllup.DayBounds(day, loc)
		rows, err := w.pool.Query(ctx, `
			select distinct visitor_id from data_purge_sessions
			where request_id=$1 and (local_day=$2 or first_ts<$4 and last_ts>=$3)`, purgeID, day, start, end)
		if err != nil {
			return fmt.Errorf("load purge installs: %w", err)
		}
		installs, err := pgx.CollectRows(rows, pgx.RowTo[int64])
		if err != nil {
			return fmt.Errorf("load purge installs: %w", err)
		}
		for len(installs) > 0 {
			batch := installs[:min(batchSize, len(installs))]
			installs = installs[len(batch):]
			if err := approllup.CorrectActiveDay(ctx, w.pool, running.siteID, day, loc, batch); err != nil {
				return fmt.Errorf("correct active installs of %s: %w", day.Format(time.DateOnly), err)
			}
			if _, err := w.pool.Exec(ctx, `update data_purge_requests set updated_at=now() where id=$1`, running.id); err != nil {
				return err
			}
		}
	}
	return nil
}
