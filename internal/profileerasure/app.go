package profileerasure

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"errors"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/appproduct"
	"supermetry/internal/db"
	"supermetry/internal/lateerase"
	"supermetry/internal/platform/audit"
	"supermetry/internal/scheduler"
	"supermetry/internal/shownerror"
	"supermetry/internal/sites"
)

const (
	appBatchSize        = 1000
	appClaimSize        = 4
	appLease            = 10 * time.Minute
	appDoneRetention    = 30 * 24 * time.Hour
	appMaxAttempts      = 20
	appErasureJobPeriod = 5 * time.Second
	appSettle           = 2 * time.Minute
	appClockSkew        = lateerase.ClockSkew
)

// AppUserHash returns the keyed hash of userID as given, which is what
// app_events.user_hash carries for an id in the form of appproduct.UserID,
// or ok=false when the project never hashed a user (no secret exists), in
// which case there is nothing to erase.
func AppUserHash(ctx context.Context, q interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, siteID int32, userID string) (hash []byte, ok bool, err error) {
	if userID == "" {
		return nil, false, errors.New("empty user id")
	}
	var secret []byte
	err = q.QueryRow(ctx, `select secret from app_hash_secrets where site_id = $1`, siteID).Scan(&secret)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("read app hash secret: %w", err)
	}
	h := hmac.New(sha256.New, secret)
	h.Write([]byte(userID))
	return h.Sum(nil), true, nil
}

// AppRequest is a queued erasure of one end user's data in an app project.
// It carries the keyed hash only, never the user id.
type AppRequest struct {
	ID               int64
	SiteID           int32
	UserHash         []byte
	LogHashes        [][]byte // further hashes that only logs carry
	Status           Status
	BodiesDeleted    int64
	EventsAnonymized int64
	Attempts         int
	LastError        *string
	RequestedBy      string
	CreatedAt        time.Time
	UpdatedAt        time.Time
	CompletedAt      *time.Time
}

const appColumns = `id,site_id,user_hash,log_hashes,status,bodies_deleted,events_anonymized,attempts,last_error,requested_by,created_at,updated_at,completed_at`

func scanAppRequest(row scanner) (AppRequest, error) {
	var r AppRequest
	err := row.Scan(&r.ID, &r.SiteID, &r.UserHash, &r.LogHashes, &r.Status, &r.BodiesDeleted, &r.EventsAnonymized,
		&r.Attempts, &r.LastError, &r.RequestedBy, &r.CreatedAt, &r.UpdatedAt, &r.CompletedAt)
	return r, err
}

// AppStore persists app user erasure requests.
type AppStore struct{ pool *pgxpool.Pool }

func NewAppStore(pool *pgxpool.Pool) *AppStore { return &AppStore{pool: pool} }

// CreateOrGetTx queues an erasure for userID, or returns the live request for
// the same user, which then waits again for what is on its way now. The caller owns
// the transaction. A project that has not hashed a user yet gets its secret here,
// because the first event can still be in a queue.
func (s *AppStore) CreateOrGetTx(ctx context.Context, tx pgx.Tx, siteID int32, userID, requestedBy string) (AppRequest, error) {
	id := appproduct.UserID(userID)
	if id == "" {
		return AppRequest{}, errors.New("empty user id")
	}
	hash, ok, err := AppUserHash(ctx, tx, siteID, id)
	if err != nil {
		return AppRequest{}, err
	}
	if !ok {
		if err := sites.InsertAppHashSecret(ctx, tx, siteID); err != nil {
			return AppRequest{}, err
		}
		if hash, _, err = AppUserHash(ctx, tx, siteID, id); err != nil {
			return AppRequest{}, err
		}
	}
	// Logs stored before every intake shortened the id carry the hash of the
	// whole id.
	logHashes := [][]byte{}
	if whole := appproduct.WholeUserID(userID); whole != id {
		h, _, err := AppUserHash(ctx, tx, siteID, whole)
		if err != nil {
			return AppRequest{}, err
		}
		logHashes = append(logHashes, h)
	}
	return scanAppRequest(tx.QueryRow(ctx, `
		insert into app_erasure_requests(site_id,user_hash,requested_by,log_hashes)
		values ($1,$2,$3,$4)
		on conflict (site_id,user_hash) where status <> 'done'
		do update set
			log_hashes=case when app_erasure_requests.log_hashes @> excluded.log_hashes then app_erasure_requests.log_hashes
				else app_erasure_requests.log_hashes || excluded.log_hashes end,
			status=case when app_erasure_requests.status='failed' then 'pending' else app_erasure_requests.status end,
			attempts=case when app_erasure_requests.status='failed' then 0 else app_erasure_requests.attempts end,
			last_error=case when app_erasure_requests.status='failed' then null else app_erasure_requests.last_error end,
			retry_after=case when app_erasure_requests.status='failed' then null else app_erasure_requests.retry_after end,
			created_at=greatest(app_erasure_requests.created_at,now()),
			updated_at=case when app_erasure_requests.status='failed' then now() else app_erasure_requests.updated_at end
		returning `+appColumns, siteID, hash, requestedBy, logHashes))
}

// GetForSite returns a request of the site, or ErrNotFound.
func (s *AppStore) GetForSite(ctx context.Context, id int64, siteID int32) (AppRequest, error) {
	r, err := scanAppRequest(s.pool.QueryRow(ctx, `select `+appColumns+` from app_erasure_requests where id=$1 and site_id=$2`, id, siteID))
	return r, notFound(err)
}

// Claim marks pending requests running and returns them. A running request
// whose lease lapsed (a crashed worker) is claimable again and counts as an
// attempt; after appMaxAttempts it fails.
func (s *AppStore) Claim(ctx context.Context, limit int) ([]AppRequest, error) {
	rows, err := s.pool.Query(ctx, `
		with candidates as (
			select id,(status='running') as reclaimed
			from app_erasure_requests
			where (status='pending' and (retry_after is null or retry_after <= now()))
			   or (status='running' and updated_at <= now()-$3::double precision*interval '1 second')
			order by created_at,id
			for update skip locked
			limit $1
		)
		update app_erasure_requests r
		set status=case when c.reclaimed and r.attempts+1 >= $2 then 'failed' else 'running' end,
		    attempts=r.attempts+case when c.reclaimed then 1 else 0 end,
		    last_error=case when c.reclaimed and r.attempts+1 >= $2 then 'worker lease expired too many times' else r.last_error end,
		    retry_after=null,
		    updated_at=now()
		from candidates c
		where r.id=c.id
		returning `+prefixed("r", appColumns), limit, appMaxAttempts, appLease.Seconds())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []AppRequest{}
	for rows.Next() {
		r, err := scanAppRequest(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func prefixed(alias, columns string) string {
	parts := strings.Split(columns, ",")
	for i, p := range parts {
		parts[i] = alias + "." + strings.TrimSpace(p)
	}
	return strings.Join(parts, ",")
}

// NeedAttention counts the requests that failed for good or are not finished
// after a day.
func (s *AppStore) NeedAttention(ctx context.Context) (int64, error) {
	return needAttention(ctx, s.pool, "app_erasure_requests")
}

// markFailure returns the request to the queue after exponential backoff
// (5 s up to 10 min), or fails it for good at the attempt limit. It returns the
// request as it is now. People see the text of cause.
func (s *AppStore) markFailure(ctx context.Context, id int64, cause error) (AppRequest, error) {
	return scanAppRequest(s.pool.QueryRow(ctx, `
		update app_erasure_requests
		set attempts=attempts+1,
		    status=case when attempts+1 >= $3 then 'failed' else 'pending' end,
		    last_error=$2,
		    retry_after=case when attempts+1 >= $3 then null else
		      now() + least(600::double precision,5*power(2,attempts)) * interval '1 second' end,
		    updated_at=now()
		where id=$1 and status='running' returning `+appColumns, id, cause.Error(), appMaxAttempts))
}

// resetAttempts starts the count of failed attempts again after a batch changed
// rows, for the same reason as Store.Progress.
func (s *AppStore) resetAttempts(ctx context.Context, id int64) error {
	if _, err := s.pool.Exec(ctx, `update app_erasure_requests set attempts=0 where id=$1 and status='running' and attempts>0`, id); err != nil {
		return fmt.Errorf("reset app erasure attempts: %w", err)
	}
	return nil
}

// AppWorker runs queued app user erasures in batches. Each batch is one
// statement that also adds to the request's counters and renews its lease, so
// a restart resumes where the last committed batch stopped and the counts stay
// exact.
type AppWorker struct {
	pool  *pgxpool.Pool
	store *AppStore
	batch int

	lockTimeout time.Duration
	// settle is how long after the request the last pass begins. What was in a queue then
	// is stored by now, or its writer compares it with the request, see lateerase. The time
	// of an event counts from when it was received, also if it waits for symbols.
	settle time.Duration
	// beforeFinish is for tests.
	beforeFinish func()
}

func NewAppWorker(pool *pgxpool.Pool, store *AppStore) *AppWorker {
	return &AppWorker{pool: pool, store: store, batch: appBatchSize, lockTimeout: db.BatchLockTimeout, settle: appSettle}
}

func (w *AppWorker) Job() scheduler.Job {
	return scheduler.Job{Name: "app-user-erasure", Every: appErasureJobPeriod, RunOnStart: true, Run: w.RunOnce}
}

func (w *AppWorker) RunOnce(ctx context.Context) error {
	requests, err := w.store.Claim(ctx, appClaimSize)
	if err != nil {
		return fmt.Errorf("claim app erasures: %w", err)
	}
	for _, r := range requests {
		if r.Status == StatusFailed {
			w.auditFailure(ctx, r)
			continue
		}
		if err := w.process(ctx, r); err != nil {
			shown := shownerror.Internal(ctx, "app user erasure attempt failed", err, "erasure_id", r.ID)
			failed, mErr := w.store.markFailure(ctx, r.ID, errors.New(shown))
			if mErr != nil {
				slog.ErrorContext(ctx, "record app erasure failure", "erasure_id", r.ID, "error", mErr)
				continue
			}
			if failed.Status == StatusFailed {
				w.auditFailure(ctx, failed)
			}
		}
	}
	return w.prune(ctx)
}

func (w *AppWorker) process(ctx context.Context, r AppRequest) error {
	// What a writer stores from now on it compares with this request, unless it is new.
	if err := lateerase.Wait(ctx, w.pool); err != nil {
		return err
	}
	// Rows are deleted only if they are known to be the user's, but the hash goes
	// wherever it is: an install hash can be the user's ID, email or username that
	// a Sentry SDK sent as device ID, and an install that only has the same text as
	// ID loses no more than a count.
	//
	// The content of an install's events is found through its hash. While an erasure
	// of that install is open, the hash therefore stays for that worker to clear,
	// also if the install is named only after this erasure has started. A failed one
	// clears nothing until someone asks again: then the content goes here, and the
	// hash with it.
	external := HashExternalID(appproduct.ProfileExternalIDOf(r.UserHash))
	var installNamed bool
	if err := w.pool.QueryRow(ctx, `select exists(select 1 from profile_erasure_requests where site_id=$1 and external_hash=$2 and status<>'done')`,
		r.SiteID, external[:]).Scan(&installNamed); err != nil {
		return fmt.Errorf("find erasure of the install: %w", err)
	}
	events := `e.user_hash = $2`
	if installNamed {
		events = `(e.user_hash = $2 or e.install_hash = $2)`
	}
	// What the user wrote, also about an event that is gone or that names no one.
	if err := w.drain(ctx, r.ID, `
with target as (
  select ctid from app_feedback where site_id = $1 and user_hash = $2 limit $3
), del as (
  delete from app_feedback f using target t where f.ctid = t.ctid returning 1
) update app_erasure_requests set updated_at = now()
where id = $4 returning (select count(*) from target), (select count(*) from del)`, r); err != nil {
		return fmt.Errorf("delete feedback of the user: %w", err)
	}
	// Feedback about the user's events and bodies come next: they are found through
	// the event row's hash, which the last phase clears. All phases are idempotent, so
	// a resumed run and a later pass go through them again.
	for _, content := range eventContents {
		count := ""
		if content.table == "app_event_bodies" {
			count = "bodies_deleted = bodies_deleted + (select count(*) from changed), "
		}
		if err := w.drain(ctx, r.ID, `with `+content.deleteSQL(events)+`
			update app_erasure_requests set `+count+`updated_at = now()
			where id = $4 returning (select count(*) from target), (select count(*) from changed)`, r); err != nil {
			return fmt.Errorf("delete %s: %w", content.table, err)
		}
	}
	// Log records carry the same keyed hash; delete them in ctid batches. The
	// request counters track event rows only, so this batch just touches
	// updated_at to report its size. A schema without logs (older migration
	// tests) has nothing to delete.
	var hasLogs bool
	if err := w.pool.QueryRow(ctx, `select to_regclass('logs') is not null`).Scan(&hasLogs); err != nil {
		return fmt.Errorf("check logs: %w", err)
	}
	for _, hash := range append([][]byte{r.UserHash}, r.LogHashes...) {
		if !hasLogs {
			break
		}
		byHash := r
		byHash.UserHash = hash
		if err := w.drain(ctx, r.ID, `
with target as (
  select tableoid, ctid from logs where site_id = $1 and user_hash = $2 limit $3
), del as (
  delete from logs l using target t where l.tableoid = t.tableoid and l.ctid = t.ctid returning 1
) update app_erasure_requests set updated_at = now()
where id = $4 returning (select count(*) from target), (select count(*) from del)`, byHash); err != nil {
			return fmt.Errorf("delete app logs: %w", err)
		}
	}
	// The same on the session state and on the session pings. The request counters
	// track error events only; these batches just touch updated_at to report their
	// size.
	for _, table := range []string{"app_sessions", "app_events"} {
		extra := ""
		if table == "app_events" {
			extra = " and kind = 'session'"
		}
		if err := w.drain(ctx, r.ID, `
with target as (
  select tableoid, ctid from `+table+` where site_id = $1 and install_hash = $2`+extra+` limit $3
), upd as (
  update `+table+` e set install_hash = null from target t where e.tableoid = t.tableoid and e.ctid = t.ctid returning 1
) update app_erasure_requests set updated_at = now()
where id = $4 returning (select count(*) from target), (select count(*) from upd)`, r); err != nil {
			return fmt.Errorf("clear %s install hash: %w", table, err)
		}
	}
	// Last: a body is stored after its event and is found through these hashes, so an
	// event that came a moment ago keeps them. If the user is still active, the next
	// request finds it. What was stored since the steps above goes with the hash. The
	// claim, just before this pass, set updated_at. The hash of an install whose own
	// erasure is open stays, see above.
	settled := r.UpdatedAt.Add(-w.settle)
	if err := w.drain(ctx, r.ID, `
with install as (
  select exists(select 1 from profile_erasure_requests where site_id = $1 and external_hash = $5 and status not in ('done','failed')) as open
), target as (
  select tableoid, ctid, event_id, ts, coalesce(`+events+`, false) as own from app_events e
  where site_id = $1 and (user_hash = $2 or (install_hash = $2 and kind <> 'session' and not (select open from install))) and received_at <= $6 limit $3
), feedback as (
  delete from app_feedback c using target t where t.own and c.site_id = $1 and c.event_id = t.event_id
), files as (
  delete from app_event_attachments a using target t where t.own and a.site_id = $1 and a.event_id = t.event_id and a.ts = t.ts
), bodies as (
  delete from app_event_bodies b using target t where t.own and b.site_id = $1 and b.event_id = t.event_id and b.ts = t.ts returning 1
), upd as (
  update app_events e set user_hash = nullif(user_hash, $2),
    install_hash = case when (select open from install) then install_hash else nullif(install_hash, $2) end
  from target t where e.tableoid = t.tableoid and e.ctid = t.ctid returning 1
) update app_erasure_requests set events_anonymized = events_anonymized + (select count(*) from upd),
  bodies_deleted = bodies_deleted + (select count(*) from bodies), updated_at = now()
where id = $4 returning (select count(*) from target), (select count(*) from upd)`, r, external[:], settled.Add(appClockSkew)); err != nil {
		return fmt.Errorf("clear app event hashes: %w", err)
	}
	if settled.Before(r.CreatedAt) {
		return w.passAgain(ctx, r)
	}
	if w.beforeFinish != nil {
		w.beforeFinish()
	}
	return w.finish(ctx, r)
}

// passAgain puts the request back into the queue for its last pass. A repeated request
// moves created_at, but the pass that is due already still comes, so repeats do not hold
// up what the first request is about.
func (w *AppWorker) passAgain(ctx context.Context, r AppRequest) error {
	if _, err := w.pool.Exec(ctx, `
		update app_erasure_requests set status='pending',last_error=null,
		    retry_after=created_at+$2::double precision*interval '1 second',updated_at=now()
		where id=$1 and status='running'`, r.ID, w.settle.Seconds()); err != nil {
		return fmt.Errorf("queue the last pass: %w", err)
	}
	return nil
}

// eventContent is a table with what someone wrote or did, as opposed to the event
// row, which stays as a count. Its rows are found through an event e.
type eventContent struct{ table, event string }

// Feedback goes with the event that it is about, also if its own hash is someone else's.
// Without a hash of its own, nothing else finds it.
var eventContents = []eventContent{
	{"app_feedback", `e.event_id=c.event_id`},
	{"app_event_attachments", `e.event_id=c.event_id and e.ts=c.ts`},
	{"app_event_bodies", `e.event_id=c.event_id and e.ts=c.ts`},
}

// deleteSQL returns the parts of a batch that deletes the content of matching
// events e of site $1, at most $3 rows.
func (c eventContent) deleteSQL(events string) string {
	return `target as (
			select c.tableoid,c.ctid from ` + c.table + ` c
			where c.site_id=$1 and exists (select 1 from app_events e where e.site_id=c.site_id and ` + c.event + ` and ` + events + `)
			limit $3
		), changed as (
			delete from ` + c.table + ` c using target t where c.tableoid=t.tableoid and c.ctid=t.ctid returning 1
		) `
}

// drain repeats a batch statement until nothing is left to change. Its arguments
// are the site, the hash, the batch size, the request and then more.
func (w *AppWorker) drain(ctx context.Context, id int64, sql string, r AppRequest, more ...any) error {
	err := db.DrainBatches(ctx, w.pool, w.lockTimeout, nil, db.SQLBatch(sql, append([]any{r.SiteID, r.UserHash, w.batch, id}, more...)...), func(ctx context.Context, progress bool) error {
		if !progress {
			return nil
		}
		return w.store.resetAttempts(ctx, id)
	})
	if errors.Is(err, pgx.ErrNoRows) {
		return fmt.Errorf("request %d is no longer running", id)
	}
	return err
}

// finish marks the request done and writes the audit row (counts only) in one
// transaction, so the audit is written exactly once. A request that was repeated
// while it ran is not done: it waits for another pass.
func (w *AppWorker) finish(ctx context.Context, claimed AppRequest) error {
	err := pgx.BeginFunc(ctx, w.pool, func(tx pgx.Tx) error {
		r, err := scanAppRequest(tx.QueryRow(ctx, `
			update app_erasure_requests
			set status='done',last_error=null,retry_after=null,updated_at=now(),completed_at=now()
			where id=$1 and status='running' and created_at=$2 and cardinality(log_hashes)=$3 returning `+appColumns, claimed.ID, claimed.CreatedAt, len(claimed.LogHashes)))
		if errors.Is(err, pgx.ErrNoRows) {
			return errRepeated
		}
		if err != nil {
			return fmt.Errorf("mark app erasure done: %w", err)
		}
		return w.auditTx(ctx, tx, r, "app.user_erased")
	})
	if errors.Is(err, errRepeated) {
		return w.passAgain(ctx, claimed)
	}
	return err
}

var errRepeated = errors.New("the request was repeated")

// auditFailure records a request that ran out of attempts. The request stays
// failed when the audit entry cannot be written.
func (w *AppWorker) auditFailure(ctx context.Context, r AppRequest) {
	if err := pgx.BeginFunc(ctx, w.pool, func(tx pgx.Tx) error { return w.auditTx(ctx, tx, r, "app.user_erase_failed") }); err != nil {
		slog.ErrorContext(ctx, "audit failed app erasure", "erasure_id", r.ID, "error", err)
	}
}

func (w *AppWorker) auditTx(ctx context.Context, tx pgx.Tx, r AppRequest, action string) error {
	var orgID int64
	if err := tx.QueryRow(ctx, `select org_id from sites where id=$1`, r.SiteID).Scan(&orgID); err != nil {
		return fmt.Errorf("load erasure organization: %w", err)
	}
	principal, err := requestedPrincipal(r.RequestedBy, orgID)
	if err != nil {
		return err
	}
	return audit.Write(ctx, tx, principal, action, "site", int64(r.SiteID), map[string]any{
		"bodies": r.BodiesDeleted, "events": r.EventsAnonymized,
	})
}

// AppHashSecret returns the project's hash secret. A project without one gets it here,
// because the first event can still be in a queue.
func AppHashSecret(ctx context.Context, tx pgx.Tx, siteID int32) (secret []byte, err error) {
	if err := sites.InsertAppHashSecret(ctx, tx, siteID); err != nil {
		return nil, err
	}
	if err := tx.QueryRow(ctx, `select secret from app_hash_secrets where site_id = $1`, siteID).Scan(&secret); err != nil {
		return nil, fmt.Errorf("read app hash secret: %w", err)
	}
	return secret, nil
}

// EraseAppInstall removes the product data of one install: its app_active_day
// rows now, its events, sessions and profile through a queued profile erasure,
// which also deletes the bodies, attachments and feedback of its error events
// and clears the install hash on them and on app sessions.
// It returns that erasure and the number of active-day rows deleted. The caller
// owns the transaction. The raw install id is only hashed here, never stored.
func EraseAppInstall(ctx context.Context, tx pgx.Tx, profiles *Store, siteID int32, installID string, secret []byte, requestedBy string) (Request, int64, error) {
	installID = appproduct.UserID(installID)
	if installID == "" || len(secret) == 0 {
		return Request{}, 0, errors.New("install id and hash secret are required")
	}
	h := hmac.New(sha256.New, secret)
	h.Write([]byte(installID))
	hash := h.Sum(nil)
	// While profiles are off, product events are stored without one, so the install
	// gets a profile here: the profile worker derives the visitor ID from it. The
	// tombstone keeps events that are still queued from bringing the profile back.
	tag, err := tx.Exec(ctx, `delete from app_active_day where site_id = $1 and visitor_id = $2`, siteID, appproduct.VisitorIDOf(hash))
	if err != nil {
		return Request{}, 0, fmt.Errorf("delete app active days: %w", err)
	}
	external := appproduct.ProfileExternalIDOf(hash)
	identity := HashExternalID(external)
	if _, err := tx.Exec(ctx, `
		insert into profile_tombstones(site_id,external_hash,erased_at) values ($1,$2,now())
		on conflict (site_id,external_hash) do update set erased_at=excluded.erased_at`, siteID, identity[:]); err != nil {
		return Request{}, 0, fmt.Errorf("remember erased install: %w", err)
	}
	var profileID int64
	if err := tx.QueryRow(ctx, `
		insert into profiles(site_id,external_id,first_seen_at,last_seen_at) values ($1,$2,now(),now())
		on conflict (site_id,external_id) do update set external_id=excluded.external_id returning id`, siteID, external).Scan(&profileID); err != nil {
		return Request{}, 0, fmt.Errorf("find install profile: %w", err)
	}
	request, err := profiles.CreateOrGetTx(ctx, tx, siteID, profileID, external, requestedBy)
	if err != nil {
		return Request{}, 0, fmt.Errorf("queue install profile erasure: %w", err)
	}
	return request, tag.RowsAffected(), nil
}

// OpenInstallErasure returns the erasure under way of the install with the same ID
// as the user of r, or a request without an ID. While there is one, the user's
// erasure leaves the install hash to it.
func OpenInstallErasure(ctx context.Context, tx pgx.Tx, r AppRequest) (Request, error) {
	external := HashExternalID(appproduct.ProfileExternalIDOf(r.UserHash))
	request, err := scanRequest(tx.QueryRow(ctx, `select `+requestColumns+` from profile_erasure_requests
		where site_id=$1 and external_hash=$2 and status not in ('done','failed')`, r.SiteID, external[:]))
	if errors.Is(err, pgx.ErrNoRows) {
		return Request{}, nil
	}
	return request, err
}

// prune drops finished requests after a month.
func (w *AppWorker) prune(ctx context.Context) error {
	_, err := w.pool.Exec(ctx, `delete from app_erasure_requests where status='done' and completed_at < now() - $1::double precision * interval '1 second'`,
		appDoneRetention.Seconds())
	return err
}
