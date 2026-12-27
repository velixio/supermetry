package replay

import (
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// MoveRequest is a stored request to move the files from one storage to another.
type MoveRequest struct {
	From, To StoredStorage
	// Finished: nothing is left to do. It stays only for the number of files left behind.
	Finished bool
	// OldVersion: a version up to 0.1.39 has begun this move.
	OldVersion bool

	// Left is how many files a finished move has left in the old storage.
	Left int64

	raw, from, to json.RawMessage
	run           *moveRun
	others        int64 // of Left, see migrationCheckpoint
	otherNames    []string
	fromKnown     bool   // From can be read, apart from its secret
	marker        string // the ID of the marker in the old storage, which it gets when the move begins
}

func (r *MoveRequest) is(stored migrationCheckpoint) bool {
	return string(stored.From) == string(r.from) && string(stored.To) == string(r.to)
}

// OpenMoveRequest returns nil if there is no request. With an error it returns a request
// that only tells which one it is.
func OpenMoveRequest(masterKey, raw []byte) (*MoveRequest, error) {
	if len(raw) == 0 || string(raw) == "null" || string(raw) == "{}" {
		return nil, nil
	}
	var wire struct {
		migrationCheckpoint
		LastKey       string `json:"last_key"`
		PendingDelete string `json:"pending_delete"`
	}
	err := json.Unmarshal(raw, &wire)
	unusable := &MoveRequest{raw: raw, from: wire.From, to: wire.To, marker: wire.ID}
	if err != nil || len(wire.From) == 0 || len(wire.To) == 0 {
		return unusable, errors.New("invalid replay migration request")
	}
	from, err := OpenStoredStorage(masterKey, wire.From)
	unusable.From, unusable.fromKnown = from, err == nil || from.Backend != ""
	if err != nil {
		return unusable, fmt.Errorf("open replay migration source settings: %w", err)
	}
	to, err := OpenStoredStorage(masterKey, wire.To)
	if err != nil {
		return unusable, fmt.Errorf("open replay migration destination settings: %w", err)
	}
	return &MoveRequest{
		From: from, To: to,
		Finished:   wire.Complete && wire.Version >= MoveVersion,
		OldVersion: wire.LastKey != "" || wire.PendingDelete != "" || wire.Complete && wire.Version == 0,
		Left:       wire.Left,
		run:        wire.Run,
		others:     wire.Others,
		otherNames: wire.OtherNames,
		raw:        raw, from: wire.From, to: wire.To, fromKnown: true, marker: wire.ID,
	}, nil
}

// ErrMoveRunning refuses a new move while the server still takes over the files of the
// last one: some would be in a third place that no request names.
var ErrMoveRunning = errors.New("the recordings of the last move are still being moved")

// ErrOldStorageUsed refuses a new move while the last one has files in a storage that the
// new request would not name.
var ErrOldStorageUsed = errors.New("files of the last move are still in the old storage")

// ErrPlaceUnknown says that two storages could not be compared.
var ErrPlaceUnknown = errors.New("it is not known whether the storages are the same place")

type moveAnswer int

const (
	noMove   moveAnswer = iota // there is no request after the save
	keepMove                   // the request stays as it is
	newMove                    // from the running storage to the saved one
)

// answerSave says what happens to the request when a storage is saved. The server uses
// a saved storage only after a restart, so the files are where it runs now. "move" and
// "leave" are the answers to the question what happens to the existing recordings.
//
//	request   runs with   saved                    request after it
//	none      A           B, move                  A to B
//	none      A           B, leave                 none
//	none      A           A, move or leave         none
//	A to B    A           B again (credentials)    A to B
//	A to B    A           C, move                  A to C: B never got a file
//	A to B    A           C, leave                 none
//	A to B    A           A, move or leave         none
//	A to B    B           B again (credentials)    A to B, goes on
//	A to B    B           A or C, move             refused: ErrMoveRunning
//	A to B    B           A or C, leave            none: the rest stays in A
//
// A finished request that has left files counts as none, but only a move back to A may
// replace it, and any other one is refused: ErrOldStorageUsed. "leave" for another place
// ends it.
func answerSave(running, saved StorageSettings, request *StorageSettings, move bool) (moveAnswer, error) {
	if request != nil {
		again, err := IsPlace(saved, *request)
		if err != nil && move {
			return noMove, errors.Join(ErrPlaceUnknown, err)
		}
		if err != nil || again {
			return keepMove, nil
		}
	}
	if !move {
		return noMove, nil
	}
	if request != nil {
		started, err := IsPlace(running, *request)
		if err != nil {
			return noMove, errors.Join(ErrPlaceUnknown, err)
		}
		if started {
			return noMove, ErrMoveRunning
		}
	}
	back, err := IsPlace(running, saved)
	if err != nil {
		return noMove, errors.Join(ErrPlaceUnknown, err)
	}
	if back {
		return noMove, nil
	}
	same, err := SamePlace(running, saved)
	if err != nil {
		return noMove, errors.Join(ErrPlaceUnknown, err)
	}
	if same {
		return noMove, ErrSamePlace
	}
	return newMove, nil
}

// SavedStorage is a save of the storage settings.
type SavedStorage struct {
	Current, Next StoredStorage
	// Running is the storage that the server opened at its start.
	Running StorageSettings
	// Resolve applies the environment.
	Resolve func(StoredStorage) StorageSettings
	Move    bool
}

// running returns the storage that the server runs with. The stored settings can have newer
// credentials than the server.
func (s SavedStorage) running() StoredStorage {
	if same, err := IsPlace(s.Running, s.Resolve(s.Current)); err == nil && same {
		return s.Current
	}
	return StoredStorage{Backend: s.Running.Backend.V, Dir: s.Running.Dir.V, S3: s.Running.S3.V}
}

// Request returns the request to store with the settings, or nil for none. pending is
// the stored one.
func (s SavedStorage) Request(masterKey, pending []byte, now time.Time) ([]byte, error) {
	request, err := OpenMoveRequest(masterKey, pending)
	if err != nil {
		if s.Move {
			request = nil // it can never run
		} else {
			return pending, nil
		}
	}
	finished := request != nil && request.Finished
	var destination *StorageSettings
	if request != nil && !finished {
		to := s.Resolve(request.To)
		destination = &to
	}
	answer, err := answerSave(s.Running, s.Resolve(s.Next), destination, s.Move)
	if err != nil {
		return nil, err
	}
	if answer == noMove && s.Move {
		if same, err := IsPlace(s.Resolve(s.Current), s.Resolve(s.Next)); err == nil && same {
			return nil, ErrSamePlace // nothing was changed, so there is nothing to move
		}
	}
	if answer == keepMove {
		return pending, nil
	}
	if answer == noMove && finished {
		// "Leave in place" is only asked for another place.
		if again, err := IsPlace(s.Resolve(s.Next), s.Resolve(request.To)); s.Move || err != nil || again {
			return pending, nil
		}
	}
	if answer == noMove {
		return nil, nil
	}
	if finished && request.Left > 0 {
		if back, err := IsPlace(s.Resolve(s.Next), s.Resolve(request.From)); err != nil || !back {
			return nil, ErrOldStorageUsed
		}
	}
	sealedFrom, err := SealStoredStorage(masterKey, s.running())
	if err != nil {
		return nil, err
	}
	sealedTo, err := SealStoredStorage(masterKey, s.Next)
	if err != nil {
		return nil, err
	}
	return json.Marshal(map[string]any{"from": json.RawMessage(sealedFrom), "to": json.RawMessage(sealedTo), "requested_at": now.UTC()})
}
