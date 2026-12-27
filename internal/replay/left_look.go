package replay

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"strconv"
	"strings"
	"time"

	"supermetry/internal/config"
)

// countPause is how long the files of a storage of the list are not counted again: a bucket can
// have millions. It is a little less than a day, so that a job each hour keeps its time.
const countPause = 23 * time.Hour

// unknownAge is how old a file without an entry must be to count as unknown.
const unknownAge = 24 * time.Hour

// leftFiles is what a storage of the list has.
type leftFiles struct {
	files, unknown, unknownBytes int64
}

// The reasons why a storage in which no file was seen stays on the list, for the dashboard.
const (
	keptUnreadable = "not_readable"     // a part of it cannot be listed
	keptOther      = "other_files"      // of someone else
	keptVanished   = "files_vanished"   // a kind of files is not there any more, and the server has not deleted the last one
	keptUnfinished = "count_unfinished" // no answer in time
	keptFailed     = "count_failed"
)

func keptReason(err error) string {
	switch leftErrorCode(err) {
	case "access_denied":
		return keptUnreadable
	case "no_answer":
		return keptUnfinished
	}
	return keptFailed
}

// LookAtLeft counts the files in each storage of the list that can be reached, once a day. It
// deletes the style sheets of projects that have no recordings there any more, as the retention
// does in the storage in use, but no file that the server knows nothing of. It returns the
// storages that were proven to have no file, see onlyMarks, by two counts in a row with a day in
// between: a server that is about to stop can still have written there. What failed in between
// starts that anew. A storage that cannot be counted, or not be proven to be empty, is no error:
// the reason is noted, and the next look is a day later. An error is one of the database.
func LookAtLeft(ctx context.Context, store BlobStore, env config.ReplayEnv, now time.Time) (empty []LeftStorage, err error) {
	erasing, ok := store.(erasingStore)
	if !ok {
		return nil, nil
	}
	s := erasing.left
	list, err := s.list(ctx)
	if err != nil {
		return nil, &OldStorageError{cause: err, left: true}
	}
	if len(list) == 0 {
		return nil, nil
	}
	periods, err := NewOrphanCleaner(s.pool, nil, env).periods(ctx)
	if err != nil {
		return nil, err
	}
	for _, entry := range list {
		proven, err := s.look(ctx, entry, periods, now)
		if err != nil {
			return empty, err
		}
		if proven {
			empty = append(empty, entry)
		}
	}
	return empty, nil
}

// look reports whether the storage was proven to have no file by this count and one before it.
func (s *LeftStorages) look(ctx context.Context, entry LeftStorage, periods map[int32]int, now time.Time) (bool, error) {
	var recent, wasEmpty bool
	if err := s.pool.QueryRow(ctx, `
		select coalesce(bool_or(tried_at > now() - make_interval(secs => $2)), false), coalesce(bool_or(empty_at < now() - make_interval(secs => $2)), false)
		from old_storage_looks where storage=$1`, entry.ID, countPause.Seconds()).Scan(&recent, &wasEmpty); err != nil {
		return false, fmt.Errorf("load the state of a storage used before: %w", err)
	}
	if recent {
		return false, nil
	}
	left, blobs, err := s.reach(ctx, entry)
	if err != nil { // it is noted, and the dashboard shows it
		return false, s.notEmpty(ctx, entry)
	}
	found, err := within(ctx, left.count, s.countWait, func(ctx context.Context) (leftFiles, error) { return s.count(ctx, left, entry, blobs, periods, now) })
	if err != nil {
		if ctx.Err() != nil || inOtherPlace(err) {
			return false, errors.Join(err, s.notEmpty(ctx, entry))
		}
		s.logUncounted(ctx, entry, err)
		return false, s.uncounted(ctx, entry, keptReason(err))
	}
	reason, err := s.whyKept(ctx, left, entry, blobs, found)
	if err != nil {
		return false, errors.Join(err, s.notEmpty(ctx, entry))
	}
	if _, err := s.pool.Exec(ctx, `
		insert into old_storage_looks as l (storage, tried_at, counted_at, files, unknown_files, unknown_bytes, kept_reason, empty_at)
		values ($1, now(), now(), $2::bigint, $3, $4, nullif($5::text, ''), case when $2 = 0 and $5 = '' then now() end)
		on conflict (storage) do update set tried_at=now(), counted_at=excluded.counted_at, files=excluded.files, unknown_files=excluded.unknown_files,
			unknown_bytes=excluded.unknown_bytes, kept_reason=excluded.kept_reason,
			empty_at=case when excluded.empty_at is not null then coalesce(l.empty_at, now()) end`,
		entry.ID, found.files, found.unknown, found.unknownBytes, reason); err != nil {
		return false, fmt.Errorf("store the state of a storage used before: %w", err)
	}
	if found.unknown > 0 {
		slog.InfoContext(ctx, "a storage used before has files that the server knows nothing of; they stay", "files", found.unknown, "bytes", found.unknownBytes)
	}
	return found.files == 0 && reason == "" && wasEmpty, nil
}

// whyKept returns why a storage must stay on the list after a count that has worked, although
// it has no file or some have vanished; or nothing if it is empty, or if it just has files.
func (s *LeftStorages) whyKept(ctx context.Context, left *leftStore, entry LeftStorage, blobs BlobStore, found leftFiles) (reason string, err error) {
	_, err = s.vanished(ctx, left, entry, blobs)
	switch {
	case ctx.Err() != nil:
		return "", ctx.Err()
	case errors.Is(err, errVanished):
		return keptVanished, nil
	case inOtherPlace(err):
		return "", err
	case err != nil:
		s.logUncounted(ctx, entry, err)
		return keptReason(err), nil
	case found.files > 0:
		return "", nil
	}
	owner, err := loadStorageOwner(ctx, s.pool)
	if err != nil {
		return "", &placeError{listPlace, err}
	}
	only, err := within(ctx, left.count, s.countWait, func(ctx context.Context) (bool, error) { return onlyMarks(ctx, blobs, entry.Marker, owner.ID) })
	switch {
	case ctx.Err() != nil:
		return "", ctx.Err()
	case err != nil:
		s.logUncounted(ctx, entry, err)
		return keptReason(err), nil
	case !only:
		return keptOther, nil
	}
	return "", nil
}

// logUncounted writes the cause of a reason that keptReason gives. A count ends with the first
// error, so there is one line for it.
func (s *LeftStorages) logUncounted(ctx context.Context, entry LeftStorage, err error) {
	backend, place := entry.Describe(s.masterKey)
	slog.WarnContext(ctx, "the files in a storage used before could not all be counted, so it stays on the list; the next try is in a day",
		"backend", backend, "place", place, "kept_reason", keptReason(err), "error", KindError(err))
}

// uncounted notes that the files could not be counted. What the last count has seen stays.
func (s *LeftStorages) uncounted(ctx context.Context, entry LeftStorage, reason string) error {
	if _, err := s.pool.Exec(ctx, `insert into old_storage_looks (storage, tried_at, kept_reason) values ($1, now(), $2)
		on conflict (storage) do update set tried_at=now(), kept_reason=excluded.kept_reason, empty_at=null`, entry.ID, reason); err != nil {
		return fmt.Errorf("store the state of a storage used before: %w", err)
	}
	return nil
}

// notEmpty forgets that a storage was empty: it is not known any more.
func (s *LeftStorages) notEmpty(ctx context.Context, entry LeftStorage) error {
	if _, err := s.pool.Exec(ctx, `update old_storage_looks set empty_at=null where storage=$1 and empty_at is not null`, entry.ID); err != nil {
		return fmt.Errorf("store the state of a storage used before: %w", err)
	}
	return nil
}

// onlyMarks reports whether a storage has nothing but the marker of its entry, the ID of this
// installation, and other markers. One listing of everything must show the first two: then it is
// about the right place, and complete. The empty folder of a disk that is not mounted does not
// have them, nor does a listing that leaves something out. Any other name counts as a file, also
// one that the server has not written.
func onlyMarks(ctx context.Context, store BlobStore, marker, id string) (bool, error) {
	lister, ok := store.(interface {
		everything(ctx context.Context, visit func(name string) error) error
	})
	if !ok {
		return false, nil
	}
	marked, owned := false, false
	err := lister.everything(ctx, func(name string) error {
		switch {
		case name == markerKey(marker):
			marked = true
		case name == installationKey:
			owned = true
		case name == deletionCheckKey: // of a check that was stopped
		case !strings.HasPrefix(name, moveFolder+"/"):
			return fs.ErrExist
		}
		return nil
	})
	if errors.Is(err, fs.ErrExist) {
		return false, nil
	}
	if err != nil {
		return false, KindError(err)
	}
	if !marked || !owned {
		return false, errLeftMarker
	}
	// The ID can be another one by now.
	stored, err := readInstallationID(ctx, store)
	if err != nil {
		return false, KindError(err)
	}
	if stored != id {
		return false, errLeftOther
	}
	return true, nil
}

func (s *LeftStorages) count(ctx context.Context, left *leftStore, entry LeftStorage, store BlobStore, periods map[int32]int, now time.Time) (found leftFiles, err error) {
	old := func(blob BlobInfo) bool { return blob.Modified.Before(now.Add(-unknownAge)) }
	sizes := map[string]int64{} // of the files that wait for a look at the database
	look := func() error {
		names := make([]string, 0, len(sizes))
		for name := range sizes {
			names = append(names, name)
		}
		unneeded, err := UnneededFiles(ctx, s.pool, names)
		for _, name := range unneeded {
			found.unknown++
			found.unknownBytes += sizes[name]
		}
		clear(sizes)
		if err != nil {
			return &placeError{listPlace, err}
		}
		return nil
	}
	recordings, sheets := map[string]bool{}, map[string]bool{} // by the folder of the project
	for _, folder := range movedFolders {
		before, last := found.files, ""
		err := walkBlobs(ctx, store, folder+"/", func(blob BlobInfo) error {
			found.files++
			if parts := strings.SplitN(blob.Key, "/", 3); folder == "replay" && len(parts) == 3 {
				if isStyleSheet(blob.Key) {
					sheets[parts[1]] = true
					return nil
				}
				recordings[parts[1]] = true
			}
			last = blob.Key
			if !old(blob) {
				return nil
			}
			if sizes[blob.Key] = blob.Size; len(sizes) < orphanLookup {
				return nil
			}
			return look()
		})
		if found.files > before { // also if the rest cannot be read
			if last != "" { // so that deletions need no look that is as long as this one
				if err := left.kinds.of(folder).keep(ctx, last); err != nil {
					return found, err
				}
			}
			if _, err := left.kinds.settle(ctx, left.kinds.of(folder), store, false); err != nil {
				return found, err
			}
		}
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return found, KindError(err)
		}
	}
	if err := look(); err != nil {
		return found, err
	}
	// No recording is added there any more, so no style sheet is needed after the last one.
	for project := range sheets {
		if recordings[project] {
			continue
		}
		siteID, err := strconv.ParseInt(project, 10, 32)
		days, known := periods[int32(siteID)]
		known = known && err == nil && days > 0
		var gone []string
		if err := walkBlobs(ctx, store, "replay/"+project+"/css/", func(blob BlobInfo) error {
			switch {
			case known && blob.Modified.Before(now.AddDate(0, 0, -days)):
				gone = append(gone, blob.Key)
			case !known && old(blob):
				found.unknown++
				found.unknownBytes += blob.Size
			}
			return nil
		}); err != nil {
			return found, KindError(err)
		}
		for _, key := range gone {
			what := s.file(key)
			if _, err := left.kinds.remove(ctx, store, key, what.wait, what.remove); err != nil {
				return found, KindError(err)
			}
			found.files--
		}
	}
	return found, nil
}

// Unmark removes the marker from a storage that LookAtLeft has returned, after it was taken off
// the list. A marker without an entry means nothing, so an error is only logged.
func Unmark(ctx context.Context, store BlobStore, entry LeftStorage) {
	erasing, ok := store.(erasingStore)
	if !ok {
		return
	}
	left := erasing.left.storeOf(entry)
	left.mu.Lock()
	blobs := left.store
	left.mu.Unlock()
	if blobs == nil {
		return
	}
	if _, err := within(ctx, left.calls, erasing.left.fileWait, func(ctx context.Context) (int64, error) { return blobs.Delete(ctx, markerKey(entry.Marker)) }); err != nil {
		slog.DebugContext(ctx, "the marker of a storage used before stays", "error", KindError(err))
	}
}
