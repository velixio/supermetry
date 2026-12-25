package replay

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// Before version 0.2.0 a recording got another entry when the server started again during
// the visit, so it was listed several times. The retention merges these entries.

// mergesPerRun is how many recordings one run of the retention merges at most.
var mergesPerRun = 500

// merger merges the entries of recordings, for all projects of one run.
type merger struct {
	pool       *pgxpool.Pool
	idleBefore time.Time // a recording with a later part may still go on
	left       int
}

// newMerger returns a merger that does nothing while files may still be moved to another
// storage: the move looks at the entries too.
func newMerger(pool *pgxpool.Pool, store BlobStore, now time.Time) *merger {
	m := &merger{pool: pool, idleBefore: now.Add(-replayRetentionIdleTimeout), left: mergesPerRun}
	if moving, ok := store.(*MovingStore); ok && !moving.over.Load() {
		m.left = 0
	}
	return m
}

// merge merges the entries of one project that are about the same file. rows are sorted by
// day and start, and so is what it returns. After an error the entries stay as they are.
func (m *merger) merge(ctx context.Context, siteID int32, rows []retainedReplay) ([]retainedReplay, error) {
	first := make(map[string]int, len(rows))
	doubles, left, person := map[string]bool{}, map[string]bool{}, map[string]int64{}
	var files []string // in the order of rows
	for i, row := range rows {
		if _, ok := first[row.blobKey]; !ok {
			first[row.blobKey] = i
		} else if !doubles[row.blobKey] {
			doubles[row.blobKey] = true
			files = append(files, row.blobKey)
		}
		// Those that mergeOne would leave as they are take no place of the others.
		if row.lastSeen.After(m.idleBefore) {
			left[row.blobKey] = true
		}
		if row.profileID != nil {
			if other, ok := person[row.blobKey]; ok && other != *row.profileID {
				left[row.blobKey] = true
			}
			person[row.blobKey] = *row.profileID
		}
	}
	files = slices.DeleteFunc(files, func(file string) bool { return left[file] })
	merged := map[string]bool{}
	var failed []error
	for _, file := range files {
		if m.left <= 0 || ctx.Err() != nil {
			break
		}
		m.left--
		row := rows[first[file]]
		entry, ok, err := m.mergeOne(ctx, siteID, row)
		if err != nil {
			failed = append(failed, fmt.Errorf("merge the entries of a recording for site %d: %w", siteID, err))
			if len(failed) == 3 {
				break
			}
			continue
		}
		if ok {
			merged[file] = true
			rows[first[file]] = entry
		}
	}
	if len(merged) > 0 {
		kept := rows[:0]
		for i, row := range rows {
			if !merged[row.blobKey] || first[row.blobKey] == i {
				kept = append(kept, row)
			}
		}
		rows = kept
	}
	return rows, errors.Join(failed...)
}

// mergeOne adds the later entries of a file to its first one and deletes them. It never
// makes an entry, so a deletion at the same time stays complete.
func (m *merger) mergeOne(ctx context.Context, siteID int32, of retainedReplay) (entry retainedReplay, ok bool, err error) {
	err = pgx.BeginFunc(ctx, m.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `set local lock_timeout = '2s'`); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `
			select started_at, last_seen_at, bytes, pages, trigger, profile_id
			from replay_sessions where site_id=$1 and session_id=$2 and blob_key=$3
			order by started_at for update`, siteID, of.sessionID, of.blobKey)
		if err != nil {
			return err
		}
		var later []time.Time
		var pages, nextPages int64
		var trigger, nextTrigger *string
		var next retainedReplay
		entry = retainedReplay{sessionID: of.sessionID, day: of.day, blobKey: of.blobKey}
		apart := false // the entries are about different people
		if _, err := pgx.ForEachRow(rows, []any{&next.startedAt, &next.lastSeen, &next.bytes, &nextPages, &nextTrigger, &next.profileID}, func() error {
			if entry.startedAt.IsZero() {
				entry.startedAt = next.startedAt
			} else {
				later = append(later, next.startedAt)
			}
			if next.lastSeen.After(entry.lastSeen) {
				entry.lastSeen = next.lastSeen
			}
			entry.bytes += next.bytes
			pages += nextPages
			if nextTrigger != nil {
				value := *nextTrigger
				trigger = &value
			}
			if next.profileID != nil {
				value := *next.profileID
				apart = apart || entry.profileID != nil && *entry.profileID != value
				entry.profileID = &value
			}
			return nil
		}); err != nil {
			return err
		}
		if len(later) == 0 || apart || entry.lastSeen.After(m.idleBefore) {
			return nil
		}
		if _, err := tx.Exec(ctx, `delete from replay_sessions where site_id=$1 and session_id=$2 and blob_key=$3 and started_at=any($4)`,
			siteID, of.sessionID, of.blobKey, later); err != nil {
			return err
		}
		if _, err := tx.Exec(ctx, `
			update replay_sessions set last_seen_at=$4, bytes=$5, pages=$6, trigger=$7, profile_id=$8
			where site_id=$1 and session_id=$2 and started_at=$3`,
			siteID, of.sessionID, entry.startedAt, entry.lastSeen, entry.bytes, pages, trigger, entry.profileID); err != nil {
			return err
		}
		ok = true
		return nil
	})
	return entry, ok && err == nil, err
}
