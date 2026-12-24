package main

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"supermetry/internal/config"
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
		"existing file":                          {to: "new", existing: true, stays: true},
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
			for range 2 { // the job runs every minute
				if err := runReplayMigration(ctx, pool, config.ReplayEnv{}, data, secret); (err != nil) != test.fails {
					t.Fatalf("error = %v, want one: %v", err, test.fails)
				}
			}
			_, err = os.Stat(filepath.Join(from, key))
			if kept := err == nil; kept == test.moved {
				t.Errorf("file in the old place: %v (%v), want %v", kept, err, !test.moved)
			}
			if test.moved {
				if _, err := os.Stat(filepath.Join(to, key)); err != nil {
					t.Error(err)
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
