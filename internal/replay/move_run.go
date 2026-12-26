package replay

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// reportEvery is how often a run tells the database how far it is.
const reportEvery = 2 * time.Second

// runReport keeps the moveRun of the checkpoint.
type runReport struct {
	conn       *pgxpool.Conn
	checkpoint *migrationCheckpoint
	// counting: the files are not those that the last whole run has left, so their number is
	// counted down. Otherwise the last one is right until the end of this run.
	counting bool
	last     []string // the others of the run before
	files    int64
	copied   int64
	refused  int64
	saved    time.Time
	rest     map[string]restingFile // what this run leaves in the old storage
	others   failedFiles            // those of rest that the new storage has with another content
}

type restingFile struct {
	size   int64
	copied bool
}

func newRunReport(conn *pgxpool.Conn, checkpoint *migrationCheckpoint, blobs []BlobInfo) *runReport {
	last := checkpoint.Run
	var named []string
	if last != nil {
		named = last.OtherNames
	}
	return &runReport{
		last: named,
		conn: conn, checkpoint: checkpoint, files: int64(len(blobs)), rest: map[string]restingFile{},
		counting: last == nil || last.Files != filesDigest(blobs),
	}
}

func (r *runReport) begin(ctx context.Context, failed *failedFiles) error {
	if !r.counting && !(r.checkpoint.Run.AllCopied && failed.count > 0) {
		return nil
	}
	return r.save(ctx, failed)
}

func namesOf(failed *failedFiles) []string {
	names, more := failed.shown()
	if more > 0 {
		names = append(names, "…")
	}
	return names
}

// file takes the outcome for one file.
func (r *runReport) file(ctx context.Context, blob BlobInfo, result moveResult, err error, failed *failedFiles) error {
	refused := errors.Is(err, errDeleteOld) && !inOtherPlace(err)
	if err == nil && result == blobOther {
		r.others.add(shownName(blob.Key), errOtherFile)
	}
	copied := refused || err == nil && (result == blobMoved || result == blobDeleted)
	if copied {
		r.copied++
	}
	if refused {
		r.refused++
	}
	if !copied || refused {
		r.rest[blob.Key] = restingFile{blob.Size, copied}
	}
	if !copied && r.checkpoint.Run.AllCopied || r.counting && time.Since(r.saved) >= reportEvery {
		return r.save(ctx, failed)
	}
	return nil
}

// save stores that not all files are copied yet.
func (r *runReport) save(ctx context.Context, failed *failedFiles) error {
	r.counting, r.saved = true, time.Now()
	r.checkpoint.Run = &moveRun{NotCopied: r.files - r.copied + failed.folders, Refused: r.refused, Failed: failed.count, Names: namesOf(failed), Others: r.others.count, OtherNames: namesOf(&r.others)}
	return saveMigrationCheckpoint(ctx, r.conn, *r.checkpoint)
}

// end is for a run that has tried every file. now is what the old storage has after it.
func (r *runReport) end(ctx context.Context, now []BlobInfo, listed bool, failed *failedFiles) error {
	run := &moveRun{NotCopied: failed.folders, Refused: r.refused, Failed: failed.count, Names: namesOf(failed), Others: r.others.count, OtherNames: namesOf(&r.others)}
	r.logOthers(ctx)
	same := listed
	seen := 0
	for _, blob := range now {
		rest, known := r.rest[blob.Key]
		if known {
			seen++
		}
		if !known || rest.size != blob.Size {
			same, rest.copied = false, false
		}
		if !rest.copied {
			run.NotCopied++
		}
	}
	if !listed {
		run.NotCopied = r.files - r.copied + failed.folders
	}
	if same = same && seen == len(r.rest); same {
		run.Files = filesDigest(now)
	}
	run.AllCopied = same && run.NotCopied == 0 && failed.count == 0
	r.checkpoint.Run = run
	return saveMigrationCheckpoint(ctx, r.conn, *r.checkpoint)
}

// logOthers names the files that the new storage has with another content, unless the run
// before has named the same ones.
func (r *runReport) logOthers(ctx context.Context) {
	if r.others.count == 0 || slices.Equal(r.last, namesOf(&r.others)) {
		return
	}
	slog.WarnContext(ctx, "files were not moved and stay in the old storage: the new one has files with the same names, but with another content. One of the two can be damaged",
		"files", r.others.count, "names", strings.Join(namesOf(&r.others), ", "))
}

func filesDigest(blobs []BlobInfo) string {
	lines := make([]string, 0, len(blobs))
	for _, blob := range blobs {
		lines = append(lines, fmt.Sprintf("%q %d\n", blob.Key, blob.Size))
	}
	slices.Sort(lines)
	sum := sha256.New()
	for _, line := range lines {
		_, _ = sum.Write([]byte(line))
	}
	return hex.EncodeToString(sum.Sum(nil))
}

// StillCopied reports whether the old storage has just the files that the last whole run of
// the move has copied. If not, that run does not count any more.
func (o *OldStorage) StillCopied(ctx context.Context, store BlobStore) (bool, error) {
	moving, ok := store.(*MovingStore)
	if !ok {
		return false, nil
	}
	old, checkpoint, err := moving.state(ctx)
	if err != nil {
		return false, err
	}
	run := checkpoint.Run
	if old == nil || run == nil || !run.AllCopied {
		return false, nil
	}
	if err := findMarker(ctx, old, markerKey(checkpoint.ID)); err != nil {
		return false, err
	}
	blobs, err := listNow(ctx, old, nil)
	if err != nil {
		return false, err
	}
	if filesDigest(blobs) == run.Files {
		return true, nil
	}
	moving.mu.Lock()
	moving.paused = time.Time{}
	moving.mu.Unlock()
	if _, err := moving.pool.Exec(ctx, `
update instance_settings set settings = settings #- '{replay_migration,run}'
where id and settings->'replay_migration'->'run'->>'files' = $3 and `+sameRequest,
		jsonOrNull(checkpoint.From), jsonOrNull(checkpoint.To), run.Files); err != nil {
		return false, fmt.Errorf("take the last run of the move back: %w", err)
	}
	return false, nil
}
