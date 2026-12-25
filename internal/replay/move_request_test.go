package replay

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"supermetry/internal/config"
	"supermetry/internal/testpg"
)

func storedS3(bucket, accessKey string) StoredStorage {
	return StoredStorage{Backend: "s3", S3: S3Settings{Endpoint: "https://s3.example.com", Bucket: bucket, Region: "eu", AccessKey: accessKey, SecretKey: "s"}}
}

// The table at answerSave.
func TestSaveAndTheRequestOfAMove(t *testing.T) {
	secret := bytes.Repeat([]byte{7}, 32)
	for name, test := range map[string]struct {
		request       string // from and to; "" for none
		runs, current string
		saved         string
		move          bool
		want          string
		err           error
	}{
		"none, move":                       {"", "A", "A", "B", true, "A B", nil},
		"none, leave":                      {"", "A", "A", "B", false, "", nil},
		"none, saved before without move":  {"", "A", "B", "C", true, "A C", nil},
		"none, move after all":             {"", "A", "B", "A", true, "", nil},
		"none, nothing changed":            {"", "A", "A", "A", false, "", nil},
		"none, nothing changed, move":      {"", "A", "A", "A", true, "", ErrSamePlace},
		"none, inside":                     {"", "A", "A", "A/in", true, "", ErrSamePlace},
		"waits, credentials":               {"A B", "A", "B", "B", false, "A B", nil},
		"waits, the same again":            {"A B", "A", "B", "B", true, "A B", nil},
		"waits, third storage":             {"A B", "A", "B", "C", true, "A C", nil},
		"waits, third storage, leave":      {"A B", "A", "B", "C", false, "", nil},
		"waits, back":                      {"A B", "A", "B", "A", false, "", nil},
		"waits, back with a move":          {"A B", "A", "B", "A", true, "", nil},
		"started, credentials":             {"A B", "B", "B", "B", false, "A B", nil},
		"started, third storage":           {"A B", "B", "B", "C", true, "", ErrMoveRunning},
		"started, back with a move":        {"A B", "B", "B", "A", true, "", ErrMoveRunning},
		"started, back":                    {"A B", "B", "B", "A", false, "", nil},
		"started, third storage, leave":    {"A B", "B", "B", "C", false, "", nil},
		"finished, new move":               {"A B done", "B", "B", "C", true, "", ErrOldStorageUsed},
		"finished, back with a move":       {"A B done", "B", "B", "A", true, "B A", nil},
		"finished, leave":                  {"A B done", "B", "B", "C", false, "", nil},
		"finished, credentials":            {"A B done", "B", "B", "B", false, "A B", nil},
		"waits for an unused storage, new": {"A B", "D", "D", "C", true, "D C", nil},
	} {
		t.Run(name, func(t *testing.T) {
			place := func(name, accessKey string) StoredStorage {
				bucket, prefix, _ := strings.Cut(name, "/")
				stored := storedS3(bucket, accessKey)
				if stored.S3.Prefix = prefix; prefix != "" {
					stored.S3.Prefix = "replay/" + prefix
				}
				return stored
			}
			resolve := func(stored StoredStorage) StorageSettings {
				return ResolveStorage(config.ReplayEnv{}, "", stored)
			}
			var pending []byte
			if fields := strings.Fields(test.request); len(fields) > 0 {
				checkpoint := migrationCheckpoint{ID: "marker", Started: true}
				if len(fields) == 3 {
					checkpoint = migrationCheckpoint{Complete: true, Version: MoveVersion, Left: 2}
				}
				for i, raw := range []*json.RawMessage{&checkpoint.From, &checkpoint.To} {
					sealed, err := SealStoredStorage(secret, place(fields[i], "old"))
					if err != nil {
						t.Fatal(err)
					}
					*raw = sealed
				}
				var err error
				if pending, err = json.Marshal(checkpoint); err != nil {
					t.Fatal(err)
				}
			}
			save := SavedStorage{
				Current: place(test.current, "stored"), Next: place(test.saved, "new"),
				Running: resolve(place(test.runs, "running")), Resolve: resolve, Move: test.move,
			}
			raw, err := save.Request(secret, pending, time.Now())
			if !errors.Is(err, test.err) {
				t.Fatalf("error = %v, want %v", err, test.err)
			}
			request, err := OpenMoveRequest(secret, raw)
			if err != nil {
				t.Fatal(err)
			}
			got := ""
			if request != nil {
				got = request.From.S3.Bucket + " " + request.To.S3.Bucket
			}
			if got != test.want {
				t.Fatalf("request = %q, want %q", got, test.want)
			}
			switch {
			case request == nil:
			case pending != nil && got == test.request[:3]:
				if !bytes.Equal(raw, pending) {
					t.Error("the request that stays has lost its state")
				}
			default:
				want := "running"
				if test.current == test.runs {
					want = "stored"
				}
				if request.From.S3.AccessKey != want || request.To.S3.AccessKey != "new" {
					t.Errorf("credentials %q and %q, want %q and new", request.From.S3.AccessKey, request.To.S3.AccessKey, want)
				}
			}
		})
	}
}

func TestRequestsOfAnOlderVersion(t *testing.T) {
	const places = `"from":{"backend":"disk","dir":"/a"},"to":{"backend":"disk","dir":"/b"}`
	for raw, want := range map[string]MoveRequest{
		`{` + places + `}`:                              {},
		`{` + places + `,"last_key":"replay/1"}`:        {OldVersion: true},
		`{` + places + `,"pending_delete":"replay/1"}`:  {OldVersion: true},
		`{` + places + `,"complete":true}`:              {OldVersion: true},
		`{` + places + `,"complete":true,"version":1}`:  {Finished: true},
		`{` + places + `,"id":"marker","started":true}`: {},
	} {
		got, err := OpenMoveRequest(nil, []byte(raw))
		if err != nil || got == nil {
			t.Fatalf("%s: %v, %v", raw, got, err)
		}
		if got.Finished != want.Finished || got.OldVersion != want.OldVersion {
			t.Errorf("%s: finished %v, old version %v", raw, got.Finished, got.OldVersion)
		}
	}
}

// A save during the run: the request that was saved is not touched, and no further file
// goes to the storage of the last one.
func TestASaveStopsTheMove(t *testing.T) {
	ctx := context.Background()
	for name, saved := range map[string]string{
		"another request": `{"from":{"dir":"B"},"to":{"dir":"C"}}`,
		"no request":      `null`,
	} {
		t.Run(name, func(t *testing.T) {
			pool, _ := testpg.New(t)
			from, to := newMigrationDiskStore(t), newMigrationDiskStore(t)
			keys := []string{"replay/1/2026-10-08/1.gz", "replay/1/2026-10-08/2.gz", "replay/1/2026-10-08/3.gz"}
			putBlobs(t, from, "text", keys...)
			setMigration(t, pool, `{"from":{"dir":"A"},"to":{"dir":"B"}}`)
			load := func() (raw string) {
				if err := pool.QueryRow(ctx, `select coalesce(settings->>'replay_migration', 'null') from instance_settings`).Scan(&raw); err != nil {
					t.Fatal(err)
				}
				return raw
			}
			request := &MoveRequest{}
			var wire migrationCheckpoint
			if err := json.Unmarshal([]byte(load()), &wire); err != nil {
				t.Fatal(err)
			}
			request.from, request.to = wire.From, wire.To
			copies, after := 0, ""
			hook := afterCopy{to, func(string) {
				if copies++; copies == 1 {
					setMigration(t, pool, saved)
					after = load()
				}
			}}
			if err := moveAll(ctx, pool, request, from, hook); err != nil {
				t.Fatal(err)
			}
			if copies != 1 {
				t.Errorf("%d files were moved, want only the one of before the save", copies)
			}
			if got := load(); got != after {
				t.Errorf("the request is %s, want %s", got, after)
			}
			// The storages of the old request are still open in this run.
			if err := moveAll(ctx, pool, request, from, hook); err != nil || copies != 1 {
				t.Errorf("a run with the old storages: %v, %d files moved", err, copies)
			}
			if err := EndMove(ctx, pool, request); err != nil {
				t.Fatal(err)
			}
			if got := load(); got != after {
				t.Errorf("after the end of the old move the request is %s, want %s", got, after)
			}
			rest, err := from.List(ctx, "replay")
			if err != nil || len(rest) != 2 {
				t.Errorf("the old place has %d files, %v; want 2", len(rest), err)
			}
		})
	}
}

func TestTheOldStorageOfAnUnusableRequest(t *testing.T) {
	sealed, err := SealStoredStorage(bytes.Repeat([]byte{7}, 32), storedS3("old", "key"))
	if err != nil {
		t.Fatal(err)
	}
	raw := []byte(`{"from":` + string(sealed) + `,"to":{"backend":"disk","dir":"/b"}}`)
	resolve := func(stored StoredStorage) StorageSettings { return ResolveStorage(config.ReplayEnv{}, "", stored) }
	old := OldStorageOf(bytes.Repeat([]byte{8}, 32), raw, resolve(StoredStorage{Backend: "disk", Dir: "/b"}), resolve)
	if old == nil || old.Backend != "s3" || !strings.HasSuffix(old.Place, "/old") || !old.CanStop() {
		t.Fatalf("old storage: %+v", old)
	}
	for raw, want := range map[string]string{
		`{"to":{"backend":"disk","dir":"/b"}}`: "unknown",
		`"x"`:                                  "unknown",
		`{"from":5,"to":{"backend":"disk","dir":"/b"}}`: "unknown",
		`{"from":{"backend":"disk","dir":"/a"},"to":5}`: "/a",
	} {
		if old := OldStorageOf(nil, []byte(raw), resolve(StoredStorage{}), resolve); old == nil || old.Place != want || !old.CanStop() {
			t.Errorf("%s: %+v, want the place %s", raw, old, want)
		}
	}
}
