package profileerasure

import (
	"context"
	"errors"
	"fmt"
	"math"
	"time"

	"github.com/jackc/pgx/v5"

	"supermetry/internal/replay"
)

// deleteLeftRecordings deletes the recordings of all visits of the request in the storages
// that are left. Those can have files that no entry names any more, because what was left in
// place is not in the index of the server for ever; so the names come from the visits. A
// recording that the index names for someone else stays.
func (w *Worker) deleteLeftRecordings(ctx context.Context, request Request) error {
	files, err := replay.LeftOnly(ctx, w.blobs)
	if err != nil {
		return leftError(ctx, err)
	}
	if files == nil {
		return nil
	}
	var failed error
	type visit struct {
		SessionID int64
		Days      []time.Time
	}
	for last := int64(math.MinInt64); ; {
		rows, err := w.pool.Query(ctx, `
			select v.session_id, (select array_agg(distinct s.local_day+shift order by s.local_day+shift)
				from profile_erasure_sessions s, generate_series(-1,1) shift where s.request_id=$3 and s.session_id=v.session_id)
			from (select distinct session_id from profile_erasure_sessions where request_id=$3 and session_id>$4) v
			where not exists (select 1 from replay_sessions r where r.site_id=$1 and r.session_id=v.session_id and not `+coveredReplaySQL+`)
			order by v.session_id limit $5`, request.SiteID, request.ProfileID, request.ID, last, recordingBatchSize)
		if err != nil {
			return errors.Join(fmt.Errorf("load the visits of the recordings: %w", err), failed)
		}
		batch, err := pgx.CollectRows(rows, pgx.RowToStructByPos[visit])
		if err != nil {
			return errors.Join(fmt.Errorf("load the visits of the recordings: %w", err), failed)
		}
		for _, visit := range batch {
			var freed int64
			for _, day := range visit.Days {
				bytes, err := files.Delete(ctx, replay.SessionKey(request.SiteID, day, visit.SessionID))
				freed += bytes
				if err != nil {
					if ctx.Err() != nil {
						return ctx.Err()
					}
					failed = firstStorageError(failed, leftError(ctx, err))
				}
				if files.Over() {
					return failed
				}
			}
			if err := w.keepAlive(request.ID)(ctx, freed > 0); err != nil {
				return errors.Join(err, failed)
			}
			last = visit.SessionID
		}
		if len(batch) < recordingBatchSize {
			return failed
		}
	}
}

func leftError(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return ctx.Err()
	}
	return storageError{error: fmt.Errorf("delete replay blob: %w", replay.KindError(err)), onlyOld: true}
}
