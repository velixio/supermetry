// Package profileerasure persists restart-safe profile deletion requests.
package profileerasure

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/deletedvisits"
	"supermetry/internal/replay"
	"supermetry/internal/shownerror"
)

const maxAttempts = 20

// waitingAttempts is as many attempts as a request counts that waits for a storage: from
// then on it tries once an hour. Only as many other errors in a row as are left end it.
const waitingAttempts = 10

var (
	ErrNotFound     = errors.New("profile erasure request not found")
	ErrInvalidState = errors.New("invalid profile erasure request state")
)

type Status string

const (
	StatusPending  Status = "pending"
	StatusRunning  Status = "running"
	StatusSettling Status = "settling"
	StatusDone     Status = "done"
	StatusFailed   Status = "failed"
)

type Request struct {
	ID           int64
	SiteID       int32
	ProfileID    int64
	ExternalHash [sha256.Size]byte
	Status       Status
	Attempts     int
	LastError    *string
	RequestedBy  string
	SettleAfter  *time.Time
	CreatedAt    time.Time
	UpdatedAt    time.Time
	CompletedAt  *time.Time

	// Counts of what could not be matched to one person, set when the request
	// is done. Nil means unknown. SharedSessionsKept is a lower bound.
	CustomEventsKept   *int64
	SharedSessionsKept *int64

	// The app project linked to the website when the request was made, or nil.
	// The person's hash there is cleared when the request is done.
	LinkedAppID               *int32
	LinkedAppHash             []byte
	LinkedAppEventsAnonymized *int64
	LinkedAppRecordsKept      *int64 // may belong to someone else
}

const leaseExpired = "worker lease expired too many times"

// ShownError returns the last error for people. The known texts
// are shown as they are, and all others, also those of an older server, in general words.
func (r Request) ShownError() *string { return shownError(r.LastError) }

func shownError(stored *string) *string {
	if stored == nil || *stored == leaseExpired {
		return stored
	}
	shown := shownerror.Text
	if old := replay.OldStorageText(*stored); old != "" {
		shown = old
	}
	return &shown
}

const requestColumns = `id,site_id,profile_id,external_hash,status,attempts,last_error,
		requested_by,settle_after,created_at,updated_at,completed_at,
		custom_events_kept,shared_sessions_kept,
		linked_app_id,linked_app_hash,linked_app_events_anonymized,linked_app_records_kept`

type BlobWork struct {
	RequestID int64
	BlobKey   string
}

type Store struct {
	pool *pgxpool.Pool
}

func New(pool *pgxpool.Pool) *Store { return &Store{pool: pool} }

func HashExternalID(externalID string) [sha256.Size]byte {
	return sha256.Sum256([]byte(externalID))
}

func RequestedByUser(id int64) string { return "user:" + strconv.FormatInt(id, 10) }

func RequestedByAPIKey(id int64) string { return "api_key:" + strconv.FormatInt(id, 10) }

// CreateOrGetTx creates a pending request, or returns the existing non-done
// request for the same identity. The caller owns the transaction.
func (s *Store) CreateOrGetTx(ctx context.Context, tx pgx.Tx, siteID int32, profileID int64, externalID, requestedBy string) (Request, error) {
	hash := HashExternalID(externalID)
	appID, appHash, err := linkedApp(ctx, tx, siteID, externalID)
	if err != nil {
		return Request{}, err
	}
	return scanRequest(tx.QueryRow(ctx, `
		insert into profile_erasure_requests(site_id,profile_id,external_hash,requested_by,linked_app_id,linked_app_hash)
		values ($1,$2,$3,$4,$5,$6)
		on conflict (site_id,external_hash) where status <> 'done'
		do update set
			-- The profile row can have been deleted and created again since.
			profile_id=excluded.profile_id,
			linked_app_id=coalesce(profile_erasure_requests.linked_app_id,excluded.linked_app_id),
			linked_app_hash=case when profile_erasure_requests.linked_app_id is null then excluded.linked_app_hash
				else profile_erasure_requests.linked_app_hash end,
			status=case when profile_erasure_requests.status='failed' then 'pending' else profile_erasure_requests.status end,
			attempts=case when profile_erasure_requests.status='failed' then 0 else profile_erasure_requests.attempts end,
			last_error=case when profile_erasure_requests.status='failed' then null else profile_erasure_requests.last_error end,
			settle_after=case when profile_erasure_requests.status in ('failed','pending') then null else profile_erasure_requests.settle_after end,
			updated_at=case when profile_erasure_requests.status='failed' then now() else profile_erasure_requests.updated_at end
		returning `+requestColumns,
		siteID, profileID, hash[:], requestedBy, appID, appHash))
}

func (s *Store) Get(ctx context.Context, id int64) (Request, error) {
	request, err := scanRequest(s.pool.QueryRow(ctx, `
		select `+requestColumns+`
		from profile_erasure_requests where id=$1`, id))
	return request, notFound(err)
}

func (s *Store) GetForSite(ctx context.Context, id int64, siteID int32) (Request, error) {
	request, err := scanRequest(s.pool.QueryRow(ctx, `
		select `+requestColumns+`
		from profile_erasure_requests where id=$1 and site_id=$2`, id, siteID))
	return request, notFound(err)
}

// closeAgainSQL puts the closed days of the visits of the requests $1 on the list of days to
// close again. A visit can go on after midnight, and its day can come from an earlier time zone.
const closeAgainSQL = `
	insert into dirty_day(site_id,day,reason)
	select distinct r.site_id, closed.day, 'profile_erasure'
	from profile_erasure_requests r join day_close closed on closed.site_id=r.site_id
	where r.id=any($1) and closed.status='done' and closed.detail_removed_at is null and exists (
		select 1 from profile_erasure_sessions affected
		where affected.request_id=r.id
		  and closed.day between affected.local_day-1 and affected.local_day+1
	)
	order by 1,2
	on conflict (site_id,day) do update set reason=excluded.reason
	returning day`

// Claim atomically marks pending work as running and returns claimable work.
// A running request becomes claimable after ten minutes so a crashed worker
// cannot strand it. Failed attempts use settle_after as their retry deadline.
//
// A request that fails for good, here or in MarkFailure, can have deleted some of its visits,
// so their days are closed again in any case.
func (s *Store) Claim(ctx context.Context, limit int) ([]Request, error) {
	if limit <= 0 {
		return []Request{}, nil
	}
	requests := make([]Request, 0)
	err := pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
		with candidates as (
			select id,(
				(status='running' and updated_at <= now()-interval '10 minutes')
				or (status='settling' and settle_after is null and updated_at <= now()-interval '10 minutes')
			) as reclaimed
			from profile_erasure_requests
			where (status='pending' and (settle_after is null or settle_after <= now()))
			   or (status='running' and updated_at <= now()-interval '10 minutes')
			   or (status='settling' and (
			       (settle_after is not null and settle_after <= now())
			       or (settle_after is null and updated_at <= now()-interval '10 minutes')
			   ))
			order by created_at,id
			for update skip locked
			limit $1
		)
		update profile_erasure_requests r
		set status=case
		        when c.reclaimed and r.attempts+1 >= $2 then 'failed'
		        when r.status='pending' then 'running'
		        else r.status
		    end,
		    attempts=r.attempts+case when c.reclaimed then 1 else 0 end,
		    last_error=case when c.reclaimed and r.attempts+1 >= $2 then '`+leaseExpired+`' else r.last_error end,
		    settle_after=case
		        when c.reclaimed and r.attempts+1 >= $2 then null
		        when r.status in ('pending','settling') then null
		        else r.settle_after
		    end,
		    updated_at=now()
		from candidates c
		where r.id=c.id
		returning `+prefixed("r", requestColumns), limit, maxAttempts)
		if err != nil {
			return err
		}
		defer rows.Close()
		var failed []int64
		for rows.Next() {
			request, err := scanRequest(rows)
			if err != nil {
				return err
			}
			requests = append(requests, request)
			if request.Status == StatusFailed {
				failed = append(failed, request.ID)
			}
		}
		if err := rows.Err(); err != nil || failed == nil {
			return err
		}
		return closeAgain(ctx, tx, failed...)
	})
	if err != nil {
		return nil, err
	}
	return requests, nil
}

func closeAgain(ctx context.Context, tx pgx.Tx, requests ...int64) error {
	if _, err := tx.Exec(ctx, closeAgainSQL, requests); err != nil {
		return fmt.Errorf("mark the days of a failed profile erasure dirty: %w", err)
	}
	return nil
}

// Heartbeat extends the lease for a claimed request after a committed batch.
func (s *Store) Heartbeat(ctx context.Context, id int64) error {
	tag, err := s.pool.Exec(ctx, `
		update profile_erasure_requests set updated_at=now()
		where id=$1 and status in ('running','settling')`, id)
	return changed(tag.RowsAffected(), err)
}

// Progress is a Heartbeat after rows were changed or a file was deleted. It also
// starts the count of failed attempts again: only a request that gets nowhere
// fails for good, not one that has much to delete and is interrupted often.
func (s *Store) Progress(ctx context.Context, id int64) error {
	tag, err := s.pool.Exec(ctx, `
		update profile_erasure_requests set updated_at=now(),attempts=0
		where id=$1 and status in ('running','settling')`, id)
	return changed(tag.RowsAffected(), err)
}

// NeedAttention counts the requests that failed for good or are not finished
// after a day. A request that makes progress between failures, or waits for a storage,
// never fails for good.
func (s *Store) NeedAttention(ctx context.Context) (int64, error) {
	return needAttention(ctx, s.pool, "profile_erasure_requests")
}

func needAttention(ctx context.Context, pool *pgxpool.Pool, table string) (count int64, err error) {
	err = pool.QueryRow(ctx, `select count(*) from `+table+`
		where status='failed' or (status<>'done' and created_at < now()-interval '24 hours')`).Scan(&count)
	return count, err
}

func (s *Store) MarkSettling(ctx context.Context, id int64, settleAfter time.Time) error {
	tag, err := s.pool.Exec(ctx, `
		update profile_erasure_requests
		set status='settling',settle_after=$2,last_error=null,updated_at=now()
		where id=$1 and status in ('running','settling')`, id, settleAfter)
	return changed(tag.RowsAffected(), err)
}

func (s *Store) MarkDone(ctx context.Context, id int64) error {
	tag, err := s.pool.Exec(ctx, `
		update profile_erasure_requests
		set status='done',settle_after=null,last_error=null,updated_at=now(),completed_at=now()
		where id=$1 and status <> 'done'`, id)
	return changed(tag.RowsAffected(), err)
}

// MarkFailure records a failed attempt. Non-terminal failures return to the
// pending queue after exponential backoff from five seconds to ten minutes.
// People see the text of cause.
func (s *Store) MarkFailure(ctx context.Context, id int64, cause error) error {
	message := "unknown error"
	if cause != nil {
		message = cause.Error()
	}
	return pgx.BeginFunc(ctx, s.pool, func(tx pgx.Tx) error {
		var status Status
		err := tx.QueryRow(ctx, `
		update profile_erasure_requests
		set attempts=attempts+1,
		    status=case when attempts+1 >= $3 then 'failed' else 'pending' end,
		    last_error=$2,
		    settle_after=case when attempts+1 >= $3 then null else
		      now() + least(600::double precision,5*power(2,attempts)) * interval '1 second' end,
		    updated_at=now()
		where id=$1 and status in ('pending','running','settling')
		returning status`, id, message, maxAttempts).Scan(&status)
		if errors.Is(err, pgx.ErrNoRows) {
			return changed(0, nil)
		}
		if err != nil || status != StatusFailed {
			return err
		}
		return closeAgain(ctx, tx, id)
	})
}

// MarkWaiting records an attempt that ended at the storage of the recordings. The request
// never fails for that: a storage can be away for days, and then it comes back.
func (s *Store) MarkWaiting(ctx context.Context, id int64, cause string) error {
	tag, err := s.pool.Exec(ctx, `
		update profile_erasure_requests
		set attempts=least(attempts+1,$3),
		    status='pending',
		    last_error=$2,
		    settle_after=now() + least(3600::double precision,5*power(2,least(attempts,$3))) * interval '1 second',
		    updated_at=now()
		where id=$1 and status in ('pending','running','settling')`, id, cause, waitingAttempts)
	return changed(tag.RowsAffected(), err)
}

// RetryTx has a failed request start again. The caller owns the transaction.
func (s *Store) RetryTx(ctx context.Context, tx pgx.Tx, id int64) error {
	tag, err := tx.Exec(ctx, `
		update profile_erasure_requests
		set status='pending',attempts=0,last_error=null,settle_after=null,
		    completed_at=null,updated_at=now()
		where id=$1 and status='failed'`, id)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 0 {
		var exists bool
		if scanErr := tx.QueryRow(ctx, `select exists(select 1 from profile_erasure_requests where id=$1)`, id).Scan(&exists); scanErr != nil {
			return scanErr
		}
		if exists {
			return ErrInvalidState
		}
		return ErrNotFound
	}
	return nil
}

// blobPauses are the times between the deletions of a file. A server can still have a
// part of a recording on its own disk: it uploads it 30 minutes after the last one, or
// when it stops, and adds no entry to the index then. A server that was off uploads it
// when it runs again, so the last look is as late as the visits are listed.
var blobPauses = []time.Duration{time.Hour, 23 * time.Hour, deletedvisits.Kept - 24*time.Hour}

// blobRetryAfter is how long a file waits that could not be deleted, so that the
// others get their turn first.
const blobRetryAfter = 15 * time.Minute

// blobInUseAfter is how long a file waits that the index names for someone else.
const blobInUseAfter = 24 * time.Hour

// RecordBlobsTx lists files that are to be deleted. One that was deleted before starts
// again: a recording that went on has stored it anew.
func (s *Store) RecordBlobsTx(ctx context.Context, tx pgx.Tx, requestID int64, blobKeys []string) error {
	for _, blobKey := range blobKeys {
		if blobKey == "" {
			return errors.New("profile erasure blob key is empty")
		}
		if _, err := tx.Exec(ctx, `
			insert into profile_erasure_blobs(request_id,blob_key)
			values ($1,$2) on conflict (request_id,blob_key) do update set deleted_at=null,deletions=0,next_at=now()`, requestID, blobKey); err != nil {
			return err
		}
	}
	return nil
}

// PendingBlobs returns the files of a request that were to be deleted at this time. Those
// that wait longest come first.
func (s *Store) PendingBlobs(ctx context.Context, requestID int64, at time.Time, limit int) ([]BlobWork, error) {
	if limit <= 0 {
		return []BlobWork{}, nil
	}
	rows, err := s.pool.Query(ctx, `
		select request_id,blob_key
		from profile_erasure_blobs
		where request_id=$1 and deleted_at is null and next_at<=$2
		order by next_at,blob_key limit $3`, requestID, at, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (BlobWork, error) {
		var blob BlobWork
		return blob, row.Scan(&blob.RequestID, &blob.BlobKey)
	})
}

// pendingOfDone is PendingBlobs for all finished requests. The files that wait longest
// come first.
func (s *Store) pendingOfDone(ctx context.Context, limit int) ([]listedRecording, error) {
	rows, err := s.pool.Query(ctx, `
		select b.request_id,b.blob_key,r.site_id,r.profile_id from profile_erasure_blobs b
		join profile_erasure_requests r on r.id=b.request_id and r.status='done'
		where b.deleted_at is null and b.next_at<=now()
		order by b.next_at,b.request_id,b.blob_key limit $1`, limit)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowToStructByPos[listedRecording])
}

// MarkBlobDeleted plans the next deletion of the file, see blobPauses, or completes it
// after the last one.
func (s *Store) MarkBlobDeleted(ctx context.Context, requestID int64, blobKey string) error {
	pauses := make([]int64, len(blobPauses))
	for i, pause := range blobPauses {
		pauses[i] = int64(pause / time.Second)
	}
	tag, err := s.pool.Exec(ctx, `
		update profile_erasure_blobs set deletions=deletions+1,
			next_at=now()+coalesce(($3::bigint[])[deletions+1],0)*interval '1 second',
			deleted_at=case when deletions>=cardinality($3::bigint[]) then now() end
		where request_id=$1 and blob_key=$2 and deleted_at is null`, requestID, blobKey, pauses)
	return changed(tag.RowsAffected(), err)
}

// postponeBlob has a file that was not deleted wait behind the others.
func (s *Store) postponeBlob(ctx context.Context, requestID int64, blobKey string, wait time.Duration) error {
	_, err := s.pool.Exec(ctx, `
		update profile_erasure_blobs set next_at=now()+$3::bigint*interval '1 second'
		where request_id=$1 and blob_key=$2 and deleted_at is null`, requestID, blobKey, int64(wait/time.Second))
	return err
}

type scanner interface {
	Scan(...any) error
}

func scanRequest(row scanner) (Request, error) {
	var request Request
	var hash []byte
	err := row.Scan(&request.ID, &request.SiteID, &request.ProfileID, &hash, &request.Status,
		&request.Attempts, &request.LastError, &request.RequestedBy, &request.SettleAfter,
		&request.CreatedAt, &request.UpdatedAt, &request.CompletedAt,
		&request.CustomEventsKept, &request.SharedSessionsKept,
		&request.LinkedAppID, &request.LinkedAppHash, &request.LinkedAppEventsAnonymized, &request.LinkedAppRecordsKept)
	if err != nil {
		return Request{}, err
	}
	if len(hash) != sha256.Size {
		return Request{}, fmt.Errorf("profile erasure request %d has %d-byte external hash", request.ID, len(hash))
	}
	copy(request.ExternalHash[:], hash)
	return request, nil
}

func notFound(err error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return ErrNotFound
	}
	return err
}

func changed(rows int64, err error) error {
	if err != nil {
		return err
	}
	if rows == 0 {
		return ErrNotFound
	}
	return nil
}
