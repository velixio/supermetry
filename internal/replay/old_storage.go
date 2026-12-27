package replay

import (
	"context"
	"errors"
	"strings"
)

// OldStorageFailure begins the error of a deletion that did not reach the old storage.
const OldStorageFailure = "the old storage of the recordings was not cleaned"

var errNotBegun = errors.New("the move has not begun; it begins about five minutes after the start of the server, and the deletion is tried again")

const (
	// earlierWayOut is what versions up to 0.2.1 have stored. "Stop using" was enough then.
	earlierWayOut    = "if that storage is gone for good, choose \"Stop using the old storage\" in the replay storage settings"
	oldStorageWayOut = earlierWayOut + ", and then \"This storage no longer exists\""
	// leftStorageWayOut names no action: which one helps depends on the state.
	leftStorageWayOut = "see the storages used before in the replay storage settings"
)

var errNoMarker = errors.New("it has no marker of the move: is its disk mounted?")

// OldStorageError is a deletion that did not reach the old storage. It does not unwrap to
// its cause: "not found" would read as "nothing to delete". Its text names no file.
type OldStorageError struct {
	cause error
	left  bool // it is on the list of LeftStorages
}

func (e *OldStorageError) Error() string {
	if inOtherPlace(e.cause) {
		return OldStorageFailure + ": " + ErrorKind(e.cause) // to give the old storage up does not help
	}
	if e.left {
		return oldStorageText(ErrorKind(e.cause), leftStorageWayOut)
	}
	return oldStorageText(ErrorKind(e.cause), oldStorageWayOut)
}

func oldStorageText(kind, wayOut string) string {
	return OldStorageFailure + ": " + kind + " (" + wayOut + ")"
}

// OldStorageText returns the text of an OldStorageError if it is in this one, and else "".
func OldStorageText(text string) string {
	_, rest, found := strings.Cut(text, OldStorageFailure+": ")
	for _, place := range []string{newPlace, usedPlace, waitingPlace, listPlace} {
		if found && strings.HasPrefix(rest, place+": ") && !strings.ContainsAny(rest, "\n\"") {
			return OldStorageFailure + ": " + rest
		}
	}
	for _, wayOut := range []string{oldStorageWayOut, earlierWayOut, leftStorageWayOut} {
		kind, _, whole := strings.Cut(rest, " ("+wayOut+")")
		if found && whole && !strings.ContainsAny(kind, "\n\"") {
			return oldStorageText(kind, wayOut)
		}
	}
	return ""
}

const (
	newPlace     = "the new storage"
	usedPlace    = "the storage in use"
	waitingPlace = "the folder for the waiting parts of recordings on this server"
	listPlace    = "the list of the old storages"
)

// placeError is an error that comes up while the old storage is used, but is one of another
// place. Its text has only the kind of the error.
type placeError struct {
	place string
	err   error
}

func (e *placeError) Error() string { return e.place + ": " + ErrorKind(e.err) }

func (e *placeError) Unwrap() error { return e.err }

func waitingError(err error) error { return &placeError{waitingPlace, err} }

func inOtherPlace(err error) bool { return errors.As(err, new(*placeError)) }

// OldStorage is the storage of a move that the server still reads and cleans.
type OldStorage struct {
	Backend string   `json:"backend"`
	Place   string   `json:"place"`
	State   OldState `json:"state"`
	Files   int64    `json:"files"` // that a finished move has left there
	// NotCopied is how many files of it the new storage does not have for certain; nil if that
	// is not known, for example before the first run of the move.
	NotCopied *int64 `json:"not_copied"`
	// RefusedFiles counts those that it did not delete in the last run of the move.
	RefusedFiles int64 `json:"refused_files"`
	// FailedFiles counts those that the last run could not move, and FailedNames has where
	// they are: for a recording only the project and the day.
	FailedFiles int64    `json:"failed_files"`
	FailedNames []string `json:"failed_names"`
	// OtherFiles counts those that stay because the new storage has another file with the same
	// name, and OtherNames has where they are.
	OtherFiles int64    `json:"other_files"`
	OtherNames []string `json:"other_names"`

	allCopied bool
}

// AllCopied reports whether a whole run of the move has copied every file.
func (o *OldStorage) AllCopied() bool { return o.allCopied }

func (o *OldStorage) take(run *moveRun) {
	o.NotCopied, o.RefusedFiles, o.FailedFiles, o.FailedNames, o.allCopied = nil, 0, 0, []string{}, false
	o.OtherFiles, o.OtherNames = 0, []string{}
	if run != nil {
		o.NotCopied, o.RefusedFiles, o.FailedFiles, o.allCopied = &run.NotCopied, run.Refused, run.Failed, run.AllCopied
		o.FailedNames = append(o.FailedNames, run.Names...)
		o.OtherFiles, o.OtherNames = run.Others, append(o.OtherNames, run.OtherNames...)
	}
}

type OldState string

const (
	OldNotBegun    OldState = "not_begun" // the move begins some minutes after the start; deletions wait
	OldMoving      OldState = "moving"
	OldFilesLeft   OldState = "files_left"
	OldUnreachable OldState = "unreachable"       // or without its files, or it refuses the marker of the move; deletions wait
	OldRefuses     OldState = "refuses_deletions" // and the new storage has all its files
)

// CanStop is false while the move goes on by itself, or has files that are not copied. A
// storage that is gone for good can be given up all the same.
func (o *OldStorage) CanStop() bool {
	return o.State == OldFilesLeft || o.State == OldUnreachable || o.State == OldRefuses
}

// Look asks the storage of the server how the old one is now.
func (o *OldStorage) Look(ctx context.Context, store BlobStore) {
	moving, ok := store.(*MovingStore)
	if !ok {
		return
	}
	old, err := moving.markedOld(ctx)
	if err == nil && old != nil {
		// It has just answered, so only what has vanished counts, and not a look that takes long.
		short, cancel := context.WithTimeout(ctx, surveyWait)
		defer cancel()
		if vanished, _ := moving.kindsOf("").vanished(short, old, false); len(vanished) > 0 {
			err = errVanished
		}
	}
	notBegun := errors.Is(err, errNotBegun)
	if notBegun {
		err = moving.oldAnswers(ctx)
	}
	switch {
	case notBegun && moving.oldFailed.Load():
		o.State = OldUnreachable
	case errors.Is(err, errCheckpoint), errors.Is(err, context.Canceled), inOtherPlace(err):
		// That says nothing about the old storage.
	case err != nil:
		o.State = OldUnreachable
	case !notBegun && o.State == OldNotBegun:
		o.State = OldMoving
		if checkpoint, err := loadMigrationCheckpoint(ctx, moving.pool); err == nil {
			o.take(checkpoint.Run)
		}
		if o.allCopied {
			o.State = OldRefuses
		}
	}
}

// oldAnswers is for a storage without a marker.
func (s *MovingStore) oldAnswers(ctx context.Context) error {
	old, _, err := s.state(ctx)
	if err == nil && old != nil {
		_, err = blobExists(ctx, old, markerKey("none"))
	}
	return err
}

// OldStorageOf returns nil if there is none.
func OldStorageOf(masterKey, raw []byte, running StorageSettings, resolve func(StoredStorage) StorageSettings) *OldStorage {
	request, err := OpenMoveRequest(masterKey, raw)
	if err != nil && request != nil {
		// The server cannot open this storage, so every deletion fails.
		if !request.fromKnown {
			return &OldStorage{Backend: "unknown", Place: "unknown", State: OldUnreachable, FailedNames: []string{}, OtherNames: []string{}}
		}
		return &OldStorage{Backend: resolve(request.From).Backend.V, Place: placeText(resolve(request.From)), State: OldUnreachable, FailedNames: []string{}, OtherNames: []string{}}
	}
	if !request.NeedsOld() {
		return nil
	}
	source := resolve(request.From)
	if !MoveUses(running, source, resolve(request.To)) {
		return nil
	}
	state := OldNotBegun
	if request.Finished {
		state = OldFilesLeft
	}
	old := &OldStorage{Backend: source.Backend.V, Place: placeText(source), State: state, Files: request.Left}
	old.take(request.run)
	if request.Finished {
		old.NotCopied = &request.Left
		old.OtherFiles, old.OtherNames = request.others, append(old.OtherNames, request.otherNames...)
	}
	return old
}

// NeedsOld reports whether files of the request may be in the old storage.
func (r *MoveRequest) NeedsOld() bool { return r != nil && (!r.Finished || r.Left > 0) }

// MoveUses reports whether the server runs with the new storage. Before the restart it
// still writes to the old one. If the new place cannot be compared, only the old one is
// an answer.
func MoveUses(running, source, destination StorageSettings) bool {
	uses, err := IsPlace(running, destination)
	if err == nil {
		return uses
	}
	waits, err := IsPlace(running, source)
	return err != nil || !waits
}

func placeText(storage StorageSettings) string {
	if storage.Backend.V != "s3" {
		return storage.Dir.V
	}
	s3 := storage.S3.V
	place := strings.TrimSuffix(endpointText(s3.Endpoint), "/") + "/" + s3.Bucket
	if prefix := strings.Trim(s3.Prefix, "/"); prefix != "" {
		place += "/" + prefix
	}
	return place
}

// endpointText leaves out what the server does not use of the address, because it can have a
// password in it.
func endpointText(endpoint string) string {
	endpoint, _, _ = strings.Cut(endpoint, "?")
	endpoint, _, _ = strings.Cut(endpoint, "#")
	scheme, rest, found := strings.Cut(endpoint, "://")
	if !found {
		scheme, rest = "", endpoint
	} else {
		scheme += "://"
	}
	return scheme + rest[strings.LastIndex(rest, "@")+1:]
}
