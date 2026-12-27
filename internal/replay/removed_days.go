package replay

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// savedGoToo decides whether the recordings that somebody has saved are deleted together with
// the single visits of their day. They show the same details of a visitor as the others.
const savedGoToo = true

// ErrRecordingStorage says that a storage of the recordings keeps them from being deleted.
var ErrRecordingStorage = errors.New("the storage of the recordings does not delete")

const (
	listRecordings = `select r.session_id, r.started_at, r.blob_key from replay_sessions r where r.site_id=$1
  and ($3 or not exists (select 1 from replay_saved s where s.site_id=r.site_id and s.session_id=r.session_id)) and `

	// dayRecordingsSQL selects the recordings of the visits of day $2. A visit can go on after
	// midnight, and its recording can begin then: the day of the visit decides. The number of
	// a visit can come again much later.
	dayRecordingsSQL = listRecordings + `r.started_at >= ($2::date-2)::timestamp at time zone 'UTC' and r.started_at < ($2::date+4)::timestamp at time zone 'UTC'
  and r.session_id in (select v.session_id from sessions_closed v where v.site_id=$1 and v.day=$2)
limit $4`

	// lateRecordingsSQL selects those of day $2 without a visit. The visit of a recording that
	// began after midnight can be on the day before. Any visit that is there keeps it: only a
	// day that is finished has none, and its own rows are deleted first.
	lateRecordingsSQL = listRecordings + `r.started_at >= ($2::date-2)::timestamp at time zone 'UTC' and r.started_at < ($2::date+4)::timestamp at time zone 'UTC' and r.day = $2::date
  and not exists (
    select 1 from sessions_closed v
    where v.site_id=r.site_id and v.day between r.day-2 and r.day+2 and v.session_id=r.session_id)
limit $4`

	recordingsBatch = 100
)

// DeleteDayRecordings deletes the recordings of a day whose single visits are being removed,
// and returns how many. It has to end without an error before the visits are deleted: only
// they tell which recordings belong to a person. What a storage used before still has is
// noted by its name. An error of proceed, which is asked before each batch, ends it.
func DeleteDayRecordings(ctx context.Context, pool *pgxpool.Pool, store BlobStore, siteID int32, day time.Time, proceed func(context.Context) error) (int, error) {
	return deleteListed(ctx, pool, store, siteID, dayRecordingsSQL, day, proceed)
}

// DeleteLateRecordings deletes the recordings of a day whose single visits are all gone: a part
// was stored late and brought an entry back.
func DeleteLateRecordings(ctx context.Context, pool *pgxpool.Pool, store BlobStore, siteID int32, day time.Time, proceed func(context.Context) error) (int, error) {
	return deleteListed(ctx, pool, store, siteID, lateRecordingsSQL, day, proceed)
}

// FindRecordings says whether a day has recordings of its visits, or without a visit.
func FindRecordings(ctx context.Context, pool *pgxpool.Pool, siteID int32, day time.Time) (found bool, err error) {
	for _, sql := range []string{dayRecordingsSQL, lateRecordingsSQL} {
		if err := pool.QueryRow(ctx, `select exists (`+sql+`)`, siteID, day.Format(time.DateOnly), savedGoToo, 1).Scan(&found); err != nil || found {
			return found, err
		}
	}
	return false, nil
}

// deleteListed can stop anywhere: an entry goes after its file, and a file that is gone is no
// error.
func deleteListed(ctx context.Context, pool *pgxpool.Pool, store BlobStore, siteID int32, sql string, day time.Time, proceed func(context.Context) error) (deleted int, err error) {
	store = InUse(store)
	files := NewDeletions(store)
	for {
		if err := proceed(ctx); err != nil {
			return deleted, err
		}
		rows, err := pool.Query(ctx, sql, siteID, day.Format(time.DateOnly), savedGoToo, recordingsBatch)
		if err != nil {
			return deleted, fmt.Errorf("list recordings to delete: %w", err)
		}
		type recording struct {
			SessionID int64
			StartedAt time.Time
			File      string
		}
		batch, err := pgx.CollectRows(rows, pgx.RowToStructByPos[recording])
		if err != nil {
			return deleted, fmt.Errorf("list recordings to delete: %w", err)
		}
		if len(batch) == 0 {
			return deleted, nil
		}
		if store == nil {
			return deleted, fmt.Errorf("%w: there is none", ErrRecordingStorage)
		}
		for _, r := range batch {
			_, oldErr, err := files.Delete(ctx, r.File)
			if err != nil {
				return deleted, fmt.Errorf("%w, for site %d: %w", ErrRecordingStorage, siteID, kindError{err})
			}
			noted := Opened(store)
			if oldErr != nil {
				noted = store // the old storage of a move, too
			}
			var version string
			if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
				if _, err := tx.Exec(ctx, `delete from replay_sessions where site_id=$1 and session_id=$2 and started_at=$3`, siteID, r.SessionID, r.StartedAt); err != nil {
					return err
				}
				if err := RecordDeletions(ctx, tx, noted, r.File); err != nil || oldErr == nil {
					return err
				}
				// A key outside the list and the move denotes the storage in use (roles.go).
				return tx.QueryRow(ctx, `insert into old_storage_deletions(storage,name) values ('in-use',$1)
					on conflict (storage,name) do update set tried_at=null returning xmin::text`, r.File).Scan(&version)
			}); errors.As(err, new(*OldStorageError)) {
				return deleted, fmt.Errorf("%w, for site %d: %w", ErrRecordingStorage, siteID, err)
			} else if err != nil {
				return deleted, fmt.Errorf("delete the index entry of a recording for site %d: %w", siteID, err)
			}
			if oldErr != nil {
				// Until the note was there, the move could copy the file again.
				if _, err := DeleteInUse(store).Delete(ctx, r.File); err != nil {
					return deleted, fmt.Errorf("%w, for site %d: %w", ErrRecordingStorage, siteID, kindError{err})
				}
				if _, err := pool.Exec(ctx, `delete from old_storage_deletions where storage='in-use' and name=$1 and xmin::text=$2`, r.File, version); err != nil {
					return deleted, fmt.Errorf("clear the recording deletion for site %d: %w", siteID, err)
				}
			}
			deleted++
		}
	}
}
