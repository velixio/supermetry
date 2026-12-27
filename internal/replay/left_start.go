package replay

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/config"
)

// StartedStorage is the storage that a server starts with. It is compared with the one of the
// start before: a test copy or a restored backup gets its own storage from the environment, and
// must not delete in those that are on the list of the real server.
type StartedStorage struct {
	MasterKey []byte
	Env       config.ReplayEnv
	DataDir   string
	Running   StorageSettings
	// Pool and Store, the running storage, tell whether the files were moved by hand.
	Pool  *pgxpool.Pool
	Store BlobStore

	// same has the entries, and the storage of the start before under "", that are the running
	// storage under another name.
	same map[string]bool
	// moved: the running storage has the ID of this installation, and the folder of the start
	// before is gone or has no files.
	moved bool
	// hasID: the running storage has the ID. lostID: it had it at the start before.
	hasID, lostID bool
}

// usedStorage is stored in instance_settings under replay_storage_used.
type usedStorage struct {
	Storage json.RawMessage `json:"storage"` // without its keys
	Env     string          `json:"env"`     // the places that the environment sets
	Data    string          `json:"data"`    // the data folder, which has the default folder
	ID      bool            `json:"id"`      // the storage has the ID of this installation
}

// StartState is what the settings of the instance have. What is not there is nil.
type StartState struct{ Storage, Move, Left, Used []byte }

// StartChange is what a start changes in them.
type StartChange struct {
	Left, Used []byte
	Again      []LeftStorage // taken off the list, because the server uses them
	Added      []LeftStorage
	// Marker is the key of the storage of the start before, if it is new on the list. The notes
	// about the storage in use get it.
	Marker string
	// ByHand is the folder of the start before, if its files seem to have been moved by hand.
	ByHand string
	// EndsMove: the request to move files goes, and its old storage is on the list.
	EndsMove bool
	// Unconfirmed is how many entries wait for an administrator from now on.
	Unconfirmed int
}

// Resolve asks the disks which of the storages are the running one. It is not for a
// transaction. What is not known when ctx ends stays on the list.
func (s *StartedStorage) Resolve(ctx context.Context, state StartState) error {
	list, err := DecodeLeft(state.Left)
	if err != nil {
		return err
	}
	places := map[string]StorageSettings{}
	for _, entry := range list {
		places[entry.ID], _ = entry.settings(s.MasterKey)
	}
	used, before := openUsed(s.MasterKey, state.Used)
	if before != nil {
		places[""] = *before
	}
	looks := make(chan storageLook, 1)
	go func() { looks <- s.look(ctx, used, before, list) }()
	type answer struct {
		id   string
		same bool
	}
	answers := make(chan answer, len(places))
	for id, place := range places {
		go func() {
			same, err := IsPlace(place, s.Running)
			answers <- answer{id, err == nil && same}
		}()
	}
	s.same = map[string]bool{}
	for range places {
		select {
		case got := <-answers:
			s.same[got.id] = got.same
		case <-ctx.Done():
			return nil
		}
	}
	select {
	case look := <-looks:
		s.moved, s.hasID, s.lostID = look.moved, look.hasID, look.lostID
	case <-ctx.Done():
		s.hasID = used != nil && used.ID
	}
	return nil
}

type storageLook struct{ moved, hasID, lostID bool }

// look asks the running storage for the ID of this installation, and gives it one if it never
// had one. used and before are nil if nothing is known of the start before. One of the list had
// the ID and a marker: with neither, it can be the empty folder of a disk that is away.
func (s *StartedStorage) look(ctx context.Context, used *usedStorage, before *StorageSettings, list []LeftStorage) (result storageLook) {
	if s.Store == nil {
		return result
	}
	store := Opened(s.Store)
	stays := false
	if before != nil {
		same, err := IsPlace(*before, s.Running)
		stays = err == nil && same
	}
	had := stays && used.ID
	for _, entry := range list {
		if !had && entry.isPlace(s.MasterKey, s.Running) {
			marked, err := blobExists(ctx, store, markerKey(entry.Marker))
			had = err != nil || !marked
		}
	}
	ours, err := isOurs(ctx, s.Pool, store)
	switch {
	case errors.Is(err, errLeftOther):
		result.lostID = had
	case err != nil:
		result.hasID = had // not known
	case ours:
		result.hasID = true
		result.moved = before != nil && !stays && before.Backend.V != "s3" && hasNoFiles(before.Dir.V)
	case had:
		result.lostID = true
	default:
		if _, err := ownStorage(ctx, s.Pool, store, time.Now()); err == nil {
			result.hasID, _ = isOurs(ctx, s.Pool, store)
		}
	}
	return result
}

// hasNoFiles is for a person who has moved the folder by hand. What cannot be told counts as
// not moved: then the old folder comes on the list.
func hasNoFiles(dir string) bool {
	if _, err := os.Stat(dir); err != nil {
		return errors.Is(err, fs.ErrNotExist)
	}
	return filepath.WalkDir(dir, func(_ string, entry fs.DirEntry, err error) error {
		if err == nil && !entry.IsDir() {
			err = fs.ErrExist
		}
		return err
	}) == nil
}

// openUsed returns nil if there is no note of the start before, or one that cannot be read.
func openUsed(masterKey, raw []byte) (*usedStorage, *StorageSettings) {
	var used usedStorage
	if len(raw) == 0 || string(raw) == "null" || json.Unmarshal(raw, &used) != nil {
		return nil, nil
	}
	place, err := (LeftStorage{Storage: used.Storage}).settings(masterKey)
	if err != nil {
		return nil, nil
	}
	return &used, &place
}

// hadID reports whether the last start was with this storage, and found the ID of this
// installation there.
func hadID(masterKey, raw []byte, running StorageSettings) bool {
	used, place := openUsed(masterKey, raw)
	return used != nil && used.ID && samePlaceAs(*place, running)
}

// isDefault reports whether the place is the default folder: with another data folder it is
// another one.
func isDefault(place StorageSettings, data string) bool {
	return samePlaceAs(place, StorageSettings{Backend: Value[string]{V: "disk"}, Dir: Value[string]{V: filepath.Join(data, "replay")}})
}

func (s *StartedStorage) used() (usedStorage, error) {
	stored := StoredStorage{Backend: s.Running.Backend.V}
	if stored.Backend == "s3" {
		stored.S3 = s.Running.S3.V
		stored.S3.Endpoint, stored.S3.AccessKey, stored.S3.SecretKey = endpointText(stored.S3.Endpoint), "", ""
	} else {
		dir, err := filepath.Abs(s.Running.Dir.V)
		if err != nil {
			return usedStorage{}, fmt.Errorf("resolve the replay folder: %w", err)
		}
		stored.Dir = dir
	}
	raw, err := SealStoredStorage(s.MasterKey, stored)
	if err != nil {
		return usedStorage{}, err
	}
	places := []string{s.Env.Dir}
	if s.Env.S3 != nil {
		places = append(places, placeText(ResolveStorage(s.Env, "", StoredStorage{})))
	}
	data, err := filepath.Abs(s.DataDir)
	if err != nil {
		return usedStorage{}, fmt.Errorf("resolve the data folder: %w", err)
	}
	return usedStorage{Storage: raw, Env: strings.Join(places, "\n"), Data: data, ID: s.hasID}, nil
}

// Change returns what the start stores, or nil if nothing changed. It asks no disk.
//
// The storage in use may only change by a save in the settings, which puts the one before on
// the list or requests a move from it. After any other change it is not known whether the list
// is about this server, so each entry waits for an administrator. The same holds if the storage
// in use has lost the ID of this installation: it can be an empty one of a copy. The one before
// does not come on the list if its files were moved by hand.
func (s *StartedStorage) Change(state StartState, now time.Time) (*StartChange, error) {
	list, err := DecodeLeft(state.Left)
	if err != nil {
		return nil, err
	}
	used, before := openUsed(s.MasterKey, state.Used)
	next, err := s.used()
	if err != nil {
		return nil, err
	}
	is := func(place StorageSettings) func(LeftStorage) bool {
		return func(entry LeftStorage) bool { return entry.isPlace(s.MasterKey, place) }
	}
	change := &StartChange{}
	ended := s.endedMove(state.Move, used)
	kept := slices.DeleteFunc(slices.Clone(list), func(entry LeftStorage) bool {
		again := s.same[entry.ID] || is(s.Running)(entry)
		if again {
			change.Again = append(change.Again, entry)
		}
		return again
	})
	other := before != nil && !s.same[""] && !samePlaceAs(*before, s.Running)
	unknown := s.lostID || before == nil && len(list) > 0
	if other {
		moved := false
		if request, _ := OpenMoveRequest(s.MasterKey, state.Move); request != nil && request.fromKnown {
			moved = ended == nil && samePlaceAs(MovedFrom(s.Env, s.DataDir, request.From), *before) && samePlaceAs(ResolveStorage(s.Env, s.DataDir, request.To), s.Running)
		}
		listed := slices.ContainsFunc(list, is(*before))
		otherData := used.Data != next.Data && (isDefault(s.Running, next.Data) || isDefault(*before, used.Data))
		unknown = s.lostID || used.Env != next.Env || otherData || !listed && !moved
		if unknown && !listed && !moved && s.moved {
			change.ByHand = before.Dir.V
		}
		if unknown && !listed && !moved && !s.moved {
			left := leaving{storage: *before, reason: LeftByEnvironment}
			// The dashboard can still have the keys.
			if stored, err := OpenStoredStorage(s.MasterKey, state.Storage); err == nil {
				if saved := ResolveStorage(config.ReplayEnv{}, s.DataDir, stored); samePlaceAs(saved, *before) {
					left.storage = saved
				}
			}
			if ended != nil && samePlaceAs(ended.storage, *before) {
				left.marker = ended.marker // it has the notes about both
			}
			if kept, change.Added, err = leave(s.MasterKey, kept, now, left); err != nil {
				return nil, err
			}
			for _, entry := range change.Added {
				change.Marker = entry.Marker
			}
		}
	}
	if ended != nil {
		var added []LeftStorage
		if kept, added, err = leave(s.MasterKey, kept, now, *ended); err != nil {
			return nil, err
		}
		for i := range kept {
			if len(added) > 0 && kept[i].ID == added[0].ID && !unknown {
				kept[i].Unconfirmed = true
				change.Unconfirmed++
			}
		}
		change.Added, change.EndsMove = append(change.Added, added...), true
	}
	if unknown {
		for i := range kept {
			if !kept[i].Unconfirmed {
				kept[i].Unconfirmed = true
				change.Unconfirmed++
			}
		}
	}
	if used != nil && used.Env == next.Env && used.Data == next.Data && used.ID == next.ID && samePlaceAs(*before, s.Running) && len(change.Again) == 0 && !change.EndsMove && change.Unconfirmed == 0 {
		return nil, nil
	}
	if change.Left, err = encodeLeft(kept); err != nil {
		return nil, err
	}
	if change.Used, err = json.Marshal(next); err != nil {
		return nil, fmt.Errorf("encode the storage of the start: %w", err)
	}
	return change, nil
}

// endedMove returns the old storage of a request that this start ends: the environment sets the
// storage now, so both places of the request are the same one, see runReplayMigration. Nothing
// else knows the old one then. It returns nil if the move goes on, or if there is nothing left.
func (s *StartedStorage) endedMove(move []byte, used *usedStorage) *leaving {
	request, _ := OpenMoveRequest(s.MasterKey, move)
	if !request.NeedsOld() || !request.fromKnown {
		return nil // one that cannot be read stays, and is shown
	}
	resolve := func(stored StoredStorage) StorageSettings { return ResolveStorage(s.Env, s.DataDir, stored) }
	if !samePlaceAs(resolve(request.From), resolve(request.To)) {
		return nil
	}
	// Its folder can come from the environment of the start before.
	env, data := s.Env, s.DataDir
	if used != nil {
		env.Dir, _, _ = strings.Cut(used.Env, "\n")
		data = used.Data
	}
	old := leavingFrom(request, func(stored StoredStorage) StorageSettings { return MovedFrom(env, data, stored) }, LeftByEnvironment)
	if samePlaceAs(old.storage, s.Running) {
		return nil
	}
	return &old
}
