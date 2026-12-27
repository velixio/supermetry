package replay

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"path/filepath"
	"slices"
	"sync"
	"syscall"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/minio/minio-go/v7"
)

// LeftState is how a storage of the list is.
type LeftState string

const (
	LeftOK          LeftState = "ok"
	LeftAway        LeftState = "away"
	LeftUnconfirmed LeftState = "unconfirmed"
	LeftRefuses     LeftState = "refuses_deletions"
	// LeftInUse: the server uses it until its restart, or since then.
	LeftInUse LeftState = "in_use"
)

// LeftStatus is a storage of the list for the dashboard. It has no keys.
type LeftStatus struct {
	ID           string    `json:"id"`
	Backend      string    `json:"backend"`
	Place        string    `json:"place"`
	LeftAt       time.Time `json:"left_at"`
	Reason       string    `json:"reason"`
	State        LeftState `json:"state"`
	SecretKeySet bool      `json:"secret_key_set"` // false for a folder
	// PendingDeletions counts the names that are noted for it; a name can be a folder.
	PendingDeletions int64      `json:"pending_deletions"`
	Error            *string    `json:"error"`
	ErrorAt          *time.Time `json:"error_at"`
	LastOKAt         *time.Time `json:"last_ok_at"`
	// What the last count has found; nil before it. See LookAtLeft.
	Files        *int64     `json:"files"`
	UnknownFiles *int64     `json:"unknown_files"`
	UnknownBytes *int64     `json:"unknown_bytes"`
	CountedAt    *time.Time `json:"counted_at"`
	// CountTriedAt is also set when the count has failed; else it is the same as CountedAt. KeptReason is why the storage stays on
	// the list although no file was seen, or could be counted.
	CountTriedAt *time.Time `json:"count_tried_at"`
	KeptReason   *string    `json:"kept_reason"`
	// VanishedKinds are the kinds of files that it had and that are not there, see fileKinds.
	VanishedKinds []string `json:"vanished_kinds"`
}

// leftErrorCode returns the code of an error for the dashboard, which has the texts.
func leftErrorCode(err error) string {
	var answer minio.ErrorResponse
	var other *placeError
	switch {
	case errors.Is(err, errLeftHeld):
		return "not_checked"
	case errors.Is(err, errVanished):
		return keptVanished
	case errors.Is(err, errUsedOther):
		return "used_storage_changed"
	case errors.Is(err, errUsedLost):
		return "used_storage_lost"
	case errors.As(err, &other) && other.place == usedPlace:
		return "used_storage_failed"
	case errors.Is(err, errLeftUnknown):
		return "place_unknown"
	case errors.Is(err, errLeftKeys):
		return "keys_missing"
	case errors.Is(err, errLeftOther):
		return "other_installation"
	case errors.Is(err, errLeftMarker):
		return "files_missing"
	case errors.Is(err, errLeftConfirm):
		return "not_confirmed"
	case errors.Is(err, errLeftBusy), errors.Is(err, context.DeadlineExceeded):
		return "no_answer"
	case errors.Is(err, fs.ErrPermission), errors.Is(err, syscall.EROFS):
		return "access_denied"
	case errors.As(err, &answer) && answer.Code == "NoSuchBucket":
		return "bucket_missing"
	case errors.As(err, &answer) && (answer.StatusCode == 401 || answer.StatusCode == 403):
		return "access_denied"
	}
	return "failed"
}

// The looks that are noted.
type lookKind int

const (
	lookSeen lookKind = iota
	lookDeleted
)

// lookEvery is how often the same result is noted: a deletion can have thousands of files.
const lookEvery = time.Minute

// note stores how a storage of the list was, for the dashboard. An error of it changes nothing.
func (s *LeftStorages) note(ctx context.Context, left *leftStore, entry LeftStorage, kind lookKind, err error) {
	if ctx.Err() != nil || inOtherPlace(err) {
		return
	}
	code := ""
	if err != nil {
		code = leftErrorCode(err)
	}
	what := fmt.Sprintf("%d %s", kind, code)
	left.mu.Lock()
	known := time.Since(left.noted[what]) < lookEvery
	if !known {
		// Another result of the same kind is news again.
		noted := map[string]time.Time{what: time.Now()}
		for other, at := range left.noted {
			if other[0] != what[0] || kind == lookDeleted {
				noted[other] = at
			}
		}
		left.noted = noted
	}
	left.mu.Unlock()
	if known {
		return
	}
	var sql string
	args := []any{entry.ID}
	switch {
	case kind == lookSeen && err == nil:
		sql = `insert into old_storage_looks as l (storage, ok_at) values ($1, now()) on conflict (storage) do update set ok_at=now(), error=null, error_at=null`
	case kind == lookSeen:
		sql, args = `insert into old_storage_looks as l (storage, error, error_at) values ($1, $2, now()) on conflict (storage) do update set error=excluded.error, error_at=now()`, append(args, code)
	case err == nil:
		sql = `insert into old_storage_looks as l (storage, deleted_at) values ($1, now()) on conflict (storage) do update set deleted_at=now()`
	default:
		sql, args = `insert into old_storage_looks as l (storage, error, error_at, refused_at) values ($1, $2, now(), now()) on conflict (storage) do update set error=excluded.error, error_at=now(), refused_at=now()`, append(args, code)
	}
	if _, err := s.pool.Exec(ctx, sql, args...); err != nil {
		slog.DebugContext(ctx, "the state of a storage used before is not noted", "error", err)
	}
}

// Status returns the storages of the list. It asks each of them, but waits for none longer than
// ctx allows; then the answer has what was seen before.
func (s *LeftStorages) Status(ctx context.Context) ([]LeftStatus, error) {
	list, err := s.list(ctx)
	if err != nil {
		return nil, err
	}
	seen := make([]error, len(list))
	used := make([]error, len(list)) // why noted deletions wait for one in use
	gone := make([][]string, len(list))
	var mu sync.Mutex
	var looks sync.WaitGroup
	for i, entry := range list {
		looks.Go(func() {
			left, store, err := s.reach(ctx, entry)
			var inUse error
			var kinds []string
			if err == nil {
				kinds, err = s.vanished(ctx, left, entry, store)
			} else if errors.Is(err, errLeftInUse) {
				_, inUse = within(ctx, s.storeOf(entry).calls, s.probeWait, func(ctx context.Context) (struct{}, error) { return struct{}{}, s.checkInUse(ctx) })
				if inUse != nil && !inOtherPlace(inUse) && !errors.Is(inUse, errLeftHeld) {
					inUse = &placeError{usedPlace, inUse} // it did not answer in time
				}
			}
			mu.Lock()
			defer mu.Unlock()
			seen[i], used[i], gone[i] = err, inUse, kinds
		})
	}
	looks.Wait()
	// Also after a storage has used up the time of ctx.
	query, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
	defer cancel()
	ids := make([]string, 0, len(list))
	for _, entry := range list {
		ids = append(ids, entry.ID)
	}
	type row struct {
		pending           int64
		ok, failed        *time.Time
		code              *string
		refused, deletion *time.Time
		counted, tried    *time.Time
		kept              *string

		files, unknown, unknownBytes *int64
	}
	markers := make([]string, 0, len(list))
	for _, entry := range list {
		markers = append(markers, entry.Marker)
	}
	rows, err := s.pool.Query(query, `
		select (select count(*) from old_storage_deletions d where d.storage=e.marker), l.ok_at, l.error_at, l.error, l.refused_at, l.deleted_at, l.counted_at, l.files, l.unknown_files, l.unknown_bytes, l.tried_at, l.kept_reason
		from unnest($1::text[], $2::text[]) with ordinality as e(id, marker, place) left join old_storage_looks l on l.storage=e.id order by e.place`, ids, markers)
	if err != nil {
		return nil, fmt.Errorf("load the state of the storages used before: %w", err)
	}
	stored, err := pgx.CollectRows(rows, func(r pgx.CollectableRow) (v row, err error) {
		return v, r.Scan(&v.pending, &v.ok, &v.failed, &v.code, &v.refused, &v.deletion, &v.counted, &v.files, &v.unknown, &v.unknownBytes, &v.tried, &v.kept)
	})
	if err != nil {
		return nil, fmt.Errorf("load the state of the storages used before: %w", err)
	}
	result := make([]LeftStatus, 0, len(list))
	for i, entry := range list {
		settings, _ := entry.settings(s.masterKey)
		backend, place := entry.Describe(s.masterKey)
		status := LeftStatus{
			ID: entry.ID, Backend: backend, Place: place, LeftAt: entry.LeftAt, Reason: entry.Reason, SecretKeySet: settings.S3.V.SecretKey != "",
			State: LeftOK, PendingDeletions: stored[i].pending, LastOKAt: stored[i].ok, Error: stored[i].code, ErrorAt: stored[i].failed,
			Files: stored[i].files, UnknownFiles: stored[i].unknown, UnknownBytes: stored[i].unknownBytes, CountedAt: stored[i].counted,
			CountTriedAt: stored[i].tried, KeptReason: stored[i].kept, VanishedKinds: append([]string{}, gone[i]...),
		}
		switch err := seen[i]; {
		case err == nil:
			// Within a minute the note of a later success can be missing, see lookEvery.
			if at := stored[i].refused; at != nil && (stored[i].deletion == nil || stored[i].deletion.Before(at.Add(lookEvery))) {
				status.State = LeftRefuses
			} else {
				status.Error, status.ErrorAt = nil, nil
			}
		case errors.Is(err, errLeftInUse):
			status.State, status.Error, status.ErrorAt = LeftInUse, nil, nil
			if used[i] != nil {
				code := leftErrorCode(used[i])
				status.Error = &code
			}
		case inOtherPlace(err):
			// Nothing is deleted here, but an error of this storage from before tells more.
			status.State = LeftAway
			if status.Error == nil {
				code := leftErrorCode(err)
				status.Error = &code
			}
		default:
			status.State = LeftAway
			if errors.Is(err, errLeftConfirm) || errors.Is(err, errLeftOther) {
				status.State = LeftUnconfirmed
			}
			code := leftErrorCode(err)
			if status.Error == nil || *status.Error != code {
				status.Error, status.ErrorAt = &code, nil
			}
		}
		result = append(result, status)
	}
	return result, nil
}

// What the administrator is told when a storage of the list cannot be changed as asked.
var (
	ErrLeftChanged     = errors.New("this storage has changed or is no longer on the list: load the page again")
	ErrLeftUsed        = errors.New("the server still uses this storage: restart it first")
	ErrLeftForeign     = errors.New("this storage belongs to another installation")
	ErrLeftEmpty       = errors.New("this storage has no files of the server: is its disk mounted?")
	ErrLeftUnreachable = errors.New("this storage cannot be used at the moment")
	ErrLeftKeys        = errors.New("enter the keys of this storage first")
	ErrLeftHeld        = errors.New("the server could not check the storages at its start: restart it first")
	ErrLeftKeysRefused = errors.New("this storage does not accept these keys")
	ErrLeftNoS3        = errors.New("this storage has no keys")
	ErrLeftKinds       = errors.New("the files that are missing are not the ones that the page has shown: load the page again")
	ErrLeftListed      = errors.New("this storage is on the list or in use already")
)

// Entry returns an entry of the list. place is what the administrator has seen of it.
func (s *LeftStorages) Entry(ctx context.Context, id, place string) (LeftStorage, error) {
	list, err := s.list(ctx)
	if err != nil {
		return LeftStorage{}, err
	}
	i := slices.IndexFunc(list, func(entry LeftStorage) bool { return entry.ID == id })
	if i < 0 {
		return LeftStorage{}, ErrLeftChanged
	}
	if _, now := list[i].Describe(s.masterKey); now != place {
		return LeftStorage{}, ErrLeftChanged
	}
	return list[i], nil
}

// Uses reports whether the entry is the storage in use, also under another name. One that does
// not answer is not.
func (s *LeftStorages) Uses(ctx context.Context, entry LeftStorage) bool {
	settings, _ := entry.settings(s.masterKey)
	if samePlaceAs(settings, s.running) {
		return true
	}
	same, err := within(ctx, s.storeOf(entry).calls, s.probeWait, func(context.Context) (bool, error) { return IsPlace(settings, s.running) })
	return err == nil && same
}

// Confirm writes the marker and the ID of this installation into a storage of the list, after a
// person has said that its files are ours. That does not make the entry confirmed yet.
func (s *LeftStorages) Confirm(ctx context.Context, entry LeftStorage) error {
	if s.isHeld() {
		return ErrLeftHeld
	}
	settings, err := entry.settings(s.masterKey)
	if settings.Backend.V == "" {
		return ErrLeftUnreachable
	}
	if err != nil || settings.Backend.V == "s3" && settings.S3.V.SecretKey == "" {
		return ErrLeftKeys
	}
	left := s.storeOf(entry)
	_, err = within(ctx, left.calls, s.probeWait, func(ctx context.Context) (struct{}, error) {
		return struct{}{}, s.claim(ctx, left, entry, settings)
	})
	if err == nil {
		left.pause(nil, 0)
		left.mu.Lock()
		store := left.store
		left.mu.Unlock()
		if store != nil {
			left.kinds.survey(ctx, store)
		}
		return nil
	}
	for _, known := range []error{ErrLeftUsed, ErrLeftForeign, ErrLeftEmpty} {
		if errors.Is(err, known) {
			return known
		}
	}
	if !inOtherPlace(err) {
		s.note(ctx, left, entry, lookSeen, err)
	}
	return fmt.Errorf("%w: %w", ErrLeftUnreachable, kindError{err})
}

func (s *LeftStorages) claim(ctx context.Context, left *leftStore, entry LeftStorage, settings StorageSettings) error {
	_, err := s.probe(ctx, left, entry, settings)
	switch {
	case err == nil:
		return nil // it has both
	case errors.Is(err, errLeftInUse):
		return ErrLeftUsed
	case errors.Is(err, errLeftOther):
		return ErrLeftForeign
	case errors.Is(err, errLeftMarker):
		return ErrLeftEmpty
	case !errors.Is(err, errLeftConfirm):
		return err
	}
	left.mu.Lock()
	store := left.store
	left.mu.Unlock()
	if store == nil {
		return errLeftBusy
	}
	if ours, err := isOurs(ctx, s.pool, store); err != nil {
		return err
	} else if !ours {
		if err := giveID(ctx, s.pool, store); err != nil {
			return err
		}
	}
	return putMarker(ctx, store, markerKey(entry.Marker), leftMarkerText)
}

// vanished returns the kinds of files that have vanished, with errVanished, and keeps the reason
// for the next count and the dashboard.
func (s *LeftStorages) vanished(ctx context.Context, left *leftStore, entry LeftStorage, store BlobStore) ([]string, error) {
	kinds, err := left.kinds.vanished(ctx, store, true)
	if len(kinds) > 0 {
		s.noteVanished(ctx, entry)
		return kinds, errVanished
	}
	if err != nil {
		return nil, err
	}
	if _, err := s.pool.Exec(ctx, `update old_storage_looks set kept_reason=null where storage=$1 and kept_reason=$2`, entry.ID, keptVanished); err != nil {
		return nil, kindsError(err)
	}
	return nil, nil
}

func (s *LeftStorages) noteVanished(ctx context.Context, entry LeftStorage) {
	if _, err := s.pool.Exec(ctx, `insert into old_storage_looks as l (storage, kept_reason) values ($1, $2)
		on conflict (storage) do update set kept_reason=excluded.kept_reason, empty_at=null`, entry.ID, keptVanished); err != nil {
		slog.DebugContext(ctx, "the state of a storage used before is not noted", "error", err)
	}
}

// ConfirmGone makes sure that the kinds are those that have vanished, before a person's word counts
// that their files are gone for good.
func (s *LeftStorages) ConfirmGone(ctx context.Context, entry LeftStorage, kinds []string) error {
	left, store, err := s.reach(ctx, entry)
	switch {
	case errors.Is(err, errLeftHeld):
		return ErrLeftHeld
	case errors.Is(err, errLeftInUse):
		return ErrLeftUsed
	case err != nil:
		return fmt.Errorf("%w: %w", ErrLeftUnreachable, kindError{err})
	}
	gone, err := left.kinds.vanished(ctx, store, true)
	switch {
	case len(gone) > 0 && slices.Equal(gone, slices.Sorted(slices.Values(kinds))):
		return nil // whatever the other kinds are
	case err != nil:
		return fmt.Errorf("%w: %w", ErrLeftUnreachable, kindError{err})
	}
	return ErrLeftKinds
}

// WithKeys returns the entry with new keys, after a look at the storage with them.
func (s *LeftStorages) WithKeys(ctx context.Context, entry LeftStorage, accessKey, secretKey string) (LeftStorage, error) {
	settings, _ := entry.settings(s.masterKey)
	if settings.Backend.V != "s3" {
		return entry, ErrLeftNoS3
	}
	settings.S3.V.AccessKey, settings.S3.V.SecretKey = accessKey, secretKey
	sealed, err := SealStoredStorage(s.masterKey, StoredStorage{Backend: "s3", S3: settings.S3.V})
	if err != nil {
		return entry, err
	}
	entry.Storage = sealed
	if err := s.try(ctx, settings); err != nil {
		return entry, err
	}
	return entry, nil
}

// try reads one name in a storage with new keys.
func (s *LeftStorages) try(ctx context.Context, settings StorageSettings) error {
	ctx, cancel := context.WithTimeout(ctx, s.probeWait)
	defer cancel()
	store, err := s.open(settings)
	if err == nil {
		_, err = blobExists(ctx, store, installationKey)
	}
	if err == nil {
		return nil
	}
	if leftErrorCode(err) == "access_denied" {
		return ErrLeftKeysRefused
	}
	return fmt.Errorf("%w: %w", ErrLeftUnreachable, kindError{err})
}

// NewLeft returns an entry for a storage that a version before the list has left. It waits for
// the confirmation.
func (s *LeftStorages) NewLeft(ctx context.Context, stored StoredStorage, now time.Time) (LeftStorage, error) {
	settings := StorageSettings{Backend: Value[string]{V: stored.Backend}, Dir: Value[string]{V: stored.Dir}, S3: Value[S3Settings]{V: stored.S3}}
	list, err := s.list(ctx)
	if err != nil {
		return LeftStorage{}, err
	}
	if samePlaceAs(settings, s.running) || slices.ContainsFunc(list, func(entry LeftStorage) bool { return entry.isPlace(s.masterKey, settings) }) {
		return LeftStorage{}, ErrLeftListed
	}
	if stored.Backend == "s3" {
		if err := s.try(ctx, settings); err != nil {
			return LeftStorage{}, err
		}
	} else if err := s.lookAtFolder(ctx, settings); errors.Is(err, ErrLeftEmpty) || errors.Is(err, ErrLeftListed) {
		return LeftStorage{}, err
	} else if err != nil {
		return LeftStorage{}, fmt.Errorf("%w: %w", ErrLeftUnreachable, kindError{err})
	}
	_, added, err := leave(s.masterKey, nil, now, leaving{storage: settings, reason: LeftAdded})
	if err != nil {
		return LeftStorage{}, err
	}
	added[0].Unconfirmed = true
	return added[0], nil
}

// lookAtFolder makes sure that a folder for NewLeft exists and is not the one in use. A disk that
// does not answer can hold a call for ever, so no more than leftStoreCalls of a folder hang at
// the same time. They do not keep other folders from being added.
func (s *LeftStorages) lookAtFolder(ctx context.Context, settings StorageSettings) error {
	if !filepath.IsAbs(settings.Dir.V) {
		return ErrLeftEmpty
	}
	dir := filepath.Clean(settings.Dir.V)
	s.mu.Lock()
	busy := s.adding[dir] >= leftStoreCalls
	if !busy {
		s.adding[dir]++
	}
	s.mu.Unlock()
	if busy {
		return errLeftBusy
	}
	_, err := within(ctx, make(chan struct{}, 1), s.probeWait, func(context.Context) (struct{}, error) {
		defer func() {
			s.mu.Lock()
			defer s.mu.Unlock()
			if s.adding[dir]--; s.adding[dir] == 0 {
				delete(s.adding, dir)
			}
		}()
		if info, err := s.stat(dir); err != nil || !info.IsDir() {
			return struct{}{}, ErrLeftEmpty
		}
		if same, err := IsPlace(settings, s.running); err == nil && same {
			return struct{}{}, ErrLeftListed
		}
		return struct{}{}, nil
	})
	return err
}

// EditLeft returns the list with another entry in the place of the one with its ID; nil takes it
// off. The error is ErrLeftChanged if the entry is not what before was any more.
func EditLeft(raw []byte, before LeftStorage, after *LeftStorage) ([]byte, error) {
	list, err := DecodeLeft(raw)
	if err != nil {
		return nil, err
	}
	i := slices.IndexFunc(list, func(entry LeftStorage) bool { return entry.ID == before.ID })
	if i < 0 || !sameJSON(list[i].Storage, before.Storage) || list[i].Marker != before.Marker {
		return nil, ErrLeftChanged
	}
	if after == nil {
		list = slices.Delete(list, i, i+1)
	} else {
		list[i] = *after
	}
	return encodeLeft(list)
}

// AddLeft returns the list with one more entry.
func AddLeft(masterKey, raw []byte, entry LeftStorage) ([]byte, error) {
	list, err := DecodeLeft(raw)
	if err != nil {
		return nil, err
	}
	place, _ := entry.settings(masterKey)
	if slices.ContainsFunc(list, func(other LeftStorage) bool { return other.isPlace(masterKey, place) }) {
		return nil, ErrLeftListed
	}
	return encodeLeft(append(list, entry))
}

func sameJSON(a, b json.RawMessage) bool {
	var left, right any
	if json.Unmarshal(a, &left) != nil || json.Unmarshal(b, &right) != nil {
		return false
	}
	return fmt.Sprint(left) == fmt.Sprint(right) // maps are printed in the order of their keys
}
