package replay

import (
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/testpg"
)

func diskPlace(dir string) StorageSettings {
	return StorageSettings{Backend: Value[string]{V: "disk"}, Dir: Value[string]{V: dir}}
}

func s3Place(endpoint, bucket, prefix string) StorageSettings {
	return StorageSettings{Backend: Value[string]{V: "s3"}, S3: Value[S3Settings]{V: S3Settings{
		Endpoint: endpoint, Bucket: bucket, Prefix: prefix,
	}}}
}

func TestSamePlace(t *testing.T) {
	dir := t.TempDir()
	real, link := filepath.Join(dir, "real"), filepath.Join(dir, "link")
	if err := os.Mkdir(real, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, link); err != nil {
		t.Fatal(err)
	}
	s3 := s3Place("https://s3.example.com", "replays", "")
	rotated := s3
	rotated.S3.V.AccessKey, rotated.S3.V.SecretKey, rotated.S3.V.Region = "new", "new", "other"
	for name, test := range map[string]struct {
		a, b StorageSettings
		want bool
	}{
		"same folder":              {diskPlace(real), diskPlace(real), true},
		"not cleaned":              {diskPlace(real), diskPlace(dir + "/./other/../real/"), true},
		"symlink":                  {diskPlace(real), diskPlace(link), true},
		"new folder below symlink": {diskPlace(real), diskPlace(filepath.Join(link, "new", "deep")), true},
		"new folder of both":       {diskPlace(filepath.Join(real, "new")), diskPlace(filepath.Join(link, "new")), true},
		"folder inside":            {diskPlace(real), diskPlace(dir), true},
		"root":                     {diskPlace("/"), diskPlace(real), true},
		"similar name":             {diskPlace(real), diskPlace(real + "-2"), false},
		"disk and S3":              {diskPlace(real), s3, false},
		"other credentials":        {s3, rotated, true},
		"host, port and slash":     {s3, s3Place("https://S3.Example.com:443/", "replays", "/"), true},
		"scheme":                   {s3, s3Place("http://s3.example.com:80", "replays", ""), true},
		"other port":               {s3, s3Place("https://s3.example.com:9000", "replays", ""), false},
		"other bucket":             {s3, s3Place("https://s3.example.com", "replays-2", ""), false},
		"prefix slashes":           {s3Place("https://s3.example.com", "replays", "a/b"), s3Place("https://s3.example.com", "replays", "/a/b/"), true},
		"other prefix":             {s3, s3Place("https://s3.example.com", "replays", "a"), false},
		"prefix in the recordings": {s3, s3Place("https://s3.example.com", "replays", "replay"), true},
	} {
		t.Run(name, func(t *testing.T) {
			if got, err := SamePlace(test.a, test.b); err != nil || got != test.want {
				t.Errorf("SamePlace = %v, %v; want %v", got, err, test.want)
			}
			if got, err := SamePlace(test.b, test.a); err != nil || got != test.want {
				t.Errorf("SamePlace the other way = %v, %v; want %v", got, err, test.want)
			}
		})
	}
}

func TestSamePlaceThatCannotBeTold(t *testing.T) {
	dir := t.TempDir()
	link, loop := filepath.Join(dir, "link"), filepath.Join(dir, "loop")
	if err := os.Symlink(filepath.Join(dir, "missing"), link); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(loop, loop); err != nil {
		t.Fatal(err)
	}
	s3 := s3Place("https://s3.example.com", "replays", "")
	for name, places := range map[string][2]StorageSettings{
		"link to nothing":  {diskPlace(dir + "/other"), diskPlace(link)},
		"loop of links":    {diskPlace(dir + "/other"), diskPlace(filepath.Join(loop, "in"))},
		"invalid endpoint": {s3, s3Place("s3.example.com", "replays", "")},
	} {
		if same, err := SamePlace(places[0], places[1]); err == nil {
			t.Errorf("%s: SamePlace = %v, want an error", name, same)
		}
		if same, err := SamePlace(places[1], places[0]); err == nil {
			t.Errorf("%s: SamePlace the other way = %v, want an error", name, same)
		}
	}
}

// ignoresConditions is an S3 storage that replaces an object despite If-None-Match.
type ignoresConditions struct{ BlobStore }

func (s ignoresConditions) PutIfAbsent(context.Context, string, io.Reader) (bool, error) {
	return true, nil
}

func TestMoveOntoItselfKeepsTheRecordings(t *testing.T) {
	disk := func(t *testing.T) (BlobStore, BlobStore) {
		from := newMigrationDiskStore(t)
		link := filepath.Join(t.TempDir(), "link")
		if err := os.Symlink(from.dir, link); err != nil {
			t.Fatal(err)
		}
		to, err := NewDiskStore(link)
		if err != nil {
			t.Fatal(err)
		}
		return from, to
	}
	s3 := func(t *testing.T) (BlobStore, BlobStore) {
		server := newFakeS3(t)
		var stores [2]BlobStore
		for i := range stores {
			store, err := NewS3Store(S3Settings{
				Endpoint: server.URL(), Bucket: "replays", Region: "us-east-1", AccessKey: "a", SecretKey: "s",
			}, t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			stores[i] = store
		}
		return stores[0], stores[1]
	}
	for name, open := range map[string]func(*testing.T) (BlobStore, BlobStore){
		"disk": disk, "S3": s3,
		"S3 without conditions": func(t *testing.T) (BlobStore, BlobStore) {
			from, to := s3(t)
			return from, ignoresConditions{to}
		},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			pool, _ := testpg.New(t)
			from, to := open(t)
			keys := []string{"replay/1/2026-10-08/1.gz", "replay/1/2026-10-08/2.gz", CSSKey(1, "abcdef")}
			putBlobs(t, from, "text", keys...)
			// The second state is of an older version that stopped before a deletion.
			for _, state := range []string{`{}`, `{"last_key":"` + keys[0] + `","pending_delete":"` + keys[0] + `"}`} {
				setMigration(t, pool, state)
				if err := RunMigration(ctx, pool, from, to); err != nil {
					t.Fatal(err)
				}
				for _, key := range keys {
					assertBlob(t, ctx, from, key, "text")
				}
				assertLeft(t, pool, 2) // the style sheet is no conflict
			}
		})
	}
}

func TestMoveKeepsTheOldFileIfTheNewPlaceHasOne(t *testing.T) {
	ctx := context.Background()
	pool, _ := testpg.New(t)
	from, to := newMigrationDiskStore(t), newMigrationDiskStore(t)
	first, second, third := "replay/1/2026-10-08/1.gz", "replay/1/2026-10-08/2.gz", "replay/1/2026-10-08/3.gz"
	putBlobs(t, from, "old", first, second, third)
	putBlobs(t, to, "new", second)
	// An older version stopped before it deleted this one, which it had not copied.
	setMigration(t, pool, `{"last_key":"`+first+`","pending_delete":"`+first+`"}`)
	if err := RunMigration(ctx, pool, from, to); err != nil {
		t.Fatal(err)
	}
	assertBlob(t, ctx, from, first, "old")
	assertBlob(t, ctx, from, second, "old")
	assertBlob(t, ctx, to, second, "new")
	assertBlob(t, ctx, to, third, "old")
	assertBlobMissing(t, ctx, from, third)
	assertLeft(t, pool, 2)
}

// afterCopy calls then when a file was copied, before the source is deleted.
type afterCopy struct {
	BlobStore
	then func(key string)
}

func (s afterCopy) PutIfAbsent(ctx context.Context, key string, reader io.Reader) (bool, error) {
	stored, err := s.BlobStore.PutIfAbsent(ctx, key, reader)
	s.then(key)
	return stored, err
}

func TestMoveKeepsARecordingThatGrows(t *testing.T) {
	ctx := context.Background()
	const grows, other = "replay/1/2026-10-08/1.gz", "replay/1/2026-10-08/2.gz"
	t.Run("disk", func(t *testing.T) {
		pool, _ := testpg.New(t)
		from, to := newMigrationDiskStore(t), newMigrationDiskStore(t)
		putBlobs(t, from, "part 1", grows, other)
		err := RunMigration(ctx, pool, from, afterCopy{to, func(key string) {
			if key == grows {
				if _, err := from.Append(ctx, key, bytes.NewBufferString(", part 2")); err != nil {
					t.Error(err)
				}
			}
		}})
		if err != nil {
			t.Fatal(err)
		}
		assertBlob(t, ctx, from, grows, "part 1, part 2")
		assertBlobMissing(t, ctx, from, other)
		assertLeft(t, pool, 1)
	})
	t.Run("S3", func(t *testing.T) {
		pool, _ := testpg.New(t)
		server := newFakeS3(t)
		from, err := NewS3Store(S3Settings{
			Endpoint: server.URL(), Bucket: "replays", Region: "us-east-1", AccessKey: "a", SecretKey: "s",
		}, t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		putBlobs(t, from, "part 1", grows, other)
		err = RunMigration(ctx, pool, from, afterCopy{newMigrationDiskStore(t), func(key string) {
			if key == grows {
				server.mu.Lock()
				defer server.mu.Unlock()
				server.objects[key] = []byte("part 1, part 2")
			}
		}})
		if err != nil {
			t.Fatal(err)
		}
		assertBlob(t, ctx, from, grows, "part 1, part 2")
		assertBlobMissing(t, ctx, from, other)
		assertLeft(t, pool, 1)
	})
}

// noSize is a storage that does not answer when it is asked for a size.
type noSize struct{ *DiskStore }

func (noSize) Size(context.Context, string) (int64, error) { return 0, errors.New("no answer") }

func TestMoveKeepsTheSourceIfItsSizeCannotBeRead(t *testing.T) {
	ctx := context.Background()
	pool, _ := testpg.New(t)
	from := newMigrationDiskStore(t)
	const key = "replay/1/2026-10-08/1.gz"
	putBlobs(t, from, "text", key)
	if err := RunMigration(ctx, pool, noSize{from}, newMigrationDiskStore(t)); err != nil {
		t.Fatal(err)
	}
	assertBlob(t, ctx, from, key, "text")
	assertLeft(t, pool, 1)
}

func TestMoveErrorsDoNotNameTheRecording(t *testing.T) {
	ctx := context.Background()
	const key = "replay/1/2026-10-08/424242.gz"
	for name, state := range map[string]string{"destination": `{}`, "source of an old deletion": `{"last_key":"` + key + `","pending_delete":"` + key + `"}`} {
		t.Run(name, func(t *testing.T) {
			pool, _ := testpg.New(t)
			from, to := newMigrationDiskStore(t), newMigrationDiskStore(t)
			putBlobs(t, from, "text", key)
			broken := to
			if state != `{}` {
				broken = from
				if err := os.Remove(filepath.Join(from.dir, key)); err != nil {
					t.Fatal(err)
				}
			}
			// A link that leads to itself cannot be opened, and is not a missing file.
			link := filepath.Join(broken.dir, key)
			if err := os.MkdirAll(filepath.Dir(link), 0o750); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(filepath.Base(link), link); err != nil {
				t.Fatal(err)
			}
			setMigration(t, pool, state)
			err := RunMigration(ctx, pool, from, to)
			var path *fs.PathError
			if !errors.As(err, &path) || strings.Contains(err.Error(), "424242") {
				t.Fatalf("error = %v, want the cause without the number of the visit", err)
			}
		})
	}
}

func setMigration(t *testing.T, pool *pgxpool.Pool, state string) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), `update instance_settings set settings=jsonb_set(settings, '{replay_migration}', $1::jsonb)`, state); err != nil {
		t.Fatal(err)
	}
}

func putBlobs(t *testing.T, store BlobStore, value string, keys ...string) {
	t.Helper()
	for _, key := range keys {
		if stored, err := store.PutIfAbsent(context.Background(), key, bytes.NewBufferString(value)); err != nil || !stored {
			t.Fatalf("store %s: %v, %v", key, stored, err)
		}
	}
}

func assertLeft(t *testing.T, pool *pgxpool.Pool, want int) {
	t.Helper()
	var left int
	if err := pool.QueryRow(context.Background(), `select coalesce((settings->'replay_migration'->>'left')::int, 0) from instance_settings`).Scan(&left); err != nil || left != want {
		t.Fatalf("files left = %d, %v; want %d", left, err, want)
	}
}
