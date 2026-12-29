package profileerasure

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/appproduct"
	"supermetry/internal/approllup"
	"supermetry/internal/closer"
	"supermetry/internal/db"
	"supermetry/internal/deletedvisits"
	"supermetry/internal/lateerase"
	"supermetry/internal/platform/audit"
	"supermetry/internal/platform/authz"
	"supermetry/internal/replay"
	"supermetry/internal/scheduler"
	"supermetry/internal/session"
	"supermetry/internal/shownerror"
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
	extra          deletedvisits.ExtraPasses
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
	return &Worker{pool: pool, store: store, blobs: blobs, clock: clock, batchSize: defaultWorkerBatchSize, lockTimeout: db.BatchLockTimeout,
		invalidateSite: invalidateSite, extra: deletedvisits.ExtraPasses{}}
}

func (w *Worker) Job() scheduler.Job {
	return scheduler.Job{Name: "profile-erasure", Every: 5 * time.Second, RunOnStart: true, Run: w.RunOnce}
}

// HashJob clears what finished requests still hold some days after the end, and what a
// server of an older version left behind.
func (w *Worker) HashJob() scheduler.Job {
	return scheduler.Job{Name: "profile-erasure-hashes", Every: time.Hour, RunOnStart: true, Run: w.clearFinished}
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
			shown := shownerror.Internal(ctx, "profile erasure attempt failed", err, "erasure_id", request.ID)
			// The owner can do something about it, and StopOldReplayStorage finds these.
			if old := new(replay.OldStorageError); errors.As(err, &old) {
				shown = old.Error()
			}
			// Not errors.As: together with another error it is a failure.
			if _, waits := err.(storageError); waits {
				if recordErr := w.store.MarkWaiting(ctx, request.ID, shown); recordErr != nil {
					slog.ErrorContext(ctx, "record waiting profile erasure", "erasure_id", request.ID, "error", recordErr)
				}
				continue
			}
			if recordErr := w.store.MarkFailure(ctx, request.ID, errors.New(shown)); recordErr != nil {
				slog.ErrorContext(ctx, "record profile erasure failure", "erasure_id", request.ID, "error", recordErr)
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

// lastAsked returns when the erasure of this profile was last asked for, or the
// zero time. Each request renews its tombstone first of all, also one that finds
// the erasure already under way. In a transaction the row stays locked: a request
// is then either visible here or waits for the end of the transaction.
func lastAsked(ctx context.Context, q interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, request Request) (time.Time, error) {
	var at time.Time
	err := q.QueryRow(ctx, `select erased_at from profile_tombstones where site_id=$1 and external_hash=$2 for update`,
		request.SiteID, request.ExternalHash[:]).Scan(&at)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return time.Time{}, fmt.Errorf("read last request for the profile erasure: %w", err)
	}
	return at, nil
}

func (w *Worker) process(ctx context.Context, request Request) error {
	settling := request.Status == StatusSettling
	// What App Monitoring stores from now on it compares with this request, unless it is new.
	if err := lateerase.Wait(ctx, w.pool); err != nil {
		return err
	}
	asked, err := lastAsked(ctx, w.pool, request)
	if err != nil {
		return err
	}
	// A new request can have changed the row while this one waited for its turn.
	// Read in this order, one that comes later shows in the tombstone.
	request, err = w.store.Get(ctx, request.ID)
	if err != nil {
		return fmt.Errorf("load profile erasure: %w", err)
	}
	before, err := deletedvisits.Listed(ctx, w.pool, "profile_erasure_sessions", request.ID)
	if err != nil {
		return fmt.Errorf("count active sessions: %w", err)
	}
	// Every part gets its turn, so that one that keeps failing does not hold the others up.
	erased := errors.Join(w.eraseDatabaseRows(ctx, request), w.moveReplayRows(ctx, request))
	after, err := deletedvisits.Listed(ctx, w.pool, "profile_erasure_sessions", request.ID)
	if err != nil {
		return fmt.Errorf("count active sessions: %w", err)
	}
	erased = errors.Join(erased, w.eraseInstallReports(ctx, request))
	if erased == nil { // until then, the row leads to what is left
		erased = w.deleteProfileRow(ctx, request, asked)
	}
	erased = errors.Join(erased, w.eraseLinkedApp(ctx, request))
	// Last, because their storage can be away for days. What the next attempt needs does not
	// hang on the profile row: the request has its own lists of the files and the visits.
	files := w.deletePendingBlobs(ctx, request.ID)
	files = bothFileErrors(files, w.deleteLeftRecordings(ctx, request))
	if erased != nil {
		return errors.Join(erased, files)
	}
	if files != nil {
		return files
	}
	if !settling || after > before && w.extra.Another(request.ID) {
		// The servers end the visits that are still active, see deletedvisits.
		// The next pass removes what they wrote until then.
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
	if err := w.deleteRecordingsAgain(ctx, request); err != nil {
		return err
	}
	if err := w.finish(ctx, request, asked); err != nil {
		return err
	}
	if w.invalidateSite != nil {
		w.invalidateSite(request.SiteID)
	}
	return nil
}

func (w *Worker) rebuildAffectedDays(ctx context.Context, request Request) error {
	rows, err := w.pool.Query(ctx, closeAgainSQL, []int64{request.ID})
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
	return closer.DeleteUnmarkedTotals(ctx, w.pool, request.SiteID)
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

// installVisitors returns the visitor ID if the profile is an install of an app
// project. There, every event of an install has the same visitor ID, also those
// stored without a profile. Once the profile row is gone, the recorded sessions
// name it. Visitor IDs of a website change daily and can be shared.
func (w *Worker) installVisitors(ctx context.Context, request Request) ([]int64, error) {
	var app bool
	var external *string
	var visitors []int64
	if err := w.pool.QueryRow(ctx, `
		select s.kind='app',
		       (select external_id from profiles where site_id=$1 and id=$2),
		       (select array_agg(distinct visitor_id) from profile_erasure_sessions where request_id=$3)
		from sites s where s.id=$1`, request.SiteID, request.ProfileID, request.ID).Scan(&app, &external, &visitors); err != nil {
		return nil, fmt.Errorf("find install: %w", err)
	}
	if !app {
		return nil, nil
	}
	if external != nil {
		if mac, ok := appproduct.InstallMAC(*external); ok {
			return []int64{appproduct.VisitorIDOf(mac)}, nil
		}
	}
	return visitors, nil
}

// installMAC returns the keyed hash of the install that the request is about, or
// nil if it is about another kind of profile. Once the profile row is gone, only
// rows that arrived late can name it: the request keeps no more than a hash of
// the profile key.
func (w *Worker) installMAC(ctx context.Context, request Request) ([]byte, error) {
	var app bool
	var external *string
	if err := w.pool.QueryRow(ctx, `
		select s.kind='app',(select external_id from profiles where site_id=$1 and id=$2)
		from sites s where s.id=$1`, request.SiteID, request.ProfileID).Scan(&app, &external); err != nil {
		return nil, fmt.Errorf("find install: %w", err)
	}
	if !app {
		return nil, nil
	}
	if external != nil {
		if mac, ok := appproduct.InstallMAC(*external); ok {
			return mac, nil
		}
		return nil, nil
	}
	var mac []byte
	err := w.pool.QueryRow(ctx, `
		select install_hash from (
			select install_hash from app_events where site_id=$1 and install_hash is not null
			union all
			select install_hash from app_sessions where site_id=$1 and install_hash is not null
		) stored where sha256(convert_to('i:'||encode(install_hash,'hex'),'UTF8'))=$2 limit 1`,
		request.SiteID, request.ExternalHash[:]).Scan(&mac)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, fmt.Errorf("find late rows of the install: %w", err)
	}
	return mac, nil
}

// eraseInstallReports deletes the bodies, attachments and feedback of the
// install's error events, and then takes its hash off these events, the session
// pings and the app sessions. The rows stay, so issue and session counts keep
// their totals. A user's hash stays too: it can be someone else's.
func (w *Worker) eraseInstallReports(ctx context.Context, request Request) error {
	mac, err := w.installMAC(ctx, request)
	if err != nil || mac == nil {
		return err
	}
	type step struct{ name, sql string }
	var steps []step
	for _, content := range eventContents {
		steps = append(steps, step{"delete " + content.table, content.deleteSQL(`e.install_hash=$2`)})
	}
	for _, table := range []string{"app_events", "app_sessions"} {
		steps = append(steps, step{"clear install hash in " + table, `target as (
				select tableoid,ctid from ` + table + ` where site_id=$1 and install_hash=$2 limit $3
			), changed as (
				update ` + table + ` r set install_hash=null from target t where r.tableoid=t.tableoid and r.ctid=t.ctid returning 1
			) `})
	}
	for _, step := range steps {
		if err := db.DrainBatches(ctx, w.pool, w.lockTimeout, nil, db.SQLBatch(`with `+step.sql+foundAndChanged, request.SiteID, mac, w.batchSize), w.keepAlive(request.ID)); err != nil {
			return fmt.Errorf("%s: %w", step.name, err)
		}
	}
	return nil
}

// foundAndChanged ends a batch statement with the numbers db.DrainBatches needs.
const foundAndChanged = `select (select count(*) from target),(select count(*) from changed)`

// drain repeats a batch under the rollup lock and keeps the claim alive.
func (w *Worker) drain(ctx context.Context, request Request, run db.Batch) error {
	keepAlive := w.keepAlive(request.ID)
	return db.DrainBatches(ctx, w.pool, w.lockTimeout, func(ctx context.Context, tx pgx.Tx) error {
		if err := closer.LockRollupRefresh(ctx, tx); err != nil {
			return fmt.Errorf("lock rollup refresh: %w", err)
		}
		return nil
	}, run, func(ctx context.Context, progress bool) error {
		// A later batch may fail or wait for settling after this one commits.
		if progress && w.invalidateSite != nil {
			w.invalidateSite(request.SiteID)
		}
		return keepAlive(ctx, progress)
	})
}

// keepAlive extends the claim after a batch.
func (w *Worker) keepAlive(requestID int64) func(context.Context, bool) error {
	return func(ctx context.Context, progress bool) error {
		extend := w.store.Heartbeat
		if progress {
			extend = w.store.Progress
		}
		if err := extend(ctx, requestID); err != nil {
			return fmt.Errorf("heartbeat profile erasure: %w", err)
		}
		return nil
	}
}

func (w *Worker) eraseDatabaseRows(ctx context.Context, request Request) error {
	byRequest := []any{request.SiteID, request.ID, w.batchSize}
	byProfile := []any{request.SiteID, request.ProfileID, request.ID, w.batchSize}
	visitors, err := w.installVisitors(ctx, request)
	if err != nil {
		return err
	}
	byPerson, closedOfPerson, eventOfPerson := byProfile, `s.profile_id=$2`, `e.profile_id=$2`
	if len(visitors) > 0 {
		byPerson = append(slices.Clone(byProfile), visitors)
		closedOfPerson, eventOfPerson = `(s.profile_id=$2 or s.visitor_id=any($5))`, `(e.profile_id=$2 or e.visitor_id=any($5))`
	}
	type step struct {
		name string
		sql  string
		args []any
		// closedSessions marks the step that removes closed sessions, which
		// also has to repair the visitors' remaining ones.
		closedSessions bool
		// appRollups marks a step on rows that the app rollups write.
		appRollups bool
		// before runs once ahead of the step.
		before func(context.Context, Request) error
	}
	steps := []step{
		// Closed sessions outlive their raw events, so they are looked up by
		// their own profile link. This has to happen before the profile row
		// goes away: the foreign key then clears that link. An old one without
		// a start time can have started at any time of its local day.
		{name: "closed profile sessions", args: byPerson, sql: `with target as (
			select s.session_id,s.visitor_id,s.day,coalesce(s.started_at,s.day::timestamptz) as first_ts,
			       coalesce(s.started_at,s.day::timestamptz+interval '1 day')+make_interval(secs => s.duration_ms/1000.0) as last_ts
			from sessions_closed s
			where s.site_id=$1 and ` + closedOfPerson + ` and not exists (
				select 1 from profile_erasure_sessions k
				where k.request_id=$3 and k.session_id=s.session_id and k.local_day=s.day)
			limit $4
			), changed as (
				insert into profile_erasure_sessions(request_id,session_id,visitor_id,local_day,first_ts,last_ts)
				select $3,session_id,visitor_id,day,first_ts,last_ts from target
				on conflict (request_id,session_id,local_day) do nothing returning 1
			) ` + foundAndChanged},
		{name: "profile events", args: byPerson, sql: `with target as materialized (
				select e.tableoid,e.ctid,e.session_id,e.visitor_id,
				       coalesce(e.local_day,(e.ts at time zone 'UTC')::date) as local_day,e.ts
				from events e
				where e.site_id=$1 and ` + eventOfPerson + `
				limit $4
			), ins as (
				insert into profile_erasure_sessions(request_id,session_id,visitor_id,local_day,first_ts,last_ts)
				select $3,session_id,visitor_id,local_day,min(ts),max(ts)
				from target group by session_id,visitor_id,local_day
				order by session_id,local_day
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
					  and ` + session.VisitEventSQL + `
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
		{name: "closed sessions", args: byProfile, before: w.trimSharedSessions, closedSessions: true, sql: `
				select s.tableoid,s.ctid from sessions_closed s where s.site_id=$1
				and (s.profile_id is null or s.profile_id=$2) and exists (
					select 1 from profile_erasure_sessions k where k.request_id=$3 and k.session_id=s.session_id
					and s.day between k.local_day-1 and k.local_day)
				limit $4`},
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
	if len(visitors) > 0 {
		// The app rollups can have written these days again from events that
		// were still there. Their lock makes this wait for a run that has read
		// such events and not committed yet; a later one no longer finds any.
		steps = append(steps, step{name: "app active days", appRollups: true, args: []any{request.SiteID, visitors, w.batchSize}, sql: `with target as (
				select a.tableoid,a.ctid from app_active_day a where a.site_id=$1 and a.visitor_id=any($2) limit $3
			), changed as (
				delete from app_active_day a using target t where a.tableoid=t.tableoid and a.ctid=t.ctid returning 1
			) ` + foundAndChanged})
	}
	for _, step := range steps {
		if step.before != nil {
			if err := step.before(ctx, request); err != nil {
				return err
			}
		}
		run := db.SQLBatch(step.sql, step.args...)
		if step.closedSessions {
			run = func(ctx context.Context, tx pgx.Tx) (int64, int64, error) {
				return closer.DeleteClosedSessions(ctx, tx, request.SiteID, step.sql, step.args...)
			}
		}
		var err error
		if step.appRollups {
			err = db.DrainBatches(ctx, w.pool, w.lockTimeout, func(ctx context.Context, tx pgx.Tx) error {
				return approllup.LockSite(ctx, tx, request.SiteID)
			}, run, w.keepAlive(request.ID))
		} else {
			err = w.drain(ctx, request, run)
		}
		if err != nil {
			return fmt.Errorf("erase %s: %w", step.name, err)
		}
	}
	return nil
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
		var changed bool
		if err := pgx.BeginFunc(ctx, w.pool, func(tx pgx.Tx) error {
			if err := closer.LockRollupRefresh(ctx, tx); err != nil {
				return fmt.Errorf("lock rollup refresh: %w", err)
			}
			trimmed, err := closer.TrimClosedSessions(ctx, tx, request.SiteID, request.ProfileID, shared.day, shared.sessions)
			if err != nil {
				return fmt.Errorf("trim shared sessions: %w", err)
			}
			changed = len(trimmed) > 0
			if _, err := tx.Exec(ctx, `update profile_erasure_sessions set trimmed=true
				where request_id=$1 and session_id=any($2) and $3::date between local_day-1 and local_day`,
				request.ID, trimmed, shared.day); err != nil {
				return fmt.Errorf("mark trimmed sessions: %w", err)
			}
			return nil
		}); err != nil {
			return err
		}
		if changed && w.invalidateSite != nil {
			w.invalidateSite(request.SiteID)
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

// moveReplayRows takes all recordings of the visits out of the index and lists their
// files, whoever they name: none names anyone today, see coveredReplaySQL.
func (w *Worker) moveReplayRows(ctx context.Context, request Request) error {
	return w.drain(ctx, request, func(ctx context.Context, tx pgx.Tx) (int64, int64, error) {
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

// deletePendingBlobs tries every file that is due now once. One that the storage does not
// delete goes behind the others, also for the next attempt. The error is a storageError if
// nothing else went wrong.
func (w *Worker) deletePendingBlobs(ctx context.Context, requestID int64) (err error) {
	var began time.Time
	if err := w.pool.QueryRow(ctx, `select clock_timestamp()`).Scan(&began); err != nil {
		return fmt.Errorf("load replay blob work: %w", err)
	}
	var failed error
	var refused refusals
	files := replay.NewDeletions(w.blobs)
	last := lastOfOld{}
	defer func() {
		if postponeErr := last.postpone(ctx, w.store); postponeErr != nil {
			err = errors.Join(postponeErr, err)
		}
	}()
	for {
		pending, err := w.store.PendingBlobs(ctx, requestID, began, w.batchSize)
		if err != nil {
			return errors.Join(fmt.Errorf("load replay blob work: %w", err), failed)
		}
		if len(pending) == 0 {
			return failed
		}
		if w.blobs == nil {
			return errNoBlobStore
		}
		for _, blob := range pending {
			freed, err := deleteFile(ctx, files, blob.BlobKey)
			if err != nil {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				failed = firstStorageError(failed, err)
				if err := w.store.postponeBlob(ctx, requestID, blob.BlobKey, 0); err != nil {
					return errors.Join(fmt.Errorf("postpone replay blob work: %w", err), failed)
				}
				last.failed(requestID, blob.BlobKey, err)
				if refused.over(err) {
					return failed
				}
				if err := w.keepAlive(requestID)(ctx, freed > 0); err != nil {
					return errors.Join(err, failed)
				}
				continue
			}
			refused.over(nil)
			if err := w.store.MarkBlobDeleted(ctx, requestID, blob.BlobKey); err != nil {
				return errors.Join(fmt.Errorf("complete replay blob work: %w", err), failed)
			}
			if err := w.store.Progress(ctx, requestID); err != nil {
				return errors.Join(fmt.Errorf("heartbeat profile erasure: %w", err), failed)
			}
		}
	}
}

// lastOfOld puts the file at which the old storage failed behind those that it was not asked
// for after that. Otherwise the next attempt would begin and end with the same file.
type lastOfOld struct {
	wait      time.Duration
	requestID int64
	key       string
}

func (l *lastOfOld) failed(requestID int64, key string, err error) {
	if l.key == "" && errors.As(err, new(*replay.OldStorageError)) {
		l.requestID, l.key = requestID, key
	}
}

func (l *lastOfOld) postpone(ctx context.Context, store *Store) error {
	if l.key == "" || ctx.Err() != nil {
		return nil
	}
	if err := store.postponeBlob(ctx, l.requestID, l.key, l.wait); err != nil {
		return fmt.Errorf("postpone a file of the old storage: %w", err)
	}
	return nil
}

// firstStorageError keeps the first error of several files, but one of the old storage goes
// before the others: people can do something about it, see RunOnce.
func firstStorageError(first, next error) error {
	if first == nil || errors.As(next, new(*replay.OldStorageError)) && !errors.As(first, new(*replay.OldStorageError)) {
		return next
	}
	return first
}

// bothFileErrors is a storageError if nothing else went wrong.
func bothFileErrors(first, second error) error {
	if first == nil || second == nil {
		return cmp.Or(first, second)
	}
	_, one := first.(storageError)
	if _, two := second.(storageError); one && two {
		return firstStorageError(first, second)
	}
	return errors.Join(first, second)
}

// deleteProfileRow leaves the row alone if the erasure was asked for again during
// this pass: the next one finds the data of an install through it.
func (w *Worker) deleteProfileRow(ctx context.Context, request Request, asked time.Time) error {
	return pgx.BeginFunc(ctx, w.pool, func(tx pgx.Tx) error {
		if last, err := lastAsked(ctx, tx, request); err != nil || !last.Equal(asked) {
			return err
		}
		if _, err := tx.Exec(ctx, `delete from profiles where site_id=$1 and id=$2`, request.SiteID, request.ProfileID); err != nil {
			return fmt.Errorf("delete profile row: %w", err)
		}
		return nil
	})
}

// finish marks the request done, or has another pass follow: if the erasure was
// asked for again during this one, or if a recording is still to be deleted. The
// repeated request is about everything stored until then, and it can have created
// the profile row again.
func (w *Worker) finish(ctx context.Context, request Request, asked time.Time) error {
	again := ""
	err := pgx.BeginFunc(ctx, w.pool, func(tx pgx.Tx) error {
		last, err := lastAsked(ctx, tx, request)
		if err != nil {
			return err
		}
		// Locking the entries waits for a worker that is just listing a recording.
		// Those that were deleted once are only looked for again later, see blobPauses. An
		// older server does not count, it sets deleted_at.
		var pending bool
		if err := tx.QueryRow(ctx, `select coalesce(bool_or(deletions=0 and deleted_at is null),false) from (
			select deletions,deleted_at from profile_erasure_blobs where request_id=$1 for update) listed`, request.ID).Scan(&pending); err != nil {
			return fmt.Errorf("check recordings to delete: %w", err)
		}
		if !last.Equal(asked) {
			again = "asked for again"
		} else if pending {
			again = "recording still to be deleted"
		}
		if again != "" {
			if _, err := tx.Exec(ctx, `update profile_erasure_requests set status='settling',settle_after=$2,updated_at=now()
				where id=$1 and status in ('running','settling')`, request.ID, w.clock.Now().Add(settleDelay)); err != nil {
				return fmt.Errorf("repeat profile erasure: %w", err)
			}
			return nil
		}
		var orgID int64
		err = tx.QueryRow(ctx, `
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
		// The lists of visits and recordings stay for a while, see clearFinished and
		// LateRecordingsJob.
		return audit.Write(ctx, tx, principal, "profile.erased", "profile", request.ProfileID, metadata)
	})
	if err == nil && again != "" {
		slog.InfoContext(ctx, "profile erasure repeated", "erasure_id", request.ID, "reason", again)
	}
	return err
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
