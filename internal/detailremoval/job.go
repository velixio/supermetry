// Package detailremoval deletes the single visits, events and recordings of days that keep
// only their totals, see StoredSetting.
//
// Everything it still has to do is in the database, so it can stop at any point and another
// server can go on, also at the same time. A day goes through these states:
//
//   - its totals are written and compared with its visits, row by row and report by report. If
//     anything differs, the day keeps its visits and a person decides. The job never closes a
//     day again to make the numbers agree;
//   - it is marked (day_close.detail_removed_at) and has a record in detail_removal_day. From
//     here on reports read the totals. The visits stay for another closer.UnmarkTime, and until
//     then the mark can be taken back;
//   - its record has began_at. From here there is no way back: its recordings are deleted, then
//     its rows, those that lead from a person to the rest last;
//   - its record has finished_at. Once in a while it is looked at again, for rows that came back.
//
// Before every step the conditions of conditions.go are checked. What is not known counts as
// not met.
package detailremoval

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/closer"
	"supermetry/internal/db"
	"supermetry/internal/replay"
	"supermetry/internal/scheduler"
)

const (
	// extraDays is how many days longer than its raw events a day keeps its visits before it is
	// marked, so that late events and the last closing of the day are over.
	extraDays = 3
	// Every is how often the job runs, see Job.Run.
	Every = time.Hour
	// runTime and runWAL end a run. The deleted rows go through the write-ahead log, which needs
	// space before the deletion frees any.
	runTime   = 20 * time.Minute
	runWAL    = 2 << 30
	batchRows = 10_000
	// differingDays in a row whose totals do not match are the sign of a fault, not of a day.
	differingDays = 3
	// lookAgain is how often a finished day is looked at, and lookAtOnce how many in one run.
	lookAgain  = 7 * 24 * time.Hour
	lookAtOnce = 500
	// keptAgain is how long a day that keeps its visits is not looked at again, unless it was
	// closed again or a person has decided about it.
	keptAgain = 24 * time.Hour
)

// Reports stores the totals of a day and answers reports. It is the engine of the reports.
type Reports interface {
	WriteDetailTotals(ctx context.Context, siteID int32, day time.Time) (version int, err error)
	CountDetailTotals(ctx context.Context, tx pgx.Tx, siteID int32, day time.Time) error
	CompareReports(ctx context.Context, siteID int32, day time.Time, accepted ...string) (differ []string, asked int, err error)
	InvalidateSite(siteID int32)
}

// Setting is whether a project keeps only the totals of its older days. Since is when somebody
// chose that, or zero for a project that has had it from the start.
type Setting struct {
	On    bool
	Since time.Time
}

// Deps are what the job needs.
type Deps struct {
	Pool    *pgxpool.Pool
	Blobs   replay.BlobStore
	Reports Reports
	Layout  closer.RollupLayout
	Program string // the version of this server
	// Projects has the projects whose setting may be on. It only finds work: Setting decides.
	Projects func(context.Context) ([]int32, error)
	// Setting answers for one project, from what tx reads. When it decides about a mark or a
	// deletion, tx holds the row of the project in sites for share, until the mark or the
	// beginning of the deletion is stored. So the setting has to be stored in that row, or
	// whoever changes it has to change or lock that row in the same transaction. It must read
	// with tx only, and must lock nothing. Without it no setting is on.
	Setting func(ctx context.Context, tx pgx.Tx, siteID int32) (Setting, error)
	// Servers returns a reason to wait while a running server may not know the marks, or an
	// update was not long enough ago. Without it nothing is marked or deleted.
	Servers func(context.Context) (Reason, error)
	// Space says how much of the disk of the database is free. known is false if the database
	// is on another machine.
	Space func(context.Context) (free, total uint64, known bool, err error)
	// Now is for tests that decide which days are old. It replaces both clocks.
	Now func() time.Time
}

// Job removes the single visits of old days.
type Job struct {
	Deps
	runTime time.Duration
	runWAL  int64
	batch   int
	now     func() time.Time                         // the clock of this server
	dbNow   func(context.Context) (time.Time, error) // the one that counts
	known   map[int32]*known                         // saves the search for days until the next day begins
	storage *error                                   // what the test of the storage said in this run

	estimate *uint64 // see estimatedWAL
}

type known struct {
	through time.Time   // the last day that is old enough
	days    []time.Time // those that still have their visits
}

func New(deps Deps) *Job {
	job := &Job{Deps: deps, runTime: runTime, runWAL: runWAL, batch: batchRows, now: time.Now, known: map[int32]*known{},
		dbNow: func(ctx context.Context) (now time.Time, err error) {
			err = deps.Pool.QueryRow(ctx, `select clock_timestamp()`).Scan(&now)
			return now, err
		}}
	if deps.Now != nil {
		job.now = deps.Now
		job.dbNow = func(context.Context) (time.Time, error) { return deps.Now(), nil }
	}
	return job
}

// project is the work of one run on one project.
type project struct {
	id      int32
	run     *run
	removes bool // the setting is on and its waiting time is over
	*known
	oldEnough                    time.Time // the last day that is, by the settings of this moment
	kept                         map[time.Time]keptDay
	next                         int       // in known.days
	looked                       time.Time // the last marked day that was looked at
	differ                       int       // days in a row, see differingDays
	markChecked, noMarks, noWork bool

	worked       bool // the run has done something for it
	marked, done int
	reason       Reason
	unread       error // why its settings are not known: only this project waits
}

// keptDay is what the last look at a day has found, if it is not to be looked at again now.
type keptDay struct {
	reason Reason
	found  string
}

// run is what one run knows.
type run struct {
	began    time.Time
	wal      string // where the log of the database was
	projects []*project
	worked   bool // it has compared a day or deleted something
}

// Run does the work that is due now. It returns scheduler.Again if it stopped only because it
// had done enough.
func (j *Job) Run(ctx context.Context) error {
	j.storage, j.estimate = nil, nil
	reason, err := j.startRun(ctx)
	if err != nil {
		return err
	}
	// Totals that nobody reads have names of single visits, so they go also when nothing else may.
	// Proofs go when they are of no use any more, in every state as well.
	failed := []error{closer.DeleteLeftTotals(ctx, j.Pool), closer.DeleteOldProofs(ctx, j.Pool)}
	if reason == "" {
		if reason, err = j.holdsAll(ctx); err != nil {
			return errors.Join(append(failed, err)...)
		}
	}
	if err := j.storeReason(ctx, reason); err != nil {
		return errors.Join(append(failed, err)...)
	}
	if reason != "" {
		return errors.Join(failed...)
	}

	r := &run{began: time.Now()}
	if err := j.Pool.QueryRow(ctx, `select pg_current_wal_insert_lsn()::text`).Scan(&r.wal); err != nil {
		return errors.Join(append(failed, fmt.Errorf("read the position of the log: %w", err))...)
	}
	if r.projects, err = j.load(ctx); err != nil {
		return errors.Join(append(failed, err)...)
	}
	if err := j.forget(ctx, r.projects); err != nil {
		failed = append(failed, err)
	}
	fail := func(p *project, err error) {
		failed = append(failed, fmt.Errorf("remove the single visits of project %d: %w", p.id, err))
		p.noWork = true
		p.hold(Failed)
		delete(j.known, p.id) // the next run looks again
	}
	for _, p := range r.projects {
		p.run = r
		if p.unread != nil {
			fail(p, p.unread)
		}
	}
	// What is due goes first, in all projects: a comparison can take long and end with nothing.
	// One day of each project after the other, so that one with years does not hold up the rest.
	enough := false
	for _, step := range []func(context.Context, *project) (bool, error){j.emptyNext, j.markNext} {
		for left := slices.Clone(r.projects); len(left) > 0 && ctx.Err() == nil && !enough; {
			for index := 0; index < len(left); {
				if enough, err = j.enough(ctx, r); err != nil {
					return errors.Join(append(failed, err)...)
				}
				if enough || ctx.Err() != nil {
					break
				}
				p := left[index]
				worked, err := j.nextDay(ctx, p, step)
				p.worked = p.worked || worked
				if err != nil {
					fail(p, err)
				}
				if err != nil || !worked {
					left = slices.Delete(left, index, index+1)
					continue
				}
				index++
			}
		}
	}
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if !enough {
		if enough, err = j.lookAgain(ctx, r); err != nil {
			failed = append(failed, err)
		}
	}
	for _, p := range r.projects {
		if err := j.end(ctx, p); err != nil {
			failed = append(failed, err)
		}
	}
	if err := errors.Join(failed...); err != nil || !enough {
		return err
	}
	return scheduler.Again(time.Minute, nil)
}

// enough says that the run has worked for long enough or has written enough to the log. It is
// asked before each day and, while a day is deleted, before each batch. Others write to the
// log as well, so the first piece of work does not depend on it: each run gets further.
func (j *Job) enough(ctx context.Context, r *run) (bool, error) {
	if time.Since(r.began) >= j.runTime {
		return true, nil
	}
	if !r.worked {
		return false, nil
	}
	var written int64
	if err := j.Pool.QueryRow(ctx, `select pg_wal_lsn_diff(pg_current_wal_insert_lsn(), $1::text::pg_lsn)::bigint`, r.wal).Scan(&written); err != nil {
		return false, fmt.Errorf("read the position of the log: %w", err)
	}
	return written >= j.runWAL, nil
}

// load returns the projects that remove visits, and those that have marked days left from the
// time when they did. The one that has waited longest is the first, so that each gets its turn
// however little a run can do. A deleted project is erased as a whole.
func (j *Job) load(ctx context.Context) ([]*project, error) {
	ids, err := j.Projects(ctx)
	if err != nil {
		return nil, fmt.Errorf("list the projects that keep only totals: %w", err)
	}
	rows, err := j.Pool.Query(ctx, `
select s.id, s.timezone, s.retention_class::int
from sites s left join detail_removal r on r.site_id=s.id
where s.deleted_at is null and (s.id=any($1) or exists (
  select 1 from detail_removal_day d where d.site_id=s.id and d.finished_at is null))
order by r.worked_at nulls first, s.id`, ids)
	if err != nil {
		return nil, fmt.Errorf("load the projects that keep only totals: %w", err)
	}
	type row struct {
		ID        int32
		Timezone  string
		Retention int
	}
	loaded, err := pgx.CollectRows(rows, pgx.RowToStructByPos[row])
	if err != nil {
		return nil, fmt.Errorf("load the projects that keep only totals: %w", err)
	}
	var projects []*project
	for _, row := range loaded {
		p := project{id: row.ID}
		through, err := j.through(ctx, row.Timezone, row.Retention)
		if err != nil {
			slog.ErrorContext(ctx, "single visits stay, because the calendar of the project is not known", "site_id", p.id, "error", err)
			continue
		}
		if p.removes, p.oldEnough, p.unread = j.settings(ctx, p.id); ctx.Err() != nil {
			return nil, ctx.Err()
		}
		p.known = j.known[p.id]
		if p.known == nil || !p.through.Equal(through) {
			p.known = &known{through: through}
			delete(j.known, p.id)
		}
		projects = append(projects, &p)
	}
	return projects, nil
}

// through is the last day that is old enough, by the calendar of the project.
func (j *Job) through(ctx context.Context, timezone string, retention int) (time.Time, error) {
	location, err := time.LoadLocation(timezone)
	if err != nil {
		return time.Time{}, fmt.Errorf("load the time zone: %w", err)
	}
	now, err := j.dbNow(ctx)
	if err != nil {
		return time.Time{}, fmt.Errorf("read the clock of the database: %w", err)
	}
	year, month, day := now.In(location).Date()
	return time.Date(year, month, day-retention-extraDays, 0, 0, 0, 0, time.UTC), nil
}

// settings reads what the project wants at this moment: whether it removes visits, and the last
// day that is old enough for it. It locks nothing, so the answer can change at once.
func (j *Job) settings(ctx context.Context, siteID int32) (removes bool, oldEnough time.Time, err error) {
	err = pgx.BeginFunc(ctx, j.Pool, func(tx pgx.Tx) error {
		removes, oldEnough, err = j.settingsIn(ctx, tx, siteID, "")
		return err
	})
	return removes, oldEnough, err
}

// settingsHeld is settings in tx. Until tx ends nobody can change the row of the project.
func (j *Job) settingsHeld(ctx context.Context, tx pgx.Tx, siteID int32) (removes bool, oldEnough time.Time, err error) {
	return j.settingsIn(ctx, tx, siteID, " for share")
}

func (j *Job) settingsIn(ctx context.Context, tx pgx.Tx, siteID int32, lock string) (removes bool, oldEnough time.Time, err error) {
	var timezone string
	var retention int
	err = tx.QueryRow(ctx, `select timezone, retention_class::int from sites where id=$1 and deleted_at is null`+lock, siteID).Scan(&timezone, &retention)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, time.Time{}, nil
	}
	if err != nil {
		return false, time.Time{}, fmt.Errorf("read the settings of the project: %w", err)
	}
	// Raw events that are kept forever have the same details.
	if j.Setting == nil || retention == int(db.RetForever) {
		return false, time.Time{}, nil
	}
	setting, err := j.Setting(ctx, tx, siteID)
	if err != nil {
		return false, time.Time{}, fmt.Errorf("read whether the project keeps only totals: %w", err)
	}
	now, err := j.dbNow(ctx)
	if err != nil {
		return false, time.Time{}, fmt.Errorf("read the clock of the database: %w", err)
	}
	if !setting.On || !setting.Since.IsZero() && now.Before(setting.Since.Add(closer.UnmarkTime)) {
		return false, time.Time{}, nil
	}
	oldEnough, err = j.through(ctx, timezone, retention)
	return err == nil, oldEnough, err
}

// nextDay does a step for a project, if nothing holds it, and says whether there was work.
func (j *Job) nextDay(ctx context.Context, p *project, step func(context.Context, *project) (bool, error)) (bool, error) {
	if p.noWork {
		return false, nil
	}
	if reason, err := j.holdsProject(ctx, p.id); err != nil {
		return false, err
	} else if reason != "" {
		p.stop(reason)
		return false, nil
	}
	if err := j.askAgain(ctx, p); err != nil {
		return false, err
	}
	return step(ctx, p)
}

// askAgain reads the settings of the project again: they can have changed in the run.
func (j *Job) askAgain(ctx context.Context, p *project) error {
	removes, oldEnough, err := j.settings(ctx, p.id)
	p.removes, p.oldEnough = p.removes && removes, oldEnough
	return err
}

// emptyNext deletes the visits of the next marked day that is due.
func (j *Job) emptyNext(ctx context.Context, p *project) (bool, error) {
	due, found, err := j.dueDay(ctx, p)
	if err != nil || !found {
		return false, err
	}
	p.looked = due.day
	return true, j.empty(ctx, p, due)
}

// markNext compares the next day that has its visits, and marks it.
func (j *Job) markNext(ctx context.Context, p *project) (bool, error) {
	if !p.removes || p.noMarks {
		return false, nil
	}
	if !p.markChecked {
		p.markChecked = true
		if err := j.checkBeforeMarks(ctx, p); err != nil || p.noMarks {
			return false, err
		}
	}
	for ; p.next < len(p.days) && !p.days[p.next].After(p.oldEnough); p.next++ {
		day := p.days[p.next]
		kept, waits := p.kept[day]
		if !waits {
			return true, j.mark(ctx, p, day)
		}
		// It means the same for the project as when it was found.
		if p.noteKept(kept.reason, kept.found); p.noMarks {
			return false, nil
		}
	}
	return false, nil
}

// noteKept notes what a day that keeps its visits means for the project.
func (p *project) noteKept(reason Reason, found string) {
	p.hold(reason)
	switch {
	case reason == ReportsDiffer, reason == TotalsDiffer && found != closer.RawEvents: // raw rows that came late are no fault
		if p.differ++; p.differ >= differingDays {
			p.noMarks = true
		}
	}
}

// hold notes why visits stay. What holds up the whole project counts more than a single day.
func (p *project) hold(reason Reason) {
	if slices.Index(byWeight, reason) > slices.Index(byWeight, p.reason) {
		p.reason = reason
	}
}

// stop ends the work on the project for this run.
func (p *project) stop(reason Reason) {
	p.hold(reason)
	p.noWork = true
}

// forget takes away what held up projects that have nothing to remove any more: a run that ended
// early can have left it.
func (j *Job) forget(ctx context.Context, loaded []*project) error {
	ids := make([]int32, len(loaded))
	for index, p := range loaded {
		ids[index] = p.id
	}
	if _, err := j.Pool.Exec(ctx, `update detail_removal set reason=null, since=null, days_kept=0 where reason is not null and site_id<>all($1)`, ids); err != nil {
		return fmt.Errorf("clear what held projects up: %w", err)
	}
	return nil
}

// end stores what holds the project up, for its administrator.
func (j *Job) end(ctx context.Context, p *project) error {
	if p.marked+p.done > 0 {
		slog.InfoContext(ctx, "single visits of old days removed", "site_id", p.id, "days_marked", p.marked, "days_finished", p.done, "reason", p.reason)
	}
	if _, err := j.Pool.Exec(ctx, `
insert into detail_removal as last (site_id, checked_at, reason, since, days_kept, worked_at)
select id, clock_timestamp(), nullif($2,''), case when $2<>'' then clock_timestamp() end, $3, case when $4 then clock_timestamp() end from sites where id=$1 and deleted_at is null
on conflict (site_id) do update set checked_at=excluded.checked_at, reason=excluded.reason, days_kept=excluded.days_kept, worked_at=coalesce(excluded.worked_at,last.worked_at),
  since=case when last.reason=excluded.reason then last.since else excluded.since end`, p.id, string(p.reason), len(p.days), p.worked); err != nil {
		return fmt.Errorf("store what holds project %d up: %w", p.id, err)
	}
	return nil
}
