package replay

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
)

// The table old_storage_deletions has the names of files that the storage in use has deleted
// and that a storage used before can still have. So the storage in use never waits for an old
// one, and nothing is forgotten.

// chunkFolder has the parts of uploads. A move reads them from the old storage too, so one that
// is needed again can be there alone.
const chunkFolder = "chunks/"

// RecordDeletions notes that the files, or the folders if a name ends with a slash, are to be
// deleted in the old storage of a move and in the storages of the list. It is to be called
// before the storage in use deletes them, or in one transaction with it. The error is an
// OldStorageError if a move has not begun, because then the old storage has no ID yet.
func RecordDeletions(ctx context.Context, data interface {
	rowQuerier
	Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error)
}, store BlobStore, names ...string) error {
	var move, raw []byte
	if err := data.QueryRow(ctx, `select settings->'replay_migration', settings->'replay_left_storages' from instance_settings where id`).Scan(&move, &raw); err != nil {
		return fmt.Errorf("load the old storages: %w", err)
	}
	list, err := DecodeLeft(raw)
	if err != nil {
		return &OldStorageError{cause: &placeError{listPlace, err}, left: true}
	}
	var storages []string
	for _, entry := range list {
		storages = append(storages, entry.Marker)
	}
	if moving, ok := InUse(store).(*MovingStore); ok {
		id, err := moving.oldID(move)
		if err != nil {
			return &OldStorageError{cause: err}
		}
		if id != "" {
			storages = append(storages, id)
		}
	}
	if len(storages) == 0 || len(names) == 0 {
		return nil
	}
	// A note that is there gets a new version, so that it does not go with the older one, see
	// deleteRecorded. The order keeps two servers from waiting for each other.
	if _, err := data.Exec(ctx, `
		insert into old_storage_deletions as d (storage, name) select distinct storage, name from unnest($1::text[]) storage, unnest($2::text[]) name order by 1, 2
		on conflict (storage, name) do update set tried_at=d.tried_at`, storages, names); err != nil {
		return fmt.Errorf("note what is to be deleted in the old storages: %w", err)
	}
	return nil
}

// oldID returns the ID of the marker in the old storage, or "" if nothing of the request is
// there.
func (s *MovingStore) oldID(raw []byte) (string, error) {
	if s.over.Load() {
		return "", nil
	}
	var checkpoint migrationCheckpoint
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &checkpoint); err != nil {
			return "", errCheckpoint
		}
	}
	if s.isOver(checkpoint) {
		return "", nil
	}
	if checkpoint.ID == "" {
		return "", errNotBegun
	}
	return checkpoint.ID, nil
}

// InUseDeletions deletes in the storage in use alone, after RecordDeletions. A move takes its
// turn: it does not copy such a file again.
type InUseDeletions struct{ store BlobStore }

func DeleteInUse(store BlobStore) InUseDeletions { return InUseDeletions{InUse(store)} }

func (d InUseDeletions) Delete(ctx context.Context, key string) (int64, error) {
	if moving, ok := d.store.(*MovingStore); ok {
		freed, turnErr, err := moving.deleteFile(ctx, key, skipOld)
		return freed, errors.Join(turnErr, err)
	}
	return d.store.Delete(ctx, key)
}

func (d InUseDeletions) DeletePrefix(ctx context.Context, prefix string) (int64, error) {
	if moving, ok := d.store.(*MovingStore); ok {
		freed, turnErr, err := moving.deleteFolder(ctx, prefix, skipOld)
		return freed, errors.Join(turnErr, err)
	}
	return d.store.DeletePrefix(ctx, prefix)
}

// isRecorded reports whether the file, or a folder that it is in, is to be deleted in the old
// storage. The move must not copy it. An upload that came later needs the file again.
func isRecorded(ctx context.Context, conn *pgxpool.Conn, storage, key string) (recorded bool, err error) {
	if !utf8.ValidString(key) || strings.ContainsRune(key, 0) {
		return false, nil // the database cannot have such a name
	}
	names := []string{key}
	for i, char := range key {
		if char == '/' {
			names = append(names, key[:i+1])
		}
	}
	if err := conn.QueryRow(ctx, `select exists(select 1 from old_storage_deletions where storage=$1 and name = any($2))`, storage, names).Scan(&recorded); err != nil {
		return false, fmt.Errorf("load the notes about old storages: %w", err)
	}
	if !recorded {
		return false, nil
	}
	unneeded, err := UnneededFiles(ctx, conn, []string{key})
	return len(unneeded) > 0, err
}

// UnneededFiles leaves out the files and folders of uploads that exist, the chunks that one of
// them lists, the recordings and the days of recordings with an entry, and the files of the
// symbols from other servers that are in use. Other names are returned as they are.
func UnneededFiles(ctx context.Context, data interface {
	Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error)
}, names []string) ([]string, error) {
	type wanted struct {
		orgs []int64
		sums []string
	}
	uploads := map[string]*wanted{"app_artifact_bundles": {}, "app_dif_uploads": {}}
	var chunks, symbols []string
	var recordings, days struct {
		sites     []int32
		of, names []string
	}
	uses := map[string]string{} // what a name is about, as the queries below return it
	for _, name := range names {
		if chunk, ok := strings.CutPrefix(name, chunkFolder); ok {
			chunks = append(chunks, chunk)
			uses[name] = name
			continue
		}
		if strings.HasPrefix(name, "remote-symbols/") {
			symbols = append(symbols, name)
			uses[name] = name
			continue
		}
		if file, ok := recordingFileOf(BlobInfo{Key: name}); ok {
			recordings.sites, recordings.of = append(recordings.sites, file.siteID), append(recordings.of, strconv.FormatInt(file.sessionID, 10))
			recordings.names = append(recordings.names, name)
			uses[name] = name
			continue
		}
		if file, ok := recordingFileOf(BlobInfo{Key: name + "0.gz"}); ok && strings.HasSuffix(name, "/") {
			day := file.day.Format(time.DateOnly)
			days.sites, days.of = append(days.sites, file.siteID), append(days.of, day)
			uses[name] = fmt.Sprintf("day/%d/%s", file.siteID, day)
			continue
		}
		table, org, sum, ok := UploadOf(name)
		if !ok {
			continue
		}
		uploads[table].orgs = append(uploads[table].orgs, org)
		uploads[table].sums = append(uploads[table].sums, sum)
		uses[name] = fmt.Sprintf("%s/%d/%s", table, org, sum)
	}
	used := map[string]bool{}
	look := func(sql string, args ...any) error {
		rows, err := data.Query(ctx, sql, args...)
		if err != nil {
			return fmt.Errorf("list the files that uploads use: %w", err)
		}
		found, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return fmt.Errorf("list the files that uploads use: %w", err)
		}
		for _, use := range found {
			used[use] = true
		}
		return nil
	}
	if len(chunks) > 0 {
		if err := look(`
			select '`+chunkFolder+`' || chunk from (select unnest(chunks) as chunk from app_artifact_bundles where chunks && $1
				union all select unnest(chunks) from app_dif_uploads where chunks && $1) used
			where chunk = any($1)`, chunks); err != nil {
			return nil, err
		}
	}
	if len(symbols) > 0 {
		if err := look(`select cache_key from app_remote_symbols where cache_key = any($1)`, symbols); err != nil {
			return nil, err
		}
	}
	if len(recordings.of) > 0 {
		// A visit past midnight could have one file for each day.
		if err := look(`
			select w.name from (select distinct site, id, name from unnest($1::int[], $2::text[], $3::text[]) as w(site, id, name)) w
			where exists (select 1 from replay_sessions r where r.site_id = w.site and r.session_id = w.id::bigint and r.blob_key = w.name)`, recordings.sites, recordings.of, recordings.names); err != nil {
			return nil, err
		}
	}
	if len(days.of) > 0 {
		if err := look(`
			select 'day/' || w.site || '/' || w.day from (select distinct site, day from unnest($1::int[], $2::text[]) as w(site, day)) w
			where exists (select 1 from replay_sessions r where r.site_id = w.site and r.day = w.day::date)`, days.sites, days.of); err != nil {
			return nil, err
		}
	}
	for table, want := range uploads {
		if len(want.orgs) == 0 {
			continue
		}
		if err := look(`
			select '`+table+`/' || u.org_id || '/' || u.checksum from `+table+` u
			join (select distinct org, sum from unnest($1::bigint[], $2::text[]) as w(org, sum)) w on u.org_id=w.org and u.checksum=w.sum`, want.orgs, want.sums); err != nil {
			return nil, err
		}
	}
	var unneeded []string
	for _, name := range names {
		if !used[uses[name]] {
			unneeded = append(unneeded, name)
		}
	}
	return unneeded, nil
}

// UploadOf returns the upload that a file or a folder belongs to: its table, organization and
// checksum.
func UploadOf(name string) (table string, orgID int64, checksum string, ok bool) {
	parts := strings.Split(name, "/")
	if len(parts) < 3 {
		return "", 0, "", false
	}
	switch parts[0] {
	case "bundles":
		table = "app_artifact_bundles"
	case "difs", "difcache":
		table = "app_dif_uploads"
	default:
		return "", 0, "", false
	}
	orgID, err := strconv.ParseInt(parts[1], 10, 64)
	return table, orgID, parts[2], err == nil && parts[2] != ""
}

const (
	recordedBatch = 1000
	// recordedLook is how long what unneeded has returned is good for. A slow storage can take
	// long for a batch, and a file can be needed again meanwhile.
	recordedLook = time.Second
)

// NotedDeletions tells DeleteRecorded what it may delete.
type NotedDeletions struct {
	// Unneeded returns those that may still be deleted; a file that is needed again stays, and
	// its note goes. See UnneededFiles.
	Unneeded func(ctx context.Context, names []string) ([]string, error)
	// InUse deletes a file or folder in the storage in use, unless it is needed. The storage was
	// left when the note was made, and is used again.
	InUse func(ctx context.Context, name string) error
}

// DeleteRecorded deletes the noted files. The error has one part for each storage in which files
// are left.
func DeleteRecorded(ctx context.Context, pool *pgxpool.Pool, store BlobStore, noted NotedDeletions) error {
	rows, err := pool.Query(ctx, `select distinct storage from old_storage_deletions`)
	if err != nil {
		return fmt.Errorf("load the notes about old storages: %w", err)
	}
	pending, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return fmt.Errorf("load the notes about old storages: %w", err)
	}
	if len(pending) == 0 {
		return nil
	}
	erasing, _ := store.(erasingStore)
	moving, _ := InUse(store).(*MovingStore)
	var failed error
	for _, key := range pending {
		if ctx.Err() != nil {
			return errors.Join(failed, ctx.Err())
		}
		role, err := roleOf(ctx, pool, key)
		if err != nil {
			return errors.Join(failed, err)
		}
		run := recordedRun{pool: pool, key: key, role: role, unneeded: noted.Unneeded}
		inUse := func(ctx context.Context, name string) (bool, error) {
			if err := erasing.left.checkInUse(ctx); err != nil {
				return false, &OldStorageError{cause: err, left: true}
			}
			return true, noted.InUse(ctx, name)
		}
		switch {
		case role.entry != nil && erasing.left != nil:
			run.remove = func(ctx context.Context, name string) (reached bool, err error) {
				what := erasing.left.file(name)
				if strings.HasSuffix(name, "/") {
					what = erasing.left.folder(name)
				}
				_, reached, err = erasing.left.cleanOne(ctx, *role.entry, what)
				if errors.Is(err, errLeftInUse) {
					return inUse(ctx, name)
				}
				if err != nil {
					err = &OldStorageError{cause: err, left: true}
				}
				return reached, err
			}
		case role.moves && moving != nil && !moving.isOver(role.checkpoint):
			run.remove = func(ctx context.Context, name string) (reached bool, err error) {
				probe, cancel := context.WithTimeout(ctx, moving.oldWait)
				defer cancel()
				old, err := moving.markedOld(probe)
				if err != nil {
					return false, &OldStorageError{cause: err}
				}
				if old == nil {
					return false, errRoleChanged
				}
				remove := moving.deleteFile
				if strings.HasSuffix(name, "/") {
					remove = moving.deleteFolder
				}
				_, oldErr, _ := remove(ctx, name, onlyOld)
				if oldErr == nil && moving.over.Load() {
					return false, errRoleChanged // perhaps before the deletion
				}
				return true, oldErr
			}
		case role.entry == nil && !role.moves && erasing.left != nil:
			run.remove = inUse
		default:
			continue // this server does not know the storage: it runs with another one
		}
		failed = errors.Join(failed, run.deleteAll(ctx))
	}
	return failed
}

// errRoleChanged ends a run without an error: the next one looks at the storage anew.
var errRoleChanged = errors.New("the storage has another role now")

// storageRole is the role of the storage that a key stands for, see roles.go. Without an entry
// and a move it is the one in use.
type storageRole struct {
	entry      *LeftStorage
	moves      bool // it is the old storage of the stored request
	checkpoint migrationCheckpoint
}

func roleOf(ctx context.Context, data rowQuerier, key string) (role storageRole, err error) {
	var move, raw []byte
	if err := data.QueryRow(ctx, `select settings->'replay_migration', settings->'replay_left_storages' from instance_settings where id`).Scan(&move, &raw); err != nil {
		return role, fmt.Errorf("load the old storages: %w", err)
	}
	list, err := DecodeLeft(raw)
	if err != nil {
		return role, &OldStorageError{cause: &placeError{listPlace, err}, left: true}
	}
	if i := slices.IndexFunc(list, func(entry LeftStorage) bool { return entry.Marker == key }); i >= 0 {
		role.entry = &list[i]
	}
	if len(move) > 0 && json.Unmarshal(move, &role.checkpoint) != nil {
		return role, errCheckpoint
	}
	role.moves = role.entry == nil && role.checkpoint.ID == key
	return role, nil
}

func (r storageRole) is(other storageRole) bool {
	if r.entry == nil || other.entry == nil {
		return r.entry == other.entry && r.moves == other.moves
	}
	return r.entry.ID == other.entry.ID && r.entry.Unconfirmed == other.entry.Unconfirmed
}

// recordedRun deletes what is noted for one storage.
type recordedRun struct {
	pool     *pgxpool.Pool
	key      string
	role     storageRole
	unneeded func(context.Context, []string) ([]string, error)
	remove   func(ctx context.Context, name string) (reached bool, err error)
}

// recordedNote is a note, with the version of its row.
type recordedNote struct{ Name, Version string }

func (r recordedRun) deleteAll(ctx context.Context) error {
	var began time.Time
	if err := r.pool.QueryRow(ctx, `select clock_timestamp()`).Scan(&began); err != nil {
		return fmt.Errorf("load the notes about old storages: %w", err)
	}
	var first error
	inARow := 0
	for {
		// One that fails goes to the end, so that it does not hold up the others.
		rows, err := r.pool.Query(ctx, `
			select name, xmin::text as version from old_storage_deletions where storage=$1 and (tried_at is null or tried_at < $2)
			order by tried_at nulls first, name limit $3`, r.key, began, recordedBatch)
		if err != nil {
			return errors.Join(first, fmt.Errorf("load the notes about old storages: %w", err))
		}
		notes, err := pgx.CollectRows(rows, pgx.RowToStructByPos[recordedNote])
		if err != nil {
			return errors.Join(first, fmt.Errorf("load the notes about old storages: %w", err))
		}
		if len(notes) == 0 {
			return first
		}
		var names []string
		for _, note := range notes {
			names = append(names, note.Name)
		}
		looked := time.Now()
		unused, err := r.unneeded(ctx, names)
		if err != nil {
			return errors.Join(first, err)
		}
		// After that look: a storage that is in use again gets files of new uploads.
		now, err := roleOf(ctx, r.pool, r.key)
		if err != nil {
			return errors.Join(first, err)
		}
		if !now.is(r.role) {
			return first
		}
		left := map[string]bool{} // still to be deleted
		for _, name := range unused {
			left[name] = true
		}
		var refused []string
		stop := false
		for i, name := range unused {
			if i > 0 && time.Since(looked) > recordedLook {
				break // the others come in the next batch
			}
			reached, err := r.remove(ctx, name)
			if ctx.Err() != nil {
				return errors.Join(first, ctx.Err())
			}
			if errors.Is(err, errRoleChanged) {
				stop = true
				break
			}
			if err == nil {
				delete(left, name)
				inARow = 0
				continue
			}
			if first == nil {
				first = err
			}
			refused = append(refused, name)
			if inARow++; !reached || inARow == errorsInARow {
				stop = true
				break
			}
		}
		var done, versions []string
		for _, note := range notes {
			if !left[note.Name] {
				done, versions = append(done, note.Name), append(versions, note.Version)
			}
		}
		// What was noted again meanwhile stays: an upload that needed the file can be gone.
		if _, err := r.pool.Exec(ctx, `
			with done as (delete from old_storage_deletions d using unnest($2::text[], $3::text[]) as n(name, version)
				where d.storage=$1 and d.name=n.name and d.xmin::text=n.version)
			update old_storage_deletions set tried_at=clock_timestamp() where storage=$1 and name = any($4)`, r.key, done, versions, refused); err != nil {
			return errors.Join(first, fmt.Errorf("store the notes about old storages: %w", err))
		}
		if stop {
			return first
		}
	}
}
