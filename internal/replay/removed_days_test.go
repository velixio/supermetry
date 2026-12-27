package replay

import (
	"context"
	"errors"
	"testing"
	"time"

	"supermetry/internal/db"
)

type noDeletes struct{ BlobStore }

func (noDeletes) Delete(context.Context, string) (int64, error) { return 0, errors.New("away") }

func always(context.Context) error { return nil }

func TestDeleteRecordingsOfRemovedDays(t *testing.T) {
	ctx := context.Background()
	pool, store, siteID, _ := newRetentionFixture(t, 30, 1<<20)
	at := func(day, hour int) time.Time { return time.Date(2026, 9, day, hour, 0, 0, 0, time.UTC) }
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`create table sessions_closed_202609 partition of sessions_closed for values from ('2026-09-01') to ('2026-10-01')`)
	visit := func(site int32, day time.Time, session int64) {
		exec(`insert into sessions_closed(site_id,day,visitor_id,session_id,pageviews,custom,duration_ms,engagement_ms,vd_n,flags,seq,seq_engage,seq_scroll) values ($1,$2,1,$3,1,0,0,0,1,0,'{}','{}','{}')`, site, day, session)
	}
	// The visits of the 10th are being removed, those of the 11th stay.
	exec(`insert into day_close(site_id,day,status,version,detail_removed_at) values ($1,'2026-09-10','done',2,now()),($1,'2026-09-11','done',1,null)`, siteID)
	files := map[int64]string{}
	record := func(session int64, started time.Time) {
		files[session] = addReplaySession(t, pool, store, siteID, session, started, 10, nil)
	}
	record(1, at(10, 9)) // an ordinary one
	visit(siteID, at(10, 0), 1)
	record(2, at(11, 0)) // the visit of the 10th went on after midnight
	visit(siteID, at(10, 0), 2)
	record(3, at(10, 23)) // in another zone this is a visit of the 11th
	visit(siteID, at(11, 0), 3)
	record(4, at(10, 10)) // saved
	visit(siteID, at(10, 0), 4)
	exec(`insert into replay_saved(site_id,session_id,user_id) select $1,4,min(id) from users`, siteID)
	record(5, at(9, 10))  // its visit was purged
	record(6, at(11, 10)) // so was this one, but the day is not old enough
	record(7, at(20, 10)) // the number of the first visit again, much later
	files[7] = addReplaySession(t, pool, store, siteID, 1, at(20, 11), 10, nil)
	visit(siteID+1, at(11, 0), 5) // of another project

	broken := noDeletes{store}
	for _, storage := range []BlobStore{broken, nil} {
		if _, err := DeleteDayRecordings(ctx, pool, storage, siteID, at(10, 0), always); !errors.Is(err, ErrRecordingStorage) {
			t.Fatalf("%v although no file was deleted", err)
		}
	}
	assertReplaySessions(t, pool, siteID, []int64{5, 1, 4, 3, 2, 6, 7, 1})
	if deleted, err := DeleteDayRecordings(ctx, pool, store, siteID, at(10, 0), always); err != nil || deleted != 3 {
		t.Fatalf("%d deleted, %v; want 3", deleted, err)
	}
	assertReplaySessions(t, pool, siteID, []int64{5, 3, 6, 7, 1})
	if deleted, err := DeleteLateRecordings(ctx, pool, store, siteID, at(10, 0), always); err != nil || deleted != 0 {
		t.Fatalf("%d deleted, %v; want none, because the visits of the 9th are another day", deleted, err)
	}
	if deleted, err := DeleteLateRecordings(ctx, pool, store, siteID, at(9, 0), always); err != nil || deleted != 1 {
		t.Fatalf("%d deleted, %v; want 1", deleted, err)
	}
	assertReplaySessions(t, pool, siteID, []int64{3, 6, 7, 1})
	for session, gone := range map[int64]bool{1: true, 2: true, 3: false, 4: true, 5: true, 6: false, 7: false} {
		if gone {
			assertRetainedBlobMissing(t, store, files[session])
		} else {
			assertBlobPresent(t, store, files[session])
		}
	}
	// A part that was stored late makes a new entry. The day may have no visits any more.
	exec(`delete from sessions_closed where site_id=$1 and day='2026-09-10'`, siteID)
	record(1, at(10, 9))
	if deleted, err := DeleteLateRecordings(ctx, pool, store, siteID, at(10, 0), always); err != nil || deleted != 1 {
		t.Fatalf("%d late entries deleted, %v; want 1", deleted, err)
	}
	assertRetainedBlobMissing(t, store, files[1])
}

// The old storage of a move is away: the visits need not wait for it, because the name is
// noted together with the entry, and the move does not bring the file back.
func TestRemovedDayDoesNotWaitForAnOldStorage(t *testing.T) {
	ctx := context.Background()
	pool, now, siteID, _ := newRetentionFixture(t, 30, 1<<20)
	setMigration(t, pool, moveOfAB)
	old := newMigrationDiskStore(t)
	putBlobs(t, old, "text", markerKey("move-id"))
	day := time.Date(2026, 9, 10, 0, 0, 0, 0, time.UTC)
	key := addReplaySession(t, pool, old, siteID, 1, day.Add(time.Hour), 10, nil)
	away := noDeletes{old}

	moving := newMoving(pool, requestAB(), away, now)
	if deleted, err := DeleteLateRecordings(ctx, pool, moving, siteID, day, always); err != nil || deleted != 1 {
		t.Fatalf("%d deleted, %v; want 1", deleted, err)
	}
	assertReplaySessions(t, pool, siteID, nil)
	if got := notes(t, pool); got != "move-id:"+key {
		t.Fatalf("notes %q", got)
	}
	if err := newMoving(pool, requestAB(), old, now).Move(ctx); err != nil {
		t.Fatal(err)
	}
	assertRetainedBlobMissing(t, now, key)
	if got := notes(t, pool); got != "move-id:"+key {
		t.Fatalf("notes %q after the move", got)
	}
}

// A list that cannot be read could have a storage with the file, so the entry stays.
func TestRemovedDayWaitsForTheListOfStorages(t *testing.T) {
	ctx := context.Background()
	pool, store, siteID, _ := newRetentionFixture(t, 30, 1<<20)
	day := time.Date(2026, 9, 10, 0, 0, 0, 0, time.UTC)
	addReplaySession(t, pool, store, siteID, 1, day.Add(time.Hour), 10, nil)
	if _, err := pool.Exec(ctx, `update instance_settings set settings=jsonb_set(settings,'{replay_left_storages}','"broken"') where id`); err != nil {
		t.Fatal(err)
	}
	_, err := DeleteLateRecordings(ctx, pool, store, siteID, day, always)
	if !errors.Is(err, ErrRecordingStorage) {
		t.Errorf("%v, want ErrRecordingStorage", err)
	}
	assertReplaySessions(t, pool, siteID, []int64{1})
}

type failSecondDelete struct {
	BlobStore
	calls int
}

func (s *failSecondDelete) Delete(ctx context.Context, key string) (int64, error) {
	s.calls++
	if s.calls == 2 {
		return 0, errors.New("storage unavailable")
	}
	return s.BlobStore.Delete(ctx, key)
}

func TestRemovedDayRecordsSecondDeletionBeforeCommit(t *testing.T) {
	ctx := t.Context()
	pool, now, siteID, _ := newRetentionFixture(t, 30, 1<<20)
	setMigration(t, pool, moveOfAB)
	old := newMigrationDiskStore(t)
	putBlobs(t, old, "text", markerKey("move-id"))
	day := time.Date(2026, 9, 10, 0, 0, 0, 0, time.UTC)
	key := addReplaySession(t, pool, old, siteID, 1, day.Add(time.Hour), 10, nil)
	current := &failSecondDelete{BlobStore: now}
	moving := newMoving(pool, requestAB(), noDeletes{old}, current)
	if _, err := DeleteLateRecordings(ctx, pool, moving, siteID, day, always); !errors.Is(err, ErrRecordingStorage) || current.calls != 2 {
		t.Fatalf("calls %d, error %v", current.calls, err)
	}
	assertReplaySessions(t, pool, siteID, nil)
	if got := notes(t, pool); got != "in-use:"+key+" move-id:"+key {
		t.Fatalf("notes %q", got)
	}

	// The move copied the file back. A new cleanup run must find it without the index.
	putBlobs(t, now, "copy", key)
	f := leftFixtureOf(t, pool, now.(*DiskStore))
	f.used(t, f.now.dir)
	putBlobs(t, now, "own-id\n", installationKey)
	err := DeleteRecorded(ctx, pool, Erasing(now, f.left), NotedDeletions{
		Unneeded: func(ctx context.Context, names []string) ([]string, error) { return UnneededFiles(ctx, pool, names) },
		InUse:    func(ctx context.Context, name string) error { _, err := DeleteInUse(now).Delete(ctx, name); return err },
	})
	if err != nil {
		t.Fatal(err)
	}
	assertRetainedBlobMissing(t, now, key)
	if got := notes(t, pool); got != "move-id:"+key {
		t.Fatalf("notes after retry %q", got)
	}
}

func TestListAtMidnightExcludesMarkedEventNames(t *testing.T) {
	pool, _, siteID, now := newRetentionFixture(t, 30, 1<<20)
	ctx := t.Context()
	if err := db.EnsurePartitions(ctx, pool, now.AddDate(0, 0, -2), now); err != nil {
		t.Fatal(err)
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	for _, sql := range []string{
		`set local timezone='Pacific/Pago_Pago'`,
		`insert into dict(kind,id,value) values (7,17,'hidden')`,
	} {
		if _, err := tx.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	for _, sql := range []string{
		`insert into replay_sessions(site_id,session_id,started_at,last_seen_at,day,blob_key) values ($1,1,'2026-10-08 00:30+14','2026-10-08 00:31+14','2026-10-08','key')`,
		`insert into events(site_id,retention_class,local_day,ts,visitor_id,session_id,kind,name_id) values ($1,30,'2026-10-07','2026-10-08 00:30+14',1,1,1,17)`,
		`insert into day_close(site_id,day,status,version,detail_removed_at) values ($1,'2026-10-07','done',1,now())`,
	} {
		if _, err := tx.Exec(ctx, sql, siteID); err != nil {
			t.Fatal(err)
		}
	}
	filter := ListFilter{SiteID: siteID, From: now, To: now, Classes: []int16{30}, Limit: 10, TotalCap: 10}
	if got, err := List(ctx, tx, filter); err != nil || got.Total != 1 {
		t.Fatalf("list %+v, %v", got, err)
	}
	filter.Query = "hidden"
	if got, err := List(ctx, tx, filter); err != nil || got.Total != 0 {
		t.Fatalf("search %+v, %v", got, err)
	}
}
