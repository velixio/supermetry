package replay

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// MovingStore is the storage of the server while files may still be in the one before.
// What the server deletes is deleted in both, and a file that is not moved yet is read
// from the old one. New files, lists and sizes are only about the new one.
type MovingStore struct {
	BlobStore // the new one
	pool      *pgxpool.Pool
	request   *MoveRequest
	open      func() (BlobStore, error)
	turns     moveTurns
	// over: nothing of this request is in the old storage. That never changes back,
	// because a new request needs a restart.
	over atomic.Bool
	// recount: something was deleted in the old storage, so the number of the files that
	// were left there may be lower.
	recount atomic.Bool
	// oldFailed: the last run ended with an error of the old storage.
	oldFailed atomic.Bool
	// oldRefuses: the last deletion in the old storage failed. That says nothing about the files
	// that are not copied yet, so it is only for the pause of the move.
	oldRefuses atomic.Bool
	putOff     atomic.Bool // another server moved recordings at the last try

	// oldWait is how long the deletion of one file waits for the old storage.
	oldWait time.Duration

	mu      sync.Mutex
	old     BlobStore
	kinds   *fileKinds // of its files, under the ID of the request
	counted time.Time
	paused  time.Time // until then no run, while the old storage refuses deletions

	// unread are copies in the new storage that did not read back as they were written, and
	// could not be deleted. Only the move uses it, under its lock.
	unread map[string]bool
	// later are the files that come after the one that is moved now. Only the move uses it too.
	later []BlobInfo
	// stayed are the files, and the folders that cannot be read, that this run has left behind.
	stayed []string
}

// NewMovingStore returns a store that knows the old storage of the request. open is
// called when it is needed, and again after an error.
func NewMovingStore(pool *pgxpool.Pool, request *MoveRequest, to BlobStore, open func() (BlobStore, error)) *MovingStore {
	return &MovingStore{
		BlobStore: to, pool: pool, request: request, open: open, oldWait: oldStorageWait,
		turns: moveTurns{deleting: map[string]int{}, missed: map[string]bool{}, changed: make(chan struct{})},
	}
}

// Opened returns the storage of the server without the old one.
func Opened(store BlobStore) BlobStore {
	store = InUse(store)
	if moving, ok := store.(*MovingStore); ok {
		return moving.BlobStore
	}
	return store
}

// Walk lets the callers that can take one file after the other do so.
func (s *MovingStore) Walk(ctx context.Context, prefix string, visit func(BlobInfo) error) error {
	return walkBlobs(ctx, s.BlobStore, prefix, visit)
}

func (s *MovingStore) Open(ctx context.Context, key string) (io.ReadCloser, error) {
	reader, err := s.BlobStore.Open(ctx, key)
	if !Missing(err) || !isMoved(key) {
		return reader, err
	}
	old, _, oldErr := s.state(ctx)
	if oldErr != nil {
		return nil, fmt.Errorf("look for the file in the old storage: %w", oldErr)
	}
	if old == nil {
		return nil, err
	}
	if _, err := isOurs(ctx, s.pool, old); err != nil {
		return nil, fmt.Errorf("look for the file in the old storage: %w", err)
	}
	reader, oldErr = old.Open(ctx, key)
	if !errors.Is(oldErr, fs.ErrNotExist) {
		return reader, oldErr
	}
	return s.BlobStore.Open(ctx, key) // it can have been moved in between
}

// isMoved is false for the files that are about one storage, such as the ID of the
// installation. That of the old storage must never count for the new one.
func isMoved(key string) bool {
	folder, _, _ := strings.Cut(key, "/")
	return slices.Contains(movedFolders, folder)
}

func (s *MovingStore) Delete(ctx context.Context, key string) (int64, error) {
	freed, oldErr, err := s.deleteFile(ctx, key, askOld)
	return freed, joinOld(oldErr, err)
}

func (s *MovingStore) deleteFile(ctx context.Context, key string, rule oldRule) (freed int64, oldErr, err error) {
	short, cancel := context.WithTimeout(ctx, s.oldWait) // a person can wait for it
	defer cancel()
	return s.deleteBoth(ctx, short, key, rule, func(ctx context.Context, store BlobStore) (int64, error) {
		return store.Delete(ctx, key)
	})
}

func (s *MovingStore) DeletePrefix(ctx context.Context, prefix string) (int64, error) {
	freed, oldErr, err := s.deleteFolder(ctx, prefix, askOld)
	return freed, joinOld(oldErr, err)
}

func (s *MovingStore) deleteFolder(ctx context.Context, prefix string, rule oldRule) (freed int64, oldErr, err error) {
	return s.deleteBoth(ctx, ctx, prefix, rule, func(ctx context.Context, store BlobStore) (int64, error) {
		return store.DeletePrefix(ctx, prefix)
	})
}

func joinOld(oldErr, err error) error {
	if oldErr == nil {
		return err
	}
	return errors.Join(oldErr, err)
}

// Deletions deletes several files. Once the old storage has failed, it is not asked again,
// because each file could take oldStorageWait there.
//
// With a store of Erasing it also deletes in the storages of the list, each with the same rule.
type Deletions struct {
	store   BlobStore
	oldErr  error
	left    *LeftStorages
	refused map[string]error
}

func NewDeletions(store BlobStore) *Deletions {
	d := &Deletions{store: InUse(store), refused: map[string]error{}}
	if erasing, ok := store.(erasingStore); ok {
		d.left = erasing.left
	}
	return d
}

// Delete returns the error of the old storage apart, also for the files that it was not
// asked for any more: they can still be there. A file that is not there is no error.
func (d *Deletions) Delete(ctx context.Context, key string) (freed int64, oldErr, err error) {
	if moving, ok := d.store.(*MovingStore); ok {
		freed, oldErr, err = d.both(func(rule oldRule) (int64, error, error) { return moving.deleteFile(ctx, key, rule) })
	} else {
		freed, err = d.store.Delete(ctx, key)
	}
	if errors.Is(err, fs.ErrNotExist) {
		err = nil
	}
	if d.left == nil {
		return freed, oldErr, err
	}
	more, leftErr := d.left.clean(ctx, d.left.file(key), d.refused)
	return freed + more, joinOld(oldErr, leftErr), err
}

// DeletePrefix does the same for all files of a folder.
func (d *Deletions) DeletePrefix(ctx context.Context, prefix string) (freed int64, oldErr, err error) {
	if moving, ok := d.store.(*MovingStore); ok {
		freed, oldErr, err = d.both(func(rule oldRule) (int64, error, error) { return moving.deleteFolder(ctx, prefix, rule) })
	} else {
		freed, err = d.store.DeletePrefix(ctx, prefix)
	}
	if d.left == nil {
		return freed, oldErr, err
	}
	more, leftErr := d.left.clean(ctx, d.left.folder(prefix), d.refused)
	return freed + more, joinOld(oldErr, leftErr), err
}

func (d *Deletions) both(remove func(oldRule) (freed int64, oldErr, err error)) (freed int64, oldErr, err error) {
	if d.oldErr != nil {
		freed, _, err = remove(skipOld)
		return freed, d.oldErr, err
	}
	freed, oldErr, err = remove(askOld)
	d.oldErr = oldErr
	return freed, oldErr, err
}

// oldRule is what a deletion does with the old storage of a move.
type oldRule int

const (
	askOld  oldRule = iota
	skipOld         // it has failed before
	onlyOld         // the new one has deleted the file before
)

const oldStorageWait = 20 * time.Second

type removal func(context.Context, BlobStore) (int64, error)

// deleteBoth has no error only if both storages were cleaned, or if the old one is to be
// skipped. The new one is cleaned in any case, except with onlyOld. The call takes its turn also when nothing
// uses the old storage any more: the copy of a file can still be under way.
func (s *MovingStore) deleteBoth(ctx, oldCtx context.Context, name string, rule oldRule, remove removal) (freed int64, oldErr, err error) {
	end, oldErr := s.turns.startDelete(oldCtx, name)
	if oldErr == nil {
		if rule != skipOld {
			freed, oldErr = s.deleteOld(oldCtx, name, remove)
		}
		cleaned := oldErr == nil && rule != skipOld
		defer func() { end(cleaned) }()
	}
	if oldErr != nil && !s.over.Load() {
		oldErr = &OldStorageError{cause: oldErr}
	}
	if rule == onlyOld {
		return freed, oldErr, nil
	}
	more, err := remove(ctx, s.BlobStore)
	return freed + more, oldErr, err
}

// deleteOld deletes only in a storage that has the marker of the move and the ID of this
// installation. A disk that is not mounted shows an empty folder, and that is not "nothing to
// delete".
func (s *MovingStore) deleteOld(ctx context.Context, name string, remove removal) (int64, error) {
	old, err := s.markedOld(ctx)
	if err != nil || old == nil {
		return 0, err
	}
	s.recount.Store(true)
	freed, err := s.kindsOf("").remove(ctx, old, name, 0, remove)
	s.noteDeletion(ctx, err)
	return freed, err
}

func (s *MovingStore) noteDeletion(ctx context.Context, err error) {
	if ctx.Err() == nil && !inOtherPlace(err) && !errors.Is(err, errVanished) {
		s.oldRefuses.Store(err != nil && !errors.Is(err, fs.ErrNotExist))
	}
}

// deleteMoved deletes a file of the old storage during the move.
func (s *MovingStore) deleteMoved(ctx context.Context, from BlobStore, key string) error {
	err := s.kindsOf("").removeListed(ctx, from, key, s.stayed, s.later)
	s.noteDeletion(ctx, err)
	return err
}

// refusedPause is how long the move waits after a run in which the old storage refused every
// deletion: the next one reads all its files again to compare them.
const refusedPause = 15 * time.Minute

func (s *MovingStore) pause() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.paused = time.Now().Add(refusedPause)
}

func (s *MovingStore) isPaused() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.oldRefuses.Load() && time.Now().Before(s.paused)
}

// markedOld returns the old storage if it has the marker, and nil if it has no files any
// more.
func (s *MovingStore) markedOld(ctx context.Context) (BlobStore, error) {
	for range 2 {
		old, checkpoint, err := s.state(ctx)
		if err != nil || old == nil {
			return nil, err
		}
		if !checkpoint.Started {
			return nil, errNotBegun
		}
		marked, err := blobExists(ctx, old, markerKey(checkpoint.ID))
		if err != nil {
			return nil, err
		}
		if marked {
			ours, err := isOurs(ctx, s.pool, old)
			if err == nil && !ours {
				if err = errOldID; !checkpoint.Owned { // a move of an older version gets it soon
					err = errNotBegun
				}
			}
			if err == nil {
				s.kindsOf(checkpoint.ID).survey(ctx, old)
			}
			return old, err
		}
		// Or the move has just ended.
	}
	return nil, errNoMarker
}

// recountEvery is how often the files that a finished move has left are counted, if
// nothing was deleted there.
const recountEvery = time.Hour

const recountLimit = 5 * time.Minute

func (s *MovingStore) recountDue() bool {
	deleted := s.recount.Swap(false)
	s.mu.Lock()
	defer s.mu.Unlock()
	if !deleted && time.Since(s.counted) < recountEvery {
		return false
	}
	s.counted = time.Now()
	return true
}

// state returns the old storage, or nil if nothing of this request is there any more.
func (s *MovingStore) state(ctx context.Context) (BlobStore, migrationCheckpoint, error) {
	if s.over.Load() {
		return nil, migrationCheckpoint{}, nil
	}
	checkpoint, err := loadMigrationCheckpoint(ctx, s.pool)
	if err != nil {
		return nil, checkpoint, err
	}
	if s.isOver(checkpoint) {
		s.over.Store(true)
		return nil, checkpoint, nil
	}
	old, err := s.oldStorage()
	return old, checkpoint, err
}

func (s *MovingStore) isOver(checkpoint migrationCheckpoint) bool {
	return !s.request.is(checkpoint) || checkpoint.Complete && checkpoint.Version >= MoveVersion && checkpoint.Left == 0
}

// kindsOf returns what the server knows of the kinds of files in the old storage. Without an ID it
// is that of the last call with one, which comes with the look for the marker.
func (s *MovingStore) kindsOf(id string) *fileKinds {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.kinds == nil || id != "" && s.kinds.key != id {
		s.kinds = newFileKinds(s.pool, id, s.oldWait)
	}
	return s.kinds
}

// oldStorage opens it once: two stores of one S3 storage would not know of each other's
// waiting parts.
func (s *MovingStore) oldStorage() (BlobStore, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.old == nil {
		old, err := s.open()
		if err != nil {
			return nil, fmt.Errorf("open the old storage: %w", err)
		}
		s.old = old
	}
	return s.old, nil
}

// moveTurns keeps the move away from the files that are being deleted. A deletion waits
// only while its own file is moved, and stops the copy.
type moveTurns struct {
	mu       sync.Mutex
	moving   *moveTurn // nil between two files
	deleting map[string]int
	// missed are deletions that did not reach the old storage. Some callers do not try
	// again, so the move deletes these files instead of moving them.
	missed  map[string]bool
	changed chan struct{} // closed and replaced at the end of a turn
}

type moveTurn struct {
	key string
	// unwanted: a deletion waits for the end.
	unwanted atomic.Bool
}

func covers(name, key string) bool {
	return key == name || strings.HasPrefix(key, strings.TrimSuffix(name, "/")+"/")
}

func (t *moveTurns) startDelete(ctx context.Context, name string) (end func(done bool), err error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.deleting[name]++ // from now on the move does not begin with such a file
	end = func(done bool) {
		t.mu.Lock()
		defer t.mu.Unlock()
		t.endDelete(name, done)
	}
	for t.moving != nil && covers(name, t.moving.key) {
		t.moving.unwanted.Store(true)
		if err := t.wait(ctx); err != nil {
			t.endDelete(name, false)
			return nil, fmt.Errorf("wait for the move of the file: %w", err)
		}
	}
	return end, nil
}

func (t *moveTurns) endDelete(name string, done bool) {
	if t.deleting[name]--; t.deleting[name] == 0 {
		delete(t.deleting, name)
	}
	if done {
		delete(t.missed, name)
	} else if !strings.HasPrefix(name, chunkFolder) { // which can be needed again
		t.missed[name] = true
	}
	t.signal()
}

// startMove returns the turn, and whether the file was to be deleted before.
func (t *moveTurns) startMove(ctx context.Context, key string) (turn *moveTurn, missed bool, err error) {
	t.mu.Lock()
	defer t.mu.Unlock()
	for anyCovers(t.deleting, key) {
		if err := t.wait(ctx); err != nil {
			return nil, false, err
		}
	}
	t.moving = &moveTurn{key: key}
	return t.moving, anyCovers(t.missed, key), nil
}

func (t *moveTurns) endMove() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.moving = nil
	t.signal()
}

// wait gives the lock away until something has changed.
func (t *moveTurns) wait(ctx context.Context) error {
	changed := t.changed
	t.mu.Unlock()
	defer t.mu.Lock()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-changed:
		return nil
	}
}

func (t *moveTurns) signal() {
	close(t.changed)
	t.changed = make(chan struct{})
}

func anyCovers[V any](names map[string]V, key string) bool {
	for name := range names {
		if covers(name, key) {
			return true
		}
	}
	return false
}
