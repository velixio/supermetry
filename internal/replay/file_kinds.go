package replay

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// The marks of a storage that is not in use can be on a disk that is there, and its files on
// another one below it that is not. Then "the file is not there" does not mean that it is deleted.
//
// So the server remembers which kinds of files the storage has (old_storage_kinds): replay,
// bundles and so on. A file of the kind that is there proves that its disk is. If none is there, the
// kind has vanished, and a deletion that finds nothing fails, unless the server has deleted the last
// file itself. To know that also after a crash, or after a look or an answer that failed, it notes
// "emptying" before each deletion that can take the last file, while the files are still there to
// see. The next look that works ends that: with a file the kind stays, without one it is forgotten.
//
// What is accepted: a disk that goes away between that note and the next look that works counts as
// emptied if the deletion did not take the last file after all. That is a moment, or longer after a
// timeout or a crash. A kind that the server has never seen in the
// storage cannot be missed.
type fileKinds struct {
	pool *pgxpool.Pool
	key  string        // of the marker of the storage
	wait time.Duration // for a look

	mu       sync.Mutex
	kinds    map[string]*fileKind
	surveyAt time.Time // no survey before
}

type fileKind struct {
	name  string
	calls chan struct{} // apart from the other kinds, whose disk can be another one

	// looking has room for one, while old_storage_kinds follows a look, so that an older look does
	// not undo a newer one.
	looking chan struct{}
	witness string // a file that was there

	mu       sync.Mutex
	removing map[string]int // what is being deleted now, without the slash at the end
	// touched has what else was deleted since track; nil without it.
	touched map[string]bool
}

var errVanished = errors.New("it had files of this kind, and none is there now: is their disk mounted?")

func newFileKinds(pool *pgxpool.Pool, key string, wait time.Duration) *fileKinds {
	return &fileKinds{pool: pool, key: key, wait: wait, kinds: map[string]*fileKind{}}
}

// of returns the kind of a file or a folder.
func (k *fileKinds) of(name string) *fileKind {
	name, _, _ = strings.Cut(name, "/")
	k.mu.Lock()
	defer k.mu.Unlock()
	kind := k.kinds[name]
	if kind == nil {
		kind = &fileKind{name: name, calls: make(chan struct{}, leftStoreCalls), looking: make(chan struct{}, 1), removing: map[string]int{}}
		k.kinds[name] = kind
	}
	return kind
}

// lock waits for the turn to look.
func (k *fileKind) lock(ctx context.Context) (unlock func(), err error) {
	select {
	case k.looking <- struct{}{}:
		return func() { <-k.looking }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// begin notes that a file or a folder is being deleted, until end is called.
func (k *fileKind) begin(name string) (end func()) {
	name = strings.TrimSuffix(name, "/")
	k.mu.Lock()
	defer k.mu.Unlock()
	k.removing[name]++
	return sync.OnceFunc(func() {
		k.mu.Lock()
		defer k.mu.Unlock()
		if k.removing[name]--; k.removing[name] == 0 {
			delete(k.removing, name)
		}
	})
}

func (k *fileKind) beingRemoved() map[string]int {
	k.mu.Lock()
	defer k.mu.Unlock()
	return maps.Clone(k.removing)
}

// coveredBy reports whether the file or one of its folders is in names.
func coveredBy[V any](names map[string]V, key string) bool {
	for len(names) > 0 {
		if _, ok := names[key]; ok {
			return true
		}
		at := strings.LastIndexByte(key, '/')
		if at < 0 {
			break
		}
		key = key[:at]
	}
	return false
}

const (
	// witnessLook is how many files a look sees for the one that it remembers. Deletions go by
	// name, and so does the listing of a bucket: the first one would be the next that is deleted.
	witnessLook = 100
	// quick: the looks of a deletion have only this part of the time of others, so that the deletion
	// has time left too.
	quick = 4
	// removedLook is after how many files that are being deleted a look gives up to find another.
	removedLook = 5000
)

// look looks for a file that nobody deletes now, the witness. seen tells whether there is any
// file. The caller has the turn of the kind.
func (k *fileKinds) look(ctx context.Context, kind *fileKind, store BlobStore, wait time.Duration) (witness string, seen bool, err error) {
	known, removing, enough := kind.witness, kind.beingRemoved(), errors.New("enough")
	removed := func(key string) bool { return coveredBy(removing, key) }
	type sight struct {
		witness string
		seen    bool
	}
	got, err := within(ctx, kind.calls, wait, func(ctx context.Context) (got sight, err error) {
		if known != "" && !removed(known) {
			// If it cannot be read, the listing may still have it, or another one.
			if there, err := blobExists(ctx, store, known); there && err == nil {
				return sight{known, true}, nil
			}
		}
		others, taken := 0, 0
		err = walkBlobs(ctx, store, kind.name+"/", func(blob BlobInfo) error {
			got.seen = true
			if removed(blob.Key) {
				if taken++; taken == removedLook {
					return enough
				}
				return nil
			}
			got.witness = blob.Key
			if others++; others == witnessLook {
				return enough
			}
			return nil
		})
		if got.seen || errors.Is(err, fs.ErrNotExist) {
			err = nil
		}
		return got, err
	})
	if err != nil {
		return "", false, KindError(err)
	}
	kind.witness = got.witness
	return got.witness, got.seen, nil
}

type kindState int

const (
	kindUnknown  kindState = iota // the storage has none, and the server knows of none
	kindThere                     // it has files
	kindEmptied                   // the server has deleted the last one
	kindVanished                  // it had files, and has none
	// kindForgotten: it has none, and the note that the last one is being deleted has just been ended
	// by somebody else: by the move, or by another server. Most likely they are deleted, but that is
	// no proof for a caller that would delete the only copy.
	kindForgotten
)

// settle looks at a kind and stores what follows from it. freed: the server has just deleted files
// of it, so that none is what it expects.
func (k *fileKinds) settle(ctx context.Context, kind *fileKind, store BlobStore, freed bool) (kindState, error) {
	return k.settleIn(ctx, kind, store, freed, k.wait)
}

func (k *fileKinds) settleIn(ctx context.Context, kind *fileKind, store BlobStore, freed bool, wait time.Duration) (kindState, error) {
	unlock, err := kind.lock(ctx)
	if err != nil {
		return kindUnknown, err
	}
	defer unlock()
	_, seen, err := k.look(ctx, kind, store, wait)
	if err != nil {
		return kindUnknown, err
	}
	if seen {
		// A deletion that goes on can still take the last one.
		if _, err := k.pool.Exec(ctx, `
			insert into old_storage_kinds as k (storage, kind) values ($1, $2)
			on conflict (storage, kind) do update set emptying=false where k.emptying and $3`, k.key, kind.name, len(kind.beingRemoved()) == 0); err != nil {
			return kindUnknown, kindsError(err)
		}
		return kindThere, nil
	}
	var emptied, there, noted bool
	if err := k.pool.QueryRow(ctx, `
		with emptied as (delete from old_storage_kinds where storage=$1 and kind=$2 and (emptying or $3) returning 1)
		select exists(select 1 from emptied), exists(select 1 from old_storage_kinds where storage=$1 and kind=$2),
			exists(select 1 from old_storage_kinds where storage=$1 and kind=$2 and (emptying or $3))`,
		k.key, kind.name, freed).Scan(&emptied, &there, &noted); err != nil {
		return kindUnknown, kindsError(err)
	}
	switch {
	case emptied:
		return kindEmptied, nil
	case !there:
		return kindUnknown, nil
	case !noted:
		return kindVanished, nil // whatever another server has noted since
	}
	// The statement saw the note, and did not get to delete it: the move does not take the turn of the
	// kind, and another server has its own. They have either forgotten the kind, or seen files of it.
	if err := k.pool.QueryRow(ctx, `select exists(select 1 from old_storage_kinds where storage=$1 and kind=$2)`, k.key, kind.name).Scan(&there); err != nil {
		return kindUnknown, kindsError(err)
	}
	if there {
		return kindVanished, nil
	}
	return kindForgotten, nil
}

func kindsError(err error) error {
	return &placeError{listPlace, fmt.Errorf("the kinds of files in a storage used before: %w", err)}
}

// remove deletes a file or a folder. It returns errVanished if the storage has none of the kind
// any more and the server has not deleted the last one. A file that is not there is no error.
// Without wait, the deletion has only the time of ctx, and the caller waits for its end.
func (k *fileKinds) remove(ctx context.Context, store BlobStore, name string, wait time.Duration, remove removal) (int64, error) {
	kind := k.of(name)
	var known bool
	if err := k.pool.QueryRow(ctx, `select exists(select 1 from old_storage_kinds where storage=$1 and kind=$2)`, k.key, kind.name).Scan(&known); err != nil {
		return 0, kindsError(err)
	}
	end := kind.begin(name)
	kind.touch(name)
	others, emptying := false, false // nothing can vanish of a kind that is not known
	if known {
		var err error
		if others, emptying, err = k.prepare(ctx, kind, store); err != nil {
			end()
			return 0, err
		}
	}
	// The deletion of a big folder goes on when nobody waits any more.
	call := func(ctx context.Context) (int64, error) {
		defer end()
		return remove(ctx, store)
	}
	var freed int64
	var err error
	if wait == 0 {
		freed, err = call(ctx)
	} else {
		freed, err = within(ctx, kind.calls, wait, call)
	}
	if errors.Is(err, errLeftBusy) {
		end()
	}
	if errors.Is(err, fs.ErrNotExist) {
		err = nil
	}
	if others || !known && freed == 0 || errors.Is(err, errLeftBusy) || errors.Is(err, context.DeadlineExceeded) || ctx.Err() != nil {
		return freed, err // and the next look settles what was noted
	}
	state, lookErr := k.settleIn(context.WithoutCancel(ctx), kind, store, freed > 0 || emptying && err == nil, k.wait/quick)
	switch {
	case err != nil:
		return freed, err
	case state == kindVanished:
		return freed, errVanished
	case lookErr != nil && (freed > 0 || emptying):
		slog.DebugContext(ctx, "a storage used before was not looked at after a deletion", "error", KindError(lookErr))
		return freed, nil
	}
	return freed, lookErr
}

// prepare is for a deletion that begins. others tells whether the storage has another file of the
// kind; emptying is noted if it has only what is being deleted.
func (k *fileKinds) prepare(ctx context.Context, kind *fileKind, store BlobStore) (others, emptying bool, err error) {
	unlock, err := kind.lock(ctx)
	if err != nil {
		return false, false, err
	}
	defer unlock()
	witness, seen, err := k.look(ctx, kind, store, k.wait/quick)
	if errors.Is(err, context.DeadlineExceeded) && ctx.Err() == nil {
		// Many empty folders take long to look through, but a mount that hangs does not answer
		// either, and can be gone soon. So the deletion begins, and nothing is noted: only a look
		// after it can tell whether it did anything.
		return false, false, nil
	}
	if err != nil {
		return false, false, err
	}
	if witness != "" || !seen {
		return witness != "", false, nil
	}
	if err := k.noteEmptying(ctx, kind); err != nil {
		return false, false, err
	}
	return false, true, nil
}

// noteEmptying notes that the files that are being deleted can be the last ones. The caller has the
// turn of the kind.
func (k *fileKinds) noteEmptying(ctx context.Context, kind *fileKind) error {
	if _, err := k.pool.Exec(ctx, `update old_storage_kinds set emptying=true where storage=$1 and kind=$2`, k.key, kind.name); err != nil {
		return kindsError(err)
	}
	return nil
}

const (
	surveyWait  = 2 * time.Second // so that a storage that is slow to list holds up no deletion
	surveyEvery = 5 * time.Minute
)

// survey remembers which kinds the storage has, now and then when the server uses it, so that
// they can be missed later.
func (k *fileKinds) survey(ctx context.Context, store BlobStore) {
	k.mu.Lock()
	due := time.Now().After(k.surveyAt)
	if due {
		k.surveyAt = time.Now().Add(surveyEvery)
	}
	k.mu.Unlock()
	if !due {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, surveyWait)
	defer cancel()
	var looks sync.WaitGroup
	for _, folder := range movedFolders { // at once: one that hangs must not use up the time of the others
		looks.Go(func() {
			if _, err := k.settle(ctx, k.of(folder), store, false); err != nil {
				slog.DebugContext(ctx, "a storage used before was not looked at", "kind", folder, "error", KindError(err))
			}
		})
	}
	looks.Wait()
}

// The move has a list of all files, so it needs no look for each of its deletions: listing a
// storage with many empty folders can take long. It calls these three.

// track keeps the names of what others delete here from now on, because the list still has it.
func (k *fileKinds) track(on bool) {
	for _, folder := range movedFolders {
		kind := k.of(folder)
		kind.mu.Lock()
		kind.touched = nil
		if on {
			kind.touched = map[string]bool{}
			for name := range kind.removing { // which can end after the listing
				kind.touched[name] = true
			}
		}
		kind.mu.Unlock()
	}
}

// keep remembers a file that a listing has just had as the witness.
func (k *fileKind) keep(ctx context.Context, key string) error {
	unlock, err := k.lock(ctx)
	if err != nil {
		return err
	}
	defer unlock()
	k.witness = key
	return nil
}

func (k *fileKind) touch(name string) {
	k.mu.Lock()
	defer k.mu.Unlock()
	if k.touched != nil {
		k.touched[strings.TrimSuffix(name, "/")] = true
	}
}

// hasOther reports whether the storage has another file of the kind: one that stayed, or a later one
// in the order of the list.
func (k *fileKind) hasOther(stayed []string, later []BlobInfo) bool {
	k.mu.Lock()
	defer k.mu.Unlock()
	ofKind := func(key string) bool { return strings.HasPrefix(key, k.name+"/") }
	other := func(key string) bool { return !coveredBy(k.removing, key) && !coveredBy(k.touched, key) }
	for _, file := range later {
		if !ofKind(file.Key) {
			break
		}
		if other(file.Key) {
			return true
		}
	}
	return slices.ContainsFunc(stayed, func(key string) bool { return ofKind(key) && other(key) })
}

// removeListed deletes a file of the list. later has those after it, and stayed what the run has
// left behind: files, and folders that it could not read.
func (k *fileKinds) removeListed(ctx context.Context, store BlobStore, key string, stayed []string, later []BlobInfo) error {
	kind := k.of(key)
	defer kind.begin(key)() // before the look at the list: a deletion at the same time sees this one, or is seen
	last := !kind.hasOther(stayed, later)
	if last {
		unlock, err := kind.lock(ctx)
		if err != nil {
			return err
		}
		err = k.noteEmptying(ctx, kind)
		unlock()
		if err != nil {
			return err
		}
	}
	_, err := store.Delete(ctx, key)
	if err != nil && last {
		// The run can end before its second list, also because the server stops.
		short, cancel := context.WithTimeout(context.WithoutCancel(ctx), surveyWait)
		defer cancel()
		if there, checkErr := blobExists(short, store, key); there || checkErr != nil {
			// The check can have used up its time.
			update, cancel := context.WithTimeout(context.WithoutCancel(ctx), surveyWait)
			defer cancel()
			err = errors.Join(err, k.notEmptied(update, []string{kind.name}))
		}
	}
	return err
}

// notEmptied takes the notes back that the last files of these kinds are being deleted.
func (k *fileKinds) notEmptied(ctx context.Context, kinds []string) error {
	if _, err := k.pool.Exec(ctx, `update old_storage_kinds set emptying=false where storage=$1 and kind=any($2) and emptying`, k.key, kinds); err != nil {
		return kindsError(err)
	}
	return nil
}

// missing returns the kinds that have vanished, for a new list of all files, and ends the notes
// about the last files. unread are the folders that could not be read.
func (k *fileKinds) missing(ctx context.Context, files []BlobInfo, unread []string) ([]string, error) {
	seen := []string{}
	for _, folder := range movedFolders {
		if slices.ContainsFunc(files, func(file BlobInfo) bool { return strings.HasPrefix(file.Key, folder+"/") }) ||
			slices.ContainsFunc(unread, func(name string) bool { return strings.HasPrefix(name+"/", folder+"/") }) {
			seen = append(seen, folder)
		}
	}
	if err := k.notEmptied(ctx, seen); err != nil {
		return nil, err
	}
	if _, err := k.pool.Exec(ctx, `delete from old_storage_kinds where storage=$1 and emptying and kind <> all($2)`, k.key, seen); err != nil {
		return nil, kindsError(err)
	}
	rows, err := k.pool.Query(ctx, `select kind from old_storage_kinds where storage=$1 and kind <> all($2)`, k.key, seen)
	if err != nil {
		return nil, kindsError(err)
	}
	kinds, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, kindsError(err)
	}
	return kinds, nil
}

// remember looks at the kinds of the files, which were just listed: at the last one of each, which
// the move takes last. Only if that is gone, the kind is listed.
func (k *fileKinds) remember(ctx context.Context, store BlobStore, blobs []BlobInfo) error {
	for i, blob := range blobs {
		kind := k.of(blob.Key)
		if i+1 < len(blobs) && strings.HasPrefix(blobs[i+1].Key, kind.name+"/") {
			continue
		}
		if err := kind.keep(ctx, blob.Key); err != nil {
			return err
		}
		if _, err := k.settle(ctx, kind, store, false); inOtherPlace(err) || ctx.Err() != nil {
			return err
		} else if err != nil {
			// The list had it, so it must not be forgotten.
			if _, err := k.pool.Exec(ctx, `insert into old_storage_kinds (storage, kind) values ($1, $2)
				on conflict (storage, kind) do update set emptying=false`, k.key, kind.name); err != nil {
				return kindsError(err)
			}
		}
	}
	return nil
}

// vanished returns the kinds that have vanished, in order. The error is about those that could not
// be looked at. Those that the server is emptying cannot have vanished; with emptying it looks at them
// too, to end that.
func (k *fileKinds) vanished(ctx context.Context, store BlobStore, emptying bool) (gone []string, err error) {
	rows, err := k.pool.Query(ctx, `select kind from old_storage_kinds where storage=$1 and (not emptying or $2)`, k.key, emptying)
	if err != nil {
		return nil, kindsError(err)
	}
	known, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, kindsError(err)
	}
	var mu sync.Mutex
	var failed error
	var looks sync.WaitGroup
	for _, name := range known {
		looks.Go(func() {
			state, err := k.settle(ctx, k.of(name), store, false)
			mu.Lock()
			defer mu.Unlock()
			if failed = errors.Join(failed, err); state == kindVanished {
				gone = append(gone, name)
			}
		})
	}
	looks.Wait()
	slices.Sort(gone)
	return gone, failed
}
