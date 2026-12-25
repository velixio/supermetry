package profileerasure

import (
	"context"
	"errors"
	"fmt"
	"path"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"supermetry/internal/replay"
)

const (
	recordingBatchSize = 100
	// deleteAgainTries is how often deleteAgain follows an upload that stores the recording again.
	deleteAgainTries = 3
)

var errNoBlobStore = storageError{error: errors.New("replay blob store is unavailable")}

// storageError is an error of the storage of the recordings, see MarkWaiting.
type storageError struct {
	error
	// onlyOld: the storage in use has deleted the file, but the one before a move has not.
	onlyOld bool
}

func (e storageError) Unwrap() error { return e.error }

// deleteFile returns nil only if no storage has the file any more. Its own errors are a
// storageError, but not the end of ctx.
func deleteFile(ctx context.Context, files *replay.Deletions, key string) (freed int64, err error) {
	freed, oldErr, err := files.Delete(ctx, key)
	if oldErr == nil && err == nil {
		return freed, nil
	}
	if ctx.Err() != nil {
		return freed, ctx.Err()
	}
	return freed, storageError{
		error:   fmt.Errorf("delete replay blob: %w", replay.KindError(errors.Join(oldErr, err))),
		onlyOld: err == nil,
	}
}

// refusals counts the errors of the storage in use. Those of the old one do not count: after
// the first, it is not asked again, and the others are still deleted in the storage in use.
type refusals int

// over tells after each file whether to stop.
func (r *refusals) over(err error) bool {
	var refused storageError
	if err == nil || errors.As(err, &refused) && refused.onlyOld {
		*r = 0
		return false
	}
	*r++
	return *r >= recordingFailures
}

// listedRecording is an entry of profile_erasure_blobs with its request.
type listedRecording struct {
	RequestID int64
	Key       string
	SiteID    int32
	ProfileID int64
}

// coveredReplaySQL tells whether the replay row r belongs to request $3 about
// profile $2 of site $1. A row that names someone else does not, also if it is of a
// visit of both. But recordings are stored without a profile today, so each recording of
// a deleted visit goes as a whole, with the part of another person, as the guide says.
const coveredReplaySQL = `coalesce(r.profile_id=$2, exists (
	select 1 from profile_erasure_sessions k where k.request_id=$3 and k.session_id=r.session_id
	and r.started_at between k.first_ts-interval '1 day' and k.last_ts+interval '1 day'))`

// deleteAgain deletes a recording once more: its index rows, then the file. An
// upload can have written the file again after its first deletion. It stores the
// index row after the file, so a row that appears meanwhile means that the file
// may be new, and the deletion starts again. While the index names the file for
// someone else, the file stays. The entry stays in any case.
func (w *Worker) deleteAgain(ctx context.Context, files *replay.Deletions, recording listedRecording) (removed bool, freed int64, err error) {
	if w.blobs == nil {
		return false, 0, errNoBlobStore
	}
	// The index has no key for the file name, but the name ends with the session.
	named, args := `r.site_id=$1 and r.blob_key=$4`, []any{recording.SiteID, recording.ProfileID, recording.RequestID, recording.Key}
	if session, parseErr := strconv.ParseInt(strings.TrimSuffix(path.Base(recording.Key), ".gz"), 10, 64); parseErr == nil {
		named, args = named+` and r.session_id=$5`, append(args, session)
	}
	for range deleteAgainTries {
		if _, err := w.pool.Exec(ctx, `delete from replay_sessions r where `+named+` and `+coveredReplaySQL, args...); err != nil {
			return false, freed, fmt.Errorf("delete replay index again: %w", err)
		}
		var foreign bool
		if err := w.pool.QueryRow(ctx, `select exists(select 1 from replay_sessions r where `+named+` and not `+coveredReplaySQL+`)`, args...).Scan(&foreign); err != nil {
			return false, freed, fmt.Errorf("check replay blob: %w", err)
		}
		if foreign {
			return false, freed, nil
		}
		bytes, err := deleteFile(ctx, files, recording.Key)
		freed += bytes
		if err != nil {
			return false, freed, err
		}
		// $2 and $3 are used here only so that every query takes the same arguments.
		var stored bool
		if err := w.pool.QueryRow(ctx, `select exists(select 1 from replay_sessions r where `+named+` and $2::bigint is not null and $3::bigint is not null)`, args...).Scan(&stored); err != nil {
			return false, freed, fmt.Errorf("check replay blob: %w", err)
		}
		if !stored {
			return true, freed, nil
		}
	}
	return false, freed, errors.New("delete replay blob again: it is still being stored")
}

// deleteRecordingsAgain is the last step before a request is done. It does not count as
// one of the later looks, see blobPauses; they also reach the files behind several that the
// storage does not delete. Only a file that was still there counts as progress: a request
// that fails again and again must reach its last attempt.
func (w *Worker) deleteRecordingsAgain(ctx context.Context, request Request) error {
	last := ""
	var failed error
	var refused refusals
	files := replay.NewDeletions(w.blobs)
	for {
		rows, err := w.pool.Query(ctx, `select blob_key from profile_erasure_blobs where request_id=$1 and blob_key>$2 order by blob_key limit $3`,
			request.ID, last, recordingBatchSize)
		if err != nil {
			return errors.Join(fmt.Errorf("load listed recordings: %w", err), failed)
		}
		batch, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return errors.Join(fmt.Errorf("load listed recordings: %w", err), failed)
		}
		if len(batch) == 0 {
			return failed
		}
		for _, key := range batch {
			_, freed, err := w.deleteAgain(ctx, files, listedRecording{RequestID: request.ID, Key: key, SiteID: request.SiteID, ProfileID: request.ProfileID})
			if _, away := err.(storageError); err != nil && !away {
				return errors.Join(err, failed)
			}
			if err != nil {
				failed = firstStorageError(failed, err)
			}
			if refused.over(err) {
				return failed
			}
			if err := w.keepAlive(request.ID)(ctx, freed > 0); err != nil {
				return errors.Join(err, failed)
			}
			last = key
		}
	}
}
