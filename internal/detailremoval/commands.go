package detailremoval

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"supermetry/internal/closer"
)

// What a person can do. Everything goes through rows of the database, so a running job sees it
// before its next batch and no server has to be started again. Each change leaves an entry in
// the audit log of the organization. by names the person.

// Pause stops the removal, of one project or with siteID 0 of all.
func (j *Job) Pause(ctx context.Context, siteID int32, by string) error {
	return j.change(ctx, siteID, by, "paused", nil, func(tx pgx.Tx) error { return pause(ctx, tx, siteID, by) })
}

func pause(ctx context.Context, tx pgx.Tx, siteID int32, by string) error {
	if siteID == 0 {
		_, err := tx.Exec(ctx, `update detail_removal_state set paused_at=coalesce(paused_at,clock_timestamp()), paused_by=coalesce(paused_by,$1), pause_reason=coalesce(pause_reason,'')`, by)
		return err
	}
	_, err := tx.Exec(ctx, `insert into detail_removal as r(site_id,paused_at,paused_by) values ($1,clock_timestamp(),$2)
		on conflict (site_id) do update set paused_at=coalesce(r.paused_at,excluded.paused_at), paused_by=coalesce(r.paused_by,excluded.paused_by)`, siteID, by)
	return err
}

// PauseRestored pauses the removal in the transaction that restores a database: it says that
// days were marked long ago, and the next run would delete what was just brought back. A backup
// from before there was a removal has nothing to pause.
func PauseRestored(ctx context.Context, conn *pgx.Conn, schema string) error {
	table := pgx.Identifier{schema, "detail_removal_state"}.Sanitize()
	var exists bool
	if err := conn.QueryRow(ctx, `select to_regclass($1) is not null`, table).Scan(&exists); err != nil {
		return fmt.Errorf("look for the removal of single visits: %w", err)
	}
	if !exists {
		return nil
	}
	_, err := conn.Exec(ctx, `update `+table+` set paused_at=coalesce(paused_at,clock_timestamp()), paused_by=coalesce(paused_by,'restore'), pause_reason=$1`, string(Restored))
	if err != nil {
		return fmt.Errorf("pause the removal of single visits: %w", err)
	}
	return nil
}

// Continue ends a pause. After one because of a restore, marked days wait again from now on.
func (j *Job) Continue(ctx context.Context, siteID int32, by string) error {
	return j.change(ctx, siteID, by, "continued", nil, func(tx pgx.Tx) error {
		if siteID != 0 {
			_, err := tx.Exec(ctx, `update detail_removal set paused_at=null, paused_by=null, reason=nullif(reason,$2),
				since=case when reason is distinct from $2 then since end where site_id=$1`, siteID, string(Paused))
			return err
		}
		var restored bool
		if err := tx.QueryRow(ctx, `select coalesce(pause_reason,'')=$1 or coalesce(identity<>(`+identitySQL+`),false) from detail_removal_state for update`, string(Restored)).Scan(&restored); err != nil {
			return err
		}
		if restored {
			if err := waitAgain(ctx, tx); err != nil {
				return err
			}
		}
		// What the last run has noted is not true any more.
		if _, err := tx.Exec(ctx, `update detail_removal_state set paused_at=null, paused_by=null, pause_reason=null, identity=(`+identitySQL+`),
			reason=case when waits_until>clock_timestamp() then $3 when reason not in ($1,$2) then reason end`, string(Paused), string(Restored), string(WaitsAgain)); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `update detail_removal set reason=null, since=null where paused_at is null and reason in ($1,$2)`, string(Paused), string(Restored))
		return err
	})
}

// Pending is what keeps the removal from going on right after Continue.
type Pending struct {
	Paused     bool       // for all projects
	WaitsUntil *time.Time // for all projects, if that is still to come
	WaitsAgain bool       // the last run is so long ago that the next one starts a new wait of 7 days
	Projects   []int32    // that are paused themselves
}

// Pending reads it for all projects, or with only for one.
func (j *Job) Pending(ctx context.Context, only int32) (pending Pending, err error) {
	if err := j.Pool.QueryRow(ctx, `
select paused_at is not null, case when waits_until>clock_timestamp() then waits_until end,
  coalesce(last_run_at<clock_timestamp()-$1::interval or last_run_at>clock_timestamp(),true),
  (select coalesce(array_agg(r.site_id order by r.site_id),'{}') from detail_removal r join sites s on s.id=r.site_id
   where r.paused_at is not null and (s.deleted_at is null or $2<>0) and ($2=0 or r.site_id=$2))
from detail_removal_state`, longestPause, only).Scan(&pending.Paused, &pending.WaitsUntil, &pending.WaitsAgain, &pending.Projects); err != nil {
		return Pending{}, fmt.Errorf("read what the removal waits for: %w", err)
	}
	return pending, nil
}

// Unmark takes the marks of days back whose visits are all there. It pauses the project, or
// the next run would mark them again. closeAgain has the days that a purge or an erasure has
// changed meanwhile: they are closed again. Events that came late since the mark are not
// counted. With an error, the days before it are unmarked.
func (j *Job) Unmark(ctx context.Context, siteID int32, from, to time.Time, by string) (unmarked, closeAgain []time.Time, err error) {
	if err := j.change(ctx, siteID, by, "unmarked", map[string]any{"from": from.Format(time.DateOnly), "to": to.Format(time.DateOnly)},
		func(tx pgx.Tx) error { return pause(ctx, tx, siteID, by) }); err != nil {
		return nil, nil, err
	}
	rows, err := j.Pool.Query(ctx, `select day from detail_removal_day where site_id=$1 and day between $2 and $3 and began_at is null order by day`, siteID, from, to)
	if err != nil {
		return nil, nil, fmt.Errorf("find marked days: %w", err)
	}
	days, err := pgx.CollectRows(rows, pgx.RowTo[time.Time])
	if err != nil {
		return nil, nil, fmt.Errorf("find marked days: %w", err)
	}
	defer j.Reports.InvalidateSite(siteID)
	for _, day := range days {
		again, err := closer.UnmarkDetails(ctx, j.Pool, siteID, day)
		if errors.Is(err, closer.ErrCannotUnmark) {
			continue // its deletion has just begun, or somebody else was faster
		}
		if err != nil {
			return unmarked, closeAgain, err
		}
		unmarked = append(unmarked, day)
		if again {
			closeAgain = append(closeAgain, day)
		}
	}
	return unmarked, closeAgain, nil
}

// CloseAgain lets the ordinary job close days again whose totals differ from their visits, so
// that the visits decide. It returns how many of the days it was.
func (j *Job) CloseAgain(ctx context.Context, siteID int32, from, to time.Time, by string) (days int, err error) {
	return days, j.decide(ctx, siteID, from, to, by, "close_again", func(tx pgx.Tx) error {
		if err := closer.LockRollupRefresh(ctx, tx); err != nil {
			return err
		}
		return tx.QueryRow(ctx, `with kept as (`+undecidedSQL+`), again as (
  insert into dirty_day(site_id,day,reason) select site_id,day,'detail_removal' from kept on conflict do nothing
) select count(*) from kept`, siteID, from, to, forAPerson).Scan(&days)
	})
}

// AcceptTotals lets days whose totals differ from their visits, or whose reports differ without
// them, be marked with the totals as they are. It returns how many of the days it was. A day that
// is not as the last run has found it, and Status has shown it, is left out: the next run looks at
// it again.
func (j *Job) AcceptTotals(ctx context.Context, siteID int32, from, to time.Time, by string) (days int, err error) {
	return days, j.decide(ctx, siteID, from, to, by, "totals_accepted", func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, undecidedSQL+` order by k.day for update of k`, siteID, from, to, forAPerson)
		if err != nil {
			return err
		}
		type keptDay struct {
			SiteID   int32
			Day      time.Time
			Version  *int
			Checksum *string
		}
		undecided, err := pgx.CollectRows(rows, pgx.RowToStructByPos[keptDay])
		if err != nil {
			return err
		}
		for _, kept := range undecided {
			version, seen, err := closer.Seen(ctx, tx, siteID, kept.Day)
			if err != nil {
				return err
			}
			if kept.Version == nil || *kept.Version != version || kept.Checksum == nil || *kept.Checksum != seen {
				continue
			}
			if _, err := tx.Exec(ctx, `update detail_removal_day_kept set accepted_by=$3 where site_id=$1 and day=$2`, siteID, kept.Day, by); err != nil {
				return err
			}
			days++
		}
		return nil
	})
}

// undecidedSQL has the days from $2 to $3 of site $1 that wait only for a person, and are not
// marked. $4 is forAPerson.
const undecidedSQL = `select k.site_id,k.day,k.version,k.checksum from detail_removal_day_kept k join day_close d using (site_id,day)
  where site_id=$1 and day between $2 and $3 and k.reason=any($4) and d.status='done' and d.detail_removed_at is null`

// forAPerson are the reasons that a person can decide about.
var forAPerson = []string{string(TotalsDiffer), string(ReportsDiffer)}

func (j *Job) decide(ctx context.Context, siteID int32, from, to time.Time, by, action string, do func(pgx.Tx) error) error {
	if siteID == 0 {
		return errors.New("a project is needed")
	}
	return j.change(ctx, siteID, by, action, map[string]any{"from": from.Format(time.DateOnly), "to": to.Format(time.DateOnly)}, do)
}

// change runs do in one transaction with the entries of the audit log.
func (j *Job) change(ctx context.Context, siteID int32, by, action string, details map[string]any, do func(pgx.Tx) error) error {
	if strings.TrimSpace(by) == "" {
		return errors.New("who does this is needed")
	}
	if details == nil {
		details = map[string]any{}
	}
	details["by"] = by
	metadata, err := json.Marshal(details)
	if err != nil {
		return err
	}
	err = pgx.BeginFunc(ctx, j.Pool, func(tx pgx.Tx) error {
		// What is about all projects is an entry for the server.
		sql, args := `insert into audit_log(action,target_type,target_id,metadata) values ($1,'instance',1,$2)`, []any{"instance.detail_removal_" + action, metadata}
		if siteID != 0 {
			sql = `insert into audit_log(org_id,action,target_type,target_id,metadata) select org_id,$1,'site',id,$2 from sites where id=$3`
			args[0] = "site.detail_removal_" + action
			args = append(args, siteID)
		}
		tag, err := tx.Exec(ctx, sql, args...)
		if err != nil {
			return fmt.Errorf("write the audit entry: %w", err)
		}
		if tag.RowsAffected() != 1 {
			return fmt.Errorf("there is no project %d", siteID)
		}
		return do(tx)
	})
	if err != nil {
		return fmt.Errorf("change the removal of single visits (%s): %w", action, err)
	}
	return nil
}

// Status is what an administrator sees of the removal.
type Status struct {
	Reason     Reason // why the last run did nothing, for all projects
	LastRun    *time.Time
	WaitsUntil *time.Time
	PausedAt   *time.Time
	PausedBy   string
	// PauseReason is Restored if a restore set the pause, and empty if a person did.
	PauseReason Reason
	// SpaceUnknown says that this server cannot see how much space the database has left, so that
	// only the limit of each run protects it.
	SpaceUnknown bool
	Servers      ServersState
	Projects     []ProjectStatus
}

// ProjectStatus is the part of a project.
type ProjectStatus struct {
	SiteID   int32
	Deleted  bool // in the trash; it can be restored, also by an older version
	Reason   Reason
	Since    *time.Time
	PausedAt *time.Time
	PausedBy string
	Marked   int // days that wait and still have their visits
	Due      int // those of them that can begin now
	Begun    int
	Finished int
	Kept     []KeptDay
	CameBack []CameBack
	// Changed are the marked days whose totals are not those of the mark, and Lost those whose
	// visits are being deleted and that have no mark.
	Changed, Lost []time.Time
	// ToClose are the days that have to be closed again before a due day beside them can begin. One
	// that stays here cannot be closed: the log of the server says why.
	ToClose []time.Time
}

// KeptDay is a day that keeps its visits. Accepted totals wait for the next run.
type KeptDay struct {
	Day        time.Time
	Reason     Reason
	Found      string // what differs
	Totals     int64  // visits in the totals
	Visits     int64  // and those that are there
	Listed     int64  // visits on the list of a purge or an erasure that are not there
	AcceptedBy string
	NotCounted int64 // visits with raw rows that no total is proven to have, see closer.RawEvents
}

// ProgramFault says that the reports from the totals differ from those from the visits. That is to be
// reported. If an earlier version has stored a visit twice, accepting the totals is the way on.
func (d KeptDay) ProgramFault() bool { return d.Reason == ReportsDiffer }

// CameBack are rows that were found and deleted on a finished day.
type CameBack struct {
	Day  time.Time
	At   time.Time
	Rows map[string]int64
}

// Status reads the state of all projects, or of one. It compares the check sums of all marked
// days, which can take a while.
func (j *Job) Status(ctx context.Context, siteID int32) (Status, error) {
	status, err := j.state(ctx, siteID)
	if err != nil {
		return Status{}, err
	}
	for index := range status.Projects {
		if err := j.daysOf(ctx, &status.Projects[index]); err != nil {
			return Status{}, fmt.Errorf("read the days of project %d: %w", status.Projects[index].SiteID, err)
		}
	}
	return status, nil
}

// state is Status without the days of the projects. It is quick.
func (j *Job) state(ctx context.Context, siteID int32) (status Status, err error) {
	if err := j.Pool.QueryRow(ctx, `select coalesce(reason,''),last_run_at,waits_until,paused_at,coalesce(paused_by,''),coalesce(pause_reason,'') from detail_removal_state`).
		Scan(&status.Reason, &status.LastRun, &status.WaitsUntil, &status.PausedAt, &status.PausedBy, &status.PauseReason); err != nil {
		return Status{}, fmt.Errorf("read the state of the removal: %w", err)
	}
	if err := pgx.BeginFunc(ctx, j.Pool, func(tx pgx.Tx) (err error) {
		status.Servers, err = readServers(ctx, tx, "")
		return err
	}); err != nil {
		return Status{}, err
	}
	status.SpaceUnknown = true
	if j.Space != nil {
		_, _, known, err := j.Space(ctx)
		if err != nil {
			return Status{}, fmt.Errorf("read the free space of the database: %w", err)
		}
		status.SpaceUnknown = !known
	}
	rows, err := j.Pool.Query(ctx, `
select s.id, s.deleted_at is not null, coalesce(r.reason,''), r.since, r.paused_at, coalesce(r.paused_by,''),
  count(d.day) filter (where d.began_at is null), count(d.day) filter (where d.began_at is null and d.due_at<=clock_timestamp()),
  count(d.day) filter (where d.began_at is not null and d.finished_at is null), count(d.finished_at)
from sites s left join detail_removal r on r.site_id=s.id left join detail_removal_day d on d.site_id=s.id
where (s.deleted_at is null or $1<>0 or d.site_id is not null) and ($1=0 or s.id=$1) and (r.site_id is not null or d.site_id is not null)
group by s.id, r.site_id order by s.id`, siteID)
	if err != nil {
		return Status{}, fmt.Errorf("read the state of the projects: %w", err)
	}
	status.Projects, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (p ProjectStatus, err error) {
		err = row.Scan(&p.SiteID, &p.Deleted, &p.Reason, &p.Since, &p.PausedAt, &p.PausedBy, &p.Marked, &p.Due, &p.Begun, &p.Finished)
		return p, err
	})
	if err != nil {
		return Status{}, fmt.Errorf("read the state of the projects: %w", err)
	}
	return status, nil
}

func (j *Job) daysOf(ctx context.Context, p *ProjectStatus) error {
	rows, err := j.Pool.Query(ctx, `
select k.day, k.reason, k.found, coalesce((select visits from rollup_day r where r.site_id=k.site_id and r.day=k.day),0),
  (select count(*) from sessions_closed v where v.site_id=k.site_id and v.day=k.day),
  (select count(distinct l.session_id) from (
      select s.session_id from data_purge_requests r join data_purge_sessions s on s.request_id=r.id where r.site_id=k.site_id and s.local_day=k.day
      union all select s.session_id from profile_erasure_requests r join profile_erasure_sessions s on s.request_id=r.id where r.site_id=k.site_id and s.local_day=k.day
    ) l where not exists (select 1 from sessions_closed v where v.site_id=k.site_id and v.session_id=l.session_id and v.day between k.day-1 and k.day+1)),
  coalesce(k.accepted_by,''), 0::bigint
from detail_removal_day_kept k where k.site_id=$1 order by k.day`, p.SiteID)
	if err != nil {
		return err
	}
	if p.Kept, err = pgx.CollectRows(rows, pgx.RowToStructByPos[KeptDay]); err != nil {
		return err
	}
	for index := range p.Kept {
		if day := &p.Kept[index]; slices.Contains(strings.Split(day.Found, ", "), closer.RawEvents) {
			if day.NotCounted, err = closer.NotCountedVisits(ctx, j.Pool, p.SiteID, day.Day); err != nil {
				return err
			}
		}
	}
	rows, err = j.Pool.Query(ctx, `select day,came_back_at,coalesce(came_back,'{}') from detail_removal_day where site_id=$1 and came_back_at is not null order by day`, p.SiteID)
	if err != nil {
		return err
	}
	if p.CameBack, err = pgx.CollectRows(rows, pgx.RowToStructByPos[CameBack]); err != nil {
		return err
	}
	rows, err = j.Pool.Query(ctx, `select d.day from dirty_day d where d.site_id=$1 and exists (
		select 1 from detail_removal_day r where r.site_id=d.site_id and r.began_at is null and r.due_at<=clock_timestamp() and r.day between d.day-2 and d.day+2) order by d.day`, p.SiteID)
	if err != nil {
		return err
	}
	if p.ToClose, err = pgx.CollectRows(rows, pgx.RowTo[time.Time]); err != nil {
		return err
	}
	rows, err = j.Pool.Query(ctx, `select r.day,r.checksum,coalesce(d.detail_removed_at is not null,false) from detail_removal_day r left join day_close d using (site_id,day) where site_id=$1 order by day`, p.SiteID)
	if err != nil {
		return err
	}
	type recorded struct {
		Day      time.Time
		Checksum string
		Marked   bool
	}
	days, err := pgx.CollectRows(rows, pgx.RowToStructByPos[recorded])
	if err != nil {
		return err
	}
	for _, day := range days {
		now, err := closer.TotalsChecksum(ctx, j.Pool, p.SiteID, day.Day)
		if err != nil {
			return err
		}
		if now != day.Checksum {
			p.Changed = append(p.Changed, day.Day)
		}
		if !day.Marked {
			p.Lost = append(p.Lost, day.Day)
		}
	}
	return nil
}

// Estimate is what a removal would do in a project.
type Estimate struct {
	Days       int
	Differ     map[string][]string // the days that would stay, and what differs
	Rows       map[string]int64
	Bytes      int64 // of these rows, without their indexes; about as much goes to the log of the database
	Recordings int64
	TotalsRows int64 // that would be written
}

// DryRun looks at the days of a project that are old enough, whatever its setting is, and
// compares their totals. It changes nothing.
func (j *Job) DryRun(ctx context.Context, siteID int32) (estimate Estimate, err error) {
	var timezone string
	var retention int
	if err := j.Pool.QueryRow(ctx, `select timezone, retention_class::int from sites where id=$1 and deleted_at is null`, siteID).Scan(&timezone, &retention); err != nil {
		return Estimate{}, fmt.Errorf("load project %d: %w", siteID, err)
	}
	estimate.Differ, estimate.Rows = map[string][]string{}, map[string]int64{}
	if retention == 0 {
		return estimate, nil // it keeps everything
	}
	through, err := j.through(ctx, timezone, retention)
	if err != nil {
		return Estimate{}, err
	}
	days, err := j.findDays(ctx, siteID, through)
	if err != nil {
		return Estimate{}, err
	}
	for _, day := range days {
		var written int64
		found, err := closer.DifferingTotals(ctx, j.Pool, siteID, day, func(ctx context.Context, tx pgx.Tx) error {
			if err := j.Reports.CountDetailTotals(ctx, tx, siteID, day); err != nil {
				return err
			}
			return tx.QueryRow(ctx, `select count(*) from pg_temp.detail_totals_day where kind<>$1`, closer.HiddenNames).Scan(&written)
		})
		if err != nil {
			return Estimate{}, err
		}
		// Nothing is stored yet that detail_totals_day could agree with.
		if left := without(found.Differ, "detail_totals_day"); len(left) > 0 {
			estimate.Differ[day.Format(time.DateOnly)] = left
			continue
		}
		estimate.Days++
		estimate.TotalsRows += written
		for table, where := range map[string]string{
			"sessions_closed": `site_id=$1 and day=$2`, "custom_closed": `site_id=$1 and day=$2`, "verified_page_sessions": `site_id=$1 and day=$2`,
			"events": closer.RawEventsOfDay, "sessions": closer.RawSessionsOfDay,
		} {
			var rows, bytes int64
			if err := j.Pool.QueryRow(ctx, `select count(*), coalesce(sum(pg_column_size(one.*)),0) from `+table+` one where `+where, siteID, day).Scan(&rows, &bytes); err != nil {
				return Estimate{}, fmt.Errorf("count the rows of %s: %w", table, err)
			}
			estimate.Rows[table] += rows
			estimate.Bytes += bytes
		}
		var recordings int64
		if err := j.Pool.QueryRow(ctx, `select count(*) from replay_sessions r where r.site_id=$1 and r.started_at>=($2::date-2)::timestamp at time zone 'UTC' and r.started_at<($2::date+4)::timestamp at time zone 'UTC'
			and r.session_id in (select session_id from sessions_closed where site_id=$1 and day=$2)`, siteID, day).Scan(&recordings); err != nil {
			return Estimate{}, fmt.Errorf("count the recordings: %w", err)
		}
		estimate.Recordings += recordings
	}
	return estimate, nil
}

func without(names []string, name string) (left []string) {
	for _, n := range names {
		if n != name {
			left = append(left, n)
		}
	}
	return left
}
