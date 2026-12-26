package replay

import (
	"bytes"
	"context"
	"errors"
	"io"
	"testing"

	"supermetry/internal/testpg"
)

func TestMigrateCopiesThenDeletes(t *testing.T) {
	pool, _ := testpg.New(t)
	ctx := context.Background()
	from := newMigrationDiskStore(t)
	to := newMigrationDiskStore(t)
	putBlobs(t, from, "one", "replay/1/2026-10-08/1.gz")
	putBlobs(t, from, "two", "replay/1/2026-10-08/2.gz")
	cssKey := CSSKey(1, "abcdef")
	if _, err := from.PutIfAbsent(ctx, cssKey, bytes.NewBufferString("css")); err != nil {
		t.Fatal(err)
	}

	if err := moveAll(ctx, pool, &MoveRequest{}, from, to); err != nil {
		t.Fatal(err)
	}
	assertBlob(t, ctx, to, "replay/1/2026-10-08/1.gz", "one")
	assertBlob(t, ctx, to, "replay/1/2026-10-08/2.gz", "two")
	assertBlob(t, ctx, to, cssKey, "css")
	assertBlobMissing(t, ctx, from, "replay/1/2026-10-08/1.gz")
	assertBlobMissing(t, ctx, from, "replay/1/2026-10-08/2.gz")
	assertBlobMissing(t, ctx, from, cssKey)

	var complete bool
	if err := pool.QueryRow(ctx, `select coalesce((settings->'replay_migration'->>'complete')::boolean, false) from instance_settings where id`).Scan(&complete); err != nil {
		t.Fatal(err)
	}
	if !complete {
		t.Fatal("migration checkpoint is not complete")
	}
}

func TestMigrateResumesAfterRestart(t *testing.T) {
	pool, _ := testpg.New(t)
	ctx := context.Background()
	from := newMigrationDiskStore(t)
	to := newMigrationDiskStore(t)
	first := "replay/1/2026-10-08/1.gz"
	second := "replay/1/2026-10-08/2.gz"
	putBlobs(t, from, "one", first)
	putBlobs(t, from, "two", second)

	failing := &failForStore{taker: to, key: second}
	if err := moveAll(ctx, pool, &MoveRequest{}, from, failing); err == nil {
		t.Fatal("the move succeeded despite injected destination failure")
	}
	assertBlob(t, ctx, to, first, "one")
	assertBlobMissing(t, ctx, from, first)
	assertBlob(t, ctx, from, second, "two")

	if err := moveAll(ctx, pool, &MoveRequest{}, from, to); err != nil {
		t.Fatal(err)
	}
	assertBlob(t, ctx, to, second, "two")
	assertBlobMissing(t, ctx, from, second)
}

func newMigrationDiskStore(t *testing.T) *DiskStore {
	t.Helper()
	store, err := NewDiskStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return store
}

func assertBlob(t *testing.T, ctx context.Context, store BlobStore, key, want string) {
	t.Helper()
	reader, err := store.Open(ctx, key)
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	got, err := io.ReadAll(reader)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != want {
		t.Fatalf("blob %q = %q, want %q", key, got, want)
	}
}

func assertBlobMissing(t *testing.T, ctx context.Context, store BlobStore, key string) {
	t.Helper()
	reader, err := store.Open(ctx, key)
	if err == nil {
		reader.Close()
		t.Fatalf("blob %q still exists", key)
	}
}

// failForStore cannot take one of the files. The order of the others is that of the disk.
type failForStore struct {
	taker
	key string
}

func (s *failForStore) take(ctx context.Context, key string, source openFunc, size int64, mode takeMode) (taken, error) {
	if key == s.key {
		return taken{}, errors.New("injected destination failure")
	}
	return s.taker.take(ctx, key, source, size, mode)
}

type failAfterStore struct {
	taker
	remaining int
}

func (s *failAfterStore) take(ctx context.Context, key string, source openFunc, size int64, mode takeMode) (taken, error) {
	if s.remaining == 0 {
		return taken{}, errors.New("injected destination failure")
	}
	s.remaining--
	return s.taker.take(ctx, key, source, size, mode)
}
