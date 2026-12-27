package replay

import (
	"bytes"
	"encoding/json"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"supermetry/internal/config"
)

var leftSecret = bytes.Repeat([]byte{7}, 32)

func resolveLeft(stored StoredStorage) StorageSettings {
	return ResolveStorage(config.ReplayEnv{}, "", stored)
}

// leftText returns the buckets, or folders, of a list with their keys and reasons.
func leftText(t *testing.T, masterKey, raw []byte) string {
	t.Helper()
	list, err := DecodeLeft(raw)
	if err != nil {
		t.Fatal(err)
	}
	var texts []string
	for _, entry := range list {
		if entry.ID == "" || entry.Marker == "" || entry.LeftAt.IsZero() {
			t.Errorf("incomplete entry: %+v", entry)
		}
		storage, _ := entry.settings(masterKey)
		text := storage.Dir.V
		if storage.Backend.V == "s3" {
			text = storage.S3.V.Bucket + " " + storage.S3.V.AccessKey + " " + storage.S3.V.SecretKey
		} else if storage.Backend.V == "" {
			text = "unknown"
		}
		texts = append(texts, text+" "+entry.Reason)
	}
	return strings.Join(texts, ", ")
}

func moveOf(t *testing.T, from, to StoredStorage, checkpoint migrationCheckpoint) []byte {
	t.Helper()
	var err error
	if checkpoint.From, err = SealStoredStorage(leftSecret, from); err != nil {
		t.Fatal(err)
	}
	if checkpoint.To, err = SealStoredStorage(leftSecret, to); err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(checkpoint)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func TestASaveListsTheStoragesThatAreLeft(t *testing.T) {
	waits, started := migrationCheckpoint{}, migrationCheckpoint{ID: "move-id", Started: true}
	done := migrationCheckpoint{ID: "move-id", Started: true, Complete: true, Version: MoveVersion, Left: 2}
	empty := migrationCheckpoint{Complete: true, Version: MoveVersion}
	for name, test := range map[string]struct {
		request       *migrationCheckpoint // from A to B
		runs, current string
		saved         string
		move          bool
		want          string
	}{
		"nothing moves, leave":               {nil, "A", "A", "B", false, "A stored s left_in_place"},
		"nothing moves, move":                {nil, "A", "A", "B", true, ""},
		"nothing moves, the same":            {nil, "A", "A", "A", false, ""},
		"saved before without a restart":     {nil, "A", "B", "C", false, "A running s left_in_place"},
		"before the restart, the same":       {&waits, "A", "B", "B", false, ""},
		"before the restart, third, move":    {&waits, "A", "B", "C", true, ""},
		"before the restart, third, leave":   {&waits, "A", "B", "C", false, "A running s left_in_place"},
		"before the restart, back":           {&waits, "A", "B", "A", false, ""},
		"during the move, the same":          {&started, "B", "B", "B", false, ""},
		"during the move, leave":             {&started, "B", "B", "C", false, "B stored s left_in_place, A old s left_in_place"},
		"during the move, back":              {&started, "B", "B", "A", false, "B stored s left_in_place, A old s left_in_place"},
		"after the move, files left, leave":  {&done, "B", "B", "C", false, "B stored s left_in_place, A old s left_in_place"},
		"after the move, files left, back":   {&done, "B", "B", "A", true, "A old s left_in_place"},
		"after the move, no file left":       {&empty, "B", "B", "C", false, "B stored s left_in_place"},
		"after the move, files left, stays":  {&done, "B", "B", "B", false, ""},
		"after the move, no file left, move": {&empty, "B", "B", "C", true, ""},
	} {
		t.Run(name, func(t *testing.T) {
			save := SavedStorage{
				Current: storedS3(test.current, "stored"), Next: storedS3(test.saved, "new"),
				Running: resolveLeft(storedS3(test.runs, "running")), Resolve: resolveLeft, Move: test.move,
			}
			var before []byte
			if test.request != nil {
				before = moveOf(t, storedS3("A", "old"), storedS3("B", "old"), *test.request)
			}
			after, err := save.Request(leftSecret, before, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			list, added, err := save.Left(leftSecret, before, after, nil, resolveLeft, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			if got := leftText(t, leftSecret, list); got != test.want {
				t.Fatalf("list = %q, want %q", got, test.want)
			}
			if entries, _ := DecodeLeft(list); len(added) != len(entries) {
				t.Errorf("%d new entries of %d", len(added), len(entries))
			}
			for _, entry := range added {
				if storage, _ := entry.settings(leftSecret); storage.S3.V.Bucket == "A" && test.request != nil && test.request.Started && entry.Marker != "move-id" {
					t.Errorf("marker %q, want the one that is in the storage", entry.Marker)
				}
			}
			// The same save again.
			again, added, err := save.Left(leftSecret, before, after, list, resolveLeft, time.Now())
			if err != nil || len(added) != 0 || leftText(t, leftSecret, again) != test.want {
				t.Errorf("the second save: %q, %d new, %v", leftText(t, leftSecret, again), len(added), err)
			}
		})
	}
}

func TestTheKeysOfAListedStorage(t *testing.T) {
	left := func(accessKey string, list []byte) []byte {
		t.Helper()
		save := SavedStorage{
			Current: storedS3("A", accessKey), Next: storedS3("B", "new"),
			Running: resolveLeft(storedS3("A", accessKey)), Resolve: resolveLeft,
		}
		next, _, err := save.Left(leftSecret, nil, nil, list, resolveLeft, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		return next
	}
	secret := storedS3("A", "one")
	secret.S3.SecretKey = "a-secret-key"
	sealed := moveOf(t, secret, storedS3("B", "new"), migrationCheckpoint{})
	list, err := LeftAfterStop(leftSecret, sealed, nil, resolveLeft(storedS3("B", "new")), resolveLeft, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(list, []byte("a-secret-key")) {
		t.Error("the secret key is stored in clear")
	}
	list = left("two", list)
	if got, want := leftText(t, leftSecret, list), "A two s stopped"; got != want {
		t.Errorf("list = %q, want %q", got, want)
	}

}

func TestTheListAfterAStop(t *testing.T) {
	folder, other := t.TempDir(), t.TempDir()
	to := StoredStorage{Backend: "disk", Dir: other}
	running := resolveLeft(to)
	data := t.TempDir()
	stop := func(masterKey, move []byte, env config.ReplayEnv) []byte {
		t.Helper()
		from := func(stored StoredStorage) StorageSettings { return MovedFrom(env, data, stored) }
		list, err := LeftAfterStop(masterKey, move, nil, running, from, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		return list
	}
	wrong := bytes.Repeat([]byte{8}, 32)
	s3 := moveOf(t, storedS3("A", "old"), to, migrationCheckpoint{})
	for name, test := range map[string]struct {
		masterKey, move []byte
		env             config.ReplayEnv
		want            string
	}{
		"nothing moves":      {leftSecret, nil, config.ReplayEnv{}, ""},
		"a folder":           {leftSecret, moveOf(t, StoredStorage{Backend: "disk", Dir: folder}, to, migrationCheckpoint{}), config.ReplayEnv{}, folder + " stopped"},
		"the default folder": {leftSecret, moveOf(t, StoredStorage{Backend: "disk"}, to, migrationCheckpoint{}), config.ReplayEnv{}, filepath.Join(data, "replay") + " stopped"},
		"the one in use":     {leftSecret, moveOf(t, to, to, migrationCheckpoint{}), config.ReplayEnv{}, ""},
		"other environment":  {leftSecret, s3, config.ReplayEnv{S3: &config.S3Env{Endpoint: "https://s3.example.com", Bucket: "B", AccessKey: "env", SecretKey: "env"}}, "A old s stopped"},
		"unreadable keys":    {wrong, s3, config.ReplayEnv{}, "A old s stopped"},
		"unreadable":         {leftSecret, []byte(`"x"`), config.ReplayEnv{}, "unknown stopped"},
	} {
		t.Run(name, func(t *testing.T) {
			list := stop(test.masterKey, test.move, test.env)
			// With the right key everything is there, also what the wrong one could not read.
			if got := leftText(t, leftSecret, list); got != test.want {
				t.Errorf("list = %q, want %q", got, test.want)
			}
		})
	}
	entries, err := DecodeLeft(stop(wrong, s3, config.ReplayEnv{}))
	if err != nil || len(entries) != 1 {
		t.Fatalf("%d entries, %v", len(entries), err)
	}
	if storage, err := entries[0].settings(wrong); err == nil || storage.S3.V.Bucket != "A" {
		t.Errorf("with the wrong key: %+v, %v; want the place and an error", storage, err)
	}
	// Two that cannot be read can be two storages.
	first := stop(leftSecret, []byte(`"x"`), config.ReplayEnv{})
	list, err := LeftAfterStop(leftSecret, []byte(`"x"`), first, running, resolveLeft, time.Now())
	if err != nil || leftText(t, leftSecret, list) != "unknown stopped, unknown stopped" {
		t.Errorf("list = %s, %v", list, err)
	}
}
