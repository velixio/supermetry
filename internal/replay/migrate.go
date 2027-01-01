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
	"path"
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
	ID      string `json:"id,omitempty"`
	Started bool   `json:"started,omitempty"`
	// Owned: the old storage had the ID of this installation. Without it, it is another one now.
	Owned    bool `json:"owned,omitempty"`
	Complete bool `json:"complete"`
	Version  int  `json:"version,omitempty"`
	// Left counts the files that stay in the old place: the new one cannot have a file with
	// that name, or the database does not know the recording.
	Left int64 `json:"left,omitempty"`
	// Others counts those of Left that the new place has with another content, and OtherNames
	// has where they are, like Names of a run.
	Others     int64           `json:"others,omitempty"`
	OtherNames []string        `json:"other_names,omitempty"`
	Run        *moveRun        `json:"run,omitempty"`
	From       json.RawMessage `json:"from,omitempty"`
	To         json.RawMessage `json:"to,omitempty"`
}

// moveRun is what the runs of a move have found. It is in the database, so that all servers
// say the same about the old storage, also after a restart.
type moveRun struct {
	// NotCopied counts the files of the old storage that were not copied and read back. A
	// folder that cannot be read counts as one.
	NotCopied int64 `json:"not_copied"`
	// AllCopied: a whole run has copied and read back every file, and each one that is still
	// in the old storage is there only because that storage refuses deletions.
	AllCopied bool `json:"all_copied,omitempty"`
	// Files stands for the names and sizes of the files that the last whole run has left there.
	Files string `json:"files,omitempty"`
	// Refused counts the files that the old storage did not delete in the last run.
	Refused int64 `json:"refused,omitempty"`
	// Failed counts the files that the last run could not move, and Names has where they are.
	Failed int64    `json:"failed,omitempty"`
	Names  []string `json:"names,omitempty"`
	// Others and OtherNames are the same for the files that the new storage has with another
	// content. No run moves them.
	Others     int64    `json:"others,omitempty"`
	OtherNames []string `json:"other_names,omitempty"`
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
	if s.isPaused() {
		return nil
	}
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
	if err == nil || inOtherPlace(err) {
		return err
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
	if ours, err := isOurs(ctx, conn, from); err != nil { // its files are not for this server
		return ofOld(err)
	} else if !ours && checkpoint.Owned {
		return ofOld(errOldID)
	}
	if err := startMove(ctx, conn, &checkpoint, from, target); err != nil {
		return err
	}
	// The old storage may have parts of recordings that wait for their upload. What cannot be
	// uploaded, for example because one of them cannot be read, is moved with its file below.
	if waiting, ok := from.(interface{ uploadWaiting(context.Context) error }); ok {
		if err := waiting.uploadWaiting(ctx); err != nil && ctx.Err() == nil {
			slog.WarnContext(ctx, "not all waiting parts were uploaded to the old storage before the move", "error", err)
		}
	}
	var failed failedFiles
	kinds := s.kindsOf(checkpoint.ID)
	kinds.track(true)
	defer func() {
		kinds.track(false)
		s.later, s.stayed = nil, nil // they can be long
	}()
	s.stayed = nil
	blobs, err := listNow(ctx, from, func(folder string, err error) {
		failed.addFolder(folder, err)
		s.stayed = append(s.stayed, folder)
	})
	if err != nil {
		return err
	}
	if err := kinds.remember(ctx, from, blobs); err != nil {
		return err
	}
	report := newRunReport(conn, &checkpoint, blobs)
	if err := report.begin(ctx, &failed); err != nil {
		return err
	}
	var left, unstorable, young, deleted, moved, refused int64
	var refusal error
	inARow := 0
	for i, blob := range blobs {
		s.later = blobs[i+1:]
		mode := takeKeep
		if isRecording(blob.Key) {
			mode = takeJoin
		}
		result, err := s.moveOne(ctx, conn, checkpoint, from, target, blob, mode)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if errors.Is(err, errOtherRequest) {
			return err
		}
		if err != nil || result != blobMoved && result != blobDeleted {
			s.stayed = append(s.stayed, blob.Key)
		}
		if err := report.file(ctx, blob, result, err, &failed); err != nil {
			return err
		}
		switch {
		case errors.Is(err, errUnstorable):
			unstorable++
		case errors.Is(err, errDeleteOld) && !inOtherPlace(err):
			if refused++; refusal == nil {
				refusal = err
			}
		case err != nil:
			// The others go on, and the next run tries this one again.
			failed.add(shownName(blob.Key), err)
			if inARow++; inARow < errorsInARow {
				continue
			}
			// Is it these files or a whole storage?
			if err := checkPlaces(ctx, from, target, markerKey(checkpoint.ID)+"-target"); err != nil {
				if err := report.save(ctx, &failed); err != nil {
					return err
				}
				return fmt.Errorf("the move stops after %d errors in a row: %w", inARow, errors.Join(failed.first, err))
			}
		case result == blobStays, result == blobOther:
			left++
		case result == blobYoung:
			young++
		case result == blobDeleted:
			deleted++
		case result == blobMoved:
			moved++
		}
		inARow = 0
	}
	if deleted > 0 {
		slog.InfoContext(ctx, "files of the old storage were deleted instead of moved, because what they belong to is deleted", "files", deleted)
	}
	left += unstorable
	// Did a file come to the old place meanwhile? Then the next run goes on.
	var unread []string
	now, listErr := listNow(ctx, from, func(folder string, err error) {
		unread = append(unread, folder)
		if failed.files[folder+"/"] == 0 {
			failed.addFolder(folder, err)
		}
	})
	if ctx.Err() != nil {
		return ctx.Err()
	}
	if listErr != nil {
		unread = movedFolders // who knows
	}
	if _, err := kinds.missing(ctx, now, unread); err != nil { // the next run tells what is missing
		return err
	}
	if failed.count+refused+young > 0 || listErr != nil || int64(len(now)) != left {
		if err := report.end(ctx, now, listErr == nil, &failed); err != nil {
			return err
		}
		if refused > 0 {
			if moved+deleted == 0 {
				s.pause()
			}
			advice := "allow deletions there"
			if checkpoint.Run.AllCopied {
				advice = "all files are also in the new one: allow deletions there, or choose \"Stop using the old storage\" in the replay storage settings"
			} else if n := checkpoint.Run.NotCopied; n > 0 {
				advice += fmt.Sprintf("; %d files are not in the new one yet, so keep the old one", n)
			}
			refusal = fmt.Errorf("the old storage did not delete %d files, so they are still there (%s): %w", refused, advice, refusal)
		}
		return errors.Join(failed.err(), refusal, listErr) // or else the next run looks again
	}
	checkpoint.Others, checkpoint.OtherNames = report.others.count, namesOf(&report.others)
	if err := s.finishMove(ctx, conn, checkpoint, from, now); err != nil {
		return err
	}
	report.logOthers(ctx)
	if left > 0 {
		// The marker stays: it tells later that this is still the place with these files.
		slog.WarnContext(ctx, "files stay in the old storage: recordings that the database does not know, and files that the new storage cannot have, or has with another content. Keep that storage: what is deleted later is deleted there too", "files", left, "names", unstorable)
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
	if err := findMarker(ctx, from, markerKey(checkpoint.ID)); err != nil {
		return err
	}
	if err := claimOld(ctx, conn, &checkpoint, from); err != nil {
		return err
	}
	files, err := listNow(ctx, from, nil)
	if err != nil {
		return err
	}
	return s.finishMove(ctx, conn, checkpoint, from, files)
}

func (s *MovingStore) finishMove(ctx context.Context, conn *pgxpool.Conn, checkpoint migrationCheckpoint, from BlobStore, files []BlobInfo) error {
	marker, left := markerKey(checkpoint.ID), int64(len(files))
	// A disk that went away looks empty too.
	if err := findMarker(ctx, from, marker); err != nil {
		return err
	}
	kinds := s.kindsOf(checkpoint.ID)
	// It ends the notes about last files. With one, remember forgets a kind whose disk went away after the list.
	missing, err := kinds.missing(ctx, files, nil)
	if err != nil {
		return err
	}
	if err := kinds.remember(ctx, from, files); err != nil { // an older version did not
		return err
	}
	if len(missing) > 0 {
		return ofOld(fmt.Errorf("look for the files of the old storage: %w", errVanished))
	}
	checkpoint.Complete, checkpoint.Version, checkpoint.Left, checkpoint.Run = true, MoveVersion, left, nil
	if checkpoint.Others = min(checkpoint.Others, left); checkpoint.Others == 0 {
		checkpoint.OtherNames = nil
	}
	if left == 0 {
		// Before the key goes: notes without one are about the storage in use.
		if _, err := conn.Exec(ctx, `delete from old_storage_deletions where storage=$1`, checkpoint.ID); err != nil {
			return fmt.Errorf("remove the notes about the old storage: %w", err)
		}
		checkpoint.ID, checkpoint.Started, checkpoint.Owned = "", false, false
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
	if ours, err := isOurs(ctx, conn, from); err != nil || !ours {
		return nil
	}
	if _, err := from.Delete(ctx, installationKey); err != nil {
		slog.WarnContext(ctx, "the ID of this installation stays in the old storage", "error", err)
	}
	return nil
}

// errorsInARow is after how many errors the move checks the storages.
const errorsInARow = 5

func markerKey(id string) string { return moveFolder + "/" + id }

// startMove makes sure that the two storages are different places, and that the old one
// is the one of the first run and not, for example, the empty folder of a disk that is
// not mounted.
func startMove(ctx context.Context, conn *pgxpool.Conn, checkpoint *migrationCheckpoint, from, to BlobStore) error {
	if checkpoint.Complete { // by an older version, which took less
		checkpoint.Complete, checkpoint.ID, checkpoint.Started, checkpoint.Run = false, "", false, nil
		checkpoint.Others, checkpoint.OtherNames = 0, nil
	}
	if checkpoint.ID == "" {
		checkpoint.ID, checkpoint.Left = rand.Text(), 0
		if err := saveMigrationCheckpoint(ctx, conn, *checkpoint); err != nil {
			return err
		}
	}
	if err := checkPlaces(ctx, from, to, markerKey(checkpoint.ID)+"-target"); err != nil {
		return err
	}
	marker := markerKey(checkpoint.ID)
	if !checkpoint.Started {
		// With both files, which the save has written, it is the right one, also if it is empty.
		if marked, err := blobExists(ctx, from, marker); err != nil {
			return ofOld(fmt.Errorf("look for the marker in the old storage: %w", err))
		} else if ours, err := isOurs(ctx, conn, from); err != nil {
			return ofOld(err)
		} else if !marked || !ours {
			if err := checkSourceHasFiles(ctx, conn, from, to); err != nil {
				return err
			}
		}
		// The marker of a move that a save has ended.
		if _, err := from.DeletePrefix(ctx, moveFolder); err != nil {
			return ofOld(fmt.Errorf("clean the old storage: %w", err))
		}
		if err := putMarker(ctx, from, marker, "Supermetry moves the files of this storage to another one.\n"); err != nil {
			return ofOld(fmt.Errorf("mark the old storage: %w", err))
		}
		checkpoint.Started = true
		if err := saveMigrationCheckpoint(ctx, conn, *checkpoint); err != nil {
			return err
		}
	}
	if err := findMarker(ctx, from, marker); err != nil {
		return ofOld(err)
	}
	return claimOld(ctx, conn, checkpoint, from)
}

var errOldID = errors.New("it does not have the ID of this installation any more: is its disk mounted?")

// claimOld makes sure that the old storage, which has the marker, has the ID of this
// installation too: deletions there need both. It gives the ID once, because older versions did
// not write it.
func claimOld(ctx context.Context, conn *pgxpool.Conn, checkpoint *migrationCheckpoint, from BlobStore) error {
	ours, err := isOurs(ctx, conn, from)
	if err != nil {
		return ofOld(err)
	}
	if !ours {
		if checkpoint.Owned {
			return ofOld(errOldID)
		}
		if err := giveID(ctx, conn, from); err != nil {
			return ofOld(fmt.Errorf("write the installation ID to the old storage: %w", err))
		}
	}
	if checkpoint.Owned {
		return nil
	}
	checkpoint.Owned = true
	return saveMigrationCheckpoint(ctx, conn, *checkpoint)
}

// findMarker returns an error if the old storage has no marker.
func findMarker(ctx context.Context, from BlobStore, marker string) error {
	markers, err := from.List(ctx, moveFolder)
	if err != nil {
		return fmt.Errorf("look for the marker in the old storage: %w", err)
	}
	for _, blob := range markers {
		if blob.Key == marker {
			return nil
		}
	}
	return errors.New("the old storage is not the one of the first run, because it has no marker: is its disk mounted?")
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
	var unreadable error
	blobs, err := listReadable(ctx, from, func(_ string, err error) { unreadable = err })
	if err != nil || len(blobs) > 0 {
		return ofOld(err)
	}
	if unreadable != nil {
		return ofOld(fmt.Errorf("list the files of the old storage: %w", unreadable))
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
	blobOther // the new storage has another file with that name
	blobYoung // the database may still get to know it, or the file has just grown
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
	if !remove && !strings.HasPrefix(blob.Key, "replay/") && !strings.HasPrefix(blob.Key, chunkFolder) {
		if remove, err = isRecorded(ctx, conn, checkpoint.ID, blob.Key); err != nil {
			return blobStays, err
		}
	}
	if remove {
		if err := s.deleteMoved(ctx, from, blob.Key); err != nil {
			return blobStays, fmt.Errorf("%w: %w", errDeleteOld, kindError{err})
		}
		return blobDeleted, nil
	}
	result, err := s.moveBlob(ctx, from, to, blob.Key, mode, &turn.unwanted)
	if turn.unwanted.Load() {
		// The deletion waits for this turn, but it can have given up.
		oldErr := s.deleteMoved(ctx, from, blob.Key)
		_, newErr := to.Delete(ctx, blob.Key)
		if err := errors.Join(oldErr, newErr); err != nil {
			return blobStays, fmt.Errorf("delete a file during its move: %w", kindError{err})
		}
		return blobDeleted, nil
	}
	if errors.Is(err, errSourceGone) {
		return s.deleteCopy(ctx, conn, checkpoint, from, to, blob.Key)
	}
	return result, err
}

// deleteCopy deletes the copy of a file that another server deleted in the old storage
// meanwhile. An old disk that went away looks the same, and then the copy stays: it can
// have been joined to a part that only the new storage had.
// An entry in the database is no reason to keep the copy: the retention and the erasure
// of a project delete the files first.
func (s *MovingStore) deleteCopy(ctx context.Context, conn *pgxpool.Conn, checkpoint migrationCheckpoint, from BlobStore, to taker, key string) (moveResult, error) {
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
	kinds := s.kindsOf(checkpoint.ID)
	if state, err := kinds.settleIn(ctx, kinds.of(key), from, false, recountLimit); err != nil {
		return blobStays, fmt.Errorf("look for other files in the old storage: %w", err)
	} else if state == kindVanished || state == kindForgotten {
		return blobStays, fmt.Errorf("the file is missing after its copy: %w", errVanished)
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

// errNotReadBack: what the new storage gives back is not what it took.
var errNotReadBack = errors.New("the new storage does not give back what was copied to it")

var errDeleteOld = errors.New("delete a file in the old storage")

// moveBlob copies a file, reads it back from the new storage and then deletes it in the old one.
func (s *MovingStore) moveBlob(ctx context.Context, from BlobStore, to taker, key string, mode takeMode, unwanted *atomic.Bool) (moveResult, error) {
	name, err := validateBlobPath(key)
	if err != nil {
		return blobStays, errors.Join(errUnstorable, err)
	}
	if filepath.ToSlash(name) != key {
		return blobStays, errUnstorable // it would get another name, or the place of a folder
	}
	open := func() (io.ReadCloser, error) {
		reader, err := from.Open(ctx, key)
		if err != nil {
			return nil, err
		}
		return wantedReader{reader, unwanted}, nil
	}
	size, err := blobSize(ctx, from, key)
	if errors.Is(err, fs.ErrNotExist) {
		return blobMoved, nil // removed since the list was made
	}
	if err != nil {
		return blobStays, fmt.Errorf("read the size of a file in the old storage: %w", kindError{err})
	}
	had, err := to.take(ctx, key, open, size, mode)
	if err != nil {
		return blobStays, fmt.Errorf("copy a file to the new storage: %w", kindError{err})
	}
	if s.unread[key] {
		had = taken{}
	}
	backErr := readBack(ctx, to, key, open, size, mode, had)
	if errors.Is(backErr, errOtherFile) {
		if backErr = s.replaceChunk(ctx, to, key, open, size); backErr == nil {
			had = taken{}
		}
	}
	// A server that is still stopping can have added a part since.
	now, err := blobSize(ctx, from, key)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return blobStays, errSourceGone
	case backErr != nil && mode == takeKeep && !had.before:
		// Or the next run would take it for a file that the new storage had before.
		s.dropUnread(ctx, to, key)
	}
	switch {
	case err != nil:
		return blobStays, fmt.Errorf("read the size of a file in the old storage: %w", kindError{err})
	case errors.Is(backErr, errOtherFile):
		return blobOther, nil
	case backErr != nil:
		return blobStays, fmt.Errorf("read a file back from the new storage: %w", kindError{backErr})
	case now != size:
		return blobYoung, nil // the next run takes the rest
	}
	delete(s.unread, key)
	if err := s.deleteMoved(ctx, from, key); err != nil {
		return blobStays, fmt.Errorf("%w: %w", errDeleteOld, kindError{err})
	}
	return blobMoved, nil
}

// replaceChunk puts the old file in the place of a damaged one in the new storage, if the name
// proves that. Otherwise it returns errOtherFile.
func (s *MovingStore) replaceChunk(ctx context.Context, to taker, key string, source openFunc, size int64) error {
	target := func() (io.ReadCloser, error) { return to.Open(ctx, key) }
	damaged, err := onlyOldChunkIsWhole(key, target, source)
	if err != nil {
		return err
	}
	if !damaged {
		return errOtherFile
	}
	slog.WarnContext(ctx, "an uploaded chunk in the new storage is damaged and gets replaced by the one of the old storage", "file", key)
	s.dropUnread(ctx, to, key)
	if _, err := to.take(ctx, key, source, size, takeKeep); err != nil {
		return err
	}
	if err := readBack(ctx, to, key, source, size, takeKeep, taken{}); err != nil {
		s.dropUnread(ctx, to, key)
		return err
	}
	return nil
}

// dropUnread deletes a copy that does not read back as it was written.
func (s *MovingStore) dropUnread(ctx context.Context, to BlobStore, key string) {
	if s.unread == nil {
		s.unread = map[string]bool{}
	}
	s.unread[key] = true // should the deletion fail
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if _, err := to.Delete(ctx, key); err != nil && !errors.Is(err, fs.ErrNotExist) {
		slog.WarnContext(ctx, "a copy that could not be read back stays in the new storage", "file", shownName(key), "error", kindError{err})
	}
}

// failedFiles names the files that a run could not move.
type failedFiles struct {
	folders int64 // of count, those that could not be read
	count   int64
	first   error
	names   []string // each once, in the order of the move
	files   map[string]int
}

// mostNames is how many places the error of a run names.
const mostNames = 20

func (f *failedFiles) add(name string, err error) {
	if f.count++; f.first == nil {
		f.first, f.files = err, map[string]int{}
	}
	if f.files[name]++; f.files[name] == 1 {
		f.names = append(f.names, name)
	}
}

func (f *failedFiles) addFolder(folder string, err error) {
	f.folders++
	f.add(folder+"/", err)
}

func (f *failedFiles) err() error {
	if f.count == 0 {
		return nil
	}
	shown, more := f.shown()
	if more > 0 {
		shown = append(shown, fmt.Sprintf("and %d more places", more))
	}
	return fmt.Errorf("%d files were not moved and stay in the old storage: %s; the first one because: %w", f.count, strings.Join(shown, ", "), f.first)
}

// shown returns the first places, and how many more there are.
func (f *failedFiles) shown() (shown []string, more int) {
	for _, name := range f.names[:min(len(f.names), mostNames)] {
		if n := f.files[name]; n > 1 {
			name += fmt.Sprintf(" (%d)", n)
		}
		shown = append(shown, name)
	}
	return shown, max(0, len(f.names)-mostNames)
}

// shownName is the name of a file in the log. For a recording it is only the folder, of its
// project and day: the name of the file is the ID of the visit.
func shownName(key string) string {
	if isRecording(key) {
		return path.Dir(key) + "/"
	}
	return key
}

// listNow is listReadable with the waiting parts.
func listNow(ctx context.Context, from BlobStore, skipped func(folder string, err error)) ([]BlobInfo, error) {
	if s3, ok := from.(*S3Store); ok {
		if err := s3.spills.scan(); err != nil {
			return nil, err
		}
	}
	return listReadable(ctx, from, skipped)
}

// movedFolders has what the server keeps in the storage. supermetry-installation.txt
// stays where it is: the server writes it in each storage, with the ID of its
// installation, and it decides whether files without an entry in the database may be
// deleted there.
var movedFolders = []string{"replay", "bundles", "difs", "difcache", "remote-symbols", "chunks"}

func listMoved(ctx context.Context, from BlobStore) ([]BlobInfo, error) {
	return listReadable(ctx, from, nil)
}

// listReadable goes on after a folder that cannot be read, and tells skipped about it. Without
// skipped, that is an error.
func listReadable(ctx context.Context, from BlobStore, skipped func(folder string, err error)) ([]BlobInfo, error) {
	var all []BlobInfo
	for _, folder := range movedFolders {
		var blobs []BlobInfo
		var err error
		if disk, ok := from.(interface {
			listReadable(ctx context.Context, prefix string, skipped func(string, error)) ([]BlobInfo, error)
		}); ok && skipped != nil {
			blobs, err = disk.listReadable(ctx, folder, skipped)
		} else {
			blobs, err = from.List(ctx, folder)
		}
		if err != nil {
			return nil, fmt.Errorf("list the files of the old storage: %w", err)
		}
		all = append(all, blobs...)
	}
	return all, nil
}

// isRecording reports whether the file grows. The name of every other file says what is
// in it, so the same name in both places should be the same file: style sheets, uploads of
// releases and what is made from them. A damaged copy is not, see readBack.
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
