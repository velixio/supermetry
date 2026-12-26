package replay

import (
	"context"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/testpg"
)

func TestMoveTakesTheReleaseFiles(t *testing.T) {
	ctx := context.Background()
	pool, _ := testpg.New(t)
	from, to := newMigrationDiskStore(t), newMigrationDiskStore(t)
	files := []string{"bundles/1/abc/0", "difs/1/abc", "difcache/1/abc/id/elf-v1", "remote-symbols/electron/id", "chunks/abc"}
	putBlobs(t, from, "text", append(files, "replay/1/2026-10-08/1.gz")...)
	if err := moveAll(ctx, pool, &MoveRequest{}, from, to); err != nil {
		t.Fatal(err)
	}
	for _, key := range files {
		if got, err := blobExists(ctx, to, key); err != nil || !got {
			t.Errorf("%s in the new place: %v, %v", key, got, err)
		}
		if got, err := blobExists(ctx, from, key); err != nil || got {
			t.Errorf("%s in the old place: %v, %v", key, got, err)
		}
	}
}

// A move of an older version took only the recordings and is finished.
func TestAFinishedMoveCanRunAgainForTheReleaseFiles(t *testing.T) {
	ctx := context.Background()
	pool, _ := testpg.New(t)
	from, to := newMigrationDiskStore(t), newMigrationDiskStore(t)
	putBlobs(t, from, "text", "bundles/1/abc/0")
	setMigration(t, pool, `{"last_key":"replay/1/2026-10-08/1.gz","complete":true}`)
	if err := moveAll(ctx, pool, &MoveRequest{}, from, to); err != nil {
		t.Fatal(err)
	}
	if got, err := blobExists(ctx, to, "bundles/1/abc/0"); err != nil || !got {
		t.Errorf("the file in the new place: %v, %v", got, err)
	}
}

func addOldUpload(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), `
			with org as (insert into orgs(name, slug) values ('Org', 'org-' || md5(random()::text)) returning id)
			insert into app_dif_uploads(org_id, checksum, name, state, created_at)
			select id, repeat('a', 40), 'app', 'ok', now() - interval '2 hours' from org`); err != nil {
		t.Fatal(err)
	}
}

func TestMoveStopsWithoutTheReleaseFiles(t *testing.T) {
	ctx := context.Background()
	pool, _ := testpg.New(t)
	from, to := newMigrationDiskStore(t), newMigrationDiskStore(t)
	addOldUpload(t, pool)
	if err := moveAll(ctx, pool, &MoveRequest{}, from, to); err == nil || !strings.Contains(err.Error(), "mounted") {
		t.Fatalf("error = %v, want one about the disk", err)
	}
}

// The name of such a file says what is in it. One with another content is not the same, whoever
// made it, so the old one stays.
func TestReleaseFilesThatTheNewPlaceHas(t *testing.T) {
	ctx := context.Background()
	pool, _ := testpg.New(t)
	from, to := newMigrationDiskStore(t), newMigrationDiskStore(t)
	const same, cut, other = "chunks/abc", "difs/1/abc", "difcache/1/abc/id/elf-v1"
	putBlobs(t, from, "text", same, cut, other)
	putBlobs(t, to, "text", same)
	putBlobs(t, to, "te", cut)
	putBlobs(t, to, "made again", other)
	if err := moveAll(ctx, pool, &MoveRequest{}, from, to); err != nil {
		t.Fatal(err)
	}
	assertBlob(t, ctx, to, same, "text")
	assertBlob(t, ctx, to, cut, "text")
	assertBlob(t, ctx, to, other, "made again")
	assertBlob(t, ctx, from, other, "text")
	assertLeft(t, pool, 1)
}
