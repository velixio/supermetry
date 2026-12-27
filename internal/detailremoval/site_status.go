package detailremoval

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"supermetry/internal/closer"
)

const (
	// NotRunning is only in a SiteStatus: the job runs hourly, and the last run was longer ago.
	NotRunning Reason = "not_running"
	// lateRun is when a run is overdue. One run takes up to runTime, and others may be before it.
	lateRun = 3 * time.Hour
	// ManyDaysDiffer is only in a SiteStatus as well: until somebody has decided about the days whose
	// totals differ, no other day is marked, see differingDays.
	ManyDaysDiffer Reason = "many_days_differ"
	// shownDays limits each list of days in a SiteStatus.
	shownDays = 50
)

// SiteStatus is what the settings of a project show of the removal. Unlike Status it only reads
// what the job and the servers have noted, so that a page can ask for it: whether the check sums
// of finished days still fit, and how many visits a day has lost, says the command.
type SiteStatus struct {
	// Reasons are why details stay that would be deleted otherwise, for all projects or for this
	// one. The first weighs most.
	Reasons    []Reason
	LastRun    *time.Time
	WaitsUntil *time.Time // for all projects, if it is still to come
	Since      *time.Time // when the reason of the project began

	AllPaused, Paused bool // for all projects, or for this one

	Marked, Begun, Finished int
	NextDeletion            *time.Time // when the first marked day is due

	KeptTotal    int
	Kept         []SiteKeptDay // the oldest
	WaitingTotal int
	Waiting      []WaitingDay
	CameBack     []CameBackDay // the last

	RecordingDeletionsPending bool

	// PausedBy names a person, and Older the connections that can be of an older server, last seen
	// at OlderAt. They are for those who look after the server.
	PausedBy string
	Older    []string
	OlderAt  *time.Time
}

// SiteKeptDay is a day that keeps its visits.
type SiteKeptDay struct {
	Day    time.Time
	Reason Reason
	// Late says that there are raw events that no total is proven to have. CanCount says that
	// closing the day again counts them, which ends when a day beside it begins to go. That can be
	// from CountUntil on, if it is set, and later if something holds the removal.
	Late, CanCount bool
	Accepted       bool
	CountUntil     *time.Time
}

// WaitingDay is a day that has to be closed again. Holds says that marked days beside it wait for that.
type WaitingDay struct {
	Day   time.Time
	Since time.Time
	Holds bool
}

// CameBackDay is a finished day whose rows were found and deleted again.
type CameBackDay struct {
	Day  time.Time
	At   time.Time
	Rows int64
}

// SiteStatus reads the state of one project.
func (j *Job) SiteStatus(ctx context.Context, siteID int32) (SiteStatus, error) {
	all, err := j.state(ctx, siteID)
	if err != nil {
		return SiteStatus{}, err
	}
	var now time.Time // of the clock that all these times are from
	if err := j.Pool.QueryRow(ctx, `select clock_timestamp()`).Scan(&now); err != nil {
		return SiteStatus{}, fmt.Errorf("read the clock of the database: %w", err)
	}
	status := SiteStatus{LastRun: all.LastRun, PausedBy: all.PausedBy, AllPaused: all.PausedAt != nil}
	if names := all.Servers.now; len(names) > 0 {
		status.Older, status.OlderAt = names, &now
	} else if all.Servers.older {
		status.Older, status.OlderAt = all.Servers.OlderNames, all.Servers.OlderAt
	}
	if all.WaitsUntil != nil && all.WaitsUntil.After(now) {
		status.WaitsUntil = all.WaitsUntil
	}
	var p ProjectStatus
	if len(all.Projects) > 0 {
		p = all.Projects[0]
	}
	status.Since, status.Marked, status.Begun, status.Finished = p.Since, p.Marked, p.Begun, p.Finished
	status.Paused = p.PausedAt != nil
	if status.PausedBy == "" {
		status.PausedBy = p.PausedBy
	}
	status.Reasons = siteReasons(all, p, now)
	if err := j.daysToShow(ctx, siteID, &status); err != nil {
		return SiteStatus{}, fmt.Errorf("read the days of project %d: %w", siteID, err)
	}
	return status, nil
}

// siteReasons has what the last run has noted, without what has ended since, and what can be seen
// at this moment. All of them count: somebody who waits only for the first one would wait in vain.
func siteReasons(all Status, p ProjectStatus, now time.Time) []Reason {
	reasons := map[Reason]bool{}
	for _, reason := range []Reason{all.Reason, p.Reason} {
		switch reason {
		case "", Paused, Restored, WaitsAgain, OlderServer, ServersUnknown: // asked below
		default:
			reasons[reason] = true
		}
	}
	// A restore pauses at once, before any run.
	reasons[Restored] = all.PausedAt != nil && all.PauseReason == Restored
	if all.PausedAt != nil && !reasons[Restored] || p.PausedAt != nil {
		reasons[Paused] = true
	}
	if all.LastRun == nil || all.WaitsUntil != nil && all.WaitsUntil.After(now) {
		reasons[WaitsAgain] = true
	}
	if all.LastRun != nil && now.Sub(*all.LastRun) > lateRun {
		reasons[NotRunning] = true
	}
	// A server behind a pooler cannot see the others, whatever it has noted about them.
	if all.Servers.Pooled > 0 || all.Reason == ServersUnknown {
		reasons[ServersUnknown] = true
	}
	if all.Servers.older || all.Servers.unknowing > 0 || len(all.Servers.now) > 0 {
		reasons[OlderServer] = true
	}
	if all.Servers.recent {
		reasons[UpdateRecent] = true
	}
	var list []Reason
	for reason, holds := range reasons {
		if holds {
			list = append(list, reason)
		}
	}
	// NotRunning is not in the list of weights, so it is the last.
	slices.SortFunc(list, func(a, b Reason) int { return cmp.Compare(slices.Index(byWeight, b), slices.Index(byWeight, a)) })
	return list
}

func (j *Job) daysToShow(ctx context.Context, siteID int32, status *SiteStatus) error {
	var differ int
	if err := j.Pool.QueryRow(ctx, `select
  (select min(due_at) from detail_removal_day where site_id=$1 and finished_at is null and began_at is null),
  (select count(*) from detail_removal_day_kept where site_id=$1),
  (select count(*) from detail_removal_day_kept k join day_close d using (site_id,day) where site_id=$1 and k.version=d.version and accepted_by is null and (reason=$2 or reason=$3 and found<>$4)),
  (select count(*) from (`+waitingDaysSQL+`) w),
  exists(select 1 from old_storage_deletions where starts_with(name, 'replay/' || $1::integer || '/'))`, siteID, string(ReportsDiffer), string(TotalsDiffer), closer.RawEvents).Scan(&status.NextDeletion, &status.KeptTotal, &differ, &status.WaitingTotal, &status.RecordingDeletionsPending); err != nil {
		return err
	}
	if differ >= differingDays {
		status.Reasons = append(status.Reasons, ManyDaysDiffer)
	}
	rows, err := j.Pool.Query(ctx, `select k.day, k.reason, k.found, k.accepted_by is not null,
  b.begun, b.due
from detail_removal_day_kept k cross join lateral (
  select coalesce(bool_or(r.began_at is not null),false) begun, min(r.due_at) due from detail_removal_day r where r.site_id=k.site_id and r.day between k.day-2 and k.day+2) b
where k.site_id=$1 order by k.day limit $2`, siteID, shownDays)
	if err != nil {
		return err
	}
	if status.Kept, err = pgx.CollectRows(rows, func(row pgx.CollectableRow) (day SiteKeptDay, err error) {
		var found string
		var begun bool
		if err := row.Scan(&day.Day, &day.Reason, &found, &day.Accepted, &begun, &day.CountUntil); err != nil {
			return day, err
		}
		day.Late = slices.Contains(strings.Split(found, ", "), closer.RawEvents)
		if day.CanCount = day.Late && !begun; !day.CanCount {
			day.CountUntil = nil
		}
		return day, nil
	}); err != nil {
		return err
	}
	if rows, err = j.Pool.Query(ctx, waitingDaysSQL+` order by d.day limit $2`, siteID, shownDays); err != nil {
		return err
	}
	if status.Waiting, err = pgx.CollectRows(rows, pgx.RowToStructByPos[WaitingDay]); err != nil {
		return err
	}
	if rows, err = j.Pool.Query(ctx, `select day, came_back_at, coalesce((select sum(n::bigint) from jsonb_each_text(came_back) r(name,n)),0)::bigint
from detail_removal_day where site_id=$1 and came_back_at is not null order by came_back_at desc, day limit $2`, siteID, shownDays); err != nil {
		return err
	}
	status.CameBack, err = pgx.CollectRows(rows, pgx.RowToStructByPos[CameBackDay])
	return err
}

// waitingDaysSQL has the days of project $1 to be closed again that a due day beside them waits
// for, and those that have waited for more than a day: they cannot be closed, or the closer does
// not run.
const waitingDaysSQL = `select d.day, d.created_at, w.holds from dirty_day d cross join lateral (select exists (
    select 1 from detail_removal_day r where r.site_id=d.site_id and r.began_at is null and r.due_at<=clock_timestamp() and r.day between d.day-2 and d.day+2) holds) w
  where d.site_id=$1 and (w.holds or d.created_at<clock_timestamp()-interval '24 hours')`
