// Package datapurge deletes stored traffic that matches a date range and a
// source and/or country, then rebuilds the affected closed days. It is the
// tool for removing referrer spam that already got through.
package datapurge

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/closer"
	"supermetry/internal/db"
	"supermetry/internal/deletedvisits"
	"supermetry/internal/dict"
	"supermetry/internal/platform/audit"
	"supermetry/internal/platform/authz"
	"supermetry/internal/scheduler"
	"supermetry/internal/shownerror"
)

const (
	batchSize    = 10_000
	settleDelay  = 2 * time.Minute
	staleAfter   = 10 * time.Minute
	maxRangeDays = 366
	maxAttempts  = 5
	sourceMaxLen = 253
	// keepSessions is how long the visits of a finished purge stay known. An event
	// that had to wait in the writer until then is left out.
	keepSessions = 48 * time.Hour
	// keepFailedSessions is how long those of a failed purge stay known, for the next
	// purge of the project, which corrects their days. See takeOverFailed.
	keepFailedSessions = 30 * 24 * time.Hour
	statusPending      = "pending"
	statusRunning      = "running"
	statusSettle       = "settling"
	statusDone         = "done"
	statusFailed       = "failed"
)

var (
	// ErrInvalid means the request cannot be accepted as given.
	ErrInvalid = errors.New("invalid data purge request")
	// ErrBusy means the site already has an unfinished purge.
	ErrBusy = errors.New("a data purge is already running for this site")
)

// Request is one purge request as stored.
type Request struct {
	ID              int64      `json:"id"`
	SiteID          int32      `json:"site_id"`
	From            string     `json:"from"`
	To              string     `json:"to"`
	Source          string     `json:"source"`
	Country         string     `json:"country"`
	Status          string     `json:"status"`
	SessionsDeleted int64      `json:"sessions_deleted"`
	Error           *string    `json:"error,omitempty"`
	RequestedBy     string     `json:"requested_by"`
	CreatedAt       time.Time  `json:"created_at"`
	CompletedAt     *time.Time `json:"completed_at,omitempty"`
}

// Input describes what to delete. From and To are site-local calendar days,
// inclusive. At least one of Source and Country is required: a purge of a whole
// range is deliberately not possible here.
type Input struct {
	SiteID      int32
	From, To    time.Time
	Source      string
	Country     string
	RequestedBy string
}

func (in Input) Normalized() (Input, error) {
	in.Source = strings.TrimSpace(in.Source)
	in.Country = strings.ToUpper(strings.TrimSpace(in.Country))
	if in.From.IsZero() || in.To.IsZero() || in.From.After(in.To) {
		return in, fmt.Errorf("%w: from must be on or before to", ErrInvalid)
	}
	if in.To.Sub(in.From) > maxRangeDays*24*time.Hour {
		return in, fmt.Errorf("%w: the range may cover at most %d days", ErrInvalid, maxRangeDays)
	}
	if in.Source == "" && in.Country == "" {
		return in, fmt.Errorf("%w: give a source, a country, or both", ErrInvalid)
	}
	if len(in.Source) > sourceMaxLen {
		return in, fmt.Errorf("%w: source is too long", ErrInvalid)
	}
	if in.Country != "" && (len(in.Country) != 2 || in.Country[0] < 'A' || in.Country[0] > 'Z' || in.Country[1] < 'A' || in.Country[1] > 'Z') {
		return in, fmt.Errorf("%w: country must be a two-letter code", ErrInvalid)
	}
	return in, nil
}

// Create records a request for the worker to carry out.
func Create(ctx context.Context, pool *pgxpool.Pool, in Input) (Request, error) {
	in, err := in.Normalized()
	if err != nil {
		return Request{}, err
	}
	var request Request
	err = pool.QueryRow(ctx, `
		insert into data_purge_requests(site_id,from_day,to_day,source,country,requested_by)
		values ($1,$2,$3,$4,$5,$6)
		returning id,site_id,to_char(from_day,'YYYY-MM-DD'),to_char(to_day,'YYYY-MM-DD'),source,country,status,sessions_deleted,last_error,requested_by,created_at,completed_at`,
		in.SiteID, in.From, in.To, in.Source, in.Country, in.RequestedBy).
		Scan(&request.ID, &request.SiteID, &request.From, &request.To, &request.Source, &request.Country, &request.Status,
			&request.SessionsDeleted, &request.Error, &request.RequestedBy, &request.CreatedAt, &request.CompletedAt)
	if err != nil {
		var pgErr interface{ SQLState() string }
		if errors.As(err, &pgErr) && pgErr.SQLState() == "23505" {
			return Request{}, ErrBusy
		}
		return Request{}, fmt.Errorf("record data purge: %w", err)
	}
	return request, nil
}

// Active reports whether the site has a purge that has not finished.
func Active(ctx context.Context, pool *pgxpool.Pool, siteID int32) (bool, error) {
	var active bool
	err := pool.QueryRow(ctx, `select exists(select 1 from data_purge_requests where site_id=$1 and status in ('pending','running','settling'))`, siteID).Scan(&active)
	return active, err
}

// List returns the most recent requests for a site, newest first.
func List(ctx context.Context, pool *pgxpool.Pool, siteID int32, limit int) ([]Request, error) {
	rows, err := pool.Query(ctx, `
		select id,site_id,to_char(from_day,'YYYY-MM-DD'),to_char(to_day,'YYYY-MM-DD'),source,country,status,sessions_deleted,last_error,requested_by,created_at,completed_at
		from data_purge_requests where site_id=$1 order by id desc limit $2`, siteID, limit)
	if err != nil {
		return nil, fmt.Errorf("list data purges: %w", err)
	}
	defer rows.Close()
	out := []Request{}
	for rows.Next() {
		var request Request
		if err := rows.Scan(&request.ID, &request.SiteID, &request.From, &request.To, &request.Source, &request.Country, &request.Status,
			&request.SessionsDeleted, &request.Error, &request.RequestedBy, &request.CreatedAt, &request.CompletedAt); err != nil {
			return nil, fmt.Errorf("scan data purge: %w", err)
		}
		out = append(out, request)
	}
	return out, rows.Err()
}

// Worker carries out purge requests. Every phase is idempotent so another
// process can resume after a crash.
type Worker struct {
	pool           *pgxpool.Pool
	invalidateSite func(int32)
	now            func() time.Time
	forgotten      time.Time
	extra          deletedvisits.ExtraPasses
	lockTimeout    time.Duration
}

func NewWorker(pool *pgxpool.Pool, invalidateSite func(int32)) *Worker {
	return &Worker{pool: pool, invalidateSite: invalidateSite, now: time.Now, extra: deletedvisits.ExtraPasses{}, lockTimeout: db.BatchLockTimeout}
}

func (w *Worker) Job() scheduler.Job {
	return scheduler.Job{Name: "data-purge", Every: 5 * time.Second, RunOnStart: true, Run: w.RunOnce}
}

type claimed struct {
	id          int64
	siteID      int32
	from, to    time.Time
	source      string
	country     string
	status      string
	attempts    int
	requestedBy string
}

// RunOnce claims and processes at most one request.
func (w *Worker) RunOnce(ctx context.Context) error {
	if err := w.forgetSessions(ctx); err != nil {
		return err
	}
	request, ok, err := w.claim(ctx)
	if err != nil || !ok {
		return err
	}
	if err := w.process(ctx, request); err != nil {
		return w.fail(ctx, request, shownerror.Internal(ctx, "data purge failed", err, "purge_id", request.id, "site_id", request.siteID))
	}
	return nil
}

// forgetSessions deletes the visits of old purges, also of failed ones, about once
// an hour.
func (w *Worker) forgetSessions(ctx context.Context) error {
	now := w.now()
	if now.Sub(w.forgotten) < time.Hour {
		return nil
	}
	if _, err := w.pool.Exec(ctx, `
		delete from data_purge_sessions where request_id in (
			select id from data_purge_requests
			where status='done' and completed_at < $1 or status='failed' and updated_at < $2)`,
		now.Add(-keepSessions), now.Add(-keepFailedSessions)); err != nil {
		return fmt.Errorf("forget the visits of old data purges: %w", err)
	}
	w.forgotten = now
	return nil
}

func (w *Worker) claim(ctx context.Context) (claimed, bool, error) {
	var c claimed
	err := w.pool.QueryRow(ctx, `
		update data_purge_requests r set status=case when r.status='settling' then 'settling' else 'running' end,
			attempts=r.attempts+1, updated_at=now()
		where r.id=(
			select id from data_purge_requests
			where (status='pending' and (settle_after is null or settle_after <= now()))
			   or (status='running' and updated_at < now() - make_interval(secs => $1))
			   or (status='settling' and settle_after <= now())
			order by id for update skip locked limit 1)
		returning r.id,r.site_id,r.from_day,r.to_day,r.source,r.country,r.status,r.attempts,r.requested_by`,
		staleAfter.Seconds()).Scan(&c.id, &c.siteID, &c.from, &c.to, &c.source, &c.country, &c.status, &c.attempts, &c.requestedBy)
	if errors.Is(err, pgx.ErrNoRows) {
		return claimed{}, false, nil
	}
	if err != nil {
		return claimed{}, false, fmt.Errorf("claim data purge: %w", err)
	}
	return c, true, nil
}

// closeAgainSQL puts the closed days of the visits of request $1 on the list of days to close
// again. Visits go on after midnight, and their day can come from an earlier time zone.
const closeAgainSQL = `
	insert into dirty_day(site_id,day,reason)
	select r.site_id, closed.day, 'data_purge'
	from data_purge_requests r join day_close closed on closed.site_id=r.site_id
	where r.id=$1 and closed.status='done' and closed.detail_removed_at is null and exists (
		select 1 from data_purge_sessions affected
		where affected.request_id=r.id
		  and closed.day between affected.local_day-1 and affected.local_day+1
	)
	order by 1,2
	on conflict (site_id,day) do update set reason=excluded.reason
	returning day`

// fail returns the request to the queue after a pause that doubles from 5 s, or
// fails it for good at the attempt limit. settle_after is also the time of the
// next attempt. On a failed request it says that the first pass was over, see
// correctFailedPurges.
//
// A purge that failed for good can have deleted some of its visits, so its days are closed
// again in any case.
func (w *Worker) fail(ctx context.Context, request claimed, shown string) error {
	status := statusPending
	if request.attempts >= maxAttempts {
		status = statusFailed
	}
	if request.status == statusSettle && status == statusPending {
		status = statusSettle
	}
	return pgx.BeginFunc(ctx, w.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `
			update data_purge_requests set status=$2,last_error=$3,updated_at=now(),
				settle_after=case when $2='failed' then case when $4 then now() end else
					now()+least(600::double precision,5*power(2,greatest(attempts-1,0)))*interval '1 second' end
			where id=$1`, request.id, status, shown, request.status == statusSettle); err != nil {
			return err
		}
		if status != statusFailed {
			return nil
		}
		if _, err := tx.Exec(ctx, closeAgainSQL, request.id); err != nil {
			return fmt.Errorf("mark the days of a failed purge dirty: %w", err)
		}
		return nil
	})
}

func (w *Worker) process(ctx context.Context, request claimed) error {
	settling := request.status == statusSettle
	if err := w.takeOverFailed(ctx, request); err != nil {
		return err
	}
	before, err := deletedvisits.Listed(ctx, w.pool, "data_purge_sessions", request.id)
	if err != nil {
		return fmt.Errorf("count active sessions: %w", err)
	}
	if err := w.collect(ctx, request); err != nil {
		return err
	}
	after, err := deletedvisits.Listed(ctx, w.pool, "data_purge_sessions", request.id)
	if err != nil {
		return fmt.Errorf("count active sessions: %w", err)
	}
	if err := w.deleteRows(ctx, request); err != nil {
		return err
	}
	if !settling || after > before && w.extra.Another(request.id) {
		// Events that were still in flight when the purge started can land
		// after the first pass, and the servers end the visits that are still
		// active, see deletedvisits. A second pass after a short wait removes
		// what they wrote until then. Only passes that fail count as attempts.
		_, err := w.pool.Exec(ctx, `
			update data_purge_requests set status='settling',settle_after=$2,last_error=null,updated_at=now(),
				attempts=greatest(attempts-1,0) where id=$1`,
			request.id, w.now().Add(settleDelay))
		return err
	}
	if err := w.rebuildDays(ctx, request); err != nil {
		return err
	}
	if err := w.correctActiveDays(ctx, request); err != nil {
		return err
	}
	if err := w.finish(ctx, request); err != nil {
		return err
	}
	if w.invalidateSite != nil {
		w.invalidateSite(request.siteID)
	}
	return nil
}

// takeOverFailed moves visits of failed purges to its own list: those on a day of this one, if it
// includes the rest of the failed one's filter. It cannot find again those that they have
// deleted already, and it has to delete what is left of them and close their days again.
func (w *Worker) takeOverFailed(ctx context.Context, request claimed) error {
	if _, err := w.pool.Exec(ctx, `
		with visits as (
			delete from data_purge_sessions k using data_purge_requests failed, data_purge_requests r
			where r.id=$1 and failed.site_id=r.site_id and failed.id<>r.id and failed.status='failed'
			  and (r.source='' or lower(failed.source)=lower(r.source))
			  and (r.country='' or failed.country=r.country)
			  and k.request_id=failed.id and k.local_day between r.from_day and r.to_day
			returning k.session_id,k.visitor_id,k.local_day,k.first_ts,k.last_ts
		)
		insert into data_purge_sessions(request_id,session_id,visitor_id,local_day,first_ts,last_ts)
		select $1,session_id,min(visitor_id),local_day,min(first_ts),max(last_ts)
		from visits group by session_id,local_day order by session_id,local_day
		on conflict do nothing`, request.id); err != nil {
		return fmt.Errorf("take over the visits of failed purges: %w", err)
	}
	return nil
}

// collect records the sessions that match the request. It is repeatable: later
// passes add sessions that arrived since the first one. Visits that began after
// the request stay: they include the next ones of visitors whose visit it ended.
// Their start is from the visitor's clock, which intake lets run ahead by
// deletedvisits.ClockAhead. A visit within that time after the request goes too.
func (w *Worker) collect(ctx context.Context, request claimed) error {
	var sourceIDs []int32
	if request.source != "" {
		rows, err := w.pool.Query(ctx, `select id from dict where kind=$1 and lower(value)=lower($2)`, int16(dict.Source), request.source)
		if err != nil {
			return fmt.Errorf("look up source: %w", err)
		}
		for rows.Next() {
			var id int32
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return err
			}
			sourceIDs = append(sourceIDs, id)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		if len(sourceIDs) == 0 {
			return nil
		}
	}
	filterSource := request.source != ""
	for _, query := range []string{`
		insert into data_purge_sessions(request_id,session_id,visitor_id,local_day,first_ts,last_ts)
		select $1,s.session_id,s.visitor_id,coalesce(s.local_day,(s.start at time zone 'UTC')::date),s.start,s.last
		from sessions s
		where s.site_id=$2 and coalesce(s.local_day,(s.start at time zone 'UTC')::date) between $3 and $4
		  and (not $5 or s.source_id = any($6::int[])) and ($7='' or s.country=$7)
		  and s.start <= (select created_at+$8::bigint*interval '1 second' from data_purge_requests where id=$1)
		order by 2,4
		on conflict do nothing`, `
		insert into data_purge_sessions(request_id,session_id,visitor_id,local_day,first_ts,last_ts)
		select $1,s.session_id,s.visitor_id,s.day,coalesce(s.started_at,s.day::timestamptz),
		       coalesce(s.started_at,s.day::timestamptz)+make_interval(secs => coalesce(s.duration_ms,0)/1000.0)
		from sessions_closed s
		where s.site_id=$2 and s.day between $3 and $4
		  and (not $5 or s.source_id = any($6::int[])) and ($7='' or s.country=$7)
		  and (s.started_at is null or s.started_at <= (select created_at+$8::bigint*interval '1 second' from data_purge_requests where id=$1))
		order by 2,4
		on conflict do nothing`} {
		if _, err := w.pool.Exec(ctx, query, request.id, request.siteID, request.from, request.to, filterSource, sourceIDs, request.country, int64(deletedvisits.ClockAhead/time.Second)); err != nil {
			return fmt.Errorf("collect sessions: %w", err)
		}
	}
	return nil
}

func (w *Worker) deleteRows(ctx context.Context, request claimed) error {
	const closedSessions = "closed sessions"
	// Each selects one batch of rows of its table.
	targets := []struct{ name, table, sql string }{
		{"events", "events", `
			select e.tableoid,e.ctid from events e
			where e.site_id=$1 and exists (
				select 1 from data_purge_sessions k where k.request_id=$2 and k.session_id=e.session_id
				and e.ts between k.first_ts-interval '1 day' and k.last_ts+interval '1 day')
			limit $3`},
		{"sessions", "sessions", `
			select s.tableoid,s.ctid from sessions s where s.site_id=$1 and exists (
				select 1 from data_purge_sessions k where k.request_id=$2 and k.session_id=s.session_id
				and s.start between k.first_ts-interval '1 day' and k.last_ts)
			limit $3`},
		{closedSessions, "sessions_closed", `
			select s.tableoid,s.ctid from sessions_closed s where s.site_id=$1 and exists (
				select 1 from data_purge_sessions k where k.request_id=$2 and k.session_id=s.session_id
				and s.day between k.local_day-1 and k.local_day+1)
			limit $3`},
		{"verified sessions", "verified_page_sessions", `
			select s.tableoid,s.ctid from verified_page_sessions s where s.site_id=$1 and exists (
				select 1 from data_purge_sessions k where k.request_id=$2 and k.session_id=s.session_id
				and s.day between k.local_day-1 and k.local_day+1)
			limit $3`},
		{"closed custom events", "custom_closed", `
			select c.tableoid,c.ctid from custom_closed c where c.site_id=$1 and exists (
				select 1 from data_purge_sessions k where k.request_id=$2 and k.session_id=c.session_id
				and c.day between k.local_day-1 and k.local_day+1)
			limit $3`},
	}
	for _, target := range targets {
		run := db.SQLBatch(`with target as (`+target.sql+`), deleted as (
				delete from `+target.table+` d using target t where d.tableoid=t.tableoid and d.ctid=t.ctid returning 1
			) select (select count(*) from target),(select count(*) from deleted)`, request.siteID, request.id, batchSize)
		if target.name == closedSessions {
			run = func(ctx context.Context, tx pgx.Tx) (int64, int64, error) {
				return closer.DeleteClosedSessions(ctx, tx, request.siteID, target.sql, request.siteID, request.id, batchSize)
			}
		}
		if err := db.DrainBatches(ctx, w.pool, w.lockTimeout, closer.LockRollupRefresh, run, func(ctx context.Context, progress bool) error {
			if progress && w.invalidateSite != nil {
				w.invalidateSite(request.siteID)
			}
			_, err := w.pool.Exec(ctx, `update data_purge_requests set updated_at=now() where id=$1`, request.id)
			return err
		}); err != nil {
			return fmt.Errorf("delete %s: %w", target.name, err)
		}
	}
	return nil
}

func (w *Worker) rebuildDays(ctx context.Context, request claimed) error {
	rows, err := w.pool.Query(ctx, closeAgainSQL, request.id)
	if err != nil {
		return fmt.Errorf("mark purge days dirty: %w", err)
	}
	var days []time.Time
	for rows.Next() {
		var day time.Time
		if err := rows.Scan(&day); err != nil {
			rows.Close()
			return err
		}
		days = append(days, day)
	}
	rows.Close()
	if err := rows.Err(); err != nil {
		return err
	}
	for _, day := range days {
		if _, err := closer.CloseDay(ctx, w.pool, []int32{request.siteID}, day); err != nil {
			return fmt.Errorf("rebuild day %s: %w", day.Format(time.DateOnly), err)
		}
	}
	return closer.DeleteUnmarkedTotals(ctx, w.pool, request.siteID)
}

func (w *Worker) finish(ctx context.Context, request claimed) error {
	return pgx.BeginFunc(ctx, w.pool, func(tx pgx.Tx) error {
		var deleted int64
		if err := tx.QueryRow(ctx, `select count(distinct session_id) from data_purge_sessions where request_id=$1`, request.id).Scan(&deleted); err != nil {
			return err
		}
		var orgID int64
		err := tx.QueryRow(ctx, `
			update data_purge_requests r set status='done',settle_after=null,last_error=null,
				sessions_deleted=$2,updated_at=now(),completed_at=now()
			from sites s where r.id=$1 and r.site_id=s.id and r.status <> 'done'
			returning s.org_id`, request.id, deleted).Scan(&orgID)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("mark data purge done: %w", err)
		}
		principal, err := requestedPrincipal(request.requestedBy, orgID)
		if err != nil {
			return err
		}
		return audit.Write(ctx, tx, principal, "site.data_purged", "site", int64(request.siteID), map[string]any{
			"purge_id": request.id, "from": request.from.Format(time.DateOnly), "to": request.to.Format(time.DateOnly),
			"source": request.source, "country": request.country, "sessions_deleted": deleted,
		})
	})
}

func requestedPrincipal(requestedBy string, orgID int64) (authz.Principal, error) {
	kind, rawID, ok := strings.Cut(requestedBy, ":")
	id, err := strconv.ParseInt(rawID, 10, 64)
	if !ok || err != nil || id <= 0 {
		return authz.Principal{}, fmt.Errorf("invalid purge requester %q", requestedBy)
	}
	principal := authz.Principal{OrgID: orgID}
	switch kind {
	case "user":
		principal.UserID = id
	case "api_key":
		principal.KeyID = id
	default:
		return authz.Principal{}, fmt.Errorf("invalid purge requester %q", requestedBy)
	}
	return principal, nil
}
