package detailremoval

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	"supermetry/internal/closer"
)

// Reason is a code for what keeps visits from being removed.
type Reason string

const (
	Paused            Reason = "paused"
	Restored          Reason = "restored"
	WaitsAgain        Reason = "waits_again"
	UpdateRecent      Reason = "update_recent"
	OlderServer       Reason = "older_server"    // or a connection that can be of one
	ServersUnknown    Reason = "servers_unknown" // this server cannot see who uses the database
	ClockDiffers      Reason = "clock_differs"
	SpaceLow          Reason = "space_low"
	UpdateRunning     Reason = Reason(closer.UpdateRunning)
	PurgeOpen         Reason = Reason(closer.PurgeOpen)
	ErasureOpen       Reason = Reason(closer.ErasureOpen)
	PurgeFailed       Reason = Reason(closer.PurgeFailed)
	ErasureFailed     Reason = Reason(closer.ErasureFailed)
	RecordingsStorage Reason = "recordings_storage"
	TotalsDiffer      Reason = Reason(closer.StoredDiffer)
	ReportsDiffer     Reason = "reports_differ"  // a fault in this program or an earlier one
	TotalsChanged     Reason = "totals_changed"  // since the day was marked
	MarkMissing       Reason = "mark_missing"    // of a day whose visits are being deleted
	Overdue           Reason = "days_overdue"    // marked days that could not be finished
	HeldBySetting     Reason = "held_by_setting" // the setting is off, or on again for a short time
	DayWaits          Reason = Reason(closer.DayWaits)
	Failed            Reason = "failed" // see the log
)

// byWeight has what stops a whole project last.
var byWeight = []Reason{"", DayWaits, HeldBySetting, TotalsDiffer, ReportsDiffer, PurgeFailed, ErasureFailed, Overdue, PurgeOpen, ErasureOpen, RecordingsStorage,
	Paused, UpdateRunning, SpaceLow, ClockDiffers, UpdateRecent, OlderServer, ServersUnknown, WaitsAgain, Restored, Failed, TotalsChanged, MarkMissing}

// Reasons are all that a status can have.
func Reasons() []Reason { return byWeight[1:] }

const (
	// longestPause between two runs. After a longer one this can be a copy of the database from
	// before, so marked days wait again.
	longestPause = 24 * time.Hour
	// clocks of the server and the database may differ by less than this.
	clockDifference = 5 * time.Minute
)

// identitySQL is what a copy of the database does not share with it, if it was loaded from a
// dump or is a server that has taken over.
const identitySQL = `select concat_ws('/', (select system_identifier from pg_control_system()), (select timeline_id from pg_control_checkpoint()),
  (select oid from pg_database where datname=current_database()), 'day_close'::regclass::oid)`

// startRun notes the time of this run, in one transaction with what follows from the time of
// the last one. It does so in every run, also when there is nothing to do.
func (j *Job) startRun(ctx context.Context) (reason Reason, err error) {
	err = pgx.BeginFunc(ctx, j.Pool, func(tx pgx.Tx) error {
		var other, paused, late, waits bool
		var why string
		err := tx.QueryRow(ctx, `
select coalesce(identity<>(`+identitySQL+`),false), paused_at is not null, coalesce(pause_reason,''),
  coalesce(last_run_at<clock_timestamp()-$1::interval or last_run_at>clock_timestamp(),true), coalesce(waits_until>clock_timestamp(),false)
from detail_removal_state for update`, longestPause).Scan(&other, &paused, &why, &late, &waits)
		if err != nil {
			return err
		}
		if other && why != string(Restored) {
			slog.WarnContext(ctx, "no single visits are removed, because this is another database than in the last run, for example after a restore; "+
				"check that the visits of old days are not needed any more, and then let the removal continue")
			paused, why = true, string(Restored)
			if _, err := tx.Exec(ctx, `update detail_removal_state set paused_at=coalesce(paused_at,clock_timestamp()), paused_by=coalesce(paused_by,'job'), pause_reason=$1`, why); err != nil {
				return err
			}
		}
		if late {
			waits = true
			if err := waitAgain(ctx, tx); err != nil {
				return err
			}
		}
		if _, err := tx.Exec(ctx, `update detail_removal_state set last_run_at=clock_timestamp(), identity=coalesce(identity,(`+identitySQL+`))`); err != nil {
			return err
		}
		switch {
		case paused && why == string(Restored):
			reason = Restored
		case paused:
			reason = Paused
		case waits:
			reason = WaitsAgain
		}
		return nil
	})
	if err != nil {
		return "", fmt.Errorf("start the removal of single visits: %w", err)
	}
	return reason, nil
}

// waitAgain lets all marked days that are not finished wait once more, also those that have
// begun, and everything else.
func waitAgain(ctx context.Context, tx pgx.Tx) error {
	if _, err := tx.Exec(ctx, `update detail_removal_day set due_at=greatest(due_at,clock_timestamp()+$1::interval) where finished_at is null`, closer.UnmarkTime); err != nil {
		return err
	}
	_, err := tx.Exec(ctx, `update detail_removal_state set waits_until=clock_timestamp()+$1::interval`, closer.UnmarkTime)
	return err
}

// holdsAll says what keeps the job from its work on every project.
func (j *Job) holdsAll(ctx context.Context) (Reason, error) {
	var paused, waits, layout, slot bool
	var why string
	if err := j.Pool.QueryRow(ctx, `
select paused_at is not null, coalesce(pause_reason,''), coalesce(waits_until>clock_timestamp(),false) or last_run_at is null,
  exists (select 1 from rollup_state where singleton and pending_layout_version is null and layout_version=$1),
  exists (select 1 from pg_replication_slots where restart_lsn is not null and pg_wal_lsn_diff(pg_current_wal_lsn(),restart_lsn)>$2)
from detail_removal_state`, j.Layout.Version(), j.runWAL).Scan(&paused, &why, &waits, &layout, &slot); err != nil {
		return "", fmt.Errorf("check whether single visits may be removed: %w", err)
	}
	switch {
	case paused && why == string(Restored):
		return Restored, nil
	case paused:
		return Paused, nil
	case waits:
		return WaitsAgain, nil
	case !layout:
		return UpdateRunning, nil
	case slot:
		return SpaceLow, nil
	case j.Servers == nil:
		return ServersUnknown, nil
	}
	if reason, err := j.Servers(ctx); err != nil || reason != "" {
		return reason, err
	}
	now, err := j.dbNow(ctx)
	if err != nil {
		return "", fmt.Errorf("read the clock of the database: %w", err)
	}
	if difference := j.now().Sub(now); difference <= -clockDifference || difference >= clockDifference {
		return ClockDiffers, nil
	}
	if j.Space == nil {
		return SpaceLow, nil
	}
	free, total, isKnown, err := j.Space(ctx)
	if err != nil {
		return "", fmt.Errorf("read the free space of the database: %w", err)
	}
	if !isKnown {
		return "", nil
	}
	estimate, err := j.estimatedWAL(ctx)
	if err != nil {
		return "", err
	}
	if free < total/10 || free < 2*estimate {
		return SpaceLow, nil
	}
	return "", nil
}

// estimatedWAL is what a run writes to the log before it frees anything: at most about the
// size of what it can delete, and not more than runWAL. It is asked once in a run.
func (j *Job) estimatedWAL(ctx context.Context) (uint64, error) {
	if j.estimate == nil {
		var size int64
		if err := j.Pool.QueryRow(ctx, `
select coalesce(sum(pg_total_relation_size(part.relid)),0)::bigint
from unnest(array['sessions_closed','custom_closed','verified_page_sessions','events','sessions']) name, pg_partition_tree(name::regclass) part
where part.isleaf`).Scan(&size); err != nil {
			return 0, fmt.Errorf("estimate what the removal writes: %w", err)
		}
		estimate := uint64(min(size, j.runWAL))
		j.estimate = &estimate
	}
	return *j.estimate, nil
}

// holdsProject says what keeps the job from its work on a project, or on all. It is asked
// before each day and between two batches.
func (j *Job) holdsProject(ctx context.Context, siteID int32) (Reason, error) {
	if reason, err := j.holdsAll(ctx); err != nil || reason != "" {
		return reason, err
	}
	var paused bool
	if err := j.Pool.QueryRow(ctx, `select exists (select 1 from detail_removal where site_id=$1 and paused_at is not null)`, siteID).Scan(&paused); err != nil {
		return "", fmt.Errorf("check whether single visits of a project may be removed: %w", err)
	}
	if paused {
		return Paused, nil
	}
	return "", nil
}

// holdsDay is holdsProject, and what keeps the job from one day. stop is false if only this
// day waits.
func (j *Job) holdsDay(ctx context.Context, siteID int32, day time.Time) (reason Reason, stop bool, err error) {
	if reason, err := j.holdsProject(ctx, siteID); err != nil || reason != "" {
		return reason, true, err
	}
	deletion, err := closer.DeletionReason(ctx, j.Pool, siteID, day)
	return Reason(deletion), deletion == closer.PurgeOpen || deletion == closer.ErasureOpen, err
}

func (j *Job) storeReason(ctx context.Context, reason Reason) error {
	if _, err := j.Pool.Exec(ctx, `update detail_removal_state set reason=nullif($1,'')`, string(reason)); err != nil {
		return fmt.Errorf("store why no single visits are removed: %w", err)
	}
	return nil
}

// errHeld ends the deletion of a day between two batches.
var errHeld = errors.New("the deletion of the day waits")
