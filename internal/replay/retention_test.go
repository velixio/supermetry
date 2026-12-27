package replay

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/config"
	"supermetry/internal/db"
	"supermetry/internal/testpg"
)

func TestRetentionDeletesDaysOlderThanSiteSetting(t *testing.T) {
	pool, store, siteID, now := newRetentionFixture(t, 30, 1<<20)
	oldKey := addReplaySession(t, pool, store, siteID, 1, now.AddDate(0, 0, -31), 10, nil)
	keptKey := addReplaySession(t, pool, store, siteID, 2, now.AddDate(0, 0, -29), 10, nil)

	if err := RunRetention(context.Background(), pool, store, now); err != nil {
		t.Fatal(err)
	}
	assertRetainedBlobMissing(t, store, oldKey)
	assertBlobPresent(t, store, keptKey)
	assertReplaySessions(t, pool, siteID, []int64{2})
}

func TestQuotaDeletesOldestDaysFirst(t *testing.T) {
	pool, store, siteID, now := newRetentionFixture(t, 30, 25)
	oldestKey := addReplaySession(t, pool, store, siteID, 1, now.AddDate(0, 0, -3), 10, nil)
	middleKey := addReplaySession(t, pool, store, siteID, 2, now.AddDate(0, 0, -2), 10, nil)
	newestKey := addReplaySession(t, pool, store, siteID, 3, now.AddDate(0, 0, -1), 10, nil)

	if err := RunRetention(context.Background(), pool, store, now); err != nil {
		t.Fatal(err)
	}
	assertRetainedBlobMissing(t, store, oldestKey)
	assertBlobPresent(t, store, middleKey)
	assertBlobPresent(t, store, newestKey)
	assertReplaySessions(t, pool, siteID, []int64{2, 3})
}

func TestQuotaDeletesOldestSessionsWithinDay(t *testing.T) {
	pool, store, siteID, now := newRetentionFixture(t, 30, 15)
	day := now.AddDate(0, 0, -1)
	oldestKey := addReplaySession(t, pool, store, siteID, 1, day.Add(time.Hour), 10, nil)
	middleKey := addReplaySession(t, pool, store, siteID, 2, day.Add(2*time.Hour), 10, nil)
	newestKey := addReplaySession(t, pool, store, siteID, 3, day.Add(3*time.Hour), 10, nil)

	if err := RunRetention(context.Background(), pool, store, now); err != nil {
		t.Fatal(err)
	}
	assertRetainedBlobMissing(t, store, oldestKey)
	assertRetainedBlobMissing(t, store, middleKey)
	assertBlobPresent(t, store, newestKey)
	assertReplaySessions(t, pool, siteID, []int64{3})
}

func TestQuotaKeepsActiveSession(t *testing.T) {
	pool, store, siteID, now := newRetentionFixture(t, 30, 5)
	key := addReplaySession(t, pool, store, siteID, 1, now.Add(-10*time.Minute), 10, nil)

	if err := RunRetention(context.Background(), pool, store, now); err != nil {
		t.Fatal(err)
	}
	assertBlobPresent(t, store, key)
	assertReplaySessions(t, pool, siteID, []int64{1})
}

func TestRetentionEnvironmentOverridesSiteSetting(t *testing.T) {
	pool, store, siteID, now := newRetentionFixture(t, 90, 1<<20)
	key := addReplaySession(t, pool, store, siteID, 1, now.AddDate(0, 0, -31), 10, nil)
	days := 30

	if err := RunRetentionConfigured(context.Background(), pool, store, now, config.ReplayEnv{Retention: &days}); err != nil {
		t.Fatal(err)
	}
	assertRetainedBlobMissing(t, store, key)
	assertReplaySessions(t, pool, siteID, nil)
}

func TestRetentionRetriesProfileDelete(t *testing.T) {
	pool, store, siteID, now := newRetentionFixture(t, 30, 1<<20)
	deletedProfileID := int64(404)
	key := addReplaySession(t, pool, store, siteID, 1, now.AddDate(0, 0, -1), 10, &deletedProfileID)

	if err := RunRetention(context.Background(), pool, store, now); err != nil {
		t.Fatal(err)
	}
	assertRetainedBlobMissing(t, store, key)
	assertReplaySessions(t, pool, siteID, nil)
}

func TestRetentionGarbageCollectsOnlyUnreferencedCSS(t *testing.T) {
	pool, blobStore, siteID, now := newRetentionFixture(t, 30, 1<<20)
	store := blobStore.(*DiskStore)
	referencedCSS := []byte("body{color:green}")
	unreferencedCSS := []byte("body{color:red}")
	putCSSBlob(t, store, siteID, referencedCSS, now.AddDate(0, 0, -31))
	putCSSBlob(t, store, siteID, unreferencedCSS, now.AddDate(0, 0, -31))
	addReplaySessionBody(t, pool, store, siteID, 1, now.AddDate(0, 0, -1),
		`{"type":2,"data":{"node":{"attributes":{"_cssRef":"`+cssHash(referencedCSS)+`"}}}}`)

	if err := RunRetention(context.Background(), pool, store, now); err != nil {
		t.Fatal(err)
	}

	assertBlobPresent(t, store, CSSKey(siteID, cssHash(referencedCSS)))
	assertRetainedBlobMissing(t, store, CSSKey(siteID, cssHash(unreferencedCSS)))
}

func TestEraseSiteRemovesFilesAndRows(t *testing.T) {
	pool, store, siteID, now := newRetentionFixture(t, 30, 1<<20)
	firstKey := addReplaySession(t, pool, store, siteID, 1, now.AddDate(0, 0, -2), 10, nil)
	secondKey := addReplaySession(t, pool, store, siteID, 2, now.AddDate(0, 0, -1), 10, nil)

	if err := EraseSite(context.Background(), pool, store, siteID); err != nil {
		t.Fatal(err)
	}
	assertRetainedBlobMissing(t, store, firstKey)
	assertRetainedBlobMissing(t, store, secondKey)
	assertReplaySessions(t, pool, siteID, nil)
}

func TestEraseSessionsRemovesOnlyRequestedFilesAndRows(t *testing.T) {
	pool, store, siteID, now := newRetentionFixture(t, 30, 1<<20)
	deletedKey := addReplaySession(t, pool, store, siteID, 1, now.AddDate(0, 0, -1), 10, nil)
	keptKey := addReplaySession(t, pool, store, siteID, 2, now.AddDate(0, 0, -1), 10, nil)

	if err := EraseSessions(context.Background(), pool, store, siteID, []int64{1}); err != nil {
		t.Fatal(err)
	}
	assertRetainedBlobMissing(t, store, deletedKey)
	assertBlobPresent(t, store, keptKey)
	assertReplaySessions(t, pool, siteID, []int64{2})
}

func TestFailedBlobDeleteLeavesIndexRowForRetry(t *testing.T) {
	pool, store, siteID, now := newRetentionFixture(t, 30, 1<<20)
	addReplaySession(t, pool, store, siteID, 1, now.AddDate(0, 0, -31), 10, nil)
	wantErr := errors.New("delete unavailable")
	failing := &deleteFailureStore{BlobStore: store, err: wantErr}

	err := RunRetention(context.Background(), pool, failing, now)
	if !errors.Is(err, wantErr) {
		t.Fatalf("RunRetention() error = %v, want %v", err, wantErr)
	}
	assertReplaySessions(t, pool, siteID, []int64{1})
}

type deleteFailureStore struct {
	BlobStore
	err error
}

func (s *deleteFailureStore) DeletePrefix(context.Context, string) (int64, error) {
	return 0, s.err
}

func newRetentionFixture(t *testing.T, retentionDays int, quotaBytes int64) (*pgxpool.Pool, BlobStore, int32, time.Time) {
	t.Helper()
	pool, _ := testpg.New(t)
	ctx := context.Background()
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 10, 8, 12, 0, 0, 0, time.UTC)
	for _, statement := range []string{
		`create table replay_sessions_202609 partition of replay_sessions for values from ('2026-09-01') to ('2026-10-01')`,
		`create table replay_sessions_202610 partition of replay_sessions for values from ('2026-10-01') to ('2026-11-01')`,
	} {
		if _, err := pool.Exec(ctx, statement); err != nil {
			t.Fatal(err)
		}
	}
	var orgID int64
	if err := pool.QueryRow(ctx, `insert into orgs(name,slug) values ('Replay retention','replay-retention') returning id`).Scan(&orgID); err != nil {
		t.Fatal(err)
	}
	var siteID int32
	if err := pool.QueryRow(ctx, `
		insert into sites(org_id,public_id,name,timezone,retention_class,settings)
		values ($1,'replayretain','Replay retention','UTC',30,
		        jsonb_build_object('replay', jsonb_build_object('enabled',true,'retention_days',$2::int,'quota_bytes',$3::bigint)))
		returning id`, orgID, retentionDays, quotaBytes).Scan(&siteID); err != nil {
		t.Fatal(err)
	}
	store, err := NewDiskStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return pool, store, siteID, now
}

func addReplaySession(t *testing.T, pool *pgxpool.Pool, store BlobStore, siteID int32, sessionID int64, startedAt time.Time, size int, profileID *int64) string {
	t.Helper()
	day := time.Date(startedAt.Year(), startedAt.Month(), startedAt.Day(), 0, 0, 0, 0, time.UTC)
	key := SessionKey(siteID, day, sessionID)
	if _, err := store.Append(context.Background(), key, strings.NewReader(strings.Repeat("x", size))); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(context.Background(), `
		insert into replay_sessions(site_id,session_id,started_at,last_seen_at,day,bytes,pages,profile_id,blob_key)
		values ($1,$2,$3,$3,$4,$5,1,$6,$7)`, siteID, sessionID, startedAt, day, size, profileID, key); err != nil {
		t.Fatal(err)
	}
	return key
}

func addReplaySessionBody(t *testing.T, pool *pgxpool.Pool, store BlobStore, siteID int32, sessionID int64, startedAt time.Time, body string) string {
	t.Helper()
	compressed := gzipCSS(t, []byte(body))
	day := time.Date(startedAt.Year(), startedAt.Month(), startedAt.Day(), 0, 0, 0, 0, time.UTC)
	key := SessionKey(siteID, day, sessionID)
	if _, err := store.Append(context.Background(), key, strings.NewReader(string(compressed))); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(context.Background(), `
		insert into replay_sessions(site_id,session_id,started_at,last_seen_at,day,bytes,pages,blob_key)
		values ($1,$2,$3,$3,$4,$5,1,$6)`, siteID, sessionID, startedAt, day, len(compressed), key); err != nil {
		t.Fatal(err)
	}
	return key
}

func putCSSBlob(t *testing.T, store *DiskStore, siteID int32, css []byte, modified time.Time) {
	t.Helper()
	key := CSSKey(siteID, cssHash(css))
	if _, err := store.PutIfAbsent(context.Background(), key, strings.NewReader(string(gzipCSS(t, css)))); err != nil {
		t.Fatal(err)
	}
	name := filepath.Join(store.dir, filepath.FromSlash(key))
	if err := os.Chtimes(name, modified, modified); err != nil {
		t.Fatal(err)
	}
}

func assertReplaySessions(t *testing.T, pool *pgxpool.Pool, siteID int32, want []int64) {
	t.Helper()
	rows, err := pool.Query(context.Background(), `select session_id from replay_sessions where site_id=$1 order by started_at,session_id`, siteID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var got []int64
	for rows.Next() {
		var sessionID int64
		if err := rows.Scan(&sessionID); err != nil {
			t.Fatal(err)
		}
		got = append(got, sessionID)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(got) != len(want) {
		t.Fatalf("replay sessions = %v, want %v", got, want)
	}
	for index := range want {
		if got[index] != want[index] {
			t.Fatalf("replay sessions = %v, want %v", got, want)
		}
	}
}

func assertBlobPresent(t *testing.T, store BlobStore, key string) {
	t.Helper()
	reader, err := store.Open(context.Background(), key)
	if err != nil {
		t.Fatalf("Open(%q): %v", key, err)
	}
	if _, err := io.Copy(io.Discard, reader); err != nil {
		t.Fatal(err)
	}
	if err := reader.Close(); err != nil {
		t.Fatal(err)
	}
}

func assertRetainedBlobMissing(t *testing.T, store BlobStore, key string) {
	t.Helper()
	reader, err := store.Open(context.Background(), key)
	if err == nil {
		_ = reader.Close()
		t.Fatalf("Open(%q) succeeded, want missing blob", key)
	}
}

type failingDelete struct {
	BlobStore
	site string
}

func (s failingDelete) Delete(ctx context.Context, key string) (int64, error) {
	if strings.HasPrefix(key, s.site) {
		return 0, errors.New("no answer")
	}
	return s.BlobStore.Delete(ctx, key)
}

func (s failingDelete) DeletePrefix(ctx context.Context, prefix string) (int64, error) {
	if strings.HasPrefix(prefix, s.site) {
		return 0, errors.New("no answer")
	}
	return s.BlobStore.DeletePrefix(ctx, prefix)
}

func TestRetentionGoesOnAfterAProjectWithAnError(t *testing.T) {
	ctx := context.Background()
	pool, store, first, now := newRetentionFixture(t, 30, 1<<20)
	var second int32
	if err := pool.QueryRow(ctx, `
		insert into sites(org_id, public_id, name, timezone, retention_class, settings)
		select org_id, 'secondsite01', 'Second', timezone, retention_class, settings from sites where id = $1 returning id`, first).Scan(&second); err != nil {
		t.Fatal(err)
	}
	old := now.AddDate(0, 0, -31)
	kept := addReplaySession(t, pool, store, first, 1, old, 10, nil)
	deleted := addReplaySession(t, pool, store, second, 1, old, 10, nil)
	if err := RunRetention(ctx, pool, failingDelete{store, fmt.Sprintf("replay/%d/", first)}, now); err == nil || !strings.Contains(err.Error(), "no answer") {
		t.Fatalf("error = %v, want the one of the storage", err)
	}
	assertBlob(t, ctx, store, kept, strings.Repeat("x", 10))
	assertBlobMissing(t, ctx, store, deleted)
}

type quotaIndex struct{}

func (quotaIndex) Exec(context.Context, string, ...any) (pgconn.CommandTag, error) {
	return pgconn.CommandTag{}, nil
}

func TestQuotaAcrossMidnight(t *testing.T) {
	midnight := time.Date(2026, 10, 8, 0, 0, 0, 0, time.UTC)
	now := midnight.Add(10 * time.Minute)
	store, err := NewDiskStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	site := retentionSite{id: 1}
	site.settings.QuotaBytes.V = 5
	rows := []retainedReplay{
		{sessionID: 1, day: midnight.AddDate(0, 0, -1), lastSeen: now.Add(-30 * time.Minute), bytes: 10, blobKey: "idle"},
		{sessionID: 2, day: midnight.AddDate(0, 0, -1), lastSeen: now, bytes: 10, blobKey: "active"},
		{sessionID: 3, day: midnight, lastSeen: now, bytes: 10, blobKey: "new"},
	}
	var logs bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logs, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	kept, err := applyQuota(t.Context(), quotaIndex{}, store, site, now, rows, 30)
	if err != nil {
		t.Fatal(err)
	}
	if len(kept) != 2 || kept[0].sessionID != 2 || kept[1].sessionID != 3 {
		t.Fatalf("kept %v, want both active recordings", kept)
	}
	if !strings.Contains(logs.String(), "only active recordings") || !strings.Contains(logs.String(), "bytes=20 quota_bytes=5") {
		t.Errorf("missing quota warning in %q", logs.String())
	}
}

func TestQuotaKeepsRecordingStartedYesterday(t *testing.T) {
	pool, store, siteID, noon := newRetentionFixture(t, 30, 5)
	midnight := noon.Add(-12 * time.Hour)
	now := midnight.Add(40 * time.Minute)
	active := addReplaySession(t, pool, store, siteID, 1, midnight.Add(-5*time.Minute), 10, nil)
	idle := addReplaySession(t, pool, store, siteID, 2, midnight.Add(time.Minute), 10, nil)
	newest := addReplaySession(t, pool, store, siteID, 3, now, 10, nil)
	if _, err := pool.Exec(t.Context(), "update replay_sessions set last_seen_at=$1 where session_id=1", now); err != nil {
		t.Fatal(err)
	}
	if err := RunRetention(t.Context(), pool, store, now); err != nil {
		t.Fatal(err)
	}
	assertReplaySessions(t, pool, siteID, []int64{1, 3})
	assertBlobPresent(t, store, active)
	assertBlobPresent(t, store, newest)
	assertRetainedBlobMissing(t, store, idle)
}

func TestQuotaStopsWithinMixedDay(t *testing.T) {
	now := time.Date(2026, 10, 8, 0, 10, 0, 0, time.UTC)
	day := now.AddDate(0, 0, -1)
	store, err := NewDiskStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	site := retentionSite{id: 1}
	site.settings.QuotaBytes.V = 40
	rows := []retainedReplay{
		{sessionID: 1, day: day, lastSeen: day, bytes: 10, blobKey: "shared"},
		{sessionID: 2, day: day, lastSeen: day, bytes: 10, blobKey: "first"},
		{sessionID: 3, day: day, lastSeen: day, bytes: 10, blobKey: "second"},
		{sessionID: 1, day: day, lastSeen: now, bytes: 10, blobKey: "shared"},
		{sessionID: 4, day: now, lastSeen: now, bytes: 10, blobKey: "new"},
	}
	for _, key := range []string{"shared", "first", "second", "new"} {
		if _, err := store.Append(t.Context(), key, strings.NewReader("part")); err != nil {
			t.Fatal(err)
		}
	}
	kept, err := applyQuota(t.Context(), quotaIndex{}, store, site, now, rows, 50)
	if err != nil {
		t.Fatal(err)
	}
	if len(kept) != 4 || kept[0].sessionID != 1 || kept[1].sessionID != 3 || kept[2].sessionID != 1 || kept[3].sessionID != 4 {
		t.Fatalf("kept %v, want only the oldest idle recording removed", kept)
	}
	assertRetainedBlobMissing(t, store, "first")
	for _, key := range []string{"shared", "second", "new"} {
		assertBlobPresent(t, store, key)
	}
}
