package detailremoval

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	"supermetry/internal/closer"
	"supermetry/internal/db"
	"supermetry/internal/replay"
)

type dueDay struct {
	day           time.Time
	begun, marked bool
}

// dueDay returns the next marked day whose rows may be deleted by now. A day that has begun
// is finished whatever the settings are: half a day helps nobody. Any other has to be old
// enough by the retention period that the project has now.
func (j *Job) dueDay(ctx context.Context, p *project) (due dueDay, found bool, err error) {
	var held bool
	err = j.Pool.QueryRow(ctx, `
select exists (select 1 from detail_removal_day where site_id=$1 and finished_at is null and began_at is null and (not $2::boolean or day>$3))`, p.id, p.removes, p.oldEnough).Scan(&held)
	if err != nil {
		return dueDay{}, false, fmt.Errorf("find marked days: %w", err)
	}
	if held {
		p.hold(HeldBySetting)
	}
	err = j.Pool.QueryRow(ctx, `
select r.day, r.began_at is not null, exists (select 1 from day_close d where d.site_id=r.site_id and d.day=r.day and d.status='done' and d.detail_removed_at is not null)
from detail_removal_day r
where r.site_id=$1 and r.finished_at is null and r.due_at<=clock_timestamp() and r.day>$2 and ($3::boolean and r.day<=$4 or r.began_at is not null)
order by r.day limit 1`, p.id, p.looked, p.removes, p.oldEnough).Scan(&due.day, &due.begun, &due.marked)
	if errors.Is(err, pgx.ErrNoRows) {
		return dueDay{}, false, nil
	}
	if err != nil {
		return dueDay{}, false, fmt.Errorf("find marked days: %w", err)
	}
	return due, true, nil
}

// empty deletes the recordings and then the rows of a marked day.
func (j *Job) empty(ctx context.Context, p *project, due dueDay) error {
	if !due.marked {
		slog.ErrorContext(ctx, "a day has lost the mark that its visits are being deleted; nothing more is deleted in the project", "site_id", p.id, "day", due.day.Format(time.DateOnly))
		p.stop(MarkMissing)
		return nil
	}
	if reason, stop, err := j.holdsDay(ctx, p.id, due.day); err != nil {
		return err
	} else if stop {
		p.stop(reason)
		return nil
	} else if reason != "" {
		p.hold(reason)
		return nil
	}
	if err := j.storageDeletes(ctx, p.id); err != nil {
		return j.storageHolds(ctx, p, err)
	}
	switch err := j.begin(ctx, p, due.day); {
	case errors.Is(err, errTotalsChanged):
		slog.ErrorContext(ctx, "the totals of a day have changed since it was marked, so its visits stay", "site_id", p.id, "day", due.day.Format(time.DateOnly))
		p.stop(TotalsChanged)
		return nil
	case errors.Is(err, errKeepsNow): // the setting was changed in this moment
		p.hold(HeldBySetting)
		return nil
	case errors.Is(err, errHeld): // unmarked in this moment, or a day beside it is to be closed again first
		return nil
	case err != nil:
		return err
	}
	// Again in each run that goes on with the day: the closed visits are deleted last, so as long
	// as something is missing here they are there.
	if err := closer.KeepProofs(ctx, j.Pool, p.id, due.day); err != nil {
		return err
	}
	err := j.deleteDay(ctx, p, due.day, "rows")
	if errors.Is(err, errHeld) {
		return nil
	}
	if errors.Is(err, replay.ErrRecordingStorage) {
		return j.storageHolds(ctx, p, err)
	}
	if err != nil {
		return err
	}
	finished, reread := false, false
	if err := pgx.BeginFunc(ctx, j.Pool, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `
update detail_removal_day set finished_at=clock_timestamp(), checked_at=clock_timestamp(), own_day=own_day and not own_until_finished
where site_id=$1 and day=$2 and began_at is not null and finished_at is null and not (`+rowsLeftSQL+`)`, p.id, due.day)
		if finished = tag.RowsAffected() == 1; err != nil || !finished {
			return err
		}
		if _, err := tx.Exec(ctx, `delete from detail_removal_counted where site_id=$1 and day in (
			select day from detail_removal_day where site_id=$1 and day between $2::date-2 and $2::date+4 and finished_at is not null)`, p.id, due.day); err != nil {
			return err
		}
		// Imported numbers may show again. The reports go by the sum of all versions of the
		// project, and that of this day is final, so the latest other day changes in its place.
		shows, err := tx.Exec(ctx, `update day_close set version=version+1 where site_id=$1 and status='done' and detail_removed_at is null
			and day=(select max(day) from day_close where site_id=$1 and status='done' and detail_removed_at is null)
			and exists (select 1 from detail_removal_day where site_id=$1 and day=$2 and own_until_finished)`, p.id, due.day)
		reread = shows.RowsAffected() > 0
		return err
	}); err != nil {
		return fmt.Errorf("finish a day without single visits: %w", err)
	}
	if reread {
		j.Reports.InvalidateSite(p.id)
	}
	if finished {
		p.done++
		return nil
	}
	var other bool // server was faster
	if err := j.Pool.QueryRow(ctx, `select finished_at is not null from detail_removal_day where site_id=$1 and day=$2`, p.id, due.day).Scan(&other); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("finish a day without single visits: %w", err)
	}
	if !other {
		p.hold(Overdue)
	}
	return nil
}

// rowsLeftSQL says whether day $2 of site $1 has a row of a single visit.
const rowsLeftSQL = `exists (select 1 from sessions_closed where site_id=$1 and day=$2) or exists (select 1 from custom_closed where site_id=$1 and day=$2)
  or exists (select 1 from verified_page_sessions where site_id=$1 and day=$2)
  or exists (select 1 from events where ` + closer.RawEventsOfDay + `) or exists (select 1 from sessions where ` + closer.RawSessionsOfDay + `)`

var (
	errTotalsChanged = errors.New("the totals have changed since the mark")
	errKeepsNow      = errors.New("the project keeps the visits of the day by its settings of this moment")
)

// begin notes that the deletion of a day begins, if its totals are those of the mark, the project
// still wants it by its settings and nobody has paused the removal in this moment. From here on
// the mark cannot be taken back.
//
// It first takes the lock of closing days, so that nobody is counting raw rows of a visit over
// midnight that are about to go: closing a day asks once whether the days beside it have begun.
// Then it locks rows in this order: the pause of all, that of the project, the row of the project in
// sites, the record of the day. Who changes one of the first three waits until this is stored, or
// is seen here.
func (j *Job) begin(ctx context.Context, p *project, day time.Time) error {
	siteID := p.id
	err := pgx.BeginFunc(ctx, j.Pool, func(tx pgx.Tx) error {
		if err := closer.LockRollupRefresh(ctx, tx); err != nil {
			return err
		}
		var paused, pausedProject bool
		if err := tx.QueryRow(ctx, `select paused_at is not null from detail_removal_state for share`).Scan(&paused); err != nil {
			return err
		}
		if err := tx.QueryRow(ctx, `select paused_at is not null from detail_removal where site_id=$1 for share`, siteID).Scan(&pausedProject); err != nil && !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		if paused || pausedProject {
			p.stop(Paused)
			return errHeld
		}
		removes, oldEnough, err := j.settingsHeld(ctx, tx, siteID)
		if err != nil {
			return err
		}
		var marked string
		var begun bool
		err = tx.QueryRow(ctx, `select r.checksum, r.began_at is not null from detail_removal_day r join day_close d using (site_id,day)
			where site_id=$1 and day=$2 and r.finished_at is null and r.due_at<=clock_timestamp() and d.detail_removed_at is not null for update of r`, siteID, day).Scan(&marked, &begun)
		if errors.Is(err, pgx.ErrNoRows) {
			return errHeld
		}
		if err != nil {
			return err
		}
		if !begun {
			if deletion, err := closer.DeletionReason(ctx, tx, siteID, day); err != nil {
				return err
			} else if deletion != "" {
				p.hold(Reason(deletion))
				return errHeld
			}
			if !removes || day.After(oldEnough) {
				return errKeepsNow
			}
			// Once this day has begun, closing the days beside it counts nothing that came late.
			var waits bool
			if err := tx.QueryRow(ctx, `select exists (select 1 from dirty_day d where `+holdsBesideSQL+`)`, siteID, day).Scan(&waits); err != nil {
				return err
			}
			if waits {
				p.hold(DayWaits)
				return errHeld
			}
		}
		now, err := closer.TotalsChecksum(ctx, tx, siteID, day)
		if err != nil {
			return err
		}
		if now != marked {
			return errTotalsChanged
		}
		_, err = tx.Exec(ctx, `update detail_removal_day set began_at=coalesce(began_at,clock_timestamp()) where site_id=$1 and day=$2`, siteID, day)
		return err
	})
	if err != nil {
		return fmt.Errorf("begin to delete the single visits of a day: %w", err)
	}
	return nil
}

// holdsBesideSQL says of a row d of dirty_day that day $2 of site $1 does not begin before that day
// is closed again.
const holdsBesideSQL = `d.site_id=$1 and d.day between $2::date-2 and $2::date+2`

// storageHolds ends the work on the project for this run when a storage does not delete.
func (j *Job) storageHolds(ctx context.Context, p *project, err error) error {
	if !errors.Is(err, replay.ErrRecordingStorage) || ctx.Err() != nil {
		return err
	}
	slog.WarnContext(ctx, "single visits stay, because their recordings cannot be deleted", "site_id", p.id, "error", err)
	p.stop(RecordingsStorage)
	return nil
}

type rowsOfDay struct{ table, name, where string }

// deleteDay deletes all rows of a day and counts them in a column of its record. Without the
// visits nobody can say whose recordings these are, so the recordings go first.
func (j *Job) deleteDay(ctx context.Context, p *project, day time.Time, column string) error {
	recordings, err := replay.DeleteDayRecordings(ctx, j.Pool, j.Blobs, p.id, day, j.proceedWithRecordings(p, day))
	if counted := j.count(ctx, p.id, day, column, "recordings", int64(recordings)); err == nil {
		err = counted
	}
	if err != nil {
		return err
	}
	steps := []rowsOfDay{{"custom_closed", "custom_closed", `site_id=$1 and day=$2`}, {"verified_page_sessions", "verified_page_sessions", `site_id=$1 and day=$2`}}
	// Usually they are gone. A class with a longer time was left when the project got a shorter one.
	for _, raw := range []struct{ table, where string }{{"events", closer.RawEventsOfDay}, {"sessions", closer.RawSessionsOfDay}} {
		partitions, err := db.ListPartitions(ctx, j.Pool, raw.table)
		if err != nil {
			return fmt.Errorf("list the raw events of a day: %w", err)
		}
		for _, partition := range partitions {
			if partition.From.Before(day.AddDate(0, 0, 4)) && partition.To.After(day.AddDate(0, 0, -1)) {
				steps = append(steps, rowsOfDay{raw.table, partition.Name, raw.where})
			}
		}
	}
	steps = append(steps, rowsOfDay{"sessions_closed", "sessions_closed", `site_id=$1 and day=$2`})
	for _, step := range steps {
		if err := j.deleteRows(ctx, p, step, day, column); err != nil {
			return err
		}
	}
	return nil
}

// proceed is asked before each batch. It returns errHeld if the rest of the day has to wait,
// also for the next run when this one has done enough.
func (j *Job) proceed(ctx context.Context, p *project, day time.Time) error {
	reason, stop, err := j.holdsDay(ctx, p.id, day)
	if err != nil {
		return err
	}
	if reason == "" {
		if enough, err := j.enough(ctx, p.run); err != nil || !enough {
			return err
		}
		return errHeld
	}
	if p.hold(reason); stop {
		p.noWork = true
	}
	return errHeld
}

// proceedWithRecordings is proceed for the deletion of recordings, which asks a second time
// only when it has deleted some.
func (j *Job) proceedWithRecordings(p *project, day time.Time) func(context.Context) error {
	asked := false
	return func(ctx context.Context) error {
		p.run.worked = p.run.worked || asked
		asked = true
		return j.proceed(ctx, p, day)
	}
}

// deleteRows deletes in batches. rows.name is a table that has the day in a single partition,
// or such a partition, so the places of the rows are unique.
func (j *Job) deleteRows(ctx context.Context, p *project, rows rowsOfDay, day time.Time, column string) error {
	name := pgx.Identifier{rows.name}.Sanitize()
	for {
		if err := j.proceed(ctx, p, day); err != nil {
			return err
		}
		var deleted int64
		// For update of the record: a second server that works on the day waits for the batch.
		err := j.Pool.QueryRow(ctx, `with day as (
  select 1 from detail_removal_day where site_id=$1 and day=$2 and began_at is not null for update
), gone as (
  delete from `+name+` where `+rows.where+` and ctid = any(array(select ctid from `+name+` where `+rows.where+` limit $3)) and exists (select 1 from day) returning 1
), counted as (
  update detail_removal_day set `+column+`=coalesce(`+column+`,'{}')||jsonb_build_object($4::text,coalesce((`+column+`->>$4)::bigint,0)+(select count(*) from gone))
  where site_id=$1 and day=$2 and exists (select 1 from gone)
) select count(*) from gone`, p.id, day, j.batch, rows.table).Scan(&deleted)
		if db.IsUndefinedTable(err) {
			return nil // the retention has dropped it
		}
		if err != nil {
			return fmt.Errorf("delete the rows of a day from %s: %w", rows.name, err)
		}
		if deleted == 0 {
			return nil
		}
		p.run.worked = true
	}
}

func (j *Job) count(ctx context.Context, siteID int32, day time.Time, column, name string, n int64) error {
	if n == 0 {
		return nil
	}
	if _, err := j.Pool.Exec(ctx, `update detail_removal_day set `+column+`=coalesce(`+column+`,'{}')||jsonb_build_object($3::text,coalesce((`+column+`->>$3)::bigint,0)+$4) where site_id=$1 and day=$2`, siteID, day, name, n); err != nil {
		return fmt.Errorf("count what was deleted: %w", err)
	}
	return nil
}

// lookAgain deletes rows that came back to finished days: late events, the late part of a
// recording, or old visits that somebody has loaded. Nothing would show or count them. enough
// says that it stopped because the run has done enough.
func (j *Job) lookAgain(ctx context.Context, r *run) (enough bool, err error) {
	type finished struct {
		SiteID   int32
		Day      time.Time
		Checksum string
	}
	rows, err := j.Pool.Query(ctx, `
select r.site_id, r.day, r.checksum from detail_removal_day r
join sites s on s.id=r.site_id and s.deleted_at is null
join day_close d on d.site_id=r.site_id and d.day=r.day and d.detail_removed_at is not null
where r.finished_at is not null and coalesce(r.checked_at,r.finished_at)<clock_timestamp()-$1::interval
order by r.checked_at nulls first, r.site_id, r.day limit $2`, lookAgain, lookAtOnce)
	if err != nil {
		return false, fmt.Errorf("find finished days: %w", err)
	}
	days, err := pgx.CollectRows(rows, pgx.RowToStructByPos[finished])
	if err != nil {
		return false, fmt.Errorf("find finished days: %w", err)
	}
	var failed error
	for _, d := range days {
		if enough, err := j.enough(ctx, r); err != nil || enough {
			return enough, errors.Join(failed, err)
		}
		if err := j.lookAt(ctx, r, d.SiteID, d.Day, d.Checksum); ctx.Err() != nil {
			return false, ctx.Err()
		} else if err != nil {
			failed = errors.Join(failed, fmt.Errorf("look again at %s of project %d: %w", d.Day.Format(time.DateOnly), d.SiteID, err))
		}
	}
	return false, failed
}

func (j *Job) lookAt(ctx context.Context, r *run, siteID int32, day time.Time, marked string) error {
	if reason, _, err := j.holdsDay(ctx, siteID, day); err != nil || reason != "" {
		return err
	}
	var left bool
	if err := j.Pool.QueryRow(ctx, `select `+rowsLeftSQL, siteID, day).Scan(&left); err != nil {
		return fmt.Errorf("look for rows: %w", err)
	}
	recordings, err := replay.FindRecordings(ctx, j.Pool, siteID, day)
	if err != nil {
		return fmt.Errorf("look for recordings: %w", err)
	}
	if left || recordings {
		now, err := closer.TotalsChecksum(ctx, j.Pool, siteID, day)
		if err != nil {
			return err
		}
		if now != marked {
			slog.ErrorContext(ctx, "the totals of a day have changed since it was marked, so its visits stay", "site_id", siteID, "day", day.Format(time.DateOnly))
			for _, p := range r.projects {
				if p.id == siteID {
					p.hold(TotalsChanged)
					return nil
				}
			}
			// A project that now keeps visits need not be in this run.
			return j.end(ctx, &project{id: siteID, known: &known{}, reason: TotalsChanged})
		}
		if err := j.storageDeletes(ctx, siteID); err != nil {
			return err
		}
		slog.WarnContext(ctx, "a day without single visits had some again; they are deleted, because only the totals of the day are shown", "site_id", siteID, "day", day.Format(time.DateOnly))
		if _, err := j.Pool.Exec(ctx, `update detail_removal_day set came_back_at=clock_timestamp() where site_id=$1 and day=$2`, siteID, day); err != nil {
			return fmt.Errorf("note that rows came back: %w", err)
		}
		p := &project{id: siteID, run: r}
		if err := j.deleteDay(ctx, p, day, "came_back"); errors.Is(err, errHeld) {
			return nil
		} else if err != nil {
			return err
		}
		late, err := replay.DeleteLateRecordings(ctx, j.Pool, j.Blobs, siteID, day, j.proceedWithRecordings(p, day))
		if err := errors.Join(err, j.count(ctx, siteID, day, "came_back", "recordings", int64(late))); errors.Is(err, errHeld) {
			return nil
		} else if err != nil {
			return err
		}
	}
	if _, err := j.Pool.Exec(ctx, `update detail_removal_day set checked_at=clock_timestamp() where site_id=$1 and day=$2`, siteID, day); err != nil {
		return fmt.Errorf("note that a day was looked at: %w", err)
	}
	return nil
}
