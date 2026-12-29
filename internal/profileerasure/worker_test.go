package profileerasure

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	openapi_types "github.com/oapi-codegen/runtime/types"

	"supermetry/internal/api"
	"supermetry/internal/db"
	"supermetry/internal/dict"
	platformstore "supermetry/internal/platform/store"
	"supermetry/internal/privacy"
	"supermetry/internal/query"
	"supermetry/internal/replay"
	"supermetry/internal/shownerror"
	"supermetry/internal/sites"
	"supermetry/internal/testpg"
)

type fakeWorkerClock struct{ now time.Time }

func (c fakeWorkerClock) Now() time.Time { return c.now }

type workerRegistry struct{ site sites.Site }

func (r workerRegistry) ByPublicID(id string) (sites.Site, bool) {
	return r.site, id == r.site.PublicID
}
func (r workerRegistry) Site(id int32) (sites.Site, bool) { return r.site, id == r.site.ID }
func (r workerRegistry) All() []sites.Site                { return []sites.Site{r.site} }

type failingBlobStore struct {
	replay.BlobStore
	fail error
	only string // fail for this key only, if set
}

func (s *failingBlobStore) Delete(ctx context.Context, key string) (int64, error) {
	if s.fail != nil && (s.only == "" || s.only == key) {
		err := s.fail
		s.fail = nil
		return 0, err
	}
	return s.BlobStore.Delete(ctx, key)
}

func TestWorkerDeletesRowsSettlesLateWritesAndFinishes(t *testing.T) {
	fixture := newWorkerFixture(t)
	ctx := context.Background()
	worker := NewWorker(fixture.pool, fixture.store, fixture.blobs, fakeWorkerClock{now: fixture.now})

	if err := worker.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	request, err := fixture.store.Get(ctx, fixture.request.ID)
	if err != nil {
		t.Fatal(err)
	}
	if request.Status != StatusSettling || request.SettleAfter == nil || !request.SettleAfter.Equal(fixture.now.Add(2*time.Minute)) {
		t.Fatalf("first pass request=%+v last_error=%v", request, errorText(request.LastError))
	}
	assertErasedCounts(t, fixture.pool, fixture.siteID, fixture.profileID, 0, 0, 0, 0, 0, 0)
	if reader, err := fixture.blobs.Open(ctx, fixture.blobKey); err == nil {
		_ = reader.Close()
		t.Fatal("first pass left replay blob")
	}

	// A write already accepted before the tombstone can arrive after the first
	// pass may have had its profile link stripped by the writer guard. The
	// settling pass must still remove it and its session from the durable key.
	if _, err := fixture.pool.Exec(ctx, `
		insert into events(site_id,retention_class,local_day,ts,visitor_id,session_id,kind,profile_id)
		values ($1,30,$2,$3,10,100,1,null)`, fixture.siteID, fixture.now, fixture.now); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.pool.Exec(ctx, `
		insert into sessions(site_id,retention_class,session_id,visitor_id,start,last,local_day)
		values ($1,30,100,10,$3,$3,$2)`, fixture.siteID, fixture.now, fixture.now); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.pool.Exec(ctx, `update profile_erasure_requests set settle_after=now()-interval '1 second' where id=$1`, fixture.request.ID); err != nil {
		t.Fatal(err)
	}
	if err := worker.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	request, err = fixture.store.Get(ctx, fixture.request.ID)
	if err != nil {
		t.Fatal(err)
	}
	if request.Status != StatusDone || request.CompletedAt == nil {
		t.Fatalf("settle request=%+v", request)
	}
	assertErasedCounts(t, fixture.pool, fixture.siteID, fixture.profileID, 0, 0, 0, 0, 0, 0)
	var audits int
	if err := fixture.pool.QueryRow(ctx, `select count(*) from audit_log where action='profile.erased' and target_id=$1`, fixture.profileID).Scan(&audits); err != nil {
		t.Fatal(err)
	}
	if audits != 1 {
		t.Fatalf("profile.erased audits=%d, want 1", audits)
	}
	if err := worker.RunOnce(ctx); err != nil {
		t.Fatalf("idempotent completed run: %v", err)
	}
}

func TestWorkerRebuildsClosedDayAndInvalidatesCachedQuery(t *testing.T) {
	fixture := newWorkerFixture(t)
	ctx := context.Background()
	day := fixture.now.UTC().Truncate(24 * time.Hour)
	for _, statement := range []string{
		`update sites set created_at=$2 where id=$1`,
		`insert into day_close(site_id,day,status,version,rows) values ($1,$2,'done',1,1)`,
		`insert into rollup_day(site_id,day,visitors,visits,pageviews,bounces,duration_ms,engagement_ms,scroll_sum,scroll_n)
		 values ($1,$2,1,1,1,0,0,0,0,0)`,
	} {
		if _, err := fixture.pool.Exec(ctx, statement, fixture.siteID, day); err != nil {
			t.Fatal(err)
		}
	}
	dictionary := dict.New(fixture.pool)
	if err := dictionary.Load(ctx); err != nil {
		t.Fatal(err)
	}
	reg := workerRegistry{site: sites.Site{ID: fixture.siteID, PublicID: "erasure-cache", TZ: time.UTC, Retention: db.Ret30, ProfilesEnabled: true}}
	engine := query.NewEngine(fixture.pool, dictionary, reg)
	engine.SetTrackingMode(privacy.Identified)
	engine.SetCache(query.NewCache(16))
	engine.SetClock(func() time.Time { return fixture.now.AddDate(0, 0, 1) })
	dateRange := api.DateRange{
		From: openapi_types.Date{Time: day},
		To:   openapi_types.Date{Time: day},
	}
	request := api.QueryRequest{SiteId: fixture.siteID, DateRange: &dateRange, Metrics: []api.Metric{api.Visitors, api.Visits, api.Pageviews}}
	queryTotals := func() api.QueryResponse {
		t.Helper()
		response, err := engine.Query(ctx, request)
		if err != nil {
			t.Fatal(err)
		}
		return response
	}
	if first := queryTotals(); first.Meta.Cached || first.Totals["pageviews"] != 1 {
		t.Fatalf("first query = %+v, want uncached pageview", first)
	}
	if cached := queryTotals(); !cached.Meta.Cached || cached.Totals["pageviews"] != 1 {
		t.Fatalf("cached query = %+v, want cached pageview", cached)
	}

	// Events selects sessions_closed even before the rollups are rebuilt.
	period := api.N30d
	live := api.QueryRequest{SiteId: fixture.siteID, Period: &period, Metrics: []api.Metric{api.Events, api.Visits, api.Pageviews}}
	checkLive := func(want float64) {
		t.Helper()
		got, err := engine.Query(ctx, live)
		if err != nil {
			t.Fatal(err)
		}
		if got.Totals["visits"] != want || got.Totals["pageviews"] != want {
			t.Fatalf("live totals %v, want %v visits and pageviews", got.Totals, want)
		}
	}
	checkLive(1)
	worker := NewWorker(fixture.pool, fixture.store, fixture.blobs, fakeWorkerClock{now: fixture.now}, engine.InvalidateSite)
	if err := worker.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	checkLive(0) // first pass committed, still settling
	if _, err := fixture.pool.Exec(ctx, `update profile_erasure_requests set settle_after=now()-interval '1 second' where id=$1`, fixture.request.ID); err != nil {
		t.Fatal(err)
	}
	if err := worker.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	finished, err := fixture.store.Get(ctx, fixture.request.ID)
	if err != nil {
		t.Fatal(err)
	}
	if finished.Status != StatusDone {
		t.Fatalf("finished request = %+v last_error=%v", finished, errorText(finished.LastError))
	}

	after := queryTotals()
	if after.Meta.Cached || after.Totals["pageviews"] != 0 || after.Totals["visits"] != 0 || after.Totals["visitors"] != 0 {
		t.Fatalf("query after erasure = %+v, want uncached zero totals", after)
	}
	var dirty int
	if err := fixture.pool.QueryRow(ctx, `select count(*) from dirty_day where site_id=$1 and day=$2`, fixture.siteID, day).Scan(&dirty); err != nil {
		t.Fatal(err)
	}
	if dirty != 0 {
		t.Fatalf("dirty rows after rebuild = %d, want 0", dirty)
	}
	if err := worker.RunOnce(ctx); err != nil {
		t.Fatalf("idempotent rerun: %v", err)
	}
}

// A day with final totals keeps them, also when visits of the profile are still there.
func TestWorkerLeavesFinalTotals(t *testing.T) {
	fixture := newWorkerFixture(t)
	ctx := context.Background()
	day := fixture.now.UTC().Truncate(24 * time.Hour)
	for _, statement := range []string{
		`insert into day_close(site_id,day,status,version,detail_removed_at) values ($1,$2,'done',3,now())`,
		`insert into rollup_day(site_id,day,visitors,visits,pageviews,bounces,duration_ms,engagement_ms,scroll_sum,scroll_n)
		 values ($1,$2,50,60,70,0,0,0,0,0)`,
		`insert into detail_totals_day select $1,$2::date-n,'event','','name of day '||n,false,null,1,1,1,0,0,0,0,0,0,0,1,0,0,0 from generate_series(0,1) n`,
	} {
		if _, err := fixture.pool.Exec(ctx, statement, fixture.siteID, day); err != nil {
			t.Fatal(err)
		}
	}
	// The worker does not even ask for the day to be closed again. This trigger runs before
	// the one of the database that would skip it, and closing would skip it too.
	if _, err := fixture.pool.Exec(ctx, `create table asked(day date);
		create function note_asked() returns trigger language plpgsql as $$ begin insert into asked values (new.day); return new; end $$;
		create trigger a_note_asked before insert on dirty_day for each row execute function note_asked()`); err != nil {
		t.Fatal(err)
	}
	worker := NewWorker(fixture.pool, fixture.store, fixture.blobs, fakeWorkerClock{now: fixture.now}, nil)
	for range 2 {
		if err := worker.RunOnce(ctx); err != nil {
			t.Fatal(err)
		}
		if _, err := fixture.pool.Exec(ctx, `update profile_erasure_requests set settle_after=now()-interval '1 second' where id=$1 and status='settling'`, fixture.request.ID); err != nil {
			t.Fatal(err)
		}
	}
	finished, err := fixture.store.Get(ctx, fixture.request.ID)
	if err != nil || finished.Status != StatusDone {
		t.Fatalf("request %+v, %v", finished, err)
	}
	var visits, version, again, sessions int
	if err := fixture.pool.QueryRow(ctx, `select (select sum(visits) from rollup_day),(select version from day_close),(select count(*) from dirty_day)+(select count(*) from asked),(select count(*) from sessions_closed where profile_id=$1)`, fixture.request.ProfileID).Scan(&visits, &version, &again, &sessions); err != nil {
		t.Fatal(err)
	}
	if visits != 60 || version != 3 || again != 0 || sessions != 0 {
		t.Errorf("%d visits in version %d, %d days to close again, %d closed visits of the profile; want 60, 3, 0, 0", visits, version, again, sessions)
	}
	// Totals that were written for a day that is not marked can have names from the erased visits.
	var names string
	if err := fixture.pool.QueryRow(ctx, `select coalesce(string_agg(key,','),'') from detail_totals_day`).Scan(&names); err != nil || names != "name of day 0" {
		t.Errorf("stored names %q, %v; want those of the marked day", names, err)
	}
}

func TestWorkerCommitsEachDeletionBatch(t *testing.T) {
	fixture := newWorkerFixture(t)
	ctx := context.Background()
	if _, err := fixture.pool.Exec(ctx, `
		create table profile_erasure_delete_txids (txid bigint not null);
		create function record_profile_erasure_delete_txid() returns trigger language plpgsql as $$
		begin
			insert into profile_erasure_delete_txids values (txid_current());
			return old;
		end
		$$;
		create trigger profile_erasure_delete_txid after delete on events
		for each row execute function record_profile_erasure_delete_txid()`); err != nil {
		t.Fatal(err)
	}
	worker := NewWorker(fixture.pool, fixture.store, fixture.blobs, fakeWorkerClock{now: fixture.now})
	worker.batchSize = 1

	if err := worker.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	var rows, transactions int
	if err := fixture.pool.QueryRow(ctx, `
		select count(*),count(distinct txid) from profile_erasure_delete_txids`).Scan(&rows, &transactions); err != nil {
		t.Fatal(err)
	}
	if rows != 2 || transactions != 2 {
		t.Fatalf("event deletion batches used rows=%d transactions=%d, want 2 rows across 2 transactions", rows, transactions)
	}
}

func TestWorkerCapturesKeysFromTheDeletedEventBatch(t *testing.T) {
	fixture := newWorkerFixture(t)
	ctx := context.Background()
	for _, table := range []string{"replay_sessions", "verified_page_sessions", "custom_closed", "sessions_closed", "sessions", "events"} {
		if _, err := fixture.pool.Exec(ctx, "delete from "+table); err != nil {
			t.Fatal(err)
		}
	}
	// Force the profile lookup to use its timestamp-ordered index while the
	// old OR-based delete uses heap order. Separate LIMIT scans then select
	// different rows; an atomic doomed CTE cannot.
	connections := make([]*pgxpool.Conn, 0, fixture.pool.Config().MaxConns)
	for range fixture.pool.Config().MaxConns {
		conn, err := fixture.pool.Acquire(ctx)
		if err != nil {
			t.Fatal(err)
		}
		connections = append(connections, conn)
		if _, err := conn.Exec(ctx, "set enable_seqscan=off"); err != nil {
			t.Fatal(err)
		}
	}
	for _, conn := range connections {
		conn.Release()
	}
	if _, err := fixture.pool.Exec(ctx, `
		insert into events(site_id,retention_class,local_day,ts,visitor_id,session_id,kind,profile_id)
		values ($1,30,$2,$3,20,200,1,$5),
		       ($1,30,$2,$4,30,300,1,$5)`,
		fixture.siteID, fixture.now, fixture.now.Add(-time.Minute), fixture.now, fixture.profileID); err != nil {
		t.Fatal(err)
	}
	worker := NewWorker(fixture.pool, fixture.store, fixture.blobs, fakeWorkerClock{now: fixture.now})
	worker.batchSize = 1
	if err := worker.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.pool.Exec(ctx, `
		insert into events(site_id,retention_class,local_day,ts,visitor_id,session_id,kind,profile_id)
		values ($1,30,$2,$3,20,200,1,null)`, fixture.siteID, fixture.now, fixture.now.Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.pool.Exec(ctx, `
		update profile_erasure_requests set settle_after=now()-interval '1 second' where id=$1`, fixture.request.ID); err != nil {
		t.Fatal(err)
	}
	if err := worker.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	var lateEvents int
	if err := fixture.pool.QueryRow(ctx, `select count(*) from events where site_id=$1 and session_id=200`, fixture.siteID).Scan(&lateEvents); err != nil {
		t.Fatal(err)
	}
	if lateEvents != 0 {
		t.Fatalf("late anonymous events for the second-batch session = %d, want 0", lateEvents)
	}
}

func TestProfileEventBatchUsesProfileIndex(t *testing.T) {
	fixture := newWorkerFixture(t)
	ctx := context.Background()
	conn, err := fixture.pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	if _, err := conn.Exec(ctx, "set enable_seqscan=off"); err != nil {
		t.Fatal(err)
	}
	rows, err := conn.Query(ctx, `
		explain (costs off)
		select tableoid,ctid,session_id,visitor_id,coalesce(local_day,(ts at time zone 'UTC')::date),ts
		from events where site_id=$1 and profile_id=$2 limit 10000`, fixture.siteID, fixture.profileID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var plan strings.Builder
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			t.Fatal(err)
		}
		plan.WriteString(line)
		plan.WriteByte('\n')
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if got := plan.String(); !strings.Contains(got, "Index") || !strings.Contains(got, "profile") {
		t.Fatalf("profile event lookup did not use its profile index:\n%s", got)
	}
}

func TestWorkerRecordsSessionKeyWhenLocalDayIsNull(t *testing.T) {
	fixture := newWorkerFixture(t)
	ctx := context.Background()
	if _, err := fixture.pool.Exec(ctx, `delete from events where site_id=$1`, fixture.siteID); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.pool.Exec(ctx, `
		insert into events(site_id,retention_class,local_day,ts,visitor_id,session_id,kind,profile_id)
		values ($1,30,null,$2,40,400,1,$3)`, fixture.siteID, fixture.now, fixture.profileID); err != nil {
		t.Fatal(err)
	}
	worker := NewWorker(fixture.pool, fixture.store, fixture.blobs, fakeWorkerClock{now: fixture.now})
	if err := worker.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	var localDay time.Time
	if err := fixture.pool.QueryRow(ctx, `
		select local_day from profile_erasure_sessions where request_id=$1 and session_id=400`, fixture.request.ID).Scan(&localDay); err != nil {
		t.Fatal(err)
	}
	if want := fixture.now.UTC().Truncate(24 * time.Hour); !localDay.Equal(want) {
		t.Fatalf("fallback local day = %s, want %s", localDay, want)
	}
}

func TestWorkerRetriesBlobDeletionWithoutLosingWork(t *testing.T) {
	fixture := newWorkerFixture(t)
	ctx := context.Background()
	fault := &failingBlobStore{BlobStore: fixture.blobs, fail: errors.New("blob storage unavailable")}
	var log bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&log, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	worker := NewWorker(fixture.pool, fixture.store, fault, fakeWorkerClock{now: fixture.now})

	if err := worker.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	request, err := fixture.store.Get(ctx, fixture.request.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(log.String(), "delete replay blob: unknown error") {
		t.Fatalf("log = %q, want the cause", log.String())
	}
	if request.Status != StatusPending || request.Attempts != 1 || errorText(request.LastError) != shownerror.Text {
		t.Fatalf("failed request=%+v last_error=%v", request, errorText(request.LastError))
	}
	pending, err := fixture.store.PendingBlobs(ctx, request.ID, time.Now().Add(time.Minute), 10)
	if err != nil || len(pending) != 1 || pending[0].BlobKey != fixture.blobKey {
		t.Fatalf("pending blobs=%+v err=%v", pending, err)
	}
	reader, err := fixture.blobs.Open(ctx, fixture.blobKey)
	if err != nil {
		t.Fatalf("failed delete lost blob: %v", err)
	}
	_ = reader.Close()

	if _, err := fixture.pool.Exec(ctx, `update profile_erasure_requests set settle_after=now()-interval '1 second' where id=$1`, request.ID); err != nil {
		t.Fatal(err)
	}
	if err := worker.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	request, err = fixture.store.Get(ctx, request.ID)
	if err != nil {
		t.Fatal(err)
	}
	if request.Status != StatusSettling {
		t.Fatalf("retried request=%+v", request)
	}
	pending, err = fixture.store.PendingBlobs(ctx, request.ID, time.Now().Add(time.Minute), 10)
	if err != nil || len(pending) != 0 {
		t.Fatalf("pending after retry=%+v err=%v", pending, err)
	}
}

// An upload that was under way in the first pass can write the same recording
// again. The settling pass deletes it once more, and its key stays for the later looks.
func TestWorkerDeletesARecordingWrittenAgain(t *testing.T) {
	f := newWorkerFixture(t)
	ctx := context.Background()
	fault := &failingBlobStore{BlobStore: f.blobs}
	worker := NewWorker(f.pool, f.store, fault, fakeWorkerClock{now: f.now})
	run := func(want Status, wantKeys int) {
		t.Helper()
		if _, err := f.pool.Exec(ctx, `update profile_erasure_requests set settle_after=null,updated_at=now()-interval '1 hour'`); err != nil {
			t.Fatal(err)
		}
		if err := worker.RunOnce(ctx); err != nil {
			t.Fatal(err)
		}
		got, err := f.store.Get(ctx, f.request.ID)
		if err != nil || got.Status != want {
			t.Fatalf("request = %+v (%s) %v, want %s", got, errorText(got.LastError), err, want)
		}
		var keys int
		if err := f.pool.QueryRow(ctx, `select count(*) from profile_erasure_blobs`).Scan(&keys); err != nil || keys != wantKeys {
			t.Fatalf("%d recording keys %v, want %d", keys, err, wantKeys)
		}
	}
	run(StatusSettling, 1)
	if _, err := f.blobs.Append(ctx, f.blobKey, strings.NewReader("late")); err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(ctx, `insert into replay_sessions(site_id,session_id,started_at,last_seen_at,day,bytes,pages,blob_key)
		values ($1,100,$2::timestamptz,$2::timestamptz,$2::date,4,1,$3)`, f.siteID, f.now, f.blobKey); err != nil {
		t.Fatal(err)
	}
	// A failed attempt keeps the key, and the next one finds the recording by it.
	fault.fail = errors.New("blob storage unavailable")
	run(StatusPending, 1)
	run(StatusSettling, 1)
	run(StatusDone, 1)
	if reader, err := f.blobs.Open(ctx, f.blobKey); err == nil {
		_ = reader.Close()
		t.Error("the recording is still there")
	}
}

// While the recordings move to another storage, an erasure is not done before both
// storages were cleaned.
func TestWorkerErasesInTheOldStorageToo(t *testing.T) {
	fixture := newWorkerFixture(t)
	ctx := context.Background()
	old, err := replay.NewDiskStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	notMounted, err := replay.NewDiskStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for key, text := range map[string]string{fixture.blobKey: "old", "storage-move/marker": "old", "supermetry-installation.txt": "own-id"} {
		if _, err := old.PutIfAbsent(ctx, key, strings.NewReader(text)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := fixture.pool.Exec(ctx, `update instance_settings set settings=settings || '{"replay_storage_owner": {"id":"own-id"}, "replay_migration": {"id":"marker","started":true}}'`); err != nil {
		t.Fatal(err)
	}
	run := func(from replay.BlobStore) Request {
		t.Helper()
		blobs := replay.NewMovingStore(fixture.pool, &replay.MoveRequest{}, fixture.blobs, func() (replay.BlobStore, error) { return from, nil })
		if err := NewWorker(fixture.pool, fixture.store, blobs, fakeWorkerClock{now: fixture.now}).RunOnce(ctx); err != nil {
			t.Fatal(err)
		}
		request, err := fixture.store.Get(ctx, fixture.request.ID)
		if err != nil {
			t.Fatal(err)
		}
		return request
	}
	if request := run(notMounted); request.Status != StatusPending || !strings.Contains(errorText(request.LastError), replay.OldStorageFailure) {
		t.Fatalf("request=%+v last_error=%v, want one that says why", request, errorText(request.LastError))
	}
	if _, err := fixture.pool.Exec(ctx, `update profile_erasure_requests set settle_after=now()-interval '1 second'`); err != nil {
		t.Fatal(err)
	}
	if request := run(old); request.Status != StatusSettling {
		t.Fatalf("request=%+v last_error=%v, want settling", request, errorText(request.LastError))
	}
	for name, store := range map[string]replay.BlobStore{"old": old, "new": fixture.blobs} {
		if _, err := store.Open(ctx, fixture.blobKey); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("the recording in the %s storage: %v", name, err)
		}
	}
}

// An erasure that waits for the old storage goes on right after the end of its use.
func TestWorkerGoesOnWithoutTheOldStorage(t *testing.T) {
	fixture := newWorkerFixture(t)
	ctx := context.Background()
	gone, err := replay.NewDiskStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	var raw []byte
	if err := fixture.pool.QueryRow(ctx, `
		update instance_settings set settings=jsonb_set(settings, '{replay_migration}',
			'{"from":{"backend":"disk","dir":"/a"},"to":{"backend":"disk","dir":"/b"},"id":"marker","started":true}')
		returning settings->'replay_migration'`).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	move, err := replay.OpenMoveRequest(nil, raw)
	if err != nil {
		t.Fatal(err)
	}
	blobs := replay.NewMovingStore(fixture.pool, move, fixture.blobs, func() (replay.BlobStore, error) { return gone, nil })
	run := func(want Status) Request {
		t.Helper()
		if err := NewWorker(fixture.pool, fixture.store, blobs, fakeWorkerClock{now: fixture.now}).RunOnce(ctx); err != nil {
			t.Fatal(err)
		}
		request, err := fixture.store.Get(ctx, fixture.request.ID)
		if err != nil || request.Status != want {
			t.Fatalf("request=%+v last_error=%v, %v; want %s", request, errorText(request.LastError), err, want)
		}
		return request
	}
	run(StatusPending) // deletes the rows, and progress starts the count of the attempts again
	if _, err := fixture.pool.Exec(ctx, `update profile_erasure_requests set attempts=$1, settle_after=null`, maxAttempts-1); err != nil {
		t.Fatal(err)
	}
	if text := errorText(run(StatusPending).LastError); !strings.Contains(text, "Stop using the old storage") {
		t.Fatalf("last error %q, want one with the way out", text)
	}
	if err := platformstore.StopOldReplayStorage(ctx, &platformstore.Store{Pool: fixture.pool}, 0, replay.OldStorageFailure, func(platformstore.ReplayStorageState) ([]byte, map[string]any, error) {
		return nil, map[string]any{}, nil
	}); err != nil {
		t.Fatal(err)
	}
	run(StatusSettling)
	if _, err := fixture.blobs.Open(ctx, fixture.blobKey); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the recording: %v", err)
	}
}

// However long the storage is away, the request goes on trying, and is done once it is back.
func TestWorkerWaitsForTheStorage(t *testing.T) {
	f := newWorkerFixture(t)
	ctx := context.Background()
	fault := &failingBlobStore{BlobStore: f.blobs}
	worker := NewWorker(f.pool, f.store, fault, fakeWorkerClock{now: f.now})
	run := func(want Status) (got Request) {
		t.Helper()
		if _, err := f.pool.Exec(ctx, `update profile_erasure_requests set settle_after=null,updated_at=now()-interval '1 hour'`); err != nil {
			t.Fatal(err)
		}
		if err := worker.RunOnce(ctx); err != nil {
			t.Fatal(err)
		}
		got, err := f.store.Get(ctx, f.request.ID)
		if err != nil || got.Status != want {
			t.Fatalf("request=%+v last_error=%v, %v; want %s", got, errorText(got.LastError), err, want)
		}
		return got
	}
	var last Request
	for range 2 * maxAttempts {
		fault.fail = errors.New("no answer")
		last = run(StatusPending)
		if errorText(last.LastError) == "" || last.SettleAfter == nil {
			t.Fatalf("request=%+v, want one with an error and the time of the next attempt", last)
		}
	}
	if pause := last.SettleAfter.Sub(last.UpdatedAt); pause != time.Hour || last.Attempts != waitingAttempts {
		t.Errorf("the next attempt is after %s, and %d are counted; want an hour and %d", pause, last.Attempts, waitingAttempts)
	}
	// The waiting has not used up the attempts for other errors.
	if err := f.store.MarkFailure(ctx, f.request.ID, errors.New("another error")); err != nil {
		t.Fatal(err)
	}
	fault.fail = nil
	run(StatusSettling)
	run(StatusDone)
	if _, err := f.blobs.Open(ctx, f.blobKey); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the recording: %v", err)
	}
}

func TestWorkerRecoversStaleRunningClaim(t *testing.T) {
	fixture := newWorkerFixture(t)
	ctx := context.Background()
	claimed, err := fixture.store.Claim(ctx, 1)
	if err != nil || len(claimed) != 1 {
		t.Fatalf("initial claim=%+v err=%v", claimed, err)
	}
	if _, err := fixture.pool.Exec(ctx, `update profile_erasure_requests set updated_at=now()-interval '11 minutes' where id=$1`, fixture.request.ID); err != nil {
		t.Fatal(err)
	}
	restarted := NewWorker(fixture.pool, fixture.store, fixture.blobs, fakeWorkerClock{now: fixture.now})
	if err := restarted.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	request, err := fixture.store.Get(ctx, fixture.request.ID)
	if err != nil || request.Status != StatusSettling || request.Attempts != 0 {
		t.Fatalf("recovered request=%+v last_error=%v err=%v", request, errorText(request.LastError), err)
	}
}

func TestWorkerContinuesWhenRecordingFailureFails(t *testing.T) {
	fixture := newWorkerFixture(t)
	ctx := context.Background()
	var secondProfileID int64
	if err := fixture.pool.QueryRow(ctx, `
		insert into profiles(site_id,external_id,first_seen_at,last_seen_at)
		values ($1,'customer-2',$2,$2) returning id`, fixture.siteID, fixture.now).Scan(&secondProfileID); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.pool.Exec(ctx, `
		insert into events(site_id,retention_class,local_day,ts,visitor_id,session_id,kind,profile_id)
		values ($1,30,$2,$3,20,200,1,$4)`, fixture.siteID, fixture.now, fixture.now, secondProfileID); err != nil {
		t.Fatal(err)
	}
	var second Request
	if err := pgx.BeginFunc(ctx, fixture.pool, func(tx pgx.Tx) error {
		var err error
		second, err = fixture.store.CreateOrGetTx(ctx, tx, fixture.siteID, secondProfileID, "customer-2", fixture.request.RequestedBy)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.pool.Exec(ctx, fmt.Sprintf(`
		create function reject_first_erasure_failure() returns trigger language plpgsql as $$
		begin
			if old.id = %d and new.attempts > old.attempts then
				raise exception 'cannot record failure';
			end if;
			return new;
		end
		$$;
		create trigger reject_first_erasure_failure before update on profile_erasure_requests
		for each row execute function reject_first_erasure_failure()`, fixture.request.ID)); err != nil {
		t.Fatal(err)
	}
	fault := &failingBlobStore{BlobStore: fixture.blobs, fail: errors.New("blob storage unavailable")}
	worker := NewWorker(fixture.pool, fixture.store, fault, fakeWorkerClock{now: fixture.now})

	if err := worker.RunOnce(ctx); err != nil {
		t.Fatalf("RunOnce abandoned later claims: %v", err)
	}
	got, err := fixture.store.Get(ctx, second.ID)
	if err != nil || got.Status != StatusSettling {
		t.Fatalf("second request = %+v, err=%v; want settling", got, err)
	}
}

func TestWorkerContinuesWhenReloadingFailureFails(t *testing.T) {
	fixture := newWorkerFixture(t)
	ctx := context.Background()
	var secondProfileID int64
	if err := fixture.pool.QueryRow(ctx, `
		insert into profiles(site_id,external_id,first_seen_at,last_seen_at)
		values ($1,'customer-reload-2',$2,$2) returning id`, fixture.siteID, fixture.now).Scan(&secondProfileID); err != nil {
		t.Fatal(err)
	}
	var second Request
	if err := pgx.BeginFunc(ctx, fixture.pool, func(tx pgx.Tx) error {
		var err error
		second, err = fixture.store.CreateOrGetTx(ctx, tx, fixture.siteID, secondProfileID, "customer-reload-2", fixture.request.RequestedBy)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.pool.Exec(ctx, fmt.Sprintf(`
		create function remove_first_erasure_after_failure() returns trigger language plpgsql as $$
		begin
			if new.id = %d and new.attempts > old.attempts then
				delete from profile_erasure_requests where id=new.id;
			end if;
			return null;
		end
		$$;
		create trigger remove_first_erasure_after_failure after update on profile_erasure_requests
		for each row execute function remove_first_erasure_after_failure()`, fixture.request.ID)); err != nil {
		t.Fatal(err)
	}
	fault := &failingBlobStore{BlobStore: fixture.blobs, fail: errors.New("blob storage unavailable")}
	worker := NewWorker(fixture.pool, fixture.store, fault, fakeWorkerClock{now: fixture.now})
	if err := worker.RunOnce(ctx); err != nil {
		t.Fatalf("RunOnce abandoned later claims: %v", err)
	}
	got, err := fixture.store.Get(ctx, second.ID)
	if err != nil || got.Status != StatusSettling {
		t.Fatalf("second request = %+v, err=%v; want settling", got, err)
	}
}

func TestWorkerContinuesWhenFailureAuditFails(t *testing.T) {
	fixture := newWorkerFixture(t)
	ctx := context.Background()
	var secondProfileID int64
	if err := fixture.pool.QueryRow(ctx, `
		insert into profiles(site_id,external_id,first_seen_at,last_seen_at)
		values ($1,'customer-audit-2',$2,$2) returning id`, fixture.siteID, fixture.now).Scan(&secondProfileID); err != nil {
		t.Fatal(err)
	}
	var second Request
	if err := pgx.BeginFunc(ctx, fixture.pool, func(tx pgx.Tx) error {
		var err error
		second, err = fixture.store.CreateOrGetTx(ctx, tx, fixture.siteID, secondProfileID, "customer-audit-2", fixture.request.RequestedBy)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	fixture.leaveOneAttemptAndOneFile(t)
	if _, err := fixture.pool.Exec(ctx, fmt.Sprintf(`
		create function reject_first_erasure_audit() returns trigger language plpgsql as $$
		begin
			if new.action = 'profile.erasure_failed' and new.target_id = %d then
				raise exception 'cannot record erasure audit';
			end if;
			return new;
		end
		$$;
		create trigger reject_first_erasure_audit before insert on audit_log
		for each row execute function reject_first_erasure_audit()`, fixture.profileID)); err != nil {
		t.Fatal(err)
	}
	fault := &failingBlobStore{BlobStore: fixture.blobs, fail: errors.New("blob storage unavailable")}
	worker := NewWorker(fixture.pool, fixture.store, fault, fakeWorkerClock{now: fixture.now})
	if err := worker.RunOnce(ctx); err != nil {
		t.Fatalf("RunOnce abandoned later claims: %v", err)
	}
	got, err := fixture.store.Get(ctx, second.ID)
	if err != nil || got.Status != StatusSettling {
		t.Fatalf("second request = %+v, err=%v; want settling", got, err)
	}
}

// refuseRecordings has the database refuse to note that a recording is deleted. Unlike an
// error of the storage, that ends a request after its last attempt.
func (f workerFixture) refuseRecordings(t *testing.T) {
	t.Helper()
	if _, err := f.pool.Exec(context.Background(), `
		create function refuse() returns trigger language plpgsql as $$ begin raise exception 'refused'; end $$;
		create trigger refuse before update on profile_erasure_blobs for each row execute function refuse()`); err != nil {
		t.Fatal(err)
	}
}

// leaveOneAttemptAndOneFile leaves the request with one attempt and only the
// replay file to delete.
func (f workerFixture) leaveOneAttemptAndOneFile(t *testing.T) {
	t.Helper()
	for _, q := range []string{
		`delete from events where profile_id=(select profile_id from profile_erasure_requests where id=$1)`,
		`delete from sessions where site_id=(select site_id from profile_erasure_requests where id=$1)`,
		`insert into profile_erasure_blobs(request_id,blob_key) select $1,blob_key from replay_sessions`,
		`delete from replay_sessions where site_id=(select site_id from profile_erasure_requests where id=$1)`,
		`update profile_erasure_requests set attempts=19 where id=$1`,
	} {
		if _, err := f.pool.Exec(context.Background(), q, f.request.ID); err != nil {
			t.Fatal(err)
		}
	}
}

// A long deletion that is interrupted often fails only when it gets nowhere.
func TestWorkerCountsAttemptsFromTheLastProgress(t *testing.T) {
	outage := errors.New("blob storage unavailable")
	for name, prepare := range map[string]func(*testing.T, workerFixture){
		"rows": func(t *testing.T, f workerFixture) {
			if _, err := f.pool.Exec(context.Background(), `update profile_erasure_requests set attempts=19 where id=$1`, f.request.ID); err != nil {
				t.Fatal(err)
			}
		},
		"files": func(t *testing.T, f workerFixture) {
			f.leaveOneAttemptAndOneFile(t)
			if _, err := f.pool.Exec(context.Background(), `insert into profile_erasure_blobs(request_id,blob_key) values ($1,'zz-later')`, f.request.ID); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			f := newWorkerFixture(t)
			ctx := context.Background()
			prepare(t, f)
			fault := &failingBlobStore{BlobStore: f.blobs, fail: outage, only: map[string]string{"files": "zz-later"}[name]}
			worker := NewWorker(f.pool, f.store, fault, fakeWorkerClock{now: f.now})
			if err := worker.RunOnce(ctx); err != nil {
				t.Fatal(err)
			}
			got, err := f.store.Get(ctx, f.request.ID)
			if err != nil || got.Status != StatusPending || got.Attempts != 1 {
				t.Fatalf("after progress: %+v (%s) %v, want pending with 1 attempt", got, errorText(got.LastError), err)
			}
			// The next run finds nothing new before it fails.
			fault.fail = nil
			f.refuseRecordings(t)
			if _, err := f.pool.Exec(ctx, `update profile_erasure_requests set attempts=19,settle_after=null where id=$1`, f.request.ID); err != nil {
				t.Fatal(err)
			}
			if err := worker.RunOnce(ctx); err != nil {
				t.Fatal(err)
			}
			if got, err = f.store.Get(ctx, f.request.ID); err != nil || got.Status != StatusFailed || got.Attempts != 20 {
				t.Fatalf("without progress: %+v %v, want failed", got, err)
			}
		})
	}
}

func TestWorkerAuditsTerminalFailure(t *testing.T) {
	fixture := newWorkerFixture(t)
	ctx := context.Background()
	fixture.leaveOneAttemptAndOneFile(t)
	fixture.refuseRecordings(t)
	worker := NewWorker(fixture.pool, fixture.store, fixture.blobs, fakeWorkerClock{now: fixture.now})
	if err := worker.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	request, err := fixture.store.Get(ctx, fixture.request.ID)
	if err != nil || request.Status != StatusFailed || request.Attempts != 20 {
		t.Fatalf("terminal request=%+v err=%v", request, err)
	}
	var audits int
	if err := fixture.pool.QueryRow(ctx, `select count(*) from audit_log where action='profile.erasure_failed' and target_id=$1`, fixture.profileID).Scan(&audits); err != nil {
		t.Fatal(err)
	}
	if audits != 1 {
		t.Fatalf("failure audits=%d, want 1", audits)
	}
}

func errorText(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

type workerFixture struct {
	pool      *pgxpool.Pool
	store     *Store
	blobs     replay.BlobStore
	now       time.Time
	siteID    int32
	profileID int64
	request   Request
	blobKey   string
}

func newWorkerFixture(t *testing.T) workerFixture {
	t.Helper()
	pool, _ := testpg.New(t)
	ctx := context.Background()
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 10, 9, 10, 0, 0, 0, time.UTC)
	if err := db.EnsurePartitions(ctx, pool, now.AddDate(0, 0, -1), now.AddDate(0, 0, 1)); err != nil {
		t.Fatal(err)
	}
	var orgID, userID int64
	if err := pool.QueryRow(ctx, `insert into orgs(name,slug) values ('Worker','erasure-worker') returning id`).Scan(&orgID); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `insert into users(email,name,password_hash) values ('worker@example.test','Worker','x') returning id`).Scan(&userID); err != nil {
		t.Fatal(err)
	}
	var siteID int32
	if err := pool.QueryRow(ctx, `insert into sites(org_id,public_id,name,timezone,retention_class) values ($1,'eraseworker1','Worker','UTC',30) returning id`, orgID).Scan(&siteID); err != nil {
		t.Fatal(err)
	}
	var profileID int64
	if err := pool.QueryRow(ctx, `insert into profiles(site_id,external_id,first_seen_at,last_seen_at) values ($1,'customer-1',$2,$2) returning id`, siteID, now).Scan(&profileID); err != nil {
		t.Fatal(err)
	}
	for _, statement := range []struct {
		sql  string
		args []any
	}{
		{`insert into events(site_id,retention_class,local_day,ts,visitor_id,session_id,kind,profile_id) values ($1,30,$2::date,$3::timestamptz,10,100,1,$4),($1,30,$2::date,$3::timestamptz,10,100,0,null)`, []any{siteID, now, now, profileID}},
		{`insert into sessions(site_id,retention_class,session_id,visitor_id,start,last,local_day) values ($1,30,100,10,$3,$3,$2)`, []any{siteID, now, now}},
		{`insert into sessions_closed(site_id,day,visitor_id,session_id,pageviews,custom,duration_ms,engagement_ms,vd_n,flags,seq,seq_engage,seq_scroll) values ($1,$2,10,100,1,1,0,0,1,0,'{}','{}','{}')`, []any{siteID, now}},
		{`insert into custom_closed(site_id,day,visitor_id,name_id,path_id) values ($1,$2,10,1,1)`, []any{siteID, now}},
		{`insert into verified_page_sessions(site_id,day,session_id,visitor_id,path_id,path_policy_id,path_sanitizer_version,pageviews) values ($1,$2,100,10,1,'policy',1,1)`, []any{siteID, now}},
	} {
		if _, err := pool.Exec(ctx, statement.sql, statement.args...); err != nil {
			t.Fatal(err)
		}
	}
	blobs, err := replay.NewDiskStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	blobKey := replay.SessionKey(siteID, now, 100)
	if _, err := blobs.Append(ctx, blobKey, strings.NewReader("recording")); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `insert into replay_sessions(site_id,session_id,started_at,last_seen_at,day,bytes,pages,profile_id,blob_key) values ($1,100,$2::timestamptz,$2::timestamptz,$2::date,9,1,$3,$4)`, siteID, now, profileID, blobKey); err != nil {
		t.Fatal(err)
	}
	store := New(pool)
	var request Request
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		var err error
		request, err = store.CreateOrGetTx(ctx, tx, siteID, profileID, "customer-1", RequestedByUser(userID))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return workerFixture{pool: pool, store: store, blobs: blobs, now: now, siteID: siteID, profileID: profileID, request: request, blobKey: blobKey}
}

func assertErasedCounts(t *testing.T, pool *pgxpool.Pool, siteID int32, profileID int64, wantProfiles, wantEvents, wantSessions, wantClosed, wantCustom, wantVerified int) {
	t.Helper()
	ctx := context.Background()
	queries := []struct {
		query string
		args  []any
		want  int
	}{
		{`select count(*) from profiles where site_id=$1 and id=$2`, []any{siteID, profileID}, wantProfiles},
		{`select count(*) from events where site_id=$1 and (profile_id=$2 or session_id=100)`, []any{siteID, profileID}, wantEvents},
		{`select count(*) from sessions where site_id=$1 and session_id=100`, []any{siteID}, wantSessions},
		{`select count(*) from sessions_closed where site_id=$1 and session_id=100`, []any{siteID}, wantClosed},
		{`select count(*) from custom_closed where site_id=$1 and visitor_id=10`, []any{siteID}, wantCustom},
		{`select count(*) from verified_page_sessions where site_id=$1 and session_id=100`, []any{siteID}, wantVerified},
	}
	for _, query := range queries {
		var got int
		if err := pool.QueryRow(ctx, query.query, query.args...).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got != query.want {
			t.Fatalf("%s: got %d, want %d", query.query, got, query.want)
		}
	}
}

// The key of a recording names the session of a person, whichever step fails.
func TestWorkerNamesNoRecording(t *testing.T) {
	for name, tc := range map[string]struct {
		fail        func(t *testing.T, f workerFixture) replay.BlobStore
		step, cause string
		waits       bool // an error of the storage ends no request
	}{
		"the deletion cannot be recorded": {step: "complete replay blob work", cause: "refused", fail: func(t *testing.T, f workerFixture) replay.BlobStore {
			f.refuseRecordings(t)
			return f.blobs
		}},
		"a local file of the S3 store cannot be deleted": {step: "delete replay blob", cause: "not a directory", waits: true, fail: func(t *testing.T, f workerFixture) replay.BlobStore {
			dir := filepath.Join(t.TempDir(), "spills")
			store, err := replay.NewS3Store(replay.S3Settings{Endpoint: "http://127.0.0.1:1", Bucket: "recordings", Region: "local", AccessKey: "a", SecretKey: "b"}, dir)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := store.Append(context.Background(), f.blobKey, strings.NewReader("x")); err != nil {
				t.Fatal(err)
			}
			// A file in place of the directory makes the operating system name the path.
			if err := errors.Join(os.RemoveAll(dir), os.WriteFile(dir, nil, 0o600)); err != nil {
				t.Fatal(err)
			}
			return store
		}},
	} {
		t.Run(name, func(t *testing.T) {
			f := newWorkerFixture(t)
			ctx := context.Background()
			var log bytes.Buffer
			previous := slog.Default()
			slog.SetDefault(slog.New(slog.NewTextHandler(&log, nil)))
			t.Cleanup(func() { slog.SetDefault(previous) })
			worker := NewWorker(f.pool, f.store, tc.fail(t, f), fakeWorkerClock{now: f.now})
			// The second failure is the last one and also goes to the audit log, unless the
			// request waits for the storage.
			for range 2 {
				if err := worker.RunOnce(ctx); err != nil {
					t.Fatal(err)
				}
				if _, err := f.pool.Exec(ctx, `update profile_erasure_requests set attempts=$1,settle_after=null where status='pending'`, maxAttempts-1); err != nil {
					t.Fatal(err)
				}
			}
			texts := map[string]string{"log": log.String()}
			status, wantAudit := StatusFailed, shownerror.Text
			if tc.waits {
				status, wantAudit = StatusPending, ""
			}
			var stored, audited string
			if err := f.pool.QueryRow(ctx, `select last_error,coalesce((select metadata->>'error' from audit_log where action='profile.erasure_failed'),'')
				from profile_erasure_requests where status=$1`, status).Scan(&stored, &audited); err != nil {
				t.Fatal(err)
			}
			texts["request"], texts["audit entry"] = stored, audited
			if !strings.Contains(log.String(), tc.step) || !strings.Contains(log.String(), tc.cause) {
				t.Errorf("log: %q does not have the step %q and the cause %q", log.String(), tc.step, tc.cause)
			}
			if stored != shownerror.Text || audited != wantAudit {
				t.Errorf("request %q, audit entry %q; want %q and %q", stored, audited, shownerror.Text, wantAudit)
			}
			for place, text := range texts {
				for _, key := range []string{f.blobKey, base64.RawURLEncoding.EncodeToString([]byte(f.blobKey))} {
					if strings.Contains(text, key) {
						t.Errorf("%s: %q names the recording %q", place, text, key)
					}
				}
			}
		})
	}
}

// While something new to delete keeps arriving, a request never fails for good.
// The log and the number of requests that need attention show it nevertheless.
func TestWorkerShowsARequestThatKeepsFailing(t *testing.T) {
	f := newWorkerFixture(t)
	ctx := context.Background()
	var log bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&log, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	attention := func(want int64) {
		t.Helper()
		if got, err := f.store.NeedAttention(ctx); err != nil || got != want {
			t.Errorf("%d requests need attention, %v; want %d", got, err, want)
		}
	}

	fault := &failingBlobStore{BlobStore: f.blobs}
	worker := NewWorker(f.pool, f.store, fault, fakeWorkerClock{now: f.now})
	const runs = 3
	for range runs {
		fault.fail = &fs.PathError{Op: "unlinkat", Path: f.blobKey, Err: fs.ErrPermission}
		if _, err := f.pool.Exec(ctx, `update profile_erasure_requests set settle_after=null where id=$1`, f.request.ID); err != nil {
			t.Fatal(err)
		}
		if err := worker.RunOnce(ctx); err != nil {
			t.Fatal(err)
		}
		if _, err := f.pool.Exec(ctx, `insert into events(site_id,retention_class,local_day,ts,visitor_id,session_id,kind) values ($1,30,$2::date,$3,10,100,1)`, f.siteID, f.now, f.now); err != nil {
			t.Fatal(err)
		}
	}
	if got, err := f.store.Get(ctx, f.request.ID); err != nil || got.Status != StatusPending || got.Attempts != 1 {
		t.Fatalf("request = %+v %v, want pending with 1 attempt", got, err)
	}
	if got := strings.Count(log.String(), `msg="profile erasure attempt failed" erasure_id=1 error="delete replay blob`); got != runs {
		t.Errorf("%d of %d failed attempts are in the log %q", got, runs, log.String())
	}
	if !strings.Contains(log.String(), "permission denied") || strings.Contains(log.String(), f.blobKey) {
		t.Errorf("log %q, want the reason without the name of the recording", log.String())
	}

	attention(0)
	set := func(assignment string) {
		t.Helper()
		if _, err := f.pool.Exec(ctx, `update profile_erasure_requests set `+assignment+` where id=$1`, f.request.ID); err != nil {
			t.Fatal(err)
		}
	}
	set(`created_at=now()-interval '25 hours'`)
	attention(1)
	set(`status='done',completed_at=now()`)
	attention(0)
	set(`status='failed',completed_at=null,created_at=now()`)
	attention(1)

	app := NewAppStore(f.pool)
	for assignment, want := range map[string]int64{"'pending',now(),null": 0, "'running',now()-interval '25 hours',null": 1, "'failed',now(),null": 1, "'done',now()-interval '25 hours',now()": 0} {
		if _, err := f.pool.Exec(ctx, `delete from app_erasure_requests`); err != nil {
			t.Fatal(err)
		}
		if _, err := f.pool.Exec(ctx, `insert into app_erasure_requests(site_id,user_hash,requested_by,status,created_at,completed_at) values ($1,sha256('x'),'user:1',`+assignment+`)`, f.siteID); err != nil {
			t.Fatal(err)
		}
		if got, err := app.NeedAttention(ctx); err != nil || got != want {
			t.Errorf("app user erasure %s: %d need attention, %v; want %d", assignment, got, err, want)
		}
	}
}
