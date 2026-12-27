package replay

import (
	"context"
	"crypto/rand"
	"errors"
	"io/fs"
	"os"
	"sync"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// LeftStorages deletes files in the storages of the list. A server has one of them, so that
// a storage that does not answer costs all its jobs together little time. No database
// connection is held while a storage is asked.
type LeftStorages struct {
	pool      *pgxpool.Pool
	masterKey []byte
	running   StorageSettings
	inUse     BlobStore // the running one
	open      func(StorageSettings) (BlobStore, error)

	probeWait, fileWait, prefixWait, countWait, pause time.Duration

	stat func(string) (os.FileInfo, error)

	mu     sync.Mutex
	held   bool                  // see HoldAll
	opened map[string]*leftStore // by the ID of the entry
	adding map[string]int        // the calls of NewLeft that have not ended, by folder
}

// NewLeftStorages returns the storages of the list without the running one, whose store is
// inUse. open must use the
// same folder for the waiting parts of recordings as the server, because parts that wait for
// such a storage are deleted too.
func NewLeftStorages(pool *pgxpool.Pool, masterKey []byte, running StorageSettings, inUse BlobStore, open func(StorageSettings) (BlobStore, error)) *LeftStorages {
	return &LeftStorages{
		pool: pool, masterKey: masterKey, running: running, inUse: Opened(inUse), open: open, opened: map[string]*leftStore{},
		probeWait: 20 * time.Second, fileWait: oldStorageWait, prefixWait: 2 * time.Minute, countWait: time.Hour, pause: 5 * time.Minute,
		adding: map[string]int{}, stat: os.Stat,
	}
}

// HoldAll lets the server delete in no storage of the list: it could not find out whether they
// are the ones of this installation.
func (s *LeftStorages) HoldAll() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.held = true
}

func (s *LeftStorages) isHeld() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.held
}

// leftStoreCalls is how many calls of one storage, or of one kind of its files, can hang at the
// same time. A call to a disk that is away cannot be ended.
const leftStoreCalls = 4

type leftStore struct {
	calls chan struct{} // about the storage as a whole
	count chan struct{} // of its files, which can hang at one of them
	kinds *fileKinds

	mu     sync.Mutex
	sealed string // the settings that store was opened with
	store  BlobStore
	// apart: store is not the storage in use under another address; same: it is.
	apart, same bool
	away        error // it did not answer, or is another one; not asked again before until
	until       time.Time
	noted       map[string]time.Time // see note
}

var (
	errLeftUnknown = errors.New("it is not known which storage it was")
	errLeftKeys    = errors.New("its keys cannot be read")
	errLeftBusy    = errors.New("the storage still does not answer")
	errLeftOther   = errors.New("it has the ID of another installation")
	errLeftMarker  = errors.New("it has no marker of this server: is its disk mounted?")
	errLeftConfirm = errors.New("an administrator has to confirm that it is a storage of this server")

	errLeftHeld = errors.New("the server could not check the storages at its start, so it deletes nothing there: restart it")

	// These are about the storage in use, see checkInUse. To give up a storage does not help.
	errUsedOther = errors.New("a server that started later uses another one, so this server deletes nothing for it")
	errUsedLost  = errors.New("it does not have the ID of this installation any more: is its disk mounted? If it is, the server writes a new ID within a day, and it counts from the next restart on")

	// errLeftInUse is no failure: the caller cleans the storage in use.
	errLeftInUse = errors.New("it is the storage in use")
)

// leftRemoval is the deletion of a file or a folder and how long it may take in one storage.
type leftRemoval struct {
	name   string
	wait   time.Duration
	remove removal
}

func (s *LeftStorages) list(ctx context.Context) ([]LeftStorage, error) {
	var raw []byte
	err := s.pool.QueryRow(ctx, `select settings->'replay_left_storages' from instance_settings where id`).Scan(&raw)
	if err != nil {
		return nil, &placeError{listPlace, err}
	}
	list, err := DecodeLeft(raw)
	if err != nil {
		return nil, &placeError{listPlace, err}
	}
	return list, nil
}

// clean deletes in each storage of the list. The caller cleans the storage in use, and the old
// one of a move. If it does so before, no file is missed when someone stops the use of that one
// in between: it is on the list by now. If only the storage in use tells which files are to be
// deleted, it must be the last one. refused has the storages that failed before, which are not asked again, and gets those
// that fail now.
func (s *LeftStorages) clean(ctx context.Context, what leftRemoval, refused map[string]error) (freed int64, err error) {
	list, err := s.list(ctx)
	if err != nil {
		return 0, &OldStorageError{cause: err, left: true}
	}
	var failed error
	for _, entry := range list {
		if err := refused[entry.ID]; err != nil {
			failed = errors.Join(failed, err)
			continue
		}
		more, _, err := s.cleanOne(ctx, entry, what)
		freed += more
		if err != nil && !errors.Is(err, errLeftInUse) {
			err = &OldStorageError{cause: err, left: true}
			refused[entry.ID] = err
			failed = errors.Join(failed, err)
		}
	}
	return freed, failed
}

// cleanOne reports whether the storage was reached: then an error is about this file. The error
// is errLeftInUse, and nothing is deleted, if it is the storage in use.
func (s *LeftStorages) cleanOne(ctx context.Context, entry LeftStorage, what leftRemoval) (freed int64, reached bool, err error) {
	left, store, err := s.reach(ctx, entry)
	if err != nil {
		return 0, errors.Is(err, errLeftInUse), err
	}
	if freed, err = left.kinds.remove(ctx, store, what.name, what.wait, what.remove); errors.Is(err, errVanished) {
		s.noteVanished(ctx, entry) // the storage does not refuse
	} else {
		s.note(ctx, left, entry, lookDeleted, err)
	}
	return freed, !errors.Is(err, context.DeadlineExceeded) && !errors.Is(err, errLeftBusy), err
}

// reach returns the storage if the server may delete there.
func (s *LeftStorages) reach(ctx context.Context, entry LeftStorage) (*leftStore, BlobStore, error) {
	settings, err := entry.settings(s.masterKey)
	if settings.Backend.V == "" {
		return nil, nil, errLeftUnknown
	}
	if samePlaceAs(settings, s.running) {
		return nil, nil, errLeftInUse
	}
	if s.isHeld() { // to confirm it does not help
		return nil, nil, errLeftHeld
	}
	if entry.Unconfirmed {
		return nil, nil, errLeftConfirm
	}
	if err != nil || settings.Backend.V == "s3" && settings.S3.V.SecretKey == "" {
		return nil, nil, errLeftKeys
	}
	left := s.storeOf(entry)
	if err := left.isAway(); err != nil {
		return nil, nil, err
	}
	store, err := within(ctx, left.calls, s.probeWait, func(ctx context.Context) (BlobStore, error) {
		return s.probe(ctx, left, entry, settings)
	})
	if errors.Is(err, errLeftInUse) {
		return nil, nil, err
	}
	s.note(ctx, left, entry, lookSeen, err)
	if err != nil {
		if ctx.Err() == nil && !inOtherPlace(err) {
			left.pause(err, s.pause)
		}
		return nil, nil, err
	}
	left.kinds.survey(ctx, store)
	return left, store, nil
}

func (s *LeftStorages) storeOf(entry LeftStorage) *leftStore {
	s.mu.Lock()
	defer s.mu.Unlock()
	left := s.opened[entry.ID]
	if left == nil {
		left = &leftStore{calls: make(chan struct{}, leftStoreCalls), count: make(chan struct{}, leftStoreCalls), kinds: newFileKinds(s.pool, entry.Marker, s.probeWait)}
		s.opened[entry.ID] = left
	}
	left.mu.Lock()
	defer left.mu.Unlock()
	if left.sealed != string(entry.Storage) { // new keys
		left.sealed, left.store, left.apart, left.same, left.away = string(entry.Storage), nil, false, false, nil
	}
	return left
}

func (l *leftStore) isAway() error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.away != nil && time.Now().Before(l.until) {
		return l.away
	}
	return nil
}

func (l *leftStore) pause(err error, pause time.Duration) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.away, l.until = err, time.Now().Add(pause)
}

// within ends to wait after the given time, also for a call that does not end itself. As many as
// calls has room for can hang.
func within[T any](ctx context.Context, calls chan struct{}, wait time.Duration, call func(context.Context) (T, error)) (T, error) {
	type answer struct {
		value T
		err   error
	}
	var none T
	select {
	case calls <- struct{}{}:
	default:
		return none, errLeftBusy
	}
	short, cancel := context.WithTimeout(ctx, wait)
	defer cancel()
	answers := make(chan answer, 1)
	go func() {
		defer func() { <-calls }()
		value, err := call(short)
		answers <- answer{value, err}
	}()
	select {
	case got := <-answers:
		return got.value, got.err
	case <-short.Done():
		return none, short.Err()
	}
}

// probe opens the storage and makes sure that it is the one of the list: a disk that is not
// mounted shows an empty folder, and that is not "nothing to delete".
func (s *LeftStorages) probe(ctx context.Context, left *leftStore, entry LeftStorage, settings StorageSettings) (BlobStore, error) {
	if same, err := IsPlace(settings, s.running); err != nil {
		return nil, err
	} else if same {
		return nil, errLeftInUse
	}
	if settings.Backend.V != "s3" { // to open it would create the folder
		if info, err := os.Stat(settings.Dir.V); errors.Is(err, fs.ErrNotExist) || err == nil && !info.IsDir() {
			return nil, errLeftMarker
		} else if err != nil {
			return nil, err
		}
	}
	left.mu.Lock()
	store, sealed, apart, inUse := left.store, left.sealed, left.apart, left.same
	left.mu.Unlock()
	if store == nil {
		var err error
		if store, err = s.open(settings); err != nil {
			return nil, err
		}
		left.mu.Lock()
		if left.store == nil && left.sealed == sealed {
			left.store = store
		}
		left.mu.Unlock()
	}
	if !apart && !inUse && sameBucket(settings, s.running) {
		err := s.checkApart(ctx, store)
		if inUse = errors.Is(err, errLeftInUse); err != nil && !inUse {
			return nil, err
		}
		left.mu.Lock()
		if left.sealed == sealed {
			left.apart, left.same = !inUse, inUse
		}
		left.mu.Unlock()
	}
	if inUse {
		return nil, errLeftInUse
	}
	// Both are needed: another installation can have taken the place over, and a copy of the
	// folder can have the one without the other.
	ours, err := isOurs(ctx, s.pool, store)
	if err != nil {
		return nil, err
	}
	marker := markerKey(entry.Marker)
	marked, err := blobExists(ctx, store, marker)
	if err != nil {
		return nil, err
	}
	if marked && ours {
		return store, nil
	}
	if marked || ours {
		return nil, errLeftConfirm
	}
	return nil, withoutMarker(ctx, store)
}

// checkApart finds out whether a bucket with the name of the one in use is that one, under
// another address: a file in the one shows up in the other. Then the files are still needed.
func (s *LeftStorages) checkApart(ctx context.Context, store BlobStore) error {
	key := markerKey(rand.Text() + "-same")
	if err := putMarker(ctx, s.inUse, key, "test\n"); err != nil {
		return &placeError{usedPlace, err}
	}
	same, err := blobExists(ctx, store, key)
	clean, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	if _, deleteErr := s.inUse.Delete(clean, key); deleteErr != nil && err == nil && !same {
		err = &placeError{usedPlace, deleteErr}
	}
	if same {
		return errLeftInUse
	}
	return err
}

// checkInUse returns an error unless the storage in use is known to be the one that had the ID of
// this installation at the start, and still has it.
func (s *LeftStorages) checkInUse(ctx context.Context) error {
	if s.isHeld() {
		return errLeftHeld
	}
	var used []byte
	if err := s.pool.QueryRow(ctx, `select settings->'replay_storage_used' from instance_settings where id`).Scan(&used); err != nil {
		return &placeError{listPlace, err}
	}
	if _, place := openUsed(s.masterKey, used); place != nil && !samePlaceAs(*place, s.running) {
		return &placeError{usedPlace, errUsedOther}
	}
	if !hadID(s.masterKey, used, s.running) {
		return &placeError{usedPlace, errUsedLost}
	}
	ours, err := isOurs(ctx, s.pool, s.inUse)
	if err == nil && !ours {
		err = errUsedLost
	}
	if err != nil && !inOtherPlace(err) {
		err = &placeError{usedPlace, err}
	}
	return err
}

// isOurs reports whether the storage has the ID of this installation. That of another one is
// an error; without an ID it is not known.
func isOurs(ctx context.Context, data rowQuerier, store BlobStore) (bool, error) {
	id, err := readInstallationID(ctx, store)
	if errors.Is(err, fs.ErrNotExist) || err == nil && id == "" {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	owner, err := loadStorageOwner(ctx, data)
	if err != nil {
		return false, &placeError{listPlace, err}
	}
	if id != owner.ID {
		return false, errLeftOther
	}
	return true, nil
}

// withoutMarker returns why nothing is deleted in a storage that has neither the marker nor
// the ID: it could not be marked when it was left, or a folder is the one of a disk that is not
// mounted.
func withoutMarker(ctx context.Context, store BlobStore) error {
	walker, ok := store.(BlobWalker)
	if _, bucket := store.(*S3Store); bucket || !ok {
		return errLeftConfirm
	}
	for _, folder := range movedFolders {
		err := walker.Walk(ctx, folder, func(BlobInfo) error { return errLeftConfirm })
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
	}
	return errLeftMarker
}

// erasingStore deletes also in the storages of the list. The rest is about the store alone.
type erasingStore struct {
	BlobStore
	left *LeftStorages
}

// Erasing returns the store for the deletion of what a person, a project or a release has:
// its deletions have an OldStorageError if a storage of the list was not cleaned.
func Erasing(store BlobStore, left *LeftStorages) BlobStore {
	if store == nil || left == nil {
		return store
	}
	return erasingStore{store, left}
}

func (s erasingStore) Delete(ctx context.Context, key string) (int64, error) {
	freed, oldErr, err := NewDeletions(s).Delete(ctx, key)
	return freed, joinOld(oldErr, err)
}

func (s erasingStore) DeletePrefix(ctx context.Context, prefix string) (int64, error) {
	freed, oldErr, err := NewDeletions(s).DeletePrefix(ctx, prefix)
	return freed, joinOld(oldErr, err)
}

func (s erasingStore) Walk(ctx context.Context, prefix string, visit func(BlobInfo) error) error {
	return walkBlobs(ctx, s.BlobStore, prefix, visit)
}

// InUse returns the store without the storages of the list.
func InUse(store BlobStore) BlobStore {
	if erasing, ok := store.(erasingStore); ok {
		return erasing.BlobStore
	}
	return store
}

// LeftOnly returns a store that deletes only in the storages of the list, or nil if there are
// none.
func LeftOnly(ctx context.Context, store BlobStore) (*LeftDeletions, error) {
	erasing, ok := store.(erasingStore)
	if !ok {
		return nil, nil
	}
	list, err := erasing.left.list(ctx)
	if err != nil {
		return nil, &OldStorageError{cause: err, left: true}
	}
	if len(list) == 0 {
		return nil, nil
	}
	return &LeftDeletions{left: erasing.left, storages: len(list), refused: map[string]error{}}, nil
}

// LeftDeletions deletes several files in the storages of the list. One that has failed is not
// asked again.
type LeftDeletions struct {
	left     *LeftStorages
	storages int
	refused  map[string]error
}

// Over tells whether every storage has failed, so that more files are of no use now.
func (d *LeftDeletions) Over() bool { return len(d.refused) >= d.storages }

func (d *LeftDeletions) Delete(ctx context.Context, key string) (int64, error) {
	return d.left.clean(ctx, d.left.file(key), d.refused)
}

func (d *LeftDeletions) DeletePrefix(ctx context.Context, prefix string) (int64, error) {
	return d.left.clean(ctx, d.left.folder(prefix), d.refused)
}

func (s *LeftStorages) file(key string) leftRemoval {
	return leftRemoval{key, s.fileWait, func(ctx context.Context, store BlobStore) (int64, error) { return store.Delete(ctx, key) }}
}

func (s *LeftStorages) folder(prefix string) leftRemoval {
	return leftRemoval{prefix, s.prefixWait, func(ctx context.Context, store BlobStore) (int64, error) { return store.DeletePrefix(ctx, prefix) }}
}

// OnlyOld reports whether err is only about storages that are not in use: the one in use has
// deleted everything.
func OnlyOld(err error) bool {
	if _, old := err.(*OldStorageError); old {
		return true
	}
	if wrapped := errors.Unwrap(err); wrapped != nil {
		return OnlyOld(wrapped)
	}
	joined, ok := err.(interface{ Unwrap() []error })
	if !ok {
		return false
	}
	for _, err := range joined.Unwrap() {
		if !OnlyOld(err) {
			return false
		}
	}
	return true
}
