package detailremoval

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"supermetry/internal/closer"
	"supermetry/internal/replay"
)

// checkBeforeMarks is done once in a run, after the marked days that are due.
func (j *Job) checkBeforeMarks(ctx context.Context, p *project) error {
	if p.reason == Overdue {
		p.noMarks = true
		return nil
	}
	if err := j.storageDeletes(ctx, p.id); errors.Is(err, replay.ErrRecordingStorage) && ctx.Err() == nil {
		slog.WarnContext(ctx, "single visits stay, because their recordings could not be deleted", "site_id", p.id, "error", err)
		p.hold(RecordingsStorage)
		p.noMarks = true
	} else if err != nil {
		return err
	}
	if j.known[p.id] == nil {
		var err error
		if p.days, err = j.findDays(ctx, p.id, p.through); err != nil {
			return err
		}
		if _, err := j.Pool.Exec(ctx, `delete from detail_removal_day_kept where site_id=$1 and day<>all($2::date[])`, p.id, p.days); err != nil {
			return fmt.Errorf("forget why days keep their visits: %w", err)
		}
		j.known[p.id] = p.known
	}
	return j.loadKept(ctx, p)
}

// loadKept loads what the last looks have found of days that wait for the next one. A day that
// was closed again, or whose totals a person has accepted, does not wait, nor does one that a
// failed purge or erasure holds: to see that costs nothing.
func (j *Job) loadKept(ctx context.Context, p *project) error {
	rows, err := j.Pool.Query(ctx, `select k.day, k.reason, k.found from detail_removal_day_kept k join day_close d using (site_id,day)
		where site_id=$1 and k.accepted_by is null and k.version=d.version and k.checked_at>clock_timestamp()-$2::interval
			and k.reason<>all($3)`, p.id, keptAgain, []string{string(PurgeFailed), string(ErasureFailed)})
	if err != nil {
		return fmt.Errorf("load why days keep their visits: %w", err)
	}
	p.kept = map[time.Time]keptDay{}
	var day time.Time
	var kept keptDay
	if _, err := pgx.ForEachRow(rows, []any{&day, &kept.reason, &kept.found}, func() error {
		p.kept[day] = kept
		return nil
	}); err != nil {
		return fmt.Errorf("load why days keep their visits: %w", err)
	}
	return nil
}

// storageDeletes tests the storage of the recordings once in a run. A project without
// recordings needs none.
func (j *Job) storageDeletes(ctx context.Context, siteID int32) error {
	if j.Blobs == nil {
		var recordings bool
		if err := j.Pool.QueryRow(ctx, `select exists (select 1 from replay_sessions where site_id=$1)`, siteID).Scan(&recordings); err != nil {
			return fmt.Errorf("look for recordings: %w", err)
		}
		if !recordings {
			return nil
		}
	}
	if j.storage == nil {
		now, err := j.dbNow(ctx)
		if err != nil {
			return fmt.Errorf("read the clock of the database: %w", err)
		}
		err = replay.CheckDeletions(ctx, j.Pool, j.Blobs, now)
		j.storage = &err
	}
	return *j.storage
}

// findDays returns the closed days that are old enough, are not marked, and have a row in any
// table with single visits.
func (j *Job) findDays(ctx context.Context, siteID int32, through time.Time) ([]time.Time, error) {
	rows, err := j.Pool.Query(ctx, `
select day from (
  select day from sessions_closed where site_id=$1 and day<=$2
  union select day from verified_page_sessions where site_id=$1 and day<=$2
  union select day from custom_closed where site_id=$1 and day<=$2
  union select coalesce(local_day,(ts at time zone 'UTC')::date) from events where site_id=$1 and ts<($2::date+4)::timestamp at time zone 'UTC'
  union select local_day from sessions where site_id=$1 and start<($2::date+4)::timestamp at time zone 'UTC'
) visited join day_close closed using (day)
where closed.site_id=$1 and closed.status='done' and closed.detail_removed_at is null and day<=$2
order by day`, siteID, through)
	if err != nil {
		return nil, fmt.Errorf("find old days with visits: %w", err)
	}
	days, err := pgx.CollectRows(rows, pgx.RowTo[time.Time])
	if err != nil {
		return nil, fmt.Errorf("find old days with visits: %w", err)
	}
	return days, nil
}

// keep goes on with the next day; this one stays in the list, and a later run looks at it again,
// see loadKept. found is what a person decides about, if there is something to decide.
func (j *Job) keep(ctx context.Context, p *project, reason Reason, found closer.Comparison) error {
	p.noteKept(reason, namesOf(found.Differ))
	day := p.days[p.next]
	p.next++
	// Erasing the project waits for the row of the project, or it is gone already.
	if _, err := j.Pool.Exec(ctx, `insert into detail_removal_day_kept(site_id,day,reason,found,version,checksum,checked_at)
		select id,$2,$3,$4,coalesce(nullif($5,0),(select version from day_close where site_id=$1 and day=$2)),nullif($6,''),clock_timestamp() from sites where id=$1 and deleted_at is null for share
		on conflict (site_id,day) do update set reason=excluded.reason, found=excluded.found, version=excluded.version, checksum=excluded.checksum,
		  checked_at=excluded.checked_at, accepted_by=null`,
		p.id, day, string(reason), namesOf(found.Differ), found.Version, found.Seen); err != nil {
		return fmt.Errorf("store why a day keeps its visits: %w", err)
	}
	// The totals that nobody reads have names of single visits.
	return closer.DeleteUnmarkedTotals(ctx, j.Pool, p.id)
}

func namesOf(differ []string) string { return strings.Join(differ, ", ") }

// drop goes on with the next day and does not look at this one again today.
func (j *Job) drop(ctx context.Context, p *project) error {
	day := p.days[p.next]
	p.days = slices.Delete(p.days, p.next, p.next+1)
	if _, err := j.Pool.Exec(ctx, `delete from detail_removal_day_kept where site_id=$1 and day=$2`, p.id, day); err != nil {
		return fmt.Errorf("forget why a day keeps its visits: %w", err)
	}
	return nil
}

// mark stores the totals of a day, compares them, and makes them final.
func (j *Job) mark(ctx context.Context, p *project, day time.Time) error {
	defer func() { p.run.worked = true }()
	for again := false; ; again = true {
		reason, stop, err := j.holdsDay(ctx, p.id, day)
		if err != nil {
			return err
		}
		if stop {
			p.stop(reason)
			return closer.DeleteUnmarkedTotals(ctx, j.Pool, p.id)
		}
		if reason != "" {
			return j.keep(ctx, p, reason, closer.Comparison{})
		}
		period, err := closer.NamesPeriod(ctx, j.Pool, p.id, day)
		if err != nil {
			return err
		}
		// Always right before the mark, also when rows of this version are there: an equal
		// version does not say that no visit was deleted since.
		version, err := j.Reports.WriteDetailTotals(ctx, p.id, day)
		var decided bool
		if err == nil {
			decided, err = j.compareAndMark(ctx, p, day, version, period)
		}
		if decided {
			return err
		}
		// Something did not fit. If the day has changed meanwhile, that says nothing about it.
		now, failed := j.stateOf(ctx, p.id, day)
		switch {
		case failed != nil:
			return errors.Join(err, failed)
		case now.final:
			return j.drop(ctx, p) // another server was faster, or the project is being erased
		case err != nil && now.version == version && now.stored:
			return err
		case err != nil && version == 0:
			return err // the totals could not be written
		case again:
			return j.keep(ctx, p, DayWaits, closer.Comparison{})
		}
	}
}

// compareAndMark is mark for the totals that were just written. decided is false if something
// did not fit that can come from a change since then: mark looks at it once more. period is
// what closer.NamesPeriod said before the totals were written.
func (j *Job) compareAndMark(ctx context.Context, p *project, day time.Time, version int, period string) (decided bool, err error) {
	by := closer.Marker{By: "job", Program: j.Program}
	found, err := j.differingTotals(ctx, p.id, day)
	if err != nil {
		return false, err
	}
	if found.Version != version || !found.Stored {
		return false, nil
	}
	person, accepted, err := j.acceptedBy(ctx, p.id, day, found)
	if err != nil {
		return true, err
	}
	if len(found.Differ) > 0 {
		if names := namesOf(found.Differ); accepted != names && !strings.HasPrefix(accepted, names+", ") {
			if disturbed, err := j.disturbed(ctx, p.id, day, version, period); err != nil || disturbed {
				return false, err
			}
			return true, j.keep(ctx, p, TotalsDiffer, found)
		}
		by.Accept = found.Differ
	}
	differ, _, err := j.Reports.CompareReports(ctx, p.id, day, found.Differ...)
	if err != nil {
		return false, err
	}
	// What a person decides about is all of it, the totals and the reports.
	if all := slices.Concat(found.Differ, differ); len(all) > 0 && namesOf(all) == accepted {
		by.By = person
		if len(differ) > 0 {
			by.Seen = found.Seen
		}
	} else if len(all) > 0 {
		if disturbed, err := j.disturbed(ctx, p.id, day, version, period); err != nil || disturbed {
			return false, err
		}
		found.Differ = all
		if len(differ) == 0 {
			return true, j.keep(ctx, p, TotalsDiffer, found)
		}
		slog.ErrorContext(ctx, "a report would show other numbers without the single visits of a day; this is a fault in this version or an earlier one, and the visits stay until a person accepts the totals",
			"site_id", p.id, "day", day.Format(time.DateOnly), "reports", differ)
		return true, j.keep(ctx, p, ReportsDiffer, found)
	}
	// The comparisons can take minutes, so the settings are asked once more, with the mark.
	by.Allowed = func(ctx context.Context, tx pgx.Tx) error {
		if removes, oldEnough, err := j.settingsHeld(ctx, tx, p.id); err != nil {
			return err
		} else if !removes || day.After(oldEnough) {
			return errKeepsNow
		}
		return nil
	}
	err = closer.MarkDetailsRemoved(ctx, j.Pool, j.Layout, p.id, day, version, by)
	if err == nil {
		j.Reports.InvalidateSite(p.id)
		p.marked++
		p.differ = 0
		return true, j.drop(ctx, p)
	}
	if errors.Is(err, errKeepsNow) {
		p.noMarks = true
		return true, closer.DeleteUnmarkedTotals(ctx, j.Pool, p.id)
	}
	var why closer.NotFinal
	if !errors.As(err, &why) {
		return true, err
	}
	switch why {
	case closer.DayChanged, closer.StoredDiffer, closer.NotCounted:
		return false, nil // it was not so a moment ago
	case closer.DayEmpty:
		return true, j.drop(ctx, p)
	case closer.UpdateRunning, closer.PurgeOpen, closer.ErasureOpen:
		p.stop(Reason(why))
		return true, closer.DeleteUnmarkedTotals(ctx, j.Pool, p.id)
	}
	return true, j.keep(ctx, p, Reason(why), closer.Comparison{})
}

// acceptedBy returns who has accepted the totals of a day although something differs, and the names
// of what did. Otherwise both are "". It has to be the same day: the version, the totals and the
// visits. The caller compares the names.
func (j *Job) acceptedBy(ctx context.Context, siteID int32, day time.Time, found closer.Comparison) (person, names string, err error) {
	err = j.Pool.QueryRow(ctx, `select accepted_by, found from detail_removal_day_kept
		where site_id=$1 and day=$2 and reason=any($3) and accepted_by is not null and version=$4 and checksum=$5`,
		siteID, day, forAPerson, found.Version, found.Seen).Scan(&person, &names)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return "", "", fmt.Errorf("read whether the totals are accepted: %w", err)
	}
	return person, names, nil
}

type dayState struct {
	version int
	final   bool // not closed any more, or marked
	stored  bool // the totals that were written are there
}

func (j *Job) stateOf(ctx context.Context, siteID int32, day time.Time) (state dayState, err error) {
	err = j.Pool.QueryRow(ctx, `select coalesce(max(version),0), count(*)=0, exists (select 1 from detail_totals_day where site_id=$1 and day=$2 and kind='total')
		from day_close where site_id=$1 and day=$2 and status='done' and detail_removed_at is null`, siteID, day).Scan(&state.version, &state.final, &state.stored)
	if err != nil {
		return dayState{}, fmt.Errorf("read the state of a day: %w", err)
	}
	return state, nil
}

// disturbed says whether a difference can come from something that happened while the day was
// compared: it was closed again or marked, its new totals were deleted, one of the days that
// count for its names changed, or a purge or an erasure is at work.
func (j *Job) disturbed(ctx context.Context, siteID int32, day time.Time, version int, period string) (bool, error) {
	state, err := j.stateOf(ctx, siteID, day)
	if err != nil || state.final || state.version != version || !state.stored {
		return true, err
	}
	if now, err := closer.NamesPeriod(ctx, j.Pool, siteID, day); err != nil || now != period {
		return true, err
	}
	reason, _, err := j.holdsDay(ctx, siteID, day)
	return reason != "", err
}

func (j *Job) differingTotals(ctx context.Context, siteID int32, day time.Time) (closer.Comparison, error) {
	return closer.DifferingTotals(ctx, j.Pool, siteID, day, func(ctx context.Context, tx pgx.Tx) error {
		return j.Reports.CountDetailTotals(ctx, tx, siteID, day)
	})
}
