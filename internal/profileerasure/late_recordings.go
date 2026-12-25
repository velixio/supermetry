package profileerasure

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"supermetry/internal/deletedvisits"
	"supermetry/internal/replay"
	"supermetry/internal/scheduler"
)

const (
	lateRecordingsEvery = 5 * time.Minute
	// lateRecordingBatch is how many recordings one statement takes out of the index.
	lateRecordingBatch = 1000
	// recordingFailures in a row mean that the storage does not work.
	recordingFailures = 5
)

// LateRecordingsJob deletes recordings that are stored after the deletion of their
// profile has ended. A server without the database goes on with the visits that it has
// in memory, and adds the recordings to the index when the database is back.
func (w *Worker) LateRecordingsJob() scheduler.Job {
	return scheduler.Job{Name: "late-recordings", Every: lateRecordingsEvery, RunOnStart: true, Run: func(ctx context.Context) error {
		if err := w.deleteLateRecordings(ctx); err != nil {
			return scheduler.Again(lateRecordingsEvery, err)
		}
		return nil
	}}
}

func (w *Worker) deleteLateRecordings(ctx context.Context) error {
	for more := true; more; {
		var err error
		if more, err = w.listLateRecordings(ctx); err != nil {
			return err
		}
	}
	return w.deleteListedFiles(ctx)
}

// listLateRecordings takes recordings of the visits of finished deletions out of the
// index and lists their files, in one step: no file is without both. It looks at the
// deletions whose visits are still listed, see deletedvisits.Kept. In a visit of two
// people, a recording that names the other one stays. None does today, see
// coveredReplaySQL.
func (w *Worker) listLateRecordings(ctx context.Context) (more bool, err error) {
	tag, err := w.pool.Exec(ctx, `
		with late as materialized (
			select r.id as request_id, p.site_id, p.started_at, p.session_id, p.blob_key
			from profile_erasure_requests r
			join profile_erasure_sessions k on k.request_id=r.id
			join replay_sessions p on p.site_id=r.site_id and p.session_id=k.session_id
				and p.started_at between k.first_ts-interval '1 day' and k.last_ts+interval '1 day'
				and (p.profile_id is null or p.profile_id=r.profile_id)
			where r.status='done' and r.completed_at > now()-$2::bigint*interval '1 second'
			limit $1
		), listed as (
			insert into profile_erasure_blobs(request_id,blob_key)
			select distinct request_id,blob_key from late order by 1,2
			on conflict (request_id,blob_key) do update set deleted_at=null,deletions=0,next_at=now()
		)
		delete from replay_sessions p using late
		where p.site_id=late.site_id and p.started_at=late.started_at and p.session_id=late.session_id`, lateRecordingBatch, int64(deletedvisits.Kept/time.Second))
	if err != nil {
		return false, fmt.Errorf("list late recordings: %w", err)
	}
	return tag.RowsAffected() > 0, nil
}

// deleteListedFiles deletes the listed files of finished deletions that are due. One that
// cannot be deleted stays listed and waits behind the others, also in the next run. So
// does one that the index names for someone else by now, without an error.
func (w *Worker) deleteListedFiles(ctx context.Context) (err error) {
	var failed error
	deleted := 0
	var refused refusals
	files := replay.NewDeletions(w.blobs)
	last := lastOfOld{wait: blobRetryAfter}
	defer func() {
		if deleted > 0 {
			slog.InfoContext(ctx, "recordings of finished requests deleted", "files", deleted)
		}
	}()
	defer func() {
		if postponeErr := last.postpone(ctx, w.store); postponeErr != nil {
			err = errors.Join(postponeErr, err)
		}
	}()
	for {
		batch, err := w.store.pendingOfDone(ctx, lateRecordingBatch)
		if err != nil {
			return fmt.Errorf("load late recordings: %w", err)
		}
		if len(batch) == 0 {
			return failed
		}
		if w.blobs == nil {
			return errNoBlobStore
		}
		for _, file := range batch {
			removed, freed, err := w.deleteAgain(ctx, files, file)
			if err != nil {
				if ctx.Err() != nil {
					return ctx.Err()
				}
				failed = fmt.Errorf("delete a late recording: %w", err)
				if err := w.store.postponeBlob(ctx, file.RequestID, file.Key, blobRetryAfter); err != nil {
					return fmt.Errorf("postpone a late recording: %w", err)
				}
				last.failed(file.RequestID, file.Key, err)
				if refused.over(err) {
					return failed
				}
				continue
			}
			if removed {
				err = w.store.MarkBlobDeleted(ctx, file.RequestID, file.Key)
			} else {
				err = w.store.postponeBlob(ctx, file.RequestID, file.Key, blobInUseAfter)
			}
			if err != nil {
				return fmt.Errorf("complete a late recording: %w", err)
			}
			refused.over(nil)
			if freed > 0 {
				deleted++
			}
		}
	}
}
