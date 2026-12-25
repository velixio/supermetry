package replay

import (
	"bytes"
	"context"
	"errors"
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

func TestIsPlace(t *testing.T) {
	dir := t.TempDir()
	link := filepath.Join(t.TempDir(), "link")
	if err := os.Symlink(dir, link); err != nil {
		t.Fatal(err)
	}
	s3 := s3Place("https://s3.example.com", "replays", "a")
	for name, test := range map[string]struct {
		a, b StorageSettings
		want bool
	}{
		"symlink":       {diskPlace(dir), diskPlace(link), true},
		"folder inside": {diskPlace(dir), diskPlace(filepath.Join(dir, "in")), false},
		"disk and S3":   {diskPlace(dir), s3, false},
		"same S3":       {s3, s3Place("https://S3.example.com/", "replays", "/a/"), true},
		"other prefix":  {s3, s3Place("https://s3.example.com", "replays", "b"), false},
		"inside":        {s3Place("https://s3.example.com", "replays", ""), s3Place("https://s3.example.com", "replays", "replay"), false},
	} {
		if got, err := IsPlace(test.a, test.b); err != nil || got != test.want {
			t.Errorf("%s: IsPlace = %v, %v; want %v", name, got, err, test.want)
		}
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
				if err := moveAll(ctx, pool, &MoveRequest{}, from, to); !errors.Is(err, ErrSamePlace) {
					t.Fatalf("error = %v, want ErrSamePlace", err)
				}
				for _, key := range keys {
					assertBlob(t, ctx, from, key, "text")
				}
				if markers, err := from.List(ctx, moveFolder); err != nil || len(markers) != 0 {
					t.Errorf("markers are left: %v, %v", markers, err)
				}
			}
		})
	}
}

// afterCopy calls then when a file was copied, before the source is deleted.
type afterCopy struct {
	taker
	then func(key string)
}

func (s afterCopy) take(ctx context.Context, key string, source openFunc, size int64, mode takeMode) (bool, error) {
	taken, err := s.taker.take(ctx, key, source, size, mode)
	s.then(key)
	return taken, err
}

// noSize is a storage that does not answer when it is asked for a size after the copy.
type noSize struct {
	*DiskStore
	asked int
}

func (s *noSize) Size(ctx context.Context, key string) (int64, error) {
	if s.asked++; s.asked > 1 {
		return 0, errors.New("no answer")
	}
	return s.DiskStore.Size(ctx, key)
}

func TestMoveKeepsTheSourceIfItsSizeCannotBeRead(t *testing.T) {
	ctx := context.Background()
	pool, _ := testpg.New(t)
	from := newMigrationDiskStore(t)
	const key = "replay/1/2026-10-08/1.gz"
	putBlobs(t, from, "text", key)
	if err := moveAll(ctx, pool, &MoveRequest{}, &noSize{DiskStore: from}, newMigrationDiskStore(t)); err == nil {
		t.Fatal("the move goes on without the size")
	}
	assertBlob(t, ctx, from, key, "text")
}

func TestMoveErrorsDoNotNameTheRecording(t *testing.T) {
	ctx := context.Background()
	const key = "replay/1/2026-10-08/424242.gz"
	for name, inSource := range map[string]bool{"destination": false, "source": true} {
		t.Run(name, func(t *testing.T) {
			pool, _ := testpg.New(t)
			from, to := newMigrationDiskStore(t), newMigrationDiskStore(t)
			putBlobs(t, from, "text", key)
			path := filepath.Join(to.dir, key)
			if inSource {
				path = filepath.Join(from.dir, key)
				if err := os.Chmod(path, 0); err != nil {
					t.Fatal(err)
				}
			} else {
				// A link that leads to itself cannot be opened, and is not a missing file.
				if err := errors.Join(os.MkdirAll(filepath.Dir(path), 0o750), os.Symlink(filepath.Base(path), path)); err != nil {
					t.Fatal(err)
				}
			}
			err := moveAll(ctx, pool, &MoveRequest{}, from, to)
			var cause *fs.PathError
			if !errors.As(err, &cause) || strings.Contains(err.Error(), "424242") {
				t.Fatalf("error = %v, want the cause without the number of the visit", err)
			}
		})
	}
}

// moveAll is a run of a new server. The database has the recordings.
func moveAll(ctx context.Context, pool *pgxpool.Pool, request *MoveRequest, from, to BlobStore) error {
	if err := indexRecordings(ctx, pool, from); err != nil {
		return err
	}
	return newMoving(pool, request, from, to).Move(ctx)
}

func newMoving(pool *pgxpool.Pool, request *MoveRequest, from, to BlobStore) *MovingStore {
	return NewMovingStore(pool, request, to, func() (BlobStore, error) { return from, nil })
}

func indexRecordings(ctx context.Context, pool *pgxpool.Pool, store BlobStore) error {
	if s3, ok := store.(*S3Store); ok {
		if err := s3.spills.scan(); err != nil {
			return err
		}
	}
	blobs, err := store.List(ctx, "replay")
	if err != nil {
		return err
	}
	if _, err := pool.Exec(ctx, `create table if not exists replay_sessions_202610 partition of replay_sessions for values from ('2026-10-01') to ('2026-11-01')`); err != nil {
		return err
	}
	for _, blob := range blobs {
		if _, err := pool.Exec(ctx, `
			insert into replay_sessions(site_id, session_id, started_at, last_seen_at, day, blob_key)
			select part[1]::int, part[2]::bigint, '2026-10-08 10:00Z', now(), '2026-10-08', $1
			from regexp_match($1, '^replay/([0-9]+)/[-0-9]+/([0-9]{1,18})\.gz$') part where part is not null
			on conflict do nothing`, blob.Key); err != nil {
			return err
		}
	}
	return nil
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
