package replay

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// A storage for recordings has one of three roles, and only the changes below exist. Four
// things have to agree in each of them:
//
//   - the ID of this installation, a file in the storage. The storage in use has it since the
//     first start.
//   - the marker, a file whose name has a key: that of the entry on the list, or the ID of the
//     request to move the files. The server deletes only in a storage with the marker and the ID.
//   - the entry on the list (LeftStorage).
//   - the notes in old_storage_deletions, under the key of the marker. Notes with a key that
//     neither the list nor the request has are about the storage in use.
//
// old_storage_kinds has the same key. Its rows go with the entry and the request: see fileKinds.
//
// The roles are: in use; left (an entry on the list); old (the storage before, in a request to
// move the files, also when the move has left files there).
//
//	change                 when                       marker         ID        entry      notes
//	in use -> left         a save, "leave"; a start   put at the     stays     new        get the
//	                       with another environment   save, new key                       new key
//	in use -> old          a save, "move"             put at the     stays     none       get the
//	                                                  save, new key                       new key
//	left   -> old          a save, "move", before     stays          stays     goes       stay
//	                       the restart
//	old    -> left         "stop"; a save that ends   stays          stays     new, with  stay
//	                       or replaces the request                             the key
//	left   -> in use       a start with it, or a      stays, means   stays     goes       are carried
//	                       save of it before the      nothing                             out there
//	                       restart
//	old    -> in use       a save that goes back, before the restart: the request goes, as above.
//	                       After it: old -> left with the save, left -> in use with the start.
//	                       Both are the same place: the request goes, as above.
//	old    -> none         the move has left nothing  goes           goes      none       go
//	left   -> none         two counts, a day apart,   goes           stays     goes       there are
//	                       have proven that                                              none
//	                       it has no file, and
//	                       nothing waits
//	left   -> none         an administrator says it   stays, means   stays     goes       go
//	                       no longer exists           nothing
//	old    -> left         a start whose environment  stays          stays     new,       stay
//	                       sets the storage: the                               waits
//	                       move ends
//
// A version up to 0.2.1 knows neither the list nor the notes. After a return to it, it deletes only
// in the storage in use and in the old one of a move. What it deletes stays in the storages of
// the list, and notes can be lost, because its saves drop the keys. If it ends the use of an old
// storage, the next start of a newer version tells so, see store.NoteEarlierReplayStorages.
//
// A save works after a restart, and until then the server writes to the storage before. So a
// storage can be left, or old, and still be the one that the server runs with. Its marker is
// put then, because its disk can be away later.
//
// A request of an older version has no key, and its storage may have no ID. It gets both once,
// when the move begins or goes on. From then on a storage without the ID is not the right one
// (migrationCheckpoint.Owned).

// StorageSave is what a save of the storage settings stores with them.
type StorageSave struct {
	Move, Left []byte        // the request and the list
	Added      []LeftStorage // new on the list
	// Marker is the key of the storage that the server runs with, if it will not be the one in
	// use after a restart. The notes about the storage in use get it.
	Marker string
	// Owned: that storage had the ID of this installation at the start.
	Owned bool
}

// Save returns what is stored with the settings. from resolves the old storage of a request,
// see MovedFrom.
func (s SavedStorage) Save(masterKey []byte, state StartState, from func(StoredStorage) StorageSettings, now time.Time) (*StorageSave, error) {
	move, err := s.Request(masterKey, state.Move, now)
	if err != nil {
		return nil, err
	}
	save := &StorageSave{Owned: hadID(masterKey, state.Used, s.Running)}
	if move != nil && !bytes.Equal(move, state.Move) {
		if move, err = s.identify(masterKey, move, state, from, save.Owned); err != nil {
			return nil, err
		}
	}
	save.Move = move
	if save.Left, save.Added, err = s.Left(masterKey, state.Move, move, state.Left, from, now); err != nil {
		return nil, err
	}
	list, err := DecodeLeft(save.Left)
	if err != nil {
		return nil, err
	}
	if save.Marker = s.requestKey(masterKey, move, from); save.Marker == "" {
		save.Marker = s.listKey(masterKey, list)
	}
	return save, nil
}

// identify gives a new request the key of its old storage, the running one, which can have one
// already.
func (s SavedStorage) identify(masterKey, move []byte, state StartState, from func(StoredStorage) StorageSettings, owned bool) ([]byte, error) {
	list, err := DecodeLeft(state.Left)
	if err != nil {
		return nil, err
	}
	key := s.listKey(masterKey, list)
	if key == "" {
		key = s.requestKey(masterKey, state.Move, from)
	}
	if key == "" {
		key = rand.Text()
	}
	var fields map[string]any
	if err := json.Unmarshal(move, &fields); err != nil {
		return nil, fmt.Errorf("decode the request to move files: %w", err)
	}
	fields["id"] = key
	if owned {
		fields["owned"] = true
	}
	return json.Marshal(fields)
}

// listKey returns the key of the running storage on the list, or "".
func (s SavedStorage) listKey(masterKey []byte, list []LeftStorage) string {
	for _, entry := range list {
		if entry.isPlace(masterKey, s.Running) {
			return entry.Marker
		}
	}
	return ""
}

// requestKey returns the key of a request from the running storage, or "".
func (s SavedStorage) requestKey(masterKey, move []byte, from func(StoredStorage) StorageSettings) string {
	request, _ := OpenMoveRequest(masterKey, move)
	if request == nil || !request.fromKnown || !samePlaceAs(from(request.From), s.Running) {
		return ""
	}
	return request.marker
}

func (l LeftStorage) isPlace(masterKey []byte, place StorageSettings) bool {
	settings, _ := l.settings(masterKey)
	return settings.Backend.V != "" && samePlaceAs(settings, place)
}

var errUsedID = errors.New("the storage in use does not have the ID of this installation any more: is its disk mounted?")

// MarkRunning writes the marker into the storage that the server runs with, after a save that
// ends its use. The ID of the installation goes with it, because the server deletes only where
// both are. A storage that has lost the ID can be the empty folder of a disk that is away.
func MarkRunning(ctx context.Context, pool *pgxpool.Pool, store BlobStore, save *StorageSave) error {
	if store == nil || save == nil || save.Marker == "" {
		return nil
	}
	store = Opened(store)
	var failed error
	if ours, err := isOurs(ctx, pool, store); err == nil && !ours && save.Owned {
		failed = errUsedID
	} else if _, err := ownStorage(ctx, pool, store, time.Now()); err != nil {
		failed = KindError(err)
	}
	if !errors.Is(failed, errUsedID) {
		if err := putMarker(ctx, store, markerKey(save.Marker), leftMarkerText); err != nil {
			failed = errors.Join(failed, KindError(err))
		}
	}
	if failed != nil {
		return fmt.Errorf("mark the storage that is left: %w", failed)
	}
	return nil
}

const leftMarkerText = "Supermetry no longer uses this storage, but still deletes files in it.\n"

// withoutPlace takes a storage off the list.
func withoutPlace(masterKey []byte, list []LeftStorage, place StorageSettings) []LeftStorage {
	return slices.DeleteFunc(slices.Clone(list), func(entry LeftStorage) bool { return entry.isPlace(masterKey, place) })
}
