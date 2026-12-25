package replay

import (
	"context"
	"errors"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/config"
	"supermetry/internal/scheduler"
)

func TestRecordingFileOf(t *testing.T) {
	file, ok := recordingFileOf(BlobInfo{Key: "replay/42/2026-10-01/-17.gz"})
	if !ok || file.siteID != 42 || file.sessionID != -17 || file.day.Format(time.DateOnly) != "2026-10-01" {
		t.Fatalf("recordingFileOf() = %+v, %v", file, ok)
	}
	for _, key := range []string{
		"replay/42/css/" + strings.Repeat("ab", 32) + ".gz", "replay/42/2026-10-01/17", "replay/42/2026-10-01/+17.gz",
		"replay/042/2026-10-01/17.gz", "replay/42/2026-10-01/17.gz/x", "replay/42/2026-13-01/17.gz", "difs/42/2026-10-01/17.gz",
		"replay/99999999999/2026-10-01/17.gz", installationKey, "",
	} {
		if _, ok := recordingFileOf(BlobInfo{Key: key}); ok {
			t.Errorf("recordingFileOf(%q) is a recording", key)
		}
	}
}

// addOrphan stores a recording file without an entry.
func addOrphan(t *testing.T, store *DiskStore, siteID int32, sessionID int64, day, modified time.Time) string {
	t.Helper()
	key := SessionKey(siteID, day, sessionID)
	if _, err := store.Append(context.Background(), key, strings.NewReader("recording")); err != nil {
		t.Fatal(err)
	}
	setFileTime(t, store, key, modified)
	return key
}

func setFileTime(t *testing.T, store *DiskStore, key string, modified time.Time) {
	t.Helper()
	if err := os.Chtimes(filepath.Join(store.dir, filepath.FromSlash(key)), modified, modified); err != nil {
		t.Fatal(err)
	}
}

// wantAgain checks that the run went well and wants another one soon.
func wantAgain(t *testing.T, err error) {
	t.Helper()
	if err == nil || err.Error() != scheduler.Again(time.Minute, nil).Error() || errors.Unwrap(err) != nil {
		t.Fatalf("Run() = %v, want another run", err)
	}
}

// newOrphanFixture has a project that keeps recordings for 30 days. old is a time whose
// recordings are beyond that and orphanExtraDays; its partition exists.
func newOrphanFixture(t *testing.T) (pool *pgxpool.Pool, store *DiskStore, siteID int32, now, old time.Time) {
	t.Helper()
	pool, blobs, siteID, now := newRetentionFixture(t, 30, 1<<20)
	mustExec(t, pool, `create table replay_sessions_202608 partition of replay_sessions for values from ('2026-08-01') to ('2026-09-01')`)
	return pool, blobs.(*DiskStore), siteID, now, now.AddDate(0, 0, -40)
}

func mustExec(t *testing.T, pool *pgxpool.Pool, sql string, args ...any) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), sql, args...); err != nil {
		t.Fatal(err)
	}
}

// newOwnCleaner returns a cleaner whose storage has had the ID of the database for long enough.
func newOwnCleaner(t *testing.T, pool *pgxpool.Pool, store BlobStore, now time.Time) *OrphanCleaner {
	t.Helper()
	cleaner := NewOrphanCleaner(pool, store, config.ReplayEnv{})
	if err := cleaner.Run(context.Background(), now.Add(-installationQuiet)); err != nil {
		t.Fatal(err)
	}
	assertBlobPresent(t, store, installationKey)
	return cleaner
}

// lookTwice runs both looks.
func lookTwice(t *testing.T, cleaner *OrphanCleaner, now time.Time) {
	t.Helper()
	wantAgain(t, cleaner.Run(context.Background(), now))
	if err := cleaner.Run(context.Background(), now.Add(orphanSecondLook)); err != nil {
		t.Fatal(err)
	}
}

// wantNothingFound checks that there is no second look.
func wantNothingFound(t *testing.T, cleaner *OrphanCleaner, now time.Time) {
	t.Helper()
	if err := cleaner.Run(context.Background(), now); err != nil {
		t.Fatalf("Run() = %v, want nothing to do", err)
	}
}

func TestOrphanCleanerOnDisk(t *testing.T) {
	ctx := context.Background()
	pool, store, siteID, now, old := newOrphanFixture(t)
	limit := now.AddDate(0, 0, -30-orphanExtraDays)

	withEntry := addReplaySession(t, pool, store, siteID, 1, old, 10, nil)
	setFileTime(t, store, withEntry, old)
	otherDay := addOrphan(t, store, siteID, 1, old.AddDate(0, 0, 1), old) // the visit has an entry on another day
	orphan := addOrphan(t, store, siteID, 2, old, old)
	second := addOrphan(t, store, siteID, 3, old, old)
	late := addOrphan(t, store, siteID, 4, old, old)    // its entry comes between the two looks
	resumed := addOrphan(t, store, siteID, 5, old, old) // is written to between the two looks
	putCSSBlob(t, store, siteID, []byte("a{}"), old)
	keep := []string{
		withEntry, otherDay, late, resumed,
		addOrphan(t, store, siteID, 6, old, limit.Add(time.Minute)), // written too lately
		addOrphan(t, store, siteID, 7, limit, old),                  // of a day that is too recent
		addOrphan(t, store, siteID+1000, 8, old, old),               // of a project that is not here
		CSSKey(siteID, cssHash([]byte("a{}"))),                      // no recording
	}

	cleaner := newOwnCleaner(t, pool, store, now)
	found, more, err := cleaner.find(ctx, now)
	if err != nil || more {
		t.Fatalf("find() = %v, more %v", err, more)
	}
	want := map[string]bool{orphan: true, second: true, late: true, resumed: true}
	for _, file := range found {
		if !want[file.Key] {
			t.Errorf("find() names %q", file.Key)
		}
	}
	if len(found) != len(want) {
		t.Fatalf("find() = %v, want %v", found, want)
	}
	assertBlobPresent(t, store, orphan) // finding deletes nothing

	wantAgain(t, cleaner.Run(ctx, now))
	wantAgain(t, cleaner.Run(ctx, now.Add(time.Minute))) // too early
	assertBlobPresent(t, store, orphan)
	if _, err := pool.Exec(ctx, `insert into replay_sessions(site_id,session_id,started_at,last_seen_at,day,bytes,pages,blob_key)
		values ($1,4,$2::timestamptz,$2::timestamptz,$2::timestamptz::date,9,1,$3)`, siteID, old, late); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Append(ctx, resumed, strings.NewReader("more")); err != nil {
		t.Fatal(err)
	}
	if err := cleaner.Run(ctx, now.Add(orphanSecondLook)); err != nil {
		t.Fatal(err)
	}
	assertRetainedBlobMissing(t, store, orphan)
	assertRetainedBlobMissing(t, store, second)
	for _, key := range keep {
		assertBlobPresent(t, store, key)
	}
	assertReplaySessions(t, pool, siteID, []int64{1, 4})
}

// Entries can wait for the database while it only answers reads.
func TestOrphanCleanerWaitsForAWritableDatabase(t *testing.T) {
	ctx := context.Background()
	pool, store, siteID, now, old := newOrphanFixture(t)
	var own bool
	if err := pool.QueryRow(ctx, `select starts_with(current_database(), 'supermetry_tdb_')`).Scan(&own); err != nil {
		t.Fatal(err)
	}
	if !own {
		t.Skip("the setting would hit a database that other tests use")
	}
	orphan := addOrphan(t, store, siteID, 2, old, old)
	cleaner := newOwnCleaner(t, pool, store, now)
	wantAgain(t, cleaner.Run(ctx, now))

	if _, err := pool.Exec(ctx, `do $$ begin execute format('alter database %I set default_transaction_read_only = on', current_database()); end $$`); err != nil {
		t.Fatal(err)
	}
	pool.Reset() // new connections have the setting
	if err := cleaner.Run(ctx, now.Add(orphanSecondLook)); err == nil || !strings.Contains(err.Error(), "read-only") {
		t.Fatalf("Run() = %v, want the error of the database", err)
	}
	assertBlobPresent(t, store, orphan)

	if _, err := pool.Exec(ctx, `begin read write; do $$ begin execute format('alter database %I reset default_transaction_read_only', current_database()); end $$; commit`); err != nil {
		t.Fatal(err)
	}
	pool.Reset()
	// After an error it looks for the files again.
	later := now.Add(2 * time.Hour)
	wantAgain(t, cleaner.Run(ctx, later))
	assertBlobPresent(t, store, orphan)
	if err := cleaner.Run(ctx, later.Add(orphanSecondLook)); err != nil {
		t.Fatal(err)
	}
	assertRetainedBlobMissing(t, store, orphan)
}

func TestOrphanCleanerOnS3(t *testing.T) {
	ctx := context.Background()
	pool, disk, siteID, now, old := newOrphanFixture(t)
	server := newFakeS3(t)
	server.setPageSize(2)
	store, err := NewS3Store(S3Settings{
		Endpoint: server.URL(), Bucket: "replays", Region: "us-east-1",
		AccessKey: "test-access", SecretKey: "test-secret", Prefix: "supermetry",
	}, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close(ctx) })
	add := func(sessionID int64) string {
		t.Helper()
		key := SessionKey(siteID, old, sessionID)
		if stored, err := store.PutIfAbsent(ctx, key, strings.NewReader("recording")); err != nil || !stored {
			t.Fatalf("PutIfAbsent() = %v, %v", stored, err)
		}
		return key
	}
	entry := addReplaySession(t, pool, disk, siteID, 1, old, 10, nil)
	if add(1) != entry {
		t.Fatal("the entry has another key")
	}
	orphans := []string{add(2), add(3), add(4)}
	resumed := add(5)
	if _, err := store.Append(ctx, resumed, strings.NewReader("more")); err != nil { // waits locally for its upload
		t.Fatal(err)
	}

	cleaner := newOwnCleaner(t, pool, store, now)
	if err := cleaner.Run(ctx, now); err != nil {
		t.Fatalf("Run() = %v; files without a time must be left alone", err)
	}
	server.setModified(old)
	wantAgain(t, cleaner.Run(ctx, now))
	if err := cleaner.Run(ctx, now.Add(orphanSecondLook)); err != nil {
		t.Fatal(err)
	}
	for _, key := range orphans {
		assertRetainedBlobMissing(t, store, key)
	}
	assertBlobPresent(t, store, entry)
	assertBlobPresent(t, store, resumed)
}

// After the restore of an older backup the newer entries are missing, but their files
// are still there when the newer database comes back.
func TestOrphanCleanerAfterAnOlderBackup(t *testing.T) {
	pool, store, siteID, now, old := newOrphanFixture(t)
	cleaner := newOwnCleaner(t, pool, store, now)
	var recent []string
	for i, days := range []int{1, 8, 20, 29} {
		at := now.AddDate(0, 0, -days)
		key := addReplaySession(t, pool, store, siteID, int64(i+1), at, 10, nil)
		setFileTime(t, store, key, at)
		recent = append(recent, key)
	}
	expired := addOrphan(t, store, siteID, 9, old, old)
	mustExec(t, pool, `create table newer as select * from replay_sessions`)
	mustExec(t, pool, `delete from replay_sessions`)

	lookTwice(t, cleaner, now)
	assertRetainedBlobMissing(t, store, expired)
	mustExec(t, pool, `insert into replay_sessions select * from newer`)
	assertReplaySessions(t, pool, siteID, []int64{4, 3, 2, 1})
	for _, key := range recent {
		assertBlobPresent(t, store, key)
	}
}

func TestOrphanCleanerWithADetachedPartition(t *testing.T) {
	pool, store, siteID, now, _ := newOrphanFixture(t)
	cleaner := newOwnCleaner(t, pool, store, now)
	at := now.AddDate(0, 0, -20)
	key := addReplaySession(t, pool, store, siteID, 1, at, 10, nil)
	setFileTime(t, store, key, at)
	mustExec(t, pool, `alter table replay_sessions detach partition replay_sessions_202609`)
	assertReplaySessions(t, pool, siteID, nil)
	wantNothingFound(t, cleaner, now)
	assertBlobPresent(t, store, key)
}

// A second database with the same project number never deletes files of the first.
func TestOrphanCleanerLeavesTheStorageOfAnotherDatabase(t *testing.T) {
	ctx := context.Background()
	first, store, siteID, now, old := newOrphanFixture(t)
	second, _, secondSite, _, _ := newOrphanFixture(t)
	if siteID != secondSite {
		t.Fatalf("projects %d and %d, want the same number", siteID, secondSite)
	}
	owner := newOwnCleaner(t, first, store, now)
	orphan := addOrphan(t, store, siteID, 2, old, old)
	other := NewOrphanCleaner(second, store, config.ReplayEnv{})
	for _, days := range []int{-8, 0, 30} {
		wantNothingFound(t, other, now.AddDate(0, 0, days))
	}
	assertBlobPresent(t, store, orphan)

	// Somebody finds out that the first is gone and deletes the ID.
	if _, err := store.Delete(ctx, installationKey); err != nil {
		t.Fatal(err)
	}
	wantNothingFound(t, other, now)
	wantNothingFound(t, other, now.Add(installationQuiet-time.Minute))
	assertBlobPresent(t, store, orphan)
	wantNothingFound(t, owner, now) // now it is the one with another ID
	lookTwice(t, other, now.Add(installationQuiet))
	assertRetainedBlobMissing(t, store, orphan)
}

// A new database whose first project has the number of an old one, in a storage that
// has no ID yet.
func TestOrphanCleanerWithANewDatabaseOnOldFiles(t *testing.T) {
	pool, store, siteID, now, old := newOrphanFixture(t)
	at := now.AddDate(0, 0, -20)
	recent, expired := addOrphan(t, store, siteID, 1, at, at), addOrphan(t, store, siteID, 2, old, old)
	cleaner := NewOrphanCleaner(pool, store, config.ReplayEnv{})
	wantNothingFound(t, cleaner, now)
	wantNothingFound(t, cleaner, now.AddDate(0, 0, 6))
	assertBlobPresent(t, store, expired)
	lookTwice(t, cleaner, now.AddDate(0, 0, 7))
	assertRetainedBlobMissing(t, store, expired)
	assertBlobPresent(t, store, recent)
}

func TestOrphanCleanerFollowsAChangeBetweenTheLooks(t *testing.T) {
	pool, store, siteID, now, old := newOrphanFixture(t)
	cleaner := newOwnCleaner(t, pool, store, now)
	orphan := addOrphan(t, store, siteID, 2, old, old)
	wantAgain(t, cleaner.Run(context.Background(), now))
	mustExec(t, pool, `update sites set settings=jsonb_set(settings,'{replay,retention_days}','90')`)
	if err := cleaner.Run(context.Background(), now.Add(orphanSecondLook)); err != nil {
		t.Fatal(err)
	}
	assertBlobPresent(t, store, orphan)
	mustExec(t, pool, `update orgs set replay_retention_cap_days=30`)
	lookTwice(t, cleaner, now.Add(time.Hour))
	assertRetainedBlobMissing(t, store, orphan)
}

func TestOrphanCleanerKeepsFilesWithoutARetentionPeriod(t *testing.T) {
	pool, store, siteID, now, old := newOrphanFixture(t)
	cleaner := newOwnCleaner(t, pool, store, now)
	orphan := addOrphan(t, store, siteID, 2, old, old)
	for name, settings := range map[string]string{
		"zero days": `{"replay":{"retention_days":0}}`, "no number": `{"replay":{"retention_days":"x"}}`, "unknown field": `{"replay":{"keep":1}}`,
	} {
		mustExec(t, pool, `update sites set settings=$1::jsonb`, settings)
		wantNothingFound(t, cleaner, now)
		if _, ok := mustPeriods(t, cleaner)[siteID]; ok {
			t.Errorf("%s: the project has a period", name)
		}
	}
	mustExec(t, pool, `update sites set settings='{}', deleted_at=now()`)
	wantNothingFound(t, cleaner, now)
	mustExec(t, pool, `update sites set deleted_at=null`)
	none := 0
	cleaner.env.Retention = &none
	wantNothingFound(t, cleaner, now)
	assertBlobPresent(t, store, orphan)

	cleaner.env.Retention = nil // the default period, as for the retention
	lookTwice(t, cleaner, now)
	assertRetainedBlobMissing(t, store, orphan)
}

func mustPeriods(t *testing.T, cleaner *OrphanCleaner) map[int32]int {
	t.Helper()
	periods, err := cleaner.periods(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return periods
}

func TestOrphanCleanerStopsWhenItsTimeIsOver(t *testing.T) {
	ctx := context.Background()
	pool, store, siteID, now, old := newOrphanFixture(t)
	cleaner := newOwnCleaner(t, pool, store, now)
	cleaner.limit = 0
	keys := []string{addOrphan(t, store, siteID, 2, old, old), addOrphan(t, store, siteID, 3, old, old)}
	left := func() (count int) {
		for _, key := range keys {
			if file, err := store.Open(ctx, key); err == nil {
				_ = file.Close()
				count++
			}
		}
		return count
	}
	for want := 1; want >= 0; want-- { // each round deletes one file and asks for the next
		wantAgain(t, cleaner.Run(ctx, now))
		now = now.Add(orphanSecondLook)
		wantAgain(t, cleaner.Run(ctx, now))
		if got := left(); got != want {
			t.Fatalf("%d files left, want %d", got, want)
		}
	}
	wantNothingFound(t, cleaner, now)
}

func TestWithoutPath(t *testing.T) {
	const name = "replay/1/2026-10-01/123456.gz"
	for _, err := range []error{
		&fs.PathError{Op: "unlinkat", Path: name, Err: fs.ErrPermission},
		&url.Error{Op: "Delete", URL: "https://s3.test/" + name, Err: errors.New("closed by " + name)},
		&url.Error{Op: "Delete", URL: "https://s3.test/" + name, Err: context.DeadlineExceeded},
	} {
		if got := withoutPath(errors.Join(err)); got == nil || strings.Contains(got.Error(), "123456") {
			t.Errorf("withoutPath(%v) = %v", err, got)
		}
	}
	if err := withoutPath(&fs.PathError{Op: "open", Path: name, Err: fs.ErrPermission}); !errors.Is(err, fs.ErrPermission) {
		t.Errorf("the cause is lost: %v", err)
	}
}

// Nothing of the listing may stay behind when the walk ends early.
func TestS3WalkEndsItsListing(t *testing.T) {
	ctx := context.Background()
	server := newFakeS3(t)
	server.setPageSize(2)
	store, err := NewS3Store(S3Settings{
		Endpoint: server.URL(), Bucket: "replays", Region: "us-east-1", AccessKey: "test-access", SecretKey: "test-secret",
	}, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = store.Close(ctx) })
	for i := range int64(5) {
		if _, err := store.PutIfAbsent(ctx, SessionKey(1, time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC), i+1), strings.NewReader("x")); err != nil {
			t.Fatal(err)
		}
	}
	stop := errors.New("enough")
	if err := store.Walk(ctx, "replay/", func(BlobInfo) error { return stop }); !errors.Is(err, stop) {
		t.Fatalf("Walk() = %v", err)
	}
	listing := func() bool {
		stacks := make([]byte, 1<<20)
		return strings.Contains(string(stacks[:runtime.Stack(stacks, true)]), "(*Client).ListObjects")
	}
	for deadline := time.Now().Add(5 * time.Second); listing(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("the listing still runs after the walk")
		}
	}
}
