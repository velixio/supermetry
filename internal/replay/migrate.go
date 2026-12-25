package replay

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// MoveVersion grows when a move takes more than before. A move that an older version
// has finished runs again.
const MoveVersion = 1

// ErrSamePlace ends a move: the old and the new storage show the same files.
var ErrSamePlace = errors.New("the old and the new storage are the same place")

type migrationCheckpoint struct {
	// ID names the markers of this move. Started: the old storage has the first one.
	ID       string `json:"id,omitempty"`
	Started  bool   `json:"started,omitempty"`
	Complete bool   `json:"complete"`
	Version  int    `json:"version,omitempty"`
	// Left counts the files that stay in the old place: the new one has another file with
	// the same name and it is not known which part is the later one, or it cannot have a
	// file with that name, or the database does not know the recording.
	Left int64           `json:"left,omitempty"`
	From json.RawMessage `json:"from,omitempty"`
	To   json.RawMessage `json:"to,omitempty"`
}

// Only one server of an installation moves files. As with the lock of scheduled jobs, the name
// has the schema, because two installations can share a database. Servers up to 0.2.0 take a
// lock without it, for the whole move; a new server takes that one too, but shared, so that an
// old and a new server never move at the same time. Nobody waits: the job comes back soon.
const (
	moveLock    = `hashtext('supermetry:replay-migration:' || current_schema())`
	oldMoveLock = `hashtext('supermetry:replay-migration')`

	lockMoveSQL = `with own as materialized (select pg_try_advisory_lock(` + moveLock + `) as got)
select got, case when got then pg_try_advisory_lock_shared(` + oldMoveLock + `) else false end from own`
	unlockMoveSQL    = `select pg_advisory_unlock_shared(` + oldMoveLock + `), pg_advisory_unlock(` + moveLock + `)`
	unlockOwnMoveSQL = `select pg_advisory_unlock(` + moveLock + `)`
)

// errOtherRequest stops a run whose request was replaced or ended by a save.
var errOtherRequest = errors.New("the request of the move has changed")

// Move moves the files. What the old storage still has is what is left to do, so it can
// stop at any point and run again. A save that replaces the request ends the run. It does
// nothing while another server moves them.
func (s *MovingStore) Move(ctx context.Context) (result error) {
	conn, err := s.pool.Acquire(ctx)
	if err != nil {
		return fmt.Errorf("acquire replay migration connection: %w", err)
	}
	defer conn.Release()
	var own, old bool
	if err := conn.QueryRow(ctx, lockMoveSQL).Scan(&own, &old); err != nil {
		return fmt.Errorf("lock replay migration: %w", err)
	}
	busy := !own || !old
	if !s.putOff.Swap(busy) && busy {
		slog.InfoContext(ctx, "the move of the recordings waits: another server moves recordings")
	}
	if !own {
		return nil
	}
	unlock := unlockMoveSQL
	if !old {
		unlock = unlockOwnMoveSQL
	}
	defer func() {
		unlockCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_, unlockErr := conn.Exec(unlockCtx, unlock)
		if unlockErr != nil {
			conn.Hijack().Close(unlockCtx)
			result = errors.Join(result, fmt.Errorf("unlock replay migration: %w", unlockErr))
		}
	}()
	if !old {
		return nil // an old server moves files
	}

	checkpoint, err := loadMigrationCheckpoint(ctx, conn)
	if err != nil {
		return err
	}
	if !s.request.is(checkpoint) {
		return nil // saved since the start of the server
	}
	err = s.runMove(ctx, conn, checkpoint)
	var ofOldSide oldSideError
	s.oldFailed.Store(errors.As(err, &ofOldSide) && ctx.Err() == nil)
	if errors.Is(err, errOtherRequest) {
		slog.InfoContext(ctx, "the move of the recordings stops: the storage settings were saved again")
		return nil
	}
	return err
}

// oldSideError is an error of the old storage before the move has begun. Only with such an
// error can a person give that storage up: the new one, the database and the end of the
// server say nothing about it.
type oldSideError struct{ error }

func (e oldSideError) Unwrap() error { return e.error }

func ofOld(err error) error {
	if err == nil {
		return nil
	}
	return oldSideError{err}
}

func (s *MovingStore) runMove(ctx context.Context, conn *pgxpool.Conn, checkpoint migrationCheckpoint) error {
	if checkpoint.Complete && checkpoint.Version >= MoveVersion {
		return s.countLeft(ctx, conn, checkpoint)
	}
	target, ok := s.BlobStore.(taker)
	if !ok {
		return errors.New("the new storage cannot take files")
	}
	from, err := s.oldStorage()
	if err != nil {
		return ofOld(err)
	}
	// The old storage may have parts of recordings that wait for their upload.
	if waiting, ok := from.(interface{ uploadWaiting(context.Context) error }); ok {
		if err := waiting.uploadWaiting(ctx); err != nil {
			return ofOld(fmt.Errorf("upload the waiting parts to the old replay storage: %w", err))
		}
	}
	started, err := startMove(ctx, conn, &checkpoint, from, target)
	if err != nil {
		return err
	}
	blobs, err := listMoved(ctx, from)
	if err != nil {
		return err
	}
	var left, unstorable, failed, young, deleted int64
	var firstError error
	inARow := 0
	for _, blob := range blobs {
		mode := takeKeep
		if isRecording(blob.Key) {
			mode = takeJoin
			if blob.Modified.After(started) {
				// Written by a server that was still stopping: it can belong after what
				// was moved before.
				mode = takeLeave
			}
		}
		result, err := s.moveOne(ctx, conn, checkpoint, from, target, blob, mode)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if errors.Is(err, errOtherRequest) {
			return err
		}
		switch {
		case errors.Is(err, errUnstorable):
			unstorable++
		case err != nil:
			// The others go on, and the next run tries this one again.
			failed++
			if firstError == nil {
				firstError = err
			}
			if inARow++; inARow < errorsInARow {
				continue
			}
			// Is it these files or a whole storage?
			if err := checkPlaces(ctx, from, target, markerKey(checkpoint.ID)+"-target"); err != nil {
				return fmt.Errorf("the move stops after %d errors in a row: %w", inARow, errors.Join(firstError, err))
			}
		case result == blobStays:
			left++
		case result == blobYoung:
			young++
		case result == blobDeleted:
			deleted++
		}
		inARow = 0
	}
	if deleted > 0 {
		slog.InfoContext(ctx, "files of the old storage were deleted instead of moved, because what they belong to is deleted", "files", deleted)
	}
	if failed > 0 {
		return fmt.Errorf("%d files were not moved, the first one because: %w", failed, firstError)
	}
	if young > 0 {
		return nil // the next run looks again
	}
	left += unstorable
	// Did a file come to the old place meanwhile? Then the next run goes on.
	rest, err := countBlobs(ctx, from)
	if err != nil {
		return err
	}
	if rest != left {
		return nil
	}
	if err := finishMove(ctx, conn, checkpoint, from, left); err != nil {
		return err
	}
	if left > 0 {
		// The marker stays: it tells later that this is still the place with these files.
		slog.WarnContext(ctx, "files stay in the old storage: recordings that the database does not know, recordings that grew during the move while the new storage has other files with the same names, and files whose names the new storage cannot have. Keep that storage: what is deleted later is deleted there too", "files", left, "names", unstorable)
	}
	return nil
}

// countLeft counts the files that a finished move has left again. The last one can have
// been deleted, and then nothing needs the old storage any more.
func (s *MovingStore) countLeft(ctx context.Context, conn *pgxpool.Conn, checkpoint migrationCheckpoint) error {
	if checkpoint.Left == 0 || !s.recountDue() {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, recountLimit)
	defer cancel()
	from, err := s.oldStorage()
	if err != nil {
		return err
	}
	left, err := countBlobs(ctx, from)
	if err != nil {
		return err
	}
	return finishMove(ctx, conn, checkpoint, from, left)
}

func finishMove(ctx context.Context, conn *pgxpool.Conn, checkpoint migrationCheckpoint, from BlobStore, left int64) error {
	marker := markerKey(checkpoint.ID)
	// A disk that went away looks empty too.
	if _, err := findMarker(ctx, from, marker); err != nil {
		return err
	}
	checkpoint.Complete, checkpoint.Version, checkpoint.Left = true, MoveVersion, left
	if left == 0 {
		checkpoint.ID, checkpoint.Started = "", false
	}
	if err := saveMigrationCheckpoint(ctx, conn, checkpoint); err != nil {
		return err
	}
	if left > 0 {
		return nil
	}
	if _, err := from.Delete(ctx, marker); err != nil {
		slog.WarnContext(ctx, "the marker of the move stays in the old storage", "error", err)
	}
	return nil
}

// errorsInARow is after how many errors the move checks the storages.
const errorsInARow = 5

func markerKey(id string) string { return moveFolder + "/" + id }

// startMove makes sure that the two storages are different places, and that the old one
// is the one of the first run and not, for example, the empty folder of a disk that is
// not mounted. It returns when the move started, by the clock of the old storage.
func startMove(ctx context.Context, conn *pgxpool.Conn, checkpoint *migrationCheckpoint, from, to BlobStore) (time.Time, error) {
	if checkpoint.Complete { // by an older version, which took less
		checkpoint.Complete, checkpoint.ID, checkpoint.Started = false, "", false
	}
	if checkpoint.ID == "" {
		checkpoint.ID, checkpoint.Left = rand.Text(), 0
		if err := saveMigrationCheckpoint(ctx, conn, *checkpoint); err != nil {
			return time.Time{}, err
		}
	}
	if err := checkPlaces(ctx, from, to, markerKey(checkpoint.ID)+"-target"); err != nil {
		return time.Time{}, err
	}
	marker := markerKey(checkpoint.ID)
	if !checkpoint.Started {
		if err := checkSourceHasFiles(ctx, conn, from, to); err != nil {
			return time.Time{}, err
		}
		// The marker of a move that a save has ended.
		if _, err := from.DeletePrefix(ctx, moveFolder); err != nil {
			return time.Time{}, ofOld(fmt.Errorf("clean the old storage: %w", err))
		}
		if err := putMarker(ctx, from, marker, "Supermetry moves the files of this storage to another one.\n"); err != nil {
			return time.Time{}, ofOld(fmt.Errorf("mark the old storage: %w", err))
		}
		checkpoint.Started = true
		if err := saveMigrationCheckpoint(ctx, conn, *checkpoint); err != nil {
			return time.Time{}, err
		}
	}
	at, err := findMarker(ctx, from, marker)
	return at, ofOld(err)
}

// findMarker returns the time of the marker, or an error if the old storage has none.
func findMarker(ctx context.Context, from BlobStore, marker string) (time.Time, error) {
	markers, err := from.List(ctx, moveFolder)
	if err != nil {
		return time.Time{}, fmt.Errorf("look for the marker in the old storage: %w", err)
	}
	for _, blob := range markers {
		if blob.Key == marker {
			return blob.Modified, nil
		}
	}
	return time.Time{}, errors.New("the old storage is not the one of the first run, because it has no marker: is its disk mounted?")
}

func putMarker(ctx context.Context, store BlobStore, key, text string) error {
	if s3, ok := store.(interface {
		putMarker(ctx context.Context, key, text string) error
	}); ok {
		return s3.putMarker(ctx, key, text)
	}
	_, err := store.PutIfAbsent(ctx, key, strings.NewReader(text))
	return err
}

func checkPlaces(ctx context.Context, from, to BlobStore, marker string) error {
	if err := putMarker(ctx, to, marker, "test\n"); err != nil {
		return fmt.Errorf("mark the new storage: %w", err)
	}
	same, err := blobExists(ctx, from, marker)
	err = ofOld(err)
	if _, deleteErr := to.Delete(ctx, marker); deleteErr != nil && err == nil {
		err = deleteErr
	}
	if same {
		return ErrSamePlace
	}
	if err != nil {
		return fmt.Errorf("compare the old and the new storage: %w", err)
	}
	return nil
}

var errNoFiles = errors.New("the old storage has no files, but there are recordings or uploads of releases: is its disk mounted? (" + oldStorageWayOut + ")")

// checkSourceHasFiles refuses an old folder without files if there should be some: its
// disk may not be mounted. An S3 storage that answers with an empty list is empty.
func checkSourceHasFiles(ctx context.Context, conn *pgxpool.Conn, from, to BlobStore) error {
	if _, ok := from.(*S3Store); ok {
		return nil
	}
	count, err := countBlobs(ctx, from)
	if err != nil || count > 0 {
		return ofOld(err)
	}
	var expected bool
	if err := conn.QueryRow(ctx, `
select exists(select 1 from replay_sessions where last_seen_at < now() - interval '1 hour')
    or exists(select 1 from app_artifact_bundles where state = 'ok' and created_at < now() - interval '1 hour')
    or exists(select 1 from app_dif_uploads where state = 'ok' and created_at < now() - interval '1 hour')`).Scan(&expected); err != nil {
		return fmt.Errorf("look for recordings and uploads: %w", err)
	}
	if !expected {
		if expected, err = youngFileMissing(ctx, conn, to); err != nil {
			return err
		}
	}
	if expected {
		return ofOld(errNoFiles)
	}
	return nil
}

// youngFileMissing reports whether the new storage does not have a file of the last hour.
// What came since the start of this server is there.
func youngFileMissing(ctx context.Context, conn *pgxpool.Conn, to BlobStore) (bool, error) {
	rows, err := conn.Query(ctx, `
(select blob_key from replay_sessions where last_seen_at >= now() - interval '1 hour' order by started_at limit 100)
union all
(select 'bundles/' || org_id || '/' || checksum || '/' from app_artifact_bundles where state = 'ok' order by created_at limit 100)
union all
(select 'difs/' || org_id || '/' || checksum from app_dif_uploads where state = 'ok' order by created_at limit 100)`)
	if err != nil {
		return false, fmt.Errorf("look for new recordings and uploads: %w", err)
	}
	keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return false, fmt.Errorf("look for new recordings and uploads: %w", err)
	}
	for _, key := range keys {
		var found bool
		if strings.HasSuffix(key, "/") {
			var files []BlobInfo
			files, err = to.List(ctx, key)
			found = len(files) > 0
		} else {
			found, err = blobExists(ctx, to, key)
		}
		if err != nil {
			return false, fmt.Errorf("look for a new file in the new storage: %w", kindError{err})
		}
		if !found {
			return true, nil
		}
	}
	return false, nil
}

type moveResult int

const (
	blobStays moveResult = iota
	blobMoved
	blobDeleted
	blobYoung // the database may still get to know it
)

// indexDelay is longer than the entry of a recording takes to come to the database.
const indexDelay = time.Hour

// moveOne moves a file unless it is deleted: before, or while it is moved.
func (s *MovingStore) moveOne(ctx context.Context, conn *pgxpool.Conn, checkpoint migrationCheckpoint, from BlobStore, to taker, blob BlobInfo, mode takeMode) (moveResult, error) {
	turn, remove, err := s.turns.startMove(ctx, blob.Key)
	if err != nil {
		return blobStays, err
	}
	defer s.turns.endMove()
	// Now, because a deletion after the end of the request leaves the file in the old storage.
	if err := checkRequest(ctx, conn, checkpoint); err != nil {
		return blobStays, err
	}
	if !remove && strings.HasPrefix(blob.Key, "replay/") {
		entry, err := lookUpRecording(ctx, conn, blob.Key)
		switch {
		case err != nil:
			return blobStays, err
		case entry == entryErased:
			remove = true
		case entry == entryMissing && time.Since(blob.Modified) < indexDelay:
			return blobYoung, nil
		case entry != entryFound:
			return blobStays, nil // no proof that somebody deleted it
		}
	}
	if remove {
		if _, err := from.Delete(ctx, blob.Key); err != nil {
			return blobStays, fmt.Errorf("delete a file in the old storage: %w", kindError{err})
		}
		return blobDeleted, nil
	}
	moved, err := moveBlob(ctx, from, to, blob.Key, mode, &turn.unwanted)
	if turn.unwanted.Load() {
		// The deletion waits for this turn, but it can have given up.
		_, oldErr := from.Delete(ctx, blob.Key)
		_, newErr := to.Delete(ctx, blob.Key)
		if err := errors.Join(oldErr, newErr); err != nil {
			return blobStays, fmt.Errorf("delete a file during its move: %w", kindError{err})
		}
		return blobDeleted, nil
	}
	if errors.Is(err, errSourceGone) {
		return deleteCopy(ctx, conn, checkpoint, from, to, blob.Key)
	}
	if !moved {
		return blobStays, err
	}
	return blobMoved, err
}

// deleteCopy deletes the copy of a file that another server deleted in the old storage
// meanwhile. An old disk that went away looks the same, and then the copy stays: it can
// have been joined to a part that only the new storage had.
// An entry in the database is no reason to keep the copy: the retention and the erasure
// of a project delete the files first.
func deleteCopy(ctx context.Context, conn *pgxpool.Conn, checkpoint migrationCheckpoint, from BlobStore, to taker, key string) (moveResult, error) {
	marked, err := blobExists(ctx, from, markerKey(checkpoint.ID))
	if err == nil && !marked {
		err = errors.New("the file is missing after its copy, and so is the marker of the move: is the old disk mounted?")
	}
	if err != nil {
		return blobStays, fmt.Errorf("look for the marker in the old storage: %w", err)
	}
	if _, err := blobSize(ctx, from, key); err == nil {
		return blobStays, errors.New("the file was missing in the old storage for a moment")
	} else if !errors.Is(err, fs.ErrNotExist) {
		return blobStays, fmt.Errorf("read the size of a file in the old storage: %w", kindError{err})
	}
	// Without the lock of this connection, another server can have moved the file: then this
	// is no copy but the only one. A request that a save has ended or replaced does not matter:
	// the answer shows that this connection still holds the lock, and the copy has to go.
	if err := checkRequest(ctx, conn, checkpoint); err != nil && !errors.Is(err, errOtherRequest) {
		return blobStays, err
	}
	if _, err := to.Delete(ctx, key); err != nil {
		return blobStays, fmt.Errorf("delete the copy of a deleted file: %w", kindError{err})
	}
	return blobDeleted, nil
}

type recordingEntry int

const (
	entryNever recordingEntry = iota // no recording has such a name
	entryMissing
	entryFound
	entryErased
)

// lookUpRecording reports whether the database has the recording, or the proof that it
// was erased: with its project, or with a person. A recording made after the erasure of
// the person has an entry again, and is found. A missing entry alone proves nothing. A
// style sheet has no entry, and counts as found.
func lookUpRecording(ctx context.Context, conn *pgxpool.Conn, key string) (recordingEntry, error) {
	parts := strings.Split(key, "/")
	if len(parts) != 4 {
		return entryNever, nil
	}
	site, err := strconv.ParseInt(parts[1], 10, 32)
	if err != nil {
		return entryNever, nil
	}
	found, erased, person := true, false, false // erased: with the project
	if isStyleSheet(key) {
		err = conn.QueryRow(ctx, `select exists(select 1 from sites where id = $1 and erased_at is not null)`, site).Scan(&erased)
	} else {
		session, parseErr := strconv.ParseInt(strings.TrimSuffix(parts[3], ".gz"), 10, 64)
		if parseErr != nil {
			return entryNever, nil
		}
		err = conn.QueryRow(ctx, `
select exists(select 1 from replay_sessions where site_id = $1 and session_id = $2 and blob_key = $3),
    exists(select 1 from sites where id = $1 and erased_at is not null),
    exists(select 1 from profile_erasure_requests r
        join profile_erasure_blobs b on b.request_id = r.id and b.blob_key = $3
        where r.site_id = $1)`, site, session, key).Scan(&found, &erased, &person)
	}
	switch {
	case err != nil:
		return entryMissing, fmt.Errorf("look up a recording: %w", err)
	case erased:
		return entryErased, nil
	case found:
		return entryFound, nil
	case person:
		return entryErased, nil
	}
	return entryMissing, nil
}

var errUnwanted = errors.New("the file is being deleted")

// wantedReader stops a copy before its end, so that the new storage never gets the file.
type wantedReader struct {
	io.ReadCloser
	unwanted *atomic.Bool
}

func (r wantedReader) Read(p []byte) (int, error) {
	if r.unwanted.Load() {
		return 0, errUnwanted
	}
	return r.ReadCloser.Read(p)
}

// errSourceGone: the new storage has a copy, and the old one does not have the file any more.
var errSourceGone = errors.New("the file is gone from the old storage after its copy")

// moveBlob returns false if the file stays in the old place.
func moveBlob(ctx context.Context, from BlobStore, to taker, key string, mode takeMode, unwanted *atomic.Bool) (bool, error) {
	name, err := validateBlobPath(key)
	if err != nil {
		return false, errors.Join(errUnstorable, err)
	}
	if filepath.ToSlash(name) != key {
		return false, errUnstorable // it would get another name, or the place of a folder
	}
	open := func() (io.ReadCloser, error) {
		reader, err := from.Open(ctx, key)
		if err != nil {
			return nil, err
		}
		return wantedReader{reader, unwanted}, nil
	}
	copied := false
	for range 3 {
		size, err := blobSize(ctx, from, key)
		if errors.Is(err, fs.ErrNotExist) {
			if copied {
				return false, errSourceGone
			}
			return true, nil // removed since the list was made
		}
		if err != nil {
			return false, fmt.Errorf("read the size of a file in the old storage: %w", kindError{err})
		}
		taken, err := to.take(ctx, key, open, size, mode)
		if err != nil {
			return false, fmt.Errorf("copy a file to the new storage: %w", kindError{err})
		}
		if !taken {
			return false, nil
		}
		copied = true
		// A server that is still stopping can have added a part since.
		now, err := blobSize(ctx, from, key)
		if errors.Is(err, fs.ErrNotExist) {
			return false, errSourceGone
		}
		if err != nil {
			return false, fmt.Errorf("read the size of a file in the old storage: %w", kindError{err})
		}
		if now == size {
			if _, err := from.Delete(ctx, key); err != nil {
				return false, fmt.Errorf("delete a file in the old storage: %w", kindError{err})
			}
			return true, nil
		}
		if mode == takeJoin {
			mode = takeLeave // the first part is there, so nothing can be put before it
		}
	}
	return false, nil
}

// countBlobs counts what the old place still has, with the waiting parts.
func countBlobs(ctx context.Context, from BlobStore) (int64, error) {
	if s3, ok := from.(*S3Store); ok {
		if err := s3.spills.scan(); err != nil {
			return 0, err
		}
	}
	blobs, err := listMoved(ctx, from)
	return int64(len(blobs)), err
}

// movedFolders has what the server keeps in the storage. supermetry-installation.txt
// stays where it is: the server writes it in each storage, with the ID of its
// installation, and it decides whether files without an entry in the database may be
// deleted there.
var movedFolders = []string{"replay", "bundles", "difs", "difcache", "remote-symbols", "chunks"}

func listMoved(ctx context.Context, from BlobStore) ([]BlobInfo, error) {
	var all []BlobInfo
	for _, folder := range movedFolders {
		blobs, err := from.List(ctx, folder)
		if err != nil {
			return nil, fmt.Errorf("list the files of the old storage: %w", err)
		}
		all = append(all, blobs...)
	}
	return all, nil
}

// isRecording reports whether the file grows. The name of every other file says what is
// in it, so the same name in both places is the same file: style sheets, uploads of
// releases and what is made from them.
func isRecording(key string) bool {
	return strings.HasPrefix(key, "replay/") && !isStyleSheet(key)
}

func isStyleSheet(key string) bool {
	parts := strings.Split(key, "/")
	return len(parts) == 4 && parts[0] == "replay" && parts[2] == "css"
}

func blobSize(ctx context.Context, store BlobStore, key string) (int64, error) {
	sized, ok := store.(interface {
		Size(ctx context.Context, key string) (int64, error)
	})
	if !ok {
		return 0, errors.New("the storage does not tell the size of a file")
	}
	return sized.Size(ctx, key)
}

func blobExists(ctx context.Context, store BlobStore, key string) (bool, error) {
	reader, err := store.Open(ctx, key)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, reader.Close()
}

type rowQuerier interface {
	QueryRow(ctx context.Context, sql string, args ...any) pgx.Row
}

// errCheckpoint is an error of the database, not of a storage.
var errCheckpoint = errors.New("load replay migration checkpoint")

func loadMigrationCheckpoint(ctx context.Context, database rowQuerier) (migrationCheckpoint, error) {
	var raw []byte
	if err := database.QueryRow(ctx, `
select coalesce(settings->'replay_migration', '{}'::jsonb)
from instance_settings
where id`).Scan(&raw); err != nil {
		return migrationCheckpoint{}, fmt.Errorf("%w: %w", errCheckpoint, err)
	}
	var checkpoint migrationCheckpoint
	if err := json.Unmarshal(raw, &checkpoint); err != nil {
		return migrationCheckpoint{}, fmt.Errorf("%w: decode: %w", errCheckpoint, err)
	}
	return checkpoint, nil
}

func saveMigrationCheckpoint(ctx context.Context, conn *pgxpool.Conn, checkpoint migrationCheckpoint) error {
	raw, err := json.Marshal(checkpoint)
	if err != nil {
		return fmt.Errorf("encode replay migration checkpoint: %w", err)
	}
	command, err := conn.Exec(ctx, `
update instance_settings
set settings = jsonb_set(settings, '{replay_migration}', $3::jsonb, true)
where id and `+sameRequest, jsonOrNull(checkpoint.From), jsonOrNull(checkpoint.To), raw)
	if err != nil {
		return fmt.Errorf("save replay migration checkpoint: %w", err)
	}
	if command.RowsAffected() != 1 {
		return errOtherRequest
	}
	return nil
}

// EndMove removes the request of a move that cannot run, but not one that was saved since.
func EndMove(ctx context.Context, pool *pgxpool.Pool, request *MoveRequest) error {
	_, err := pool.Exec(ctx, `
update instance_settings
set settings = settings - 'replay_migration', updated_at = now()
where id and `+sameRequest,
		jsonOrNull(request.from), jsonOrNull(request.to))
	if err != nil {
		return fmt.Errorf("end replay migration: %w", err)
	}
	return nil
}

// sameRequest is true while the stored request is the one from $1 to $2.
const sameRequest = `settings->'replay_migration'->'from' is not distinct from $1::jsonb
  and settings->'replay_migration'->'to' is not distinct from $2::jsonb`

func jsonOrNull(raw json.RawMessage) any {
	if len(raw) == 0 {
		return nil
	}
	return []byte(raw)
}

func checkRequest(ctx context.Context, conn *pgxpool.Conn, checkpoint migrationCheckpoint) error {
	now, err := loadMigrationCheckpoint(ctx, conn)
	if err != nil {
		return err
	}
	if string(now.From) != string(checkpoint.From) || string(now.To) != string(checkpoint.To) {
		return errOtherRequest
	}
	return nil
}
