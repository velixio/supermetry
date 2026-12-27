package replay

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"slices"
	"time"

	"supermetry/internal/config"
)

// LeftStorage is a storage that the server does not use any more, in which files of it can
// be. What is to be deleted has to be deleted there too, until a person says that the storage
// no longer exists. The list of them is in the settings of the instance.
type LeftStorage struct {
	ID string `json:"id"`
	// Storage is sealed like the settings of the storage in use. Its folder is absolute, and no
	// environment variable changes it.
	Storage json.RawMessage `json:"storage"`
	// Marker is the ID of the marker in the storage, see markerKey. A folder without it can be
	// the one of a disk that is not mounted.
	Marker string    `json:"marker"`
	LeftAt time.Time `json:"left_at"`
	Reason string    `json:"reason"`
	// Unconfirmed: the server does not delete there until an administrator says that it is a
	// storage of this installation. See StartedStorage.
	Unconfirmed bool `json:"unconfirmed,omitempty"`
}

// The reasons why a storage is on the list.
const (
	LeftInPlace = "left_in_place" // another one was saved, without a move
	LeftStopped = "stopped"       // the move from it, or its use after the move, was ended
	// LeftByEnvironment: the server was started with another one.
	LeftByEnvironment = "environment"
	LeftAdded         = "added" // by an administrator: a version before the list has left it
)

// DecodeLeft reads the list. Without one it returns nil.
func DecodeLeft(raw []byte) ([]LeftStorage, error) {
	if len(raw) == 0 || string(raw) == "null" {
		return nil, nil
	}
	var list []LeftStorage
	if err := json.Unmarshal(raw, &list); err != nil {
		return nil, errors.New("invalid list of the storages with files left in them")
	}
	return list, nil
}

func encodeLeft(list []LeftStorage) ([]byte, error) {
	if len(list) == 0 {
		return nil, nil
	}
	raw, err := json.Marshal(list)
	if err != nil {
		return nil, fmt.Errorf("encode the storages with files left in them: %w", err)
	}
	return raw, nil
}

// settings returns the storage of the entry. With an error it can still have the place, but
// not the keys.
func (l LeftStorage) settings(masterKey []byte) (StorageSettings, error) {
	stored, err := OpenStoredStorage(masterKey, l.Storage)
	if err == nil && stored.Backend == "" {
		err = errors.New("the storage has no kind")
	}
	return StorageSettings{Backend: Value[string]{V: stored.Backend}, Dir: Value[string]{V: stored.Dir}, S3: Value[S3Settings]{V: stored.S3}}, err
}

// Describe returns the kind and the place for people.
func (l LeftStorage) Describe(masterKey []byte) (backend, place string) {
	storage, _ := l.settings(masterKey)
	if storage.Backend.V == "" {
		return unknownStorage, unknownStorage
	}
	return storage.Backend.V, placeText(storage)
}

const unknownStorage = "unknown"

// MovedFrom resolves the old storage of a request to move files. The environment can have
// other S3 settings since then, and these are about the storage in use.
func MovedFrom(env config.ReplayEnv, dataDir string, from StoredStorage) StorageSettings {
	env.S3 = nil
	return ResolveStorage(env, dataDir, from)
}

// leaving is a storage that is about to come on the list.
type leaving struct {
	storage StorageSettings
	// sealedSecret is what is stored of a secret key that cannot be opened now.
	sealedSecret string
	unknown      bool // not even the place can be read
	marker       string
	reason       string
}

// leavingFrom is the old storage of a stored request, which may be unusable.
func leavingFrom(request *MoveRequest, resolve func(StoredStorage) StorageSettings, reason string) leaving {
	left := leaving{marker: request.marker, reason: reason}
	if !request.fromKnown {
		left.unknown = true
		return left
	}
	left.storage = resolve(request.From)
	if s3 := left.storage.S3.V; left.storage.Backend.V == "s3" && s3.SecretKey == "" {
		var wire storedStorageJSON
		if json.Unmarshal(request.from, &wire) == nil {
			left.sealedSecret = wire.S3.SecretKey
		}
	}
	return left
}

func (l leaving) seal(masterKey []byte) (json.RawMessage, error) {
	if l.unknown {
		return json.RawMessage(`{}`), nil
	}
	stored := StoredStorage{Backend: l.storage.Backend.V}
	if stored.Backend == "s3" {
		stored.S3 = l.storage.S3.V
	} else {
		dir, err := filepath.Abs(l.storage.Dir.V)
		if err != nil {
			return nil, fmt.Errorf("resolve the replay folder: %w", err)
		}
		stored.Dir = dir
	}
	raw, err := SealStoredStorage(masterKey, stored)
	if err != nil || l.sealedSecret == "" {
		return raw, err
	}
	var wire storedStorageJSON
	if err := json.Unmarshal(raw, &wire); err != nil {
		return nil, fmt.Errorf("decode replay storage settings: %w", err)
	}
	wire.S3.SecretKey = l.sealedSecret
	return json.Marshal(wire)
}

// leave puts storages on the list and returns the entries that are new. One that is on it
// already gets the newer keys.
func leave(masterKey []byte, list []LeftStorage, now time.Time, storages ...leaving) (next, added []LeftStorage, err error) {
	next = slices.Clone(list)
	for _, storage := range storages {
		sealed, err := storage.seal(masterKey)
		if err != nil {
			return nil, nil, err
		}
		known := slices.IndexFunc(next, func(entry LeftStorage) bool {
			return !storage.unknown && entry.isPlace(masterKey, storage.storage)
		})
		if known >= 0 {
			if storage.sealedSecret == "" {
				next[known].Storage = sealed
			}
			if storage.marker != "" { // a move has replaced the older one
				next[known].Marker = storage.marker
			}
			continue
		}
		entry := LeftStorage{ID: rand.Text(), Storage: sealed, Marker: storage.marker, LeftAt: now.UTC(), Reason: storage.reason}
		if entry.Marker == "" {
			entry.Marker = entry.ID
		}
		next, added = append(next, entry), append(added, entry)
	}
	return next, added, nil
}

// Left returns the list of the storages with files left in them after the save, and what is
// new on it. before is the stored request to move files and after the one that the save
// stores. from resolves the old storage of a request, see MovedFrom.
//
// It has the changes of roles.go: the running storage is on it if the save leaves it, and so is
// the old storage of a request that ends, also if the save goes back to that one: until the
// restart the server still has to delete there.
func (s SavedStorage) Left(masterKey, before, after, list []byte, from func(StoredStorage) StorageSettings, now time.Time) (next []byte, added []LeftStorage, err error) {
	stored, err := DecodeLeft(list)
	if err != nil {
		return nil, nil, err
	}
	used := []StorageSettings{s.Resolve(s.Next)}
	if request, _ := OpenMoveRequest(masterKey, after); request != nil && request.fromKnown {
		used = append(used, from(request.From))
	}
	var storages []leaving
	if slices.ContainsFunc(used, func(other StorageSettings) bool { return samePlaceAs(s.Running, other) }) {
		stored = withoutPlace(masterKey, stored, s.Running)
	} else {
		storages = append(storages, leaving{storage: s.Resolve(s.running()), marker: s.requestKey(masterKey, before, from), reason: LeftInPlace})
	}
	if request, err := OpenMoveRequest(masterKey, before); !bytes.Equal(before, after) && (err != nil || request.NeedsOld()) {
		old := leavingFrom(request, from, LeftInPlace)
		if old.unknown || !samePlaceAs(old.storage, s.Running) {
			storages = append(storages, old)
		}
	}
	entries, added, err := leave(masterKey, stored, now, storages...)
	if err != nil {
		return nil, nil, err
	}
	next, err = encodeLeft(entries)
	return next, added, err
}

// LeftAfterStop returns the list after the use of the old storage of the request was stopped.
func LeftAfterStop(masterKey, move, list []byte, running StorageSettings, from func(StoredStorage) StorageSettings, now time.Time) ([]byte, error) {
	stored, err := DecodeLeft(list)
	if err != nil {
		return nil, err
	}
	request, _ := OpenMoveRequest(masterKey, move) // an unusable one is a storage with files too
	if request == nil {
		return list, nil
	}
	old := leavingFrom(request, from, LeftStopped)
	if !old.unknown && samePlaceAs(old.storage, running) {
		return list, nil
	}
	entries, _, err := leave(masterKey, stored, now, old)
	if err != nil {
		return nil, err
	}
	return encodeLeft(entries)
}

// LeftAudit returns what the audit log says of each entry.
func LeftAudit(masterKey []byte, entries []LeftStorage) (metadata []map[string]any) {
	for _, entry := range entries {
		backend, place := entry.Describe(masterKey)
		metadata = append(metadata, map[string]any{"backend": backend, "place": place, "reason": entry.Reason})
	}
	return metadata
}

// KnownPlace reports whether the storage with this place, as the audit log has it, is the running
// one, on the list, or the old one of a request to move files.
func KnownPlace(masterKey []byte, state StartState, running StorageSettings, from func(StoredStorage) StorageSettings, place string) bool {
	if place == placeText(running) {
		return true
	}
	if request, _ := OpenMoveRequest(masterKey, state.Move); request.NeedsOld() && request.fromKnown && place == placeText(from(request.From)) {
		return true
	}
	list, _ := DecodeLeft(state.Left)
	return slices.ContainsFunc(list, func(entry LeftStorage) bool { _, other := entry.Describe(masterKey); return other == place })
}
