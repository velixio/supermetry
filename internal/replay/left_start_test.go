package replay

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"supermetry/internal/config"
)

// start lets a server start with what is stored, and returns what is stored after it.
func start(t *testing.T, env config.ReplayEnv, state StartState) (StartState, *StartChange) {
	t.Helper()
	return startIn(t, "/data", env, state)
}

func startIn(t *testing.T, data string, env config.ReplayEnv, state StartState) (StartState, *StartChange) {
	t.Helper()
	stored, err := OpenStoredStorage(leftSecret, state.Storage)
	if err != nil {
		t.Fatal(err)
	}
	started := StartedStorage{MasterKey: leftSecret, Env: env, DataDir: data, Running: ResolveStorage(env, data, stored)}
	if err := started.Resolve(context.Background(), state); err != nil {
		t.Fatal(err)
	}
	change, err := started.Change(state, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if change != nil {
		state.Left, state.Used = change.Left, change.Used
		if change.EndsMove {
			state.Move = nil
		}
	}
	return state, change
}

// listText returns the places of the list with their reasons, and "?" for one that waits for an
// administrator.
func listText(t *testing.T, state StartState) string {
	t.Helper()
	list, err := DecodeLeft(state.Left)
	if err != nil {
		t.Fatal(err)
	}
	var texts []string
	for _, entry := range list {
		_, place := entry.Describe(leftSecret)
		text := place + " " + entry.Reason
		if entry.Unconfirmed {
			text += "?"
		}
		texts = append(texts, text)
	}
	return strings.Join(texts, ", ")
}

func sealedStorage(t *testing.T, storage StoredStorage) []byte {
	t.Helper()
	sealed, err := SealStoredStorage(leftSecret, storage)
	if err != nil {
		t.Fatal(err)
	}
	return sealed
}

func TestAStartWithAnotherStorage(t *testing.T) {
	bucket := func(name string) *config.S3Env {
		return &config.S3Env{Endpoint: "https://user:password@s3.example.com", Bucket: name, Region: "r", AccessKey: "access-key", SecretKey: "secret-key"}
	}
	disk := func(dir string) StoredStorage { return StoredStorage{Backend: "disk", Dir: dir} }
	none := config.ReplayEnv{}
	const s3 = "https://s3.example.com/"
	for name, test := range map[string]struct {
		before, now   config.ReplayEnv
		storage, next StoredStorage // stored before and now
		moves         bool          // the save has requested a move
		saved         bool          // the change is a save in the dashboard
		data          string        // the data folder now, if it is another one
		want          string
	}{
		"nothing changed":        {none, none, disk("/a"), disk("/a"), false, false, "", "/old stopped"},
		"left in the dashboard":  {none, none, disk("/a"), disk("/b"), false, true, "", "/old stopped, /a left_in_place"},
		"moved in the dashboard": {none, none, disk("/a"), disk("/b"), true, true, "", "/old stopped"},
		"left with a folder in the environment": {config.ReplayEnv{Dir: "/a"}, config.ReplayEnv{Dir: "/a"}, disk(""), storedS3("B", "key"), false, true, "",
			"/old stopped, /a left_in_place"},
		"a copy with its own folder":      {none, config.ReplayEnv{Dir: "/copy"}, disk("/a"), disk("/a"), false, false, "", "/old stopped?, /a environment?"},
		"a copy with its own bucket":      {none, config.ReplayEnv{S3: bucket("copy")}, storedS3("A", "key"), storedS3("A", "key"), false, false, "", "/old stopped?, " + s3 + "A environment?"},
		"another bucket":                  {config.ReplayEnv{S3: bucket("a")}, config.ReplayEnv{S3: bucket("copy")}, disk(""), disk(""), false, false, "", "/old stopped?, " + s3 + "a environment?"},
		"a copy without the environment":  {config.ReplayEnv{S3: bucket("a")}, none, disk(""), disk(""), false, false, "", "/old stopped?, " + s3 + "a environment?"},
		"a copy of the time after a save": {none, config.ReplayEnv{Dir: "/copy"}, disk("/a"), disk("/b"), false, true, "", "/old stopped?, /a left_in_place?"},
		"a copy during a move":            {none, config.ReplayEnv{Dir: "/copy"}, disk("/a"), disk("/b"), true, true, "", "/old stopped?, /a environment?"},
		"back to the one of the list":     {none, config.ReplayEnv{Dir: "/old"}, disk("/a"), disk("/a"), false, false, "", "/a environment?"},
		"new keys": {config.ReplayEnv{S3: bucket("a")}, config.ReplayEnv{S3: func() *config.S3Env { env := bucket("a"); env.SecretKey = "new"; return env }()},
			disk(""), disk(""), false, false, "", "/old stopped"},
		"left for the default folder":                          {none, none, disk("/a"), disk(""), false, true, "", "/old stopped, /a left_in_place"},
		"a copy of that with another data folder":              {none, none, disk("/a"), disk(""), false, true, "/copy", "/old stopped?, /a left_in_place?"},
		"a copy with another data folder":                      {none, none, disk(""), disk(""), false, false, "/copy", "/old stopped?, /data/replay environment?"},
		"another data folder, but the same one for recordings": {none, none, disk("/a"), disk("/a"), false, false, "/copy", "/old stopped"},
	} {
		t.Run(name, func(t *testing.T) {
			state, change := start(t, test.before, StartState{Storage: sealedStorage(t, test.storage)})
			if change == nil || state.Left != nil {
				t.Fatalf("the first start: %+v", change)
			}
			for _, key := range []string{"access-key", "secret-key", "password", "user"} {
				if strings.Contains(string(state.Used), key) {
					t.Errorf("%s has %q", state.Used, key)
				}
			}
			list, err := json.Marshal([]LeftStorage{{ID: "old", Marker: "old", Reason: LeftStopped, Storage: sealedStorage(t, disk("/old"))}})
			if err != nil {
				t.Fatal(err)
			}
			state.Left = list
			if test.saved {
				resolve := func(stored StoredStorage) StorageSettings { return ResolveStorage(test.before, "/data", stored) }
				save := SavedStorage{Current: test.storage, Next: test.next, Running: resolve(test.storage), Resolve: resolve, Move: test.moves}
				if state.Move, err = save.Request(leftSecret, nil, time.Now()); err != nil {
					t.Fatal(err)
				}
				from := func(stored StoredStorage) StorageSettings { return MovedFrom(test.before, "/data", stored) }
				if state.Left, _, err = save.Left(leftSecret, nil, state.Move, state.Left, from, time.Now()); err != nil {
					t.Fatal(err)
				}
			}
			state.Storage = sealedStorage(t, test.next)
			data := cmp.Or(test.data, "/data")
			state, _ = startIn(t, data, test.now, state)
			if got := listText(t, state); got != test.want {
				t.Errorf("list %q, want %q", got, test.want)
			}
			// The next start changes nothing, also not what is confirmed.
			if again, change := startIn(t, data, test.now, state); change != nil {
				t.Errorf("the next start: %q, %+v", listText(t, again), change)
			}
		})
	}
}

// If the record of the last start is missing, it is not known whose list it is.
func TestAStartWithAListAndNoRecord(t *testing.T) {
	list := fmt.Sprintf(`[{"id":"old","marker":"old","reason":"stopped","storage":%s}]`, sealedStorage(t, StoredStorage{Backend: "disk", Dir: "/old"}))
	state, _ := start(t, config.ReplayEnv{}, StartState{Left: []byte(list)})
	if got := listText(t, state); got != "/old stopped?" {
		t.Errorf("list %q", got)
	}
	started := StartedStorage{MasterKey: leftSecret, Running: resolveLeft(StoredStorage{Backend: "disk", Dir: "/a"})}
	if err := started.Resolve(context.Background(), StartState{Left: []byte(`"x"`)}); err == nil {
		t.Error("a list that cannot be read: no error")
	}
	if _, err := started.Change(StartState{Left: []byte(`"x"`)}, time.Now()); err == nil {
		t.Error("a list that cannot be read: no error")
	}
	// The next start has a good note again.
	for _, note := range []string{`"x"`, `{}`, `{"storage":{"backend":""}}`, `{"storage":{"unknown":1}}`} {
		state, _ := start(t, config.ReplayEnv{}, StartState{Left: []byte(list), Used: []byte(note)})
		if got := listText(t, state); got != "/old stopped?" {
			t.Errorf("%s: list %q", note, got)
		}
		if _, change := start(t, config.ReplayEnv{}, state); change != nil {
			t.Errorf("%s: the next start changes %+v", note, change)
		}
	}
}

// The dashboard still has the keys of the storage that the environment replaces.
func TestAStartKeepsTheKeysOfTheDashboard(t *testing.T) {
	stored := storedS3("A", "key")
	stored.S3.SecretKey = "a-secret-key"
	state, _ := start(t, config.ReplayEnv{}, StartState{Storage: sealedStorage(t, stored)})
	_, change := start(t, config.ReplayEnv{Dir: "/copy", S3: &config.S3Env{Endpoint: "https://s3.example.com", Bucket: "copy"}}, state)
	if change == nil || len(change.Added) != 1 {
		t.Fatalf("change %+v", change)
	}
	if storage, err := change.Added[0].settings(leftSecret); err != nil || storage.S3.V.SecretKey != "a-secret-key" {
		t.Errorf("keys %+v, %v", storage.S3.V, err)
	}
}

// The same folder can have two names.
func TestAStartWithALinkToTheSameStorage(t *testing.T) {
	dir := t.TempDir()
	folder, link := filepath.Join(dir, "folder"), filepath.Join(dir, "link")
	if err := os.Mkdir(folder, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(folder, link); err != nil {
		t.Fatal(err)
	}
	state, _ := start(t, config.ReplayEnv{Dir: folder}, StartState{})
	state.Left = fmt.Appendf(nil, `[{"id":"old","marker":"old","reason":"stopped","storage":%s},{"id":"alias","marker":"alias","reason":"stopped","storage":%s}]`,
		sealedStorage(t, StoredStorage{Backend: "disk", Dir: "/old"}), sealedStorage(t, StoredStorage{Backend: "disk", Dir: folder}))
	state, change := start(t, config.ReplayEnv{Dir: link}, state)
	if got := listText(t, state); got != "/old stopped" || change == nil || len(change.Again) != 1 {
		t.Errorf("list %q, change %+v", got, change)
	}
}

// A person has moved the folder by hand and changed the environment.
func TestAStartAfterAMoveByHand(t *testing.T) {
	ctx := context.Background()
	for name, test := range map[string]struct {
		prepare func(t *testing.T, old string, now *DiskStore)
		listed  bool
	}{
		"the old folder is gone": {func(*testing.T, string, *DiskStore) {}, false},
		"the old folder has no files": {func(t *testing.T, old string, _ *DiskStore) {
			if err := os.MkdirAll(filepath.Join(old, "replay", "1"), 0o700); err != nil {
				t.Fatal(err)
			}
		}, false},
		"the old folder has a file": {func(t *testing.T, old string, _ *DiskStore) {
			store, err := NewDiskStore(old)
			if err != nil {
				t.Fatal(err)
			}
			putBlobs(t, store, "text", leftFile)
		}, true},
		"the new folder has no ID": {func(t *testing.T, _ string, now *DiskStore) {
			if _, err := now.Delete(ctx, installationKey); err != nil {
				t.Fatal(err)
			}
		}, true},
		"the new folder has the ID of another installation": {func(t *testing.T, _ string, now *DiskStore) {
			if _, err := now.Delete(ctx, installationKey); err != nil {
				t.Fatal(err)
			}
			putBlobs(t, now, "id-of-another\n", installationKey)
		}, true},
	} {
		for _, others := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, others on the list: %v", name, others), func(t *testing.T) {
				f := newLeftFixture(t)
				if _, err := f.pool.Exec(ctx, `update instance_settings set settings=jsonb_set(settings, '{replay_storage_owner}', '{"id":"own-id"}')`); err != nil {
					t.Fatal(err)
				}
				old := filepath.Join(t.TempDir(), "old")
				state, _ := start(t, config.ReplayEnv{Dir: old}, StartState{})
				putBlobs(t, f.now, "own-id\n", installationKey)
				test.prepare(t, old, f.now)
				var want []string
				if others {
					state.Left = fmt.Appendf(nil, `[{"id":"a","marker":"a","reason":"stopped","storage":%s}]`, sealedStorage(t, StoredStorage{Backend: "disk", Dir: "/a"}))
					want = append(want, "/a stopped?")
				}
				if test.listed {
					want = append(want, old+" environment?")
				}
				env := config.ReplayEnv{Dir: f.now.dir}
				started := StartedStorage{MasterKey: leftSecret, Env: env, Running: ResolveStorage(env, "", StoredStorage{}), Pool: f.pool, Store: f.now}
				if err := started.Resolve(ctx, state); err != nil {
					t.Fatal(err)
				}
				change, err := started.Change(state, time.Now())
				if err != nil {
					t.Fatal(err)
				}
				state.Left, state.Used = change.Left, change.Used
				if got := listText(t, state); got != strings.Join(want, ", ") {
					t.Errorf("list %q, want %q", got, want)
				}
				// The log names a folder that is not listed: its disk can be away.
				if (change.ByHand == old) == test.listed || (change.Marker != "") != test.listed {
					t.Errorf("moved by hand from %q, key %q", change.ByHand, change.Marker)
				}
			})
		}
	}
}

// The storage in use had the ID of this installation at the start before, and has it no more: it
// can be the empty one of a copy.
func TestAStartWithAStorageThatHasLostItsID(t *testing.T) {
	ctx := context.Background()
	f := newLeftFixture(t)
	env := config.ReplayEnv{Dir: f.now.dir}
	list := fmt.Appendf(nil, `[{"id":"a","marker":"a","reason":"stopped","storage":%s}]`, sealedStorage(t, StoredStorage{Backend: "disk", Dir: "/a"}))
	state := StartState{}
	next := func(want string) {
		t.Helper()
		started := StartedStorage{MasterKey: leftSecret, Env: env, Running: ResolveStorage(env, "", StoredStorage{}), Pool: f.pool, Store: f.now}
		if err := started.Resolve(ctx, state); err != nil {
			t.Fatal(err)
		}
		change, err := started.Change(state, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		if change != nil {
			state.Left, state.Used = change.Left, change.Used
		}
		if got := listText(t, state); got != want {
			t.Errorf("list %q, want %q", got, want)
		}
	}
	next("") // gives the storage the ID
	assertBlob(t, ctx, f.now, installationKey, "own-id\n")
	state.Left = list
	next("/a stopped")
	if _, err := f.now.Delete(ctx, installationKey); err != nil {
		t.Fatal(err)
	}
	next("/a stopped?")
	state.Left = list
	next("/a stopped") // the storage has a new one
	if _, err := f.now.Delete(ctx, installationKey); err != nil {
		t.Fatal(err)
	}
	putBlobs(t, f.now, "id-of-another\n", installationKey)
	next("/a stopped?")
}

// The environment sets an S3 storage while the files are still in the old one of a move, so the
// move ends. Both the storage of the start before and the old one come on the list.
func TestAStartThatEndsAMove(t *testing.T) {
	disk := func(dir string) StoredStorage { return StoredStorage{Backend: "disk", Dir: dir} }
	bucket := config.ReplayEnv{S3: &config.S3Env{Endpoint: "https://s3.example.com", Bucket: "new", Region: "r", AccessKey: "a", SecretKey: "s"}}
	request := func(from, to StoredStorage, more string) []byte {
		return fmt.Appendf(nil, `{"id":"move-id","from":%s,"to":%s%s}`, sealedStorage(t, from), sealedStorage(t, to), more)
	}
	for name, test := range map[string]struct {
		before, now config.ReplayEnv
		used        StoredStorage // of the start before
		move        []byte
		want        string
		note        string // the key that the notes about the storage in use get
	}{
		"before the restart":        {config.ReplayEnv{}, bucket, disk("/a"), request(disk("/a"), disk("/b"), ""), "/a environment?", "move-id"},
		"after it":                  {config.ReplayEnv{}, bucket, disk("/b"), request(disk("/a"), disk("/b"), ""), "/b environment?, /a environment?", "own"},
		"with files left":           {config.ReplayEnv{}, bucket, disk("/b"), request(disk("/a"), disk("/b"), `,"complete":true,"version":2,"left":3`), "/b environment?, /a environment?", "own"},
		"with nothing left":         {config.ReplayEnv{}, bucket, disk("/b"), request(disk("/a"), disk("/b"), `,"complete":true,"version":2`), "/b environment?", "own"},
		"a folder":                  {config.ReplayEnv{}, config.ReplayEnv{Dir: "/c"}, disk("/b"), request(disk("/a"), disk("/b"), ""), "/b environment?, /a environment?", "own"},
		"the folder of the time":    {config.ReplayEnv{Dir: "/x"}, bucket, disk("/x"), request(disk(""), storedS3("B", "key"), ""), "/x environment?", "move-id"},
		"back to the old one":       {config.ReplayEnv{}, config.ReplayEnv{Dir: "/a"}, disk("/b"), request(disk("/a"), disk("/b"), ""), "/b environment?", "own"},
		"the environment as before": {bucket, bucket, disk("/b"), request(disk("/a"), disk("/b"), ""), "/a environment?", ""},
		"the move goes on":          {config.ReplayEnv{}, config.ReplayEnv{}, disk("/b"), request(disk("/a"), disk("/b"), ""), "", ""},
	} {
		t.Run(name, func(t *testing.T) {
			state, _ := start(t, test.before, StartState{Storage: sealedStorage(t, test.used)})
			state.Move = test.move
			state, change := start(t, test.now, state)
			if got := listText(t, state); got != test.want {
				t.Errorf("list %q, want %q", got, test.want)
			}
			key := ""
			if change != nil {
				key = change.Marker
			}
			if key != "" && key != "move-id" {
				key = "own"
			}
			if key != test.note {
				t.Errorf("the notes get the key %q, want %q", key, test.note)
			}
			list, err := DecodeLeft(state.Left)
			if err != nil {
				t.Fatal(err)
			}
			for _, entry := range list {
				if _, place := entry.Describe(leftSecret); place == "/a" && entry.Marker != "move-id" {
					t.Errorf("the marker of the old storage is %q", entry.Marker)
				}
			}
			if again, change := start(t, test.now, state); change != nil {
				t.Errorf("the next start: %q, %+v", listText(t, again), change)
			}
		})
	}
}
