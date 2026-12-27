package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/config"
	"supermetry/internal/platform/store"
	"supermetry/internal/replay"
	"supermetry/internal/testpg"
)

func TestReplayMigrationRequests(t *testing.T) {
	const key = "replay/1/2026-10-08/1.gz"
	secret := bytes.Repeat([]byte{7}, 32)
	for name, test := range map[string]struct {
		to       string // below the data folder; the old place is "recordings"
		link     string // where "link" leads to, if set
		existing bool   // the new place has a file with that name
		fails    bool
		moved    bool
		stays    bool // the request stays
	}{
		"same folder, saved by an older version": {to: "recordings"},
		"folder inside":                          {to: "recordings/inside"},
		"symlink":                                {to: "link", link: "recordings"},
		"link to nothing":                        {to: "link", link: "missing", fails: true, stays: true},
		"other folder":                           {to: "new", moved: true},
		"existing file":                          {to: "new", existing: true, moved: true},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			pool, _ := testpg.New(t)
			data := t.TempDir()
			from, to := filepath.Join(data, "recordings"), filepath.Join(data, test.to)
			write := func(dir, value string) {
				store, err := replay.NewDiskStore(dir)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := store.Append(ctx, key, bytes.NewBufferString(value)); err != nil {
					t.Fatal(err)
				}
			}
			write(from, "old")
			if test.existing {
				write(to, "new")
			}
			if test.link != "" {
				if err := os.Symlink(filepath.Join(data, test.link), to); err != nil {
					t.Fatal(err)
				}
			}
			request := map[string]any{"requested_at": "2026-12-24T00:00:00Z"}
			for field, dir := range map[string]string{"from": from, "to": to} {
				sealed, err := replay.SealStoredStorage(secret, replay.StoredStorage{Backend: "disk", Dir: dir})
				if err != nil {
					t.Fatal(err)
				}
				request[field] = json.RawMessage(sealed)
			}
			raw, err := json.Marshal(request)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := pool.Exec(ctx, `update instance_settings set settings=jsonb_set(settings, '{replay_migration}', $1::jsonb)`, raw); err != nil {
				t.Fatal(err)
			}
			var store replay.BlobStore
			if !test.fails {
				if store, err = replay.NewDiskStore(to); err != nil {
					t.Fatal(err)
				}
			}
			indexMovedRecording(t, pool)
			if store, err = withOldReplayStore(ctx, pool, diskStorage(to), store, config.ReplayEnv{}, data, secret); err != nil {
				t.Fatal(err)
			}
			for range 2 { // the job runs every minute
				if err := runReplayMigration(ctx, pool, store, config.ReplayEnv{}, data, secret); (err != nil) != test.fails {
					t.Fatalf("error = %v, want one: %v", err, test.fails)
				}
			}
			_, err = os.Stat(filepath.Join(from, key))
			if kept := err == nil; kept == test.moved {
				t.Errorf("file in the old place: %v (%v), want %v", kept, err, !test.moved)
			}
			if test.moved {
				want := "old"
				if test.existing {
					want = "oldnew"
				}
				if got, err := os.ReadFile(filepath.Join(to, key)); err != nil || string(got) != want {
					t.Errorf("the new place has %q, %v; want %q", got, err, want)
				}
			}
			var stays bool
			if err := pool.QueryRow(ctx, `select settings ? 'replay_migration' from instance_settings`).Scan(&stays); err != nil {
				t.Fatal(err)
			}
			if stays != test.stays {
				t.Errorf("request stays = %v, want %v", stays, test.stays)
			}
		})
	}
}

func diskStorage(dir string) replay.StorageSettings {
	return replay.ResolveStorage(config.ReplayEnv{}, "", replay.StoredStorage{Backend: "disk", Dir: dir})
}

func requestReplayMove(t *testing.T, pool *pgxpool.Pool, secret []byte, from, to replay.StoredStorage) {
	t.Helper()
	request := map[string]any{"requested_at": "2026-12-24T00:00:00Z"}
	for field, storage := range map[string]replay.StoredStorage{"from": from, "to": to} {
		sealed, err := replay.SealStoredStorage(secret, storage)
		if err != nil {
			t.Fatal(err)
		}
		request[field] = json.RawMessage(sealed)
	}
	raw, err := json.Marshal(request)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(context.Background(), `update instance_settings set settings=jsonb_set(settings, '{replay_migration}', $1::jsonb)`, raw); err != nil {
		t.Fatal(err)
	}
}

// Until the restart, the server still writes to the old place.
func TestReplayMoveWaitsForTheRestart(t *testing.T) {
	ctx := context.Background()
	pool, _ := testpg.New(t)
	secret, data := bytes.Repeat([]byte{7}, 32), t.TempDir()
	from, to := filepath.Join(data, "old"), filepath.Join(data, "new")
	const key = "replay/1/2026-10-08/1.gz"
	store, err := replay.NewDiskStore(from)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.Append(ctx, key, strings.NewReader("one ")); err != nil {
		t.Fatal(err)
	}
	next, err := replay.NewDiskStore(to)
	if err != nil {
		t.Fatal(err)
	}
	requestReplayMove(t, pool, secret, replay.StoredStorage{Backend: "disk", Dir: from}, replay.StoredStorage{Backend: "disk", Dir: to})

	indexMovedRecording(t, pool)
	before, err := withOldReplayStore(ctx, pool, diskStorage(from), store, config.ReplayEnv{}, data, secret)
	if err != nil {
		t.Fatal(err)
	}
	if err := runReplayMigration(ctx, pool, before, config.ReplayEnv{}, data, secret); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(from, key)); err != nil {
		t.Errorf("before the restart: %v, want the recording in the old place", err)
	}
	if _, err := store.Append(ctx, key, strings.NewReader("two ")); err != nil {
		t.Fatal(err)
	}
	after, err := withOldReplayStore(ctx, pool, diskStorage(to), next, config.ReplayEnv{}, data, secret)
	if err != nil {
		t.Fatal(err)
	}
	if err := runReplayMigration(ctx, pool, after, config.ReplayEnv{}, data, secret); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(filepath.Join(to, key)); err != nil || string(got) != "one two " {
		t.Errorf("after the restart the new place has %q, %v; want both parts", got, err)
	}
}

// moveFixture has S3 storages at one address, one per bucket, and a data folder.
type moveFixture struct {
	t      *testing.T
	pool   *pgxpool.Pool
	secret []byte
	data   string
	server *httptest.Server

	mu      sync.Mutex
	objects map[string]string // with the bucket

	saved   replay.StoredStorage
	running replay.StorageSettings
	store   replay.BlobStore
}

const movedRecording = "replay/1/2026-10-08/1.gz"

// indexMovedRecording makes the recording known to the database.
func indexMovedRecording(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	for _, statement := range []string{
		`create table if not exists replay_sessions_202610 partition of replay_sessions for values from ('2026-10-01') to ('2026-11-01')`,
		`insert into replay_sessions(site_id,session_id,started_at,last_seen_at,day,blob_key) values (1,1,'2026-10-08 10:00Z',now(),'2026-10-08','` + movedRecording + `')`,
	} {
		if _, err := pool.Exec(context.Background(), statement); err != nil {
			t.Fatal(err)
		}
	}
}

func newMoveFixture(t *testing.T) *moveFixture {
	pool, _ := testpg.New(t)
	f := &moveFixture{t: t, pool: pool, secret: bytes.Repeat([]byte{7}, 32), data: t.TempDir(), objects: map[string]string{}}
	indexMovedRecording(t, pool)
	f.server = httptest.NewServer(f)
	t.Cleanup(f.server.Close)
	return f
}

// ServeHTTP answers the requests that a move needs.
func (f *moveFixture) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body) // before the lock: a move reads it from another object
	if err != nil {
		f.t.Error(err)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if strings.Contains(r.Header.Get("Authorization"), "Credential=wrong/") {
		w.WriteHeader(http.StatusForbidden)
		return
	}
	key := strings.TrimPrefix(r.URL.Path, "/")
	object, found := f.objects[key]
	etag := fmt.Sprintf(`"%x"`, sha256.Sum256([]byte(object)))
	switch {
	case r.Method == http.MethodGet && r.URL.Query().Get("list-type") == "2":
		bucket := strings.Trim(key, "/") + "/"
		var answer struct {
			XMLName  xml.Name `xml:"ListBucketResult"`
			Contents []struct {
				Key          string
				Size         int
				LastModified time.Time
			}
		}
		for _, name := range slices.Sorted(maps.Keys(f.objects)) {
			if strings.HasPrefix(name, bucket+r.URL.Query().Get("prefix")) {
				answer.Contents = append(answer.Contents, struct {
					Key          string
					Size         int
					LastModified time.Time
				}{strings.TrimPrefix(name, bucket), len(f.objects[name]), time.Date(2026, 10, 8, 0, 0, 0, 0, time.UTC)})
			}
		}
		w.Header().Set("Content-Type", "application/xml")
		_ = xml.NewEncoder(w).Encode(answer)
	case r.Method == http.MethodPut:
		if match := r.Header.Get("If-Match"); found && r.Header.Get("If-None-Match") == "*" || match != "" && (!found || match != etag) {
			w.WriteHeader(http.StatusPreconditionFailed)
			return
		}
		f.objects[key] = string(body)
	case r.Method == http.MethodDelete:
		delete(f.objects, key)
		w.WriteHeader(http.StatusNoContent)
	case !found:
		w.WriteHeader(http.StatusNotFound)
	default:
		w.Header().Set("Content-Length", strconv.Itoa(len(object)))
		w.Header().Set("Last-Modified", "Thu, 08 Oct 2026 00:00:00 GMT")
		w.Header().Set("ETag", etag)
		if r.Method == http.MethodGet {
			_, _ = io.WriteString(w, object)
		}
	}
}

func (f *moveFixture) s3(bucket, accessKey string) replay.StoredStorage {
	return replay.StoredStorage{Backend: "s3", S3: replay.S3Settings{
		Endpoint: f.server.URL, Bucket: bucket, Region: "eu", AccessKey: accessKey, SecretKey: "s",
	}}
}

func (f *moveFixture) disk() replay.StoredStorage {
	return replay.StoredStorage{Backend: "disk", Dir: filepath.Join(f.data, "recordings")}
}

func (f *moveFixture) resolve(stored replay.StoredStorage) replay.StorageSettings {
	return replay.ResolveStorage(config.ReplayEnv{}, f.data, stored)
}

// start is a restart of the server, after a stop that uploaded nothing.
func (f *moveFixture) start() {
	f.t.Helper()
	f.running = f.resolve(f.saved)
	if err := sortReplayParts(context.Background(), f.pool, f.running, config.ReplayEnv{}, f.data, f.secret); err != nil {
		f.t.Fatal(err)
	}
	var err error
	if f.store, err = openReplayStore(f.running, f.data); err != nil {
		f.t.Fatal(err)
	}
	if f.store, err = withOldReplayStore(context.Background(), f.pool, f.running, f.store, config.ReplayEnv{}, f.data, f.secret); err != nil {
		f.t.Fatal(err)
	}
}

func (f *moveFixture) save(next replay.StoredStorage, move bool) error {
	f.t.Helper()
	sealed, err := replay.SealStoredStorage(f.secret, next)
	if err != nil {
		f.t.Fatal(err)
	}
	save := replay.SavedStorage{Current: f.saved, Next: next, Running: f.running, Resolve: f.resolve, Move: move}
	err = store.SetInstanceReplayStorage(context.Background(), &store.Store{Pool: f.pool}, 0, sealed, replay.OldStorageFailure, func(stored store.ReplayStorageState) (store.ReplayStorageSave, error) {
		from := func(stored replay.StoredStorage) replay.StorageSettings {
			return replay.MovedFrom(config.ReplayEnv{}, f.data, stored)
		}
		saved, err := save.Save(f.secret, replay.StartState{Move: stored.Move}, from, time.Now())
		if err != nil {
			return store.ReplayStorageSave{}, err
		}
		return store.ReplayStorageSave{Move: saved.Move}, nil // the list is for other tests
	})
	if err == nil {
		f.saved = next
	}
	return err
}

func (f *moveFixture) mustSave(next replay.StoredStorage, move bool) {
	f.t.Helper()
	if err := f.save(next, move); err != nil {
		f.t.Fatal(err)
	}
}

func (f *moveFixture) add(text string) {
	f.t.Helper()
	if _, err := f.store.Append(context.Background(), movedRecording, strings.NewReader(text)); err != nil {
		f.t.Fatal(err)
	}
}

func (f *moveFixture) upload() {
	f.t.Helper()
	if s3, ok := replay.Opened(f.store).(*replay.S3Store); ok {
		if err := s3.CloseSession(context.Background(), movedRecording); err != nil {
			f.t.Fatal(err)
		}
	}
}

// job runs every minute.
func (f *moveFixture) job() (err error) {
	for range 3 {
		err = runReplayMigration(context.Background(), f.pool, f.store, config.ReplayEnv{}, f.data, f.secret)
	}
	return err
}

func (f *moveFixture) mustJob() {
	f.t.Helper()
	if err := f.job(); err != nil {
		f.t.Fatal(err)
	}
}

// want checks the recording in the running storage, that no other one has a file, and
// that no request is left.
func (f *moveFixture) want(text string) {
	f.t.Helper()
	f.upload()
	reader, err := f.store.Open(context.Background(), movedRecording)
	if err != nil {
		f.t.Fatal(err)
	}
	defer reader.Close()
	if got, err := io.ReadAll(reader); err != nil || string(got) != text {
		f.t.Errorf("the recording is %q, %v; want %q", got, err, text)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	for key := range f.objects {
		if f.running.Backend.V != "s3" || key != f.running.S3.V.Bucket+"/"+movedRecording {
			f.t.Errorf("a file is left at %s", key)
		}
	}
	if others, _, err := replay.OtherSpills(replaySpillDir(f.data)); err != nil || others != 0 {
		f.t.Errorf("%d parts still wait, %v", others, err)
	}
	if f.pending() {
		f.t.Error("the request stays")
	}
}

func (f *moveFixture) pending() (pending bool) {
	f.t.Helper()
	if err := f.pool.QueryRow(context.Background(), `select settings ? 'replay_migration' from instance_settings`).Scan(&pending); err != nil {
		f.t.Fatal(err)
	}
	return pending
}

// The orders of saves, restarts and parts. Every server stops without an upload.
func TestReplayMoves(t *testing.T) {
	// The server runs with A, which has one part of a recording; the next one waits.
	begin := func(t *testing.T) (f *moveFixture, a, b, c replay.StoredStorage) {
		f = newMoveFixture(t)
		a, b, c = f.s3("aaa", "k"), f.s3("bbb", "k"), f.s3("ccc", "k")
		f.running = f.resolve(a)
		f.mustSave(a, false)
		f.start()
		f.add("one ")
		f.upload()
		f.add("two ")
		return f, a, b, c
	}
	t.Run("S3 to S3, the visit goes on", func(t *testing.T) {
		f, _, b, _ := begin(t)
		f.mustSave(b, true)
		f.mustJob() // waits for the restart
		f.start()
		f.add("three ")
		f.upload() // before the move has started
		f.add("four ")
		f.mustJob()
		f.want("one two three four ")
	})
	t.Run("S3 to disk, the visit goes on", func(t *testing.T) {
		f, _, _, _ := begin(t)
		f.mustSave(f.disk(), true)
		f.start()
		f.add("three ")
		f.mustJob()
		f.want("one two three ")
	})
	t.Run("third storage before the restart", func(t *testing.T) {
		f, _, b, c := begin(t)
		f.mustSave(b, true)
		f.mustSave(c, true)
		f.start()
		f.mustJob()
		f.want("one two ")
	})
	t.Run("back before the restart", func(t *testing.T) {
		for _, move := range []bool{false, true} {
			f, a, b, _ := begin(t)
			f.mustSave(b, true)
			f.mustSave(a, move)
			f.start()
			f.mustJob()
			f.want("one two ")
		}
	})
	t.Run("back after the restart without a move", func(t *testing.T) {
		f, a, b, _ := begin(t)
		f.mustSave(b, true)
		f.start()
		f.mustSave(a, false)
		f.mustJob()
		f.start()
		f.add("three ")
		f.want("one two three ")
	})
	t.Run("back after the restart with a move", func(t *testing.T) {
		f, a, b, _ := begin(t)
		f.mustSave(b, true)
		f.start()
		f.add("three ")
		if err := f.save(a, true); !errors.Is(err, replay.ErrMoveRunning) {
			t.Fatalf("error = %v, want %v", err, replay.ErrMoveRunning)
		}
		f.mustJob()
		f.mustSave(a, true)
		f.start()
		f.add("four ")
		f.mustJob()
		f.want("one two three four ")
	})
	t.Run("corrected credentials", func(t *testing.T) {
		f, _, b, _ := begin(t)
		f.mustSave(f.s3("bbb", "wrong"), true)
		f.start()
		if err := f.job(); err == nil {
			t.Fatal("no error with wrong credentials")
		}
		f.mustSave(b, false)
		if !f.pending() {
			t.Fatal("the request is gone")
		}
		f.start()
		f.mustJob()
		f.want("one two ")
	})
}

// The parts of versions up to 0.1.39, which are all in one folder.
func TestPartsOfAnOlderVersion(t *testing.T) {
	for name, test := range map[string]struct {
		request string // "", "waits" or "started": from A
		disk    bool   // the server runs on disk, not with B
		want    string // the bucket, "" for the shared folder
	}{
		"no request":             {want: "bbb"},
		"no request, disk":       {disk: true},
		"request waits":          {request: "waits", want: "aaa"},
		"request waits, disk":    {request: "waits", disk: true, want: "aaa"},
		"move has begun":         {request: "started", want: "bbb"},
		"move has begun to disk": {request: "started", disk: true, want: "aaa"},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			f := newMoveFixture(t)
			running := f.s3("bbb", "k")
			if test.disk {
				running = f.disk()
			}
			if test.request != "" {
				requestReplayMove(t, f.pool, f.secret, f.s3("aaa", "k"), running)
			}
			if test.request == "started" {
				if _, err := f.pool.Exec(ctx, `update instance_settings set settings=jsonb_set(settings, '{replay_migration,last_key}', '"replay/1"')`); err != nil {
					t.Fatal(err)
				}
			}
			shared, err := replay.NewS3Store(f.s3("any", "k").S3, replaySpillDir(f.data))
			if err != nil {
				t.Fatal(err)
			}
			if _, err := shared.Append(ctx, movedRecording, strings.NewReader("part")); err != nil {
				t.Fatal(err)
			}
			f.saved = running
			f.start()
			f.start()
			dir := replaySpillDir(f.data)
			if test.want != "" {
				if dir, err = replay.SpillDir(dir, f.s3(test.want, "k").S3); err != nil {
					t.Fatal(err)
				}
			}
			files, err := filepath.Glob(filepath.Join(dir, "*.spill"))
			if err != nil || len(files) != 1 {
				t.Errorf("%d parts at %q, %v; want 1", len(files), test.want, err)
			}
			if all, _, err := replay.OtherSpills(replaySpillDir(f.data)); err != nil || all != 1 {
				t.Errorf("%d parts in all, %v; want 1", all, err)
			}
		})
	}
}

// The owner has taken the old storage away.
func TestStopUsingAnUnreachableStorage(t *testing.T) {
	f := newMoveFixture(t)
	ctx := context.Background()
	f.saved = f.s3("old", "key")
	f.start()
	f.add("text")
	f.upload()
	f.mustSave(f.disk(), true)
	f.start()
	f.server.Close()
	if err := f.job(); err == nil {
		t.Fatal("the move has no error")
	}
	if _, err := f.store.Delete(ctx, movedRecording); err == nil || !strings.Contains(err.Error(), replay.OldStorageFailure) {
		t.Fatalf("error = %v, want the one of the old storage", err)
	}

	if err := store.StopOldReplayStorage(ctx, &store.Store{Pool: f.pool}, 0, replay.OldStorageFailure, func(stored store.ReplayStorageState) ([]byte, map[string]any, error) {
		old := replay.OldStorageOf(f.secret, stored.Move, f.running, f.resolve)
		if old.Look(ctx, f.store); !old.CanStop() || old.Place != f.server.URL+"/old" {
			t.Errorf("old storage: %+v", old)
		}
		return nil, map[string]any{}, nil
	}); err != nil {
		t.Fatal(err)
	}
	// Without a restart.
	if _, err := f.store.Delete(ctx, movedRecording); err != nil {
		t.Error(err)
	}
	if _, err := f.store.Open(ctx, movedRecording); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("read: %v, want that the file is missing", err)
	}
	f.mustJob()
	if f.pending() {
		t.Error("the request is back")
	}
}

func TestAStorageThatIsUsedAgainIsNotOnTheList(t *testing.T) {
	ctx := context.Background()
	pool, _ := testpg.New(t)
	secret := bytes.Repeat([]byte{7}, 32)
	data := &store.Store{Pool: pool}
	first, second, third := t.TempDir(), t.TempDir(), t.TempDir()
	leave := func(dir string) {
		t.Helper()
		sealed, err := replay.SealStoredStorage(secret, replay.StoredStorage{Backend: "disk", Dir: dir})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `
			update instance_settings set settings=jsonb_set(settings, '{replay_left_storages}',
				coalesce(settings->'replay_left_storages', '[]') || jsonb_build_array(jsonb_build_object('id', $1::text, 'storage', $2::jsonb, 'marker', $1::text, 'left_at', now(), 'reason', 'stopped')))`, dir, sealed); err != nil {
			t.Fatal(err)
		}
	}
	leave(first)
	leave(second)
	if _, err := pool.Exec(ctx, `update instance_settings set settings=settings || jsonb_build_object('replay_storage_used', jsonb_build_object('env', '', 'storage', jsonb_build_object('backend', 'disk', 'dir', $1::text)))`, third); err != nil {
		t.Fatal(err)
	}
	for _, step := range []struct{ saved, runs, list, audit string }{
		{"", third, first + ", " + second, ""},
		{third, first, second + ", " + third, first}, // a save has put the one in use on the list
		{"", first, second + ", " + third, first},    // the next start
		{first, second, third + ", " + first, first + ", " + second},
	} {
		if step.saved != "" {
			leave(step.saved)
		}
		if err := noteReplayStorage(ctx, data, replay.StartedStorage{MasterKey: secret, Running: diskStorage(step.runs)}); err != nil {
			t.Fatal(err)
		}
		var list, audit string
		if err := pool.QueryRow(ctx, `
			select case when settings ? 'replay_left_storages' then (select string_agg(concat(entry->>'id', case when entry ? 'unconfirmed' then '?' end), ', ' order by place) from jsonb_array_elements(settings->'replay_left_storages') with ordinality as list(entry, place)) else 'none' end,
			       (select coalesce(string_agg(metadata->>'place', ', ' order by id), '') from audit_log where action='instance.replay_storage.used_again')
			from instance_settings where id`).Scan(&list, &audit); err != nil {
			t.Fatal(err)
		}
		if list != step.list || audit != step.audit {
			t.Errorf("the server runs with %s: list %q, audit %q; want %q and %q", step.runs, list, audit, step.list, step.audit)
		}
	}
}

// What version 0.1.39 has stored, when the old folder is not there any more.
func TestStopUsingTheStorageOfAMoveOf0139(t *testing.T) {
	ctx := context.Background()
	for name, state := range map[string]string{
		"finished with files left": `{"last_key":"replay/1/2026-10-08/1.gz","complete":true,"left":2}`,
		"not finished":             `{"last_key":"replay/1/2026-10-08/1.gz","complete":false}`,
	} {
		for folder, missing := range map[string]bool{"empty": false, "missing": true} {
			t.Run(name+", "+folder, func(t *testing.T) {
				f := newMoveFixture(t)
				f.saved = replay.StoredStorage{Backend: "disk", Dir: t.TempDir()}
				old := f.saved.Dir
				f.running = f.resolve(f.saved)
				f.mustSave(f.disk(), true)
				if missing {
					// A file is there, so that the server cannot make the folder again.
					if err := errors.Join(os.Remove(old), os.WriteFile(old, nil, 0o600)); err != nil {
						t.Fatal(err)
					}
				}
				if _, err := f.pool.Exec(ctx, `
					update instance_settings set settings=jsonb_set(settings,'{replay_migration}',settings->'replay_migration' || $1::jsonb)`, state); err != nil {
					t.Fatal(err)
				}
				if _, err := f.pool.Exec(ctx, `update replay_sessions set last_seen_at='2026-10-08 10:01Z'`); err != nil {
					t.Fatal(err)
				}
				f.start()
				f.add("text")
				if err := f.job(); err == nil {
					t.Fatal("the move has no error")
				}
				if _, err := f.store.Delete(ctx, movedRecording); err == nil || !strings.Contains(err.Error(), "Stop using the old storage") {
					t.Fatalf("error = %v, want one that names the way out", err)
				}
				if err := store.StopOldReplayStorage(ctx, &store.Store{Pool: f.pool}, 0, replay.OldStorageFailure, func(stored store.ReplayStorageState) ([]byte, map[string]any, error) {
					shown := replay.OldStorageOf(f.secret, stored.Move, f.running, f.resolve)
					if shown.Look(ctx, f.store); shown.State != replay.OldUnreachable || shown.Place != old {
						t.Errorf("old storage: %+v, want %s", shown, old)
					}
					return nil, map[string]any{}, nil
				}); err != nil {
					t.Fatal(err)
				}
				if _, err := f.store.Delete(ctx, movedRecording); err != nil {
					t.Errorf("after the stop: %v", err)
				}
				f.mustJob()
			})
		}
	}
}

// A move that a version before 0.2.0 finished runs again. If another server moves recordings
// at that time, the request stays until it has.
func TestRequestStaysWhileAnotherServerMoves(t *testing.T) {
	const key = "replay/1/2026-10-08/1.gz"
	for _, busy := range []bool{false, true} {
		pool, _ := testpg.New(t)
		secret, data := bytes.Repeat([]byte{7}, 32), t.TempDir()
		from, to := filepath.Join(data, "recordings"), filepath.Join(data, "new")
		oldStore, err := replay.NewDiskStore(from)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := oldStore.Append(t.Context(), key, strings.NewReader("old")); err != nil {
			t.Fatal(err)
		}
		requestReplayMove(t, pool, secret, replay.StoredStorage{Backend: "disk", Dir: from}, replay.StoredStorage{Backend: "disk", Dir: to})
		if _, err := pool.Exec(t.Context(), `update instance_settings set settings=jsonb_set(settings,'{replay_migration,complete}','true')`); err != nil {
			t.Fatal(err)
		}
		indexMovedRecording(t, pool)
		newStore, err := replay.NewDiskStore(to)
		if err != nil {
			t.Fatal(err)
		}
		store, err := withOldReplayStore(t.Context(), pool, diskStorage(to), newStore, config.ReplayEnv{}, data, secret)
		if err != nil {
			t.Fatal(err)
		}
		requested := func() (stays bool) {
			t.Helper()
			if err := pool.QueryRow(t.Context(), `select settings ? 'replay_migration' from instance_settings`).Scan(&stays); err != nil {
				t.Fatal(err)
			}
			return stays
		}
		run := func() {
			t.Helper()
			if err := runReplayMigration(t.Context(), pool, store, config.ReplayEnv{}, data, secret); err != nil {
				t.Fatal(err)
			}
		}
		if busy {
			tx, err := pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer tx.Rollback(context.Background())
			if _, err := tx.Exec(t.Context(), `select pg_advisory_xact_lock(hashtext('supermetry:replay-migration'))`); err != nil {
				t.Fatal(err)
			}
			for range 2 {
				run()
				if !requested() {
					t.Fatal("the request is gone before the move")
				}
			}
			if err := tx.Rollback(t.Context()); err != nil {
				t.Fatal(err)
			}
		}
		run()
		if requested() {
			t.Errorf("busy %v: the request stays after the move", busy)
		}
		if _, err := os.Stat(filepath.Join(from, key)); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("busy %v: the file is still in the old place: %v", busy, err)
		}
		if _, err := os.Stat(filepath.Join(to, key)); err != nil {
			t.Errorf("busy %v: the file is not in the new place: %v", busy, err)
		}
	}
}

func TestOnlyAFinishedMoveOfThisVersionEnds(t *testing.T) {
	pool, _ := testpg.New(t)
	if _, err := pool.Exec(t.Context(), `insert into instance_settings(id) values(true) on conflict do nothing`); err != nil {
		t.Fatal(err)
	}
	for move, ends := range map[string]bool{
		`{"complete":true,"version":1}`:          true,
		`{"complete":true,"version":2}`:          true,
		`{"complete":true}`:                      false,
		`{"complete":true,"version":0}`:          false,
		`{"complete":true,"version":null}`:       false,
		`{"complete":true,"version":""}`:         false,
		`{"complete":true,"version":"1"}`:        false,
		`{"complete":true,"version":"x"}`:        false,
		`{"complete":true,"version":[1]}`:        false,
		`{"complete":true,"version":{"a":1}}`:    false,
		`{"complete":"x","version":1}`:           false,
		`{"complete":false,"version":1}`:         false,
		`{"version":1}`:                          false,
		`{"complete":true,"version":1,"left":2}`: false,
		`null`:                                   false,
		`[]`:                                     false,
	} {
		if _, err := pool.Exec(t.Context(), `update instance_settings set settings=jsonb_build_object('replay_migration',$1::jsonb,'other',1)`, move); err != nil {
			t.Fatal(err)
		}
		if err := endFinishedMove(t.Context(), pool); err != nil {
			t.Errorf("%s: %v", move, err)
		}
		var stays, other bool
		if err := pool.QueryRow(t.Context(), `select settings ? 'replay_migration', settings ? 'other' from instance_settings`).Scan(&stays, &other); err != nil || stays == ends || !other {
			t.Errorf("%s: the request stays %v, the other settings %v, %v", move, stays, other, err)
		}
	}
}
