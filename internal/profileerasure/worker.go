package profileerasure

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/closer"
	"supermetry/internal/platform/audit"
	"supermetry/internal/platform/authz"
	"supermetry/internal/replay"
	"supermetry/internal/scheduler"
)

const (
	defaultWorkerBatchSize = 10_000
	workerClaimSize        = 8
	settleDelay            = 2 * time.Minute
)

type workerClock interface {
	Now() time.Time
}

type wallWorkerClock struct{}

func (wallWorkerClock) Now() time.Time { return time.Now() }

// Worker completes durable profile erasure requests. Every database phase is
// idempotent so a different process can safely resume after a crash.
type Worker struct {
	pool           *pgxpool.Pool
	store          *Store
	blobs          replay.BlobStore
	clock          workerClock
	batchSize      int
	lockTimeout    time.Duration
	invalidateSite func(int32)
}

func NewWorker(pool *pgxpool.Pool, store *Store, blobs replay.BlobStore, clock workerClock, invalidators ...func(int32)) *Worker {
	if store == nil && pool != nil {
		store = New(pool)
	}
	if clock == nil {
		clock = wallWorkerClock{}
	}
	var invalidateSite func(int32)
	if len(invalidators) > 0 {
		invalidateSite = invalidators[0]
	}
	return &Worker{pool: pool, store: store, blobs: blobs, clock: clock, batchSize: defaultWorkerBatchSize, lockTimeout: batchLockTimeout, invalidateSite: invalidateSite}
}

func (w *Worker) Job() scheduler.Job {
	return scheduler.Job{Name: "profile-erasure", Every: 5 * time.Second, RunOnStart: true, Run: w.RunOnce}
}

// HashJob clears hashes that a server of an older version left behind. Such a
// server can only run during an update, so hourly is often enough.
func (w *Worker) HashJob() scheduler.Job {
	return scheduler.Job{Name: "profile-erasure-hashes", Every: time.Hour, RunOnStart: true, Run: w.clearFinishedHashes}
}

func (w *Worker) RunOnce(ctx context.Context) error {
	if w == nil || w.pool == nil || w.store == nil {
		return errors.New("profile erasure worker is not configured")
	}
	requests, err := w.store.Claim(ctx, workerClaimSize)
	if err != nil {
		return fmt.Errorf("claim profile erasures: %w", err)
	}
	for _, request := range requests {
		if request.Status == StatusFailed {
			if err := w.auditFailure(ctx, request); err != nil {
				slog.ErrorContext(ctx, "audit failed profile erasure", "erasure_id", request.ID, "error", err)
			}
			continue
		}
		if err := w.process(ctx, request); err != nil {
			if recordErr := w.store.MarkFailure(ctx, request.ID, err); recordErr != nil {
				slog.ErrorContext(ctx, "record profile erasure failure", "erasure_id", request.ID,
					"error", errors.Join(err, recordErr))
				continue
			}
			failed, loadErr := w.store.Get(ctx, request.ID)
			if loadErr != nil {
				slog.ErrorContext(ctx, "load failed profile erasure", "erasure_id", request.ID, "error", loadErr)
				continue
			}
			if failed.Status == StatusFailed {
				if auditErr := w.auditFailure(ctx, failed); auditErr != nil {
					slog.ErrorContext(ctx, "audit failed profile erasure", "erasure_id", request.ID, "error", auditErr)
				}
			}
		}
	}
	return nil
}

func (w *Worker) auditFailure(ctx context.Context, request Request) error {
	return pgx.BeginFunc(ctx, w.pool, func(tx pgx.Tx) error {
		var orgID int64
		if err := tx.QueryRow(ctx, `select org_id from sites where id=$1`, request.SiteID).Scan(&orgID); err != nil {
			return fmt.Errorf("load erasure organization: %w", err)
		}
		principal, err := requestedPrincipal(request.RequestedBy, orgID)
		if err != nil {
			return err
		}
		metadata := map[string]any{"site_id": request.SiteID, "erasure_id": request.ID, "attempts": request.Attempts}
		if request.LastError != nil {
			metadata["error"] = *request.LastError
		}
		if err := audit.Write(ctx, tx, principal, "profile.erasure_failed", "profile", request.ProfileID, metadata); err != nil {
			return fmt.Errorf("audit failed profile erasure: %w", err)
		}
		return nil
	})
}

func (w *Worker) process(ctx context.Context, request Request) error {
	settling := request.Status == StatusSettling
	if err := w.eraseDatabaseRows(ctx, request); err != nil {
		return err
	}
	if err := w.deletePendingBlobs(ctx, request.ID); err != nil {
		return err
	}
	if err := w.eraseLinkedApp(ctx, request); err != nil {
		return err
	}
	if _, err := w.pool.Exec(ctx, `delete from profiles where site_id=$1 and id=$2`, request.SiteID, request.ProfileID); err != nil {
		return fmt.Errorf("delete profile row: %w", err)
	}
	if !settling {
		if err := w.store.MarkSettling(ctx, request.ID, w.clock.Now().Add(settleDelay)); err != nil {
			return fmt.Errorf("mark profile erasure settling: %w", err)
		}
		return nil
	}
	if err := w.rebuildAffectedDays(ctx, request); err != nil {
		return err
	}
	if err := w.countLinkedAppRecords(ctx, request); err != nil {
		return err
	}
	if err := w.finish(ctx, request); err != nil {
		return err
	}
	if w.invalidateSite != nil {
		w.invalidateSite(request.SiteID)
	}
	return nil
}

func (w *Worker) rebuildAffectedDays(ctx context.Context, request Request) error {
	rows, err := w.pool.Query(ctx, `
		insert into dirty_day(site_id,day,reason)
		select distinct $2::integer, closed.day, 'profile_erasure'
		from day_close closed
		where closed.site_id=$2 and closed.status='done' and exists (
			select 1 from profile_erasure_sessions affected
			where affected.request_id=$1
			  and closed.day between affected.local_day-1 and affected.local_day+1
		)
		on conflict (site_id,day) do update set reason=excluded.reason
		returning day`, request.ID, request.SiteID)
	if err != nil {
		return fmt.Errorf("mark profile erasure days dirty: %w", err)
	}
	var days []time.Time
	for rows.Next() {
		var day time.Time
		if err := rows.Scan(&day); err != nil {
			rows.Close()
			return fmt.Errorf("scan profile erasure dirty day: %w", err)
		}
		days = append(days, day)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return fmt.Errorf("iterate profile erasure dirty days: %w", err)
	}
	rows.Close()
	for _, day := range days {
		if _, err := closer.CloseDay(ctx, w.pool, []int32{request.SiteID}, day); err != nil {
			return fmt.Errorf("rebuild profile erasure day %s: %w", day.Format(time.DateOnly), err)
		}
		// An old profile can touch years of days; keep the claim alive.
		if err := w.store.Heartbeat(ctx, request.ID); err != nil {
			return fmt.Errorf("heartbeat profile erasure: %w", err)
		}
	}
	return nil
}

// sharedSessionsSQL lists the recorded sessions in which raw events name another
// profile. Two people can use one browser within one session (sign out, sign
// in), and the events that name the other person are not ours to delete. It is
// one set, not a lookup per session: events have no index on the session.
const sharedSessionsSQL = `shared as materialized (
				select distinct e.session_id from events e
				join profile_erasure_sessions k on k.request_id=$3 and k.session_id=e.session_id
				where e.site_id=$1 and e.profile_id is not null and e.profile_id<>$2
				  and e.ts between k.first_ts-interval '1 day' and k.last_ts+interval '1 day'
			)`

// foundAndChanged ends a batch statement with the numbers drainBatches needs.
const foundAndChanged = `select (select count(*) from target),(select count(*) from changed)`

// closedTargetSQL is one batch of the closed sessions that go as a whole.
const closedTargetSQL = `with target as (
	select s.tableoid,s.ctid from sessions_closed s where s.site_id=$1
	and (s.profile_id is null or s.profile_id=$2) and exists (
		select 1 from profile_erasure_sessions k where k.request_id=$3 and k.session_id=s.session_id
		and s.day between k.local_day-1 and k.local_day)
	limit $4)`

// drain repeats a batch under the rollup lock and keeps the claim alive.
func (w *Worker) drain(ctx context.Context, requestID int64, run batch) error {
	return drainBatches(ctx, w.pool, w.lockTimeout, func(ctx context.Context, tx pgx.Tx) error {
		if err := closer.LockRollupRefresh(ctx, tx); err != nil {
			return fmt.Errorf("lock rollup refresh: %w", err)
		}
		return nil
	}, run, func(ctx context.Context) error {
		if err := w.store.Heartbeat(ctx, requestID); err != nil {
			return fmt.Errorf("heartbeat profile erasure: %w", err)
		}
		return nil
	})
}

func (w *Worker) eraseDatabaseRows(ctx context.Context, request Request) error {
	byRequest := []any{request.SiteID, request.ID, w.batchSize}
	byProfile := []any{request.SiteID, request.ProfileID, request.ID, w.batchSize}
	steps := []struct {
		name string
		sql  string
		args []any
		// closedSessions marks the step that removes closed sessions, which
		// also has to repair the visitors' remaining ones.
		closedSessions bool
		// before runs once ahead of the step.
		before func(context.Context, Request) error
	}{
		// Closed sessions outlive their raw events, so they are looked up by
		// their own profile link. This has to happen before the profile row
		// goes away: the foreign key then clears that link. An old one without
		// a start time can have started at any time of its local day.
		{name: "closed profile sessions", args: byProfile, sql: `with target as (
			select s.session_id,s.visitor_id,s.day,coalesce(s.started_at,s.day::timestamptz) as first_ts,
			       coalesce(s.started_at,s.day::timestamptz+interval '1 day')+make_interval(secs => s.duration_ms/1000.0) as last_ts
			from sessions_closed s
			where s.site_id=$1 and s.profile_id=$2 and not exists (
				select 1 from profile_erasure_sessions k
				where k.request_id=$3 and k.session_id=s.session_id and k.local_day=s.day)
			limit $4
			), changed as (
				insert into profile_erasure_sessions(request_id,session_id,visitor_id,local_day,first_ts,last_ts)
				select $3,session_id,visitor_id,day,first_ts,last_ts from target
				on conflict (request_id,session_id,local_day) do nothing returning 1
			) ` + foundAndChanged},
		{name: "profile events", args: byProfile, sql: `with target as materialized (
				select e.tableoid,e.ctid,e.session_id,e.visitor_id,
				       coalesce(e.local_day,(e.ts at time zone 'UTC')::date) as local_day,e.ts
				from events e
				where e.site_id=$1 and e.profile_id=$2
				limit $4
			), ins as (
				insert into profile_erasure_sessions(request_id,session_id,visitor_id,local_day,first_ts,last_ts)
				select $3,session_id,visitor_id,local_day,min(ts),max(ts)
				from target group by session_id,visitor_id,local_day
				on conflict (request_id,session_id,local_day) do update
				set first_ts=least(profile_erasure_sessions.first_ts,excluded.first_ts),
				    last_ts=greatest(profile_erasure_sessions.last_ts,excluded.last_ts)
				returning 1
			), changed as (
				delete from events e using target t where e.tableoid=t.tableoid and e.ctid=t.ctid returning 1
			) ` + foundAndChanged},
		// Events without a profile go with the session: late events of the
		// erased profile arrive with their link already stripped.
		{name: "session events", args: byProfile, sql: `with target as (
				select e.tableoid,e.ctid from events e
				where e.site_id=$1 and (e.profile_id is null or e.profile_id=$2) and exists (
					select 1 from profile_erasure_sessions k where k.request_id=$3 and k.session_id=e.session_id
					and e.ts between k.first_ts-interval '1 day' and k.last_ts+interval '1 day')
				limit $4
			), changed as (
				delete from events e using target t where e.tableoid=t.tableoid and e.ctid=t.ctid returning 1
			) ` + foundAndChanged},
		{name: "sessions", args: byProfile, sql: `with ` + sharedSessionsSQL + `, target as (
				select s.tableoid,s.ctid from sessions s where s.site_id=$1 and exists (
					select 1 from profile_erasure_sessions k where k.request_id=$3 and k.session_id=s.session_id
					and s.start between k.first_ts-interval '1 day' and k.last_ts)
				and not exists (select 1 from shared where shared.session_id=s.session_id)
				limit $4
			), changed as (
				delete from sessions s using target t where s.tableoid=t.tableoid and s.ctid=t.ctid returning 1
			) ` + foundAndChanged},
		// What is left of a shared session describes only the other person.
		// Its start stays: it is part of the key the writer updates it by.
		// If the session is still open after the settling pass, the next flush
		// of the in-memory session writes the totals of the whole visit back
		// (counts, last activity, exit page), which the day's close then uses.
		// The events themselves stay erased.
		{name: "shared sessions", args: byProfile, sql: `with ` + sharedSessionsSQL + `, target as (
				select s.tableoid,s.ctid,rest.* from shared
				join sessions s on s.site_id=$1 and s.session_id=shared.session_id
				cross join lateral (
					select count(*) filter (where e.kind=0)::integer as pageviews,
					       count(*) filter (where e.kind=1)::integer as events,
					       least(coalesce(sum(e.engagement_ms),0),2147483647)::integer as engagement_ms,
					       coalesce((array_agg(e.path_id order by e.ts,e.path_id) filter (where e.kind=0))[1],0) as entry_path,
					       coalesce((array_agg(e.path_id order by e.ts desc,e.path_id) filter (where e.kind=0))[1],0) as exit_path,
					       max(e.ts) as last
					from events e
					where e.site_id=s.site_id and e.session_id=s.session_id
					  and e.ts between s.start-interval '1 day' and s.last+interval '1 day'
				) rest
				where exists (
					select 1 from profile_erasure_sessions k where k.request_id=$3 and k.session_id=s.session_id
					and s.start between k.first_ts-interval '1 day' and k.last_ts)
				and (s.pageviews,s.events,s.engagement_ms,s.entry_path,s.exit_path,s.last)
				    is distinct from (rest.pageviews,rest.events,rest.engagement_ms,rest.entry_path,rest.exit_path,greatest(rest.last,s.start))
				limit $4
			), changed as (update sessions s set pageviews=t.pageviews,events=t.events,engagement_ms=t.engagement_ms,
				entry_path=t.entry_path,exit_path=t.exit_path,last=greatest(t.last,s.start),
				bounce=(t.pageviews=1 and t.events=0)
			from target t where s.tableoid=t.tableoid and s.ctid=t.ctid returning 1
			) ` + foundAndChanged},
		// A row labelled with another profile is never deleted whole. If raw
		// events of that profile survive it has been trimmed by now; if not,
		// nothing tells the two people's parts apart any more.
		{name: "closed sessions", args: byProfile, before: w.trimSharedSessions, closedSessions: true, sql: closedTargetSQL + `
			delete from sessions_closed s using target t where s.tableoid=t.tableoid and s.ctid=t.ctid
			returning s.day,s.visitor_id`},
		// From here on, a closed session that is still there belongs to someone
		// else, and so do its verified pages and custom events.
		{name: "verified sessions", args: byRequest, sql: `with target as (
				select v.tableoid,v.ctid from verified_page_sessions v where v.site_id=$1 and exists (
					select 1 from profile_erasure_sessions k where k.request_id=$2 and k.session_id=v.session_id
					and v.day between k.local_day-1 and k.local_day+1)
				and not exists (
					select 1 from sessions_closed s where s.site_id=v.site_id and s.session_id=v.session_id
					and s.day between v.day-1 and v.day)
				limit $3
			), changed as (
				delete from verified_page_sessions v using target t where v.tableoid=t.tableoid and v.ctid=t.ctid returning 1
			) ` + foundAndChanged},
		{name: "closed custom events", args: byRequest, sql: `with target as (
				select c.tableoid,c.ctid from custom_closed c where c.site_id=$1 and exists (
					select 1 from profile_erasure_sessions k where k.request_id=$2 and k.session_id=c.session_id
					and c.day between k.local_day-1 and k.local_day)
				and not exists (
					select 1 from sessions_closed s where s.site_id=c.site_id and s.session_id=c.session_id and s.day=c.day)
				limit $3
			), changed as (
				delete from custom_closed c using target t where c.tableoid=t.tableoid and c.ctid=t.ctid returning 1
			) ` + foundAndChanged},
		// Custom events closed before their session was recorded only carry the
		// daily visitor ID, which several people can share. They go only when
		// no closed session of that visitor and day remains.
		{name: "closed custom events without a session", args: byRequest, sql: `with target as (
				select c.tableoid,c.ctid from custom_closed c where c.site_id=$1 and ` + unattributedCustomSQL + `
				and not exists (
					select 1 from sessions_closed s
					where s.site_id=c.site_id and s.day=c.day and s.visitor_id=c.visitor_id)
				limit $3
			), changed as (
				delete from custom_closed c using target t where c.tableoid=t.tableoid and c.ctid=t.ctid returning 1
			) ` + foundAndChanged},
	}
	for _, step := range steps {
		if step.before != nil {
			if err := step.before(ctx, request); err != nil {
				return err
			}
		}
		run := sqlBatch(step.sql, step.args...)
		if step.closedSessions {
			// It returns the deleted rows, so another statement counts first.
			run = func(ctx context.Context, tx pgx.Tx) (found, deleted int64, err error) {
				if err := tx.QueryRow(ctx, closedTargetSQL+` select count(*) from target`, step.args...).Scan(&found); err != nil || found == 0 {
					return 0, 0, err
				}
				deleted, err = closer.DeleteClosedSessions(ctx, tx, request.SiteID, step.sql, step.args...)
				return found, deleted, err
			}
		}
		if err := w.drain(ctx, request.ID, run); err != nil {
			return fmt.Errorf("erase %s: %w", step.name, err)
		}
	}
	return w.moveReplayRows(ctx, request)
}

// trimSharedSessions reduces the closed sessions that raw events show to be
// shared with another profile to that profile's part. It finds them once, which
// reads the site's raw events, and then holds the rollup lock only for one day
// at a time. Repeating a day after a crash changes nothing.
func (w *Worker) trimSharedSessions(ctx context.Context, request Request) error {
	rows, err := w.pool.Query(ctx, `with `+sharedSessionsSQL+`
		select s.day,array_agg(distinct s.session_id) from shared
		join profile_erasure_sessions k on k.request_id=$3 and k.session_id=shared.session_id
		join sessions_closed s on s.site_id=$1 and s.session_id=k.session_id
			and s.day between k.local_day-1 and k.local_day
		group by s.day order by s.day`, request.SiteID, request.ProfileID, request.ID)
	if err != nil {
		return fmt.Errorf("find shared sessions: %w", err)
	}
	type sharedDay struct {
		day      time.Time
		sessions []int64
	}
	var days []sharedDay
	var next sharedDay
	if _, err := pgx.ForEachRow(rows, []any{&next.day, &next.sessions}, func() error {
		days = append(days, next)
		next.sessions = nil
		return nil
	}); err != nil {
		return fmt.Errorf("find shared sessions: %w", err)
	}
	for _, shared := range days {
		if err := pgx.BeginFunc(ctx, w.pool, func(tx pgx.Tx) error {
			if err := closer.LockRollupRefresh(ctx, tx); err != nil {
				return fmt.Errorf("lock rollup refresh: %w", err)
			}
			trimmed, err := closer.TrimClosedSessions(ctx, tx, request.SiteID, request.ProfileID, shared.day, shared.sessions)
			if err != nil {
				return fmt.Errorf("trim shared sessions: %w", err)
			}
			if _, err := tx.Exec(ctx, `update profile_erasure_sessions set trimmed=true
				where request_id=$1 and session_id=any($2) and $3::date between local_day-1 and local_day`,
				request.ID, trimmed, shared.day); err != nil {
				return fmt.Errorf("mark trimmed sessions: %w", err)
			}
			return nil
		}); err != nil {
			return err
		}
		if err := w.store.Heartbeat(ctx, request.ID); err != nil {
			return fmt.Errorf("heartbeat profile erasure: %w", err)
		}
	}
	return nil
}

// closedSessionRemainsSQL and sessionGoneSQL tell for a recorded session k of
// site $1 whether its closed session is still there, and whether nothing is.
const (
	closedSessionRemainsSQL = `exists (
		select 1 from sessions_closed s where s.site_id=$1 and s.session_id=k.session_id
		and s.day between k.local_day-1 and k.local_day)`
	sessionGoneSQL = `not ` + closedSessionRemainsSQL + ` and not exists (
		select 1 from sessions s where s.site_id=$1 and s.session_id=k.session_id
		and s.start between k.first_ts-interval '1 day' and k.last_ts)`
)

// unattributedCustomSQL matches closed custom events c without a session whose
// visitor ID and day belong to a session of request $2.
const unattributedCustomSQL = `c.session_id is null and exists (
	select 1 from profile_erasure_sessions k
	where k.request_id=$2 and k.visitor_id=c.visitor_id and c.day between k.local_day-1 and k.local_day)`

func (w *Worker) moveReplayRows(ctx context.Context, request Request) error {
	return w.drain(ctx, request.ID, func(ctx context.Context, tx pgx.Tx) (int64, int64, error) {
		rows, err := tx.Query(ctx, `
			select started_at,session_id,blob_key
			from replay_sessions r
			where r.site_id=$1 and (r.profile_id=$2 or exists (
				select 1 from profile_erasure_sessions k where k.request_id=$3 and k.session_id=r.session_id
				and r.started_at between k.first_ts-interval '1 day' and k.last_ts+interval '1 day'))
			order by started_at,session_id limit $4`, request.SiteID, request.ProfileID, request.ID, w.batchSize)
		if err != nil {
			return 0, 0, fmt.Errorf("load replay rows: %w", err)
		}
		type replayRow struct {
			startedAt time.Time
			sessionID int64
			blobKey   string
		}
		batch := make([]replayRow, 0, w.batchSize)
		keys := make([]string, 0, w.batchSize)
		for rows.Next() {
			var row replayRow
			if err := rows.Scan(&row.startedAt, &row.sessionID, &row.blobKey); err != nil {
				rows.Close()
				return 0, 0, fmt.Errorf("scan replay row: %w", err)
			}
			batch = append(batch, row)
			keys = append(keys, row.blobKey)
		}
		rowsErr := rows.Err()
		rows.Close()
		if rowsErr != nil {
			return 0, 0, fmt.Errorf("iterate replay rows: %w", rowsErr)
		}
		if err := w.store.RecordBlobsTx(ctx, tx, request.ID, keys); err != nil {
			return 0, 0, fmt.Errorf("record replay blob work: %w", err)
		}
		var deleted int64
		for _, row := range batch {
			tag, err := tx.Exec(ctx, `delete from replay_sessions where site_id=$1 and started_at=$2 and session_id=$3`, request.SiteID, row.startedAt, row.sessionID)
			if err != nil {
				return 0, 0, fmt.Errorf("delete replay index row: %w", err)
			}
			deleted += tag.RowsAffected()
		}
		return int64(len(batch)), deleted, nil
	})
}

func (w *Worker) deletePendingBlobs(ctx context.Context, requestID int64) error {
	for {
		pending, err := w.store.PendingBlobs(ctx, requestID, w.batchSize)
		if err != nil {
			return fmt.Errorf("load replay blob work: %w", err)
		}
		if len(pending) == 0 {
			return nil
		}
		if w.blobs == nil {
			return errors.New("replay blob store is unavailable")
		}
		for _, blob := range pending {
			if _, err := w.blobs.Delete(ctx, blob.BlobKey); err != nil && !errors.Is(err, fs.ErrNotExist) {
				return fmt.Errorf("delete replay blob %q: %w", blob.BlobKey, err)
			}
			if err := w.store.MarkBlobDeleted(ctx, requestID, blob.BlobKey); err != nil {
				return fmt.Errorf("complete replay blob work %q: %w", blob.BlobKey, err)
			}
		}
	}
}

func (w *Worker) finish(ctx context.Context, request Request) error {
	return pgx.BeginFunc(ctx, w.pool, func(tx pgx.Tx) error {
		var orgID int64
		err := tx.QueryRow(ctx, `
			update profile_erasure_requests r set status='done',settle_after=null,last_error=null,
				updated_at=now(),completed_at=now()
			from sites s where r.id=$1 and r.site_id=s.id and r.status <> 'done'
			returning s.org_id`, request.ID).Scan(&orgID)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("mark profile erasure done: %w", err)
		}
		principal, err := requestedPrincipal(request.RequestedBy, orgID)
		if err != nil {
			return err
		}
		metadata := map[string]any{"site_id": request.SiteID, "erasure_id": request.ID, "aggregates_adjusted": false}
		var erased, customKept, sharedKept, appCleared int64
		var appKept *int64
		if err := tx.QueryRow(ctx, `with counted as (
				select (select count(distinct k.session_id) from profile_erasure_sessions k
				        where k.request_id=$2 and `+sessionGoneSQL+`) as erased,
				       (select count(*) from custom_closed c where c.site_id=$1 and `+unattributedCustomSQL+`) as custom_kept,
				       (select count(*) from (
				          select 1 from profile_erasure_sessions k
				          where k.request_id=$2 and `+closedSessionRemainsSQL+`
				          group by k.session_id having not bool_or(k.trimmed)) untrimmed) as shared_kept
			) update profile_erasure_requests r set
				custom_events_kept=counted.custom_kept,
				shared_sessions_kept=counted.shared_kept,
				linked_app_hash=null
			from counted where r.id=$2
			returning counted.erased,r.custom_events_kept,r.shared_sessions_kept,
				coalesce(r.linked_app_events_anonymized,0),r.linked_app_records_kept`,
			request.SiteID, request.ID).Scan(&erased, &customKept, &sharedKept, &appCleared, &appKept); err != nil {
			return fmt.Errorf("count erased sessions: %w", err)
		}
		metadata["sessions_erased"] = erased
		metadata["custom_events_kept"] = customKept
		metadata["shared_sessions_kept"] = sharedKept
		if request.LinkedAppID != nil {
			metadata["linked_app_site_id"] = *request.LinkedAppID
			metadata["linked_app_events_anonymized"] = appCleared
			metadata["linked_app_records_kept"] = appKept
		}
		// The work list names the visitor's sessions and times; it is personal
		// data too once the erasure is over.
		if _, err := tx.Exec(ctx, `delete from profile_erasure_sessions where request_id=$1`, request.ID); err != nil {
			return fmt.Errorf("clear erased session keys: %w", err)
		}
		return audit.Write(ctx, tx, principal, "profile.erased", "profile", request.ProfileID, metadata)
	})
}

func requestedPrincipal(requestedBy string, orgID int64) (authz.Principal, error) {
	kind, rawID, ok := strings.Cut(requestedBy, ":")
	if !ok {
		return authz.Principal{}, fmt.Errorf("invalid erasure requester %q", requestedBy)
	}
	id, err := strconv.ParseInt(rawID, 10, 64)
	if err != nil || id <= 0 {
		return authz.Principal{}, fmt.Errorf("invalid erasure requester %q", requestedBy)
	}
	principal := authz.Principal{OrgID: orgID}
	switch kind {
	case "user":
		principal.UserID = id
	case "api_key":
		principal.KeyID = id
	default:
		return authz.Principal{}, fmt.Errorf("invalid erasure requester %q", requestedBy)
	}
	return principal, nil
}
