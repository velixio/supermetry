package replay

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/config"
	"supermetry/internal/scheduler"
	"supermetry/internal/sites"
)

const (
	// orphanExtraDays is how many days a recording file without an entry is kept beyond
	// the retention period of its project, counted from its last write and from the day in
	// its name. A missing entry alone is no reason to delete: after the restore of an older
	// backup the files are newer than the entries. But the retention would have deleted
	// what is that old.
	orphanExtraDays = 7
	// orphanSecondLook is the time between finding the files and deleting them. After an
	// outage it gives the servers time to store the entries that waited.
	orphanSecondLook = 15 * time.Minute
	// orphanNextRound is the pause before the next files, if there were too many for one round.
	orphanNextRound = time.Minute
	// orphanRetry is the pause after an error; a run lists all recordings.
	orphanRetry = time.Hour
	// maxOrphans is about how many files one round deletes at most.
	maxOrphans = 10_000
	// orphanLookup is how many files one query asks for.
	orphanLookup = 500
	// orphanRoundLimit is how long one round deletes at most.
	orphanRoundLimit = 10 * time.Minute
)

// OrphanCleaner deletes recording files that have no entry in replay_sessions. The
// retention works on the entries, so it never deletes these files, and they are
// missing in the quota.
type OrphanCleaner struct {
	pool    *pgxpool.Pool
	store   BlobStore
	env     config.ReplayEnv
	limit   time.Duration   // orphanRoundLimit
	found   []recordingFile // of the first look
	foundAt time.Time
	more    bool // the first look stopped at maxOrphans
}

// NewOrphanCleaner returns a cleaner whose Run is for one scheduler job.
func NewOrphanCleaner(pool *pgxpool.Pool, store BlobStore, env config.ReplayEnv) *OrphanCleaner {
	return &OrphanCleaner{pool: pool, store: store, env: env, limit: orphanRoundLimit}
}

type recordingFile struct {
	BlobInfo
	siteID    int32
	day       time.Time
	sessionID int64
}

// recordingFileOf reads the name of a recording file. Other files, such as those with
// the style sheets, are not ok.
func recordingFileOf(blob BlobInfo) (file recordingFile, ok bool) {
	parts := strings.Split(blob.Key, "/")
	if len(parts) != 4 {
		return recordingFile{}, false
	}
	siteID, siteErr := strconv.ParseInt(parts[1], 10, 32)
	day, dayErr := time.Parse(time.DateOnly, parts[2])
	sessionID, sessionErr := strconv.ParseInt(strings.TrimSuffix(parts[3], ".gz"), 10, 64)
	if siteErr != nil || dayErr != nil || sessionErr != nil || SessionKey(int32(siteID), day, sessionID) != blob.Key {
		return recordingFile{}, false
	}
	return recordingFile{BlobInfo: blob, siteID: int32(siteID), day: day, sessionID: sessionID}, true
}

// Run looks for the files, and in its next run deletes those that are still without
// an entry and unchanged. It does nothing while the storage may belong to another
// installation.
func (c *OrphanCleaner) Run(ctx context.Context, now time.Time) error {
	if own, err := ownStorage(ctx, c.pool, c.store, now); err != nil || !own {
		c.found, c.more = nil, false
		if err != nil {
			return scheduler.Again(orphanRetry, withoutPath(err))
		}
		return nil
	}
	if len(c.found) == 0 {
		found, more, err := c.find(ctx, now)
		if err != nil {
			return scheduler.Again(orphanRetry, withoutPath(err))
		}
		if len(found) == 0 {
			return nil
		}
		var bytes int64
		for _, file := range found {
			bytes += file.Size
		}
		slog.InfoContext(ctx, "recording files without an entry found; they are deleted if none appears", "files", len(found), "bytes", bytes, "more", more)
		c.found, c.foundAt, c.more = found, now, more
		return scheduler.Again(orphanSecondLook, nil)
	}
	if wait := c.foundAt.Add(orphanSecondLook).Sub(now); wait > 0 && wait <= orphanSecondLook {
		return scheduler.Again(wait, nil)
	}
	deleted, freed, stopped, err := c.remove(ctx, now)
	slog.InfoContext(ctx, "recording files without an entry deleted", "files", deleted, "kept", len(c.found)-deleted, "bytes", freed)
	more := (c.more || stopped) && deleted > 0
	c.found, c.more = nil, false
	switch {
	case err != nil:
		return scheduler.Again(orphanRetry, withoutPath(err))
	case more:
		return scheduler.Again(orphanNextRound, nil)
	}
	return nil
}

var errEnoughOrphans = errors.New("enough recording files found")

// find lists the files that are old enough and have no entry. It changes nothing.
func (c *OrphanCleaner) find(ctx context.Context, now time.Time) (found []recordingFile, more bool, err error) {
	periods, err := c.periods(ctx)
	if err != nil {
		return nil, false, err
	}
	var batch []recordingFile
	look := func() error {
		orphans, err := c.withoutEntry(ctx, batch)
		if err != nil {
			return err
		}
		batch = batch[:0]
		found = append(found, orphans...)
		if len(found) >= maxOrphans {
			return errEnoughOrphans
		}
		return nil
	}
	err = walkBlobs(ctx, c.store, "replay/", func(blob BlobInfo) error {
		file, ok := recordingFileOf(blob)
		if !ok || !oldEnough(file, periods, now) {
			return nil
		}
		if batch = append(batch, file); len(batch) < orphanLookup {
			return nil
		}
		return look()
	})
	if err == nil && len(batch) > 0 {
		err = look()
	}
	if errors.Is(err, errEnoughOrphans) {
		return found, true, nil
	}
	if err != nil {
		return nil, false, fmt.Errorf("find recording files without an entry: %w", err)
	}
	return found, false, nil
}

// oldEnough says whether the retention of the project would have deleted the file at
// least orphanExtraDays ago. It is false for a project without a known period, and for
// a storage that names no time.
func oldEnough(file recordingFile, periods map[int32]int, now time.Time) bool {
	days, ok := periods[file.siteID]
	if !ok || days <= 0 {
		return false
	}
	limit := now.AddDate(0, 0, -days-orphanExtraDays)
	return !file.Modified.IsZero() && file.Modified.Before(limit) && file.day.AddDate(0, 0, 1).Before(limit)
}

// remove deletes the found files that are unchanged, still old enough and still without
// an entry. stopped means that the time for one round was over.
func (c *OrphanCleaner) remove(ctx context.Context, now time.Time) (deleted int, freed int64, stopped bool, err error) {
	began := time.Now()
	periods, err := c.periods(ctx)
	if err != nil {
		return 0, 0, false, err
	}
	type folder struct {
		siteID int32
		day    time.Time
	}
	folders := map[folder]map[string]time.Time{}
	for _, file := range c.found {
		key := folder{file.siteID, file.day}
		if folders[key] == nil {
			folders[key] = map[string]time.Time{}
		}
		folders[key][file.Key] = file.Modified
	}
	looked := false
	for key, found := range folders {
		// Not before the first folder, so that each round gets on.
		if looked && time.Since(began) >= c.limit {
			return deleted, freed, true, nil
		}
		looked = true
		var files []recordingFile
		prefix := fmt.Sprintf("replay/%d/%s/", key.siteID, key.day.Format(time.DateOnly))
		err := walkBlobs(ctx, c.store, prefix, func(blob BlobInfo) error {
			modified, ok := found[blob.Key]
			if file, valid := recordingFileOf(blob); ok && valid && blob.Modified.Equal(modified) && oldEnough(file, periods, now) {
				files = append(files, file)
			}
			return nil
		})
		if err != nil {
			return deleted, freed, false, fmt.Errorf("list recording files again: %w", err)
		}
		for len(files) > 0 {
			batch := files[:min(orphanLookup, len(files))]
			files = files[len(batch):]
			orphans, err := c.withoutEntry(ctx, batch)
			if err != nil {
				return deleted, freed, false, err
			}
			for _, file := range orphans {
				bytes, err := c.store.Delete(ctx, file.Key)
				if err != nil {
					return deleted, freed, false, fmt.Errorf("delete a recording file without an entry: %w", err)
				}
				if bytes > 0 || file.Size == 0 { // otherwise something else deleted it meanwhile
					deleted++
					freed += bytes
				}
				if time.Since(began) >= c.limit {
					return deleted, freed, true, nil
				}
			}
		}
	}
	return deleted, freed, false, nil
}

// readCurrent reads from a database that also stores. While it only answers reads,
// entries wait that it does not show. The first statement changes nothing, and fails
// then; it is in the same transaction so that both ask the same server.
func (c *OrphanCleaner) readCurrent(ctx context.Context, read func(pgx.Tx) error) error {
	return pgx.BeginFunc(ctx, c.pool, func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `delete from replay_sessions where false`); err != nil {
			return fmt.Errorf("check that recording entries can be stored: %w", err)
		}
		return read(tx)
	})
}

// periods returns the days for which each project keeps recordings now. Projects whose
// setting cannot be read are missing, and so are deleted ones, which the retention
// leaves alone too until they are erased.
func (c *OrphanCleaner) periods(ctx context.Context) (map[int32]int, error) {
	periods := map[int32]int{}
	err := c.readCurrent(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
			select s.id, coalesce(s.settings->'replay', '{}'::jsonb), o.replay_retention_cap_days
			from sites s join orgs o on o.id = s.org_id where s.deleted_at is null`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var siteID int32
			var raw []byte
			var orgCap *int
			if err := rows.Scan(&siteID, &raw, &orgCap); err != nil {
				return err
			}
			input, err := sites.ParseReplaySiteInput(raw)
			if err != nil {
				slog.WarnContext(ctx, "recording files without an entry stay, because the replay settings of the project cannot be read", "site_id", siteID)
				continue
			}
			input.OrgRetentionCapDays = orgCap
			periods[siteID] = ResolveSite(c.env, input).RetentionDays.V
		}
		return rows.Err()
	})
	if err != nil {
		return nil, fmt.Errorf("load the retention periods of recordings: %w", err)
	}
	return periods, nil
}

// withoutEntry returns those of the files whose visit has no entry, on whatever day.
func (c *OrphanCleaner) withoutEntry(ctx context.Context, files []recordingFile) ([]recordingFile, error) {
	siteIDs, sessionIDs := make([]int32, len(files)), make([]int64, len(files))
	for i, file := range files {
		siteIDs[i], sessionIDs[i] = file.siteID, file.sessionID
	}
	var numbers []int64
	err := c.readCurrent(ctx, func(tx pgx.Tx) error {
		rows, err := tx.Query(ctx, `
			select f.n from unnest($1::int[], $2::bigint[]) with ordinality f(site_id, session_id, n)
			where not exists (select 1 from replay_sessions r where r.site_id = f.site_id and r.session_id = f.session_id)
			order by f.n`, siteIDs, sessionIDs)
		if err != nil {
			return err
		}
		numbers, err = pgx.CollectRows(rows, pgx.RowTo[int64])
		return err
	})
	if err != nil {
		return nil, fmt.Errorf("look up recording entries: %w", err)
	}
	orphans := make([]recordingFile, len(numbers))
	for i, n := range numbers {
		orphans[i] = files[n-1]
	}
	return orphans, nil
}

// withoutPath takes the name of the file out of an error of the storage, because it
// has the number of the visit and the scheduler logs the error.
func withoutPath(err error) error {
	var file *fs.PathError
	if errors.As(err, &file) {
		return fmt.Errorf("recording storage: %s: %w", file.Op, file.Err)
	}
	var request *url.Error
	if errors.As(err, &request) {
		var network *net.OpError
		switch {
		case errors.As(err, &network):
			return fmt.Errorf("recording storage: %w", network)
		case errors.Is(err, context.Canceled):
			return fmt.Errorf("recording storage: %w", context.Canceled)
		case errors.Is(err, context.DeadlineExceeded):
			return fmt.Errorf("recording storage: %w", context.DeadlineExceeded)
		}
		return errors.New("recording storage: a request failed")
	}
	return err
}

// walkBlobs visits the files one by one if the store can do that.
func walkBlobs(ctx context.Context, store BlobStore, prefix string, visit func(BlobInfo) error) error {
	if walker, ok := store.(BlobWalker); ok {
		return walker.Walk(ctx, prefix, visit)
	}
	blobs, err := store.List(ctx, prefix)
	if err != nil {
		return err
	}
	for _, blob := range blobs {
		if err := visit(blob); err != nil {
			return err
		}
	}
	return nil
}
