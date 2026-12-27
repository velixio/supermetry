package rehydrate_test

import (
	"context"
	"math"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/closer"
	"supermetry/internal/db"
	"supermetry/internal/realtime"
	"supermetry/internal/rehydrate"
	"supermetry/internal/salts"
	"supermetry/internal/session"
	"supermetry/internal/testpg"
	"supermetry/internal/writer"
)

type realClock struct{}

func (realClock) Now() time.Time { return time.Now() }

func TestKill9RestartContinuesSession(t *testing.T) {
	pool, _ := testpg.New(t)
	ctx := context.Background()
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC().Truncate(time.Microsecond)
	if err := db.EnsurePartitions(ctx, pool, now.AddDate(0, 0, -1), now.AddDate(0, 0, 2)); err != nil {
		t.Fatal(err)
	}
	insertEvents(t, pool, 1, 77, 500, now.Add(-10*time.Minute), now.Add(-8*time.Minute), now.Add(-5*time.Minute))
	insertSessionRow(t, pool, 1, 77, 500, now.Add(-10*time.Minute), 1)

	memory := session.NewMemory(4, realClock{})
	restored, err := rehydrate.Run(ctx, pool, memory, now)
	if err != nil || restored != 1 {
		t.Fatalf("restored=%d err=%v", restored, err)
	}

	result := memory.Touch(session.Hit{
		SiteID:    1,
		Retention: db.Ret30,
		TS:        now,
		LocalDay:  salts.LocalDay(now, time.UTC),
		VisitorID: 77,
		Kind:      0,
		PathID:    3,
	})
	if result.New || result.SessionID != 500 {
		t.Fatalf("session split after restart: %+v", result)
	}
	if snapshot := findSnapshot(t, memory.Dirty(10), 500); snapshot.Pageviews != 4 || snapshot.UTMSource != 16 || snapshot.Region != 21 || snapshot.City != 22 ||
		snapshot.BrowserVer != 31 || snapshot.OSVer != 32 || snapshot.Language != 33 || snapshot.Hostname != 34 || snapshot.ScreenBucket != 3 {
		t.Fatalf("rehydrated snapshot=%+v, want first-event dimensions preserved", snapshot)
	}
}

func insertEvents(t *testing.T, pool *pgxpool.Pool, siteID int32, visitorID, sessionID int64, timestamps ...time.Time) {
	t.Helper()
	for index, timestamp := range timestamps {
		_, err := pool.Exec(context.Background(), `
INSERT INTO events (
    site_id, retention_class, local_day, ts, visitor_id, session_id,
    kind, path_id, source_id, utm_source_id, medium_id, campaign_id, country, region_id, city_id,
    browser_id, os_id, device, screen, browser_ver_id, os_ver_id, language_id, hostname_id, engagement_ms
) VALUES ($1, $2, $3, $4, $5, $6, 0, $7, 11, 16, 12, 13, 'US', 21, 22, 14, 15, 2, $8, $9, $10, $11, $12, 0)`,
			siteID, db.Ret30, timestamp.UTC().Truncate(24*time.Hour), timestamp, visitorID, sessionID, int32(index+1),
			int16(1280+index*640), int32(31+index), int32(32+index), int32(33+index), int32(34+index))
		if err != nil {
			t.Fatal(err)
		}
	}
}

func insertSessionRow(t *testing.T, pool *pgxpool.Pool, siteID int32, visitorID, sessionID int64, start time.Time, pageviews int32) {
	t.Helper()
	_, err := pool.Exec(context.Background(), `
INSERT INTO sessions (
    site_id, retention_class, session_id, visitor_id, start, last, local_day,
    entry_path, exit_path, source_id, utm_source_id, medium_id, campaign_id, country, region_id, city_id,
    browser_id, os_id, device, pageviews, events, engagement_ms, bounce
) VALUES ($1, $2, $3, $4, $5, $5, $6, 1, 1, 11, 16, 12, 13, 'US', 21, 22, 14, 15, 2, $7, 0, 0, true)`,
		siteID, db.Ret30, sessionID, visitorID, start, start.UTC().Truncate(24*time.Hour), pageviews)
	if err != nil {
		t.Fatal(err)
	}
}

func findSnapshot(t *testing.T, snapshots []session.Snapshot, sessionID int64) session.Snapshot {
	t.Helper()
	for _, snapshot := range snapshots {
		if snapshot.SessionID == sessionID {
			return snapshot
		}
	}
	t.Fatalf("session %d not found in snapshots", sessionID)
	return session.Snapshot{}
}

func migratedPool(t *testing.T, now time.Time) *pgxpool.Pool {
	t.Helper()
	pool, _ := testpg.New(t)
	ctx := context.Background()
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if err := db.EnsurePartitions(ctx, pool, now.AddDate(0, 0, -5), now.AddDate(0, 0, 2)); err != nil {
		t.Fatal(err)
	}
	return pool
}

func insertFlushedSessionRow(t *testing.T, pool *pgxpool.Pool, siteID int32, visitorID, sessionID int64, start, last time.Time, pageviews int32) {
	t.Helper()
	_, err := pool.Exec(context.Background(), `
INSERT INTO sessions (
    site_id, retention_class, session_id, visitor_id, start, last, local_day,
    entry_path, exit_path, source_id, utm_source_id, medium_id, campaign_id, country, region_id, city_id,
    browser_id, os_id, device, pageviews, events, engagement_ms, bounce
) VALUES ($1, $2, $3, $4, $5, $6, $7, 1, 1, 11, 16, 12, 13, 'US', 21, 22, 14, 15, 2, $8, 0, 0, false)`,
		siteID, db.Ret30, sessionID, visitorID, start, last, start.UTC().Truncate(24*time.Hour), pageviews)
	if err != nil {
		t.Fatal(err)
	}
}

func touch(memory *session.Memory, visitorID int64, now time.Time) session.Result {
	return memory.Touch(session.Hit{
		SiteID: 1, Retention: db.Ret30, TS: now, LocalDay: salts.LocalDay(now, time.UTC),
		VisitorID: visitorID, Kind: 0, PathID: 3,
	})
}

// A session ends only after 30 idle minutes, so a live one can be days old. Restoring it must
// read back to where it began, not just the last half hour.
func TestLongRunningSessionIsRestoredFromItsFirstEvent(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Microsecond)
	pool := migratedPool(t, now)
	started := now.Add(-72 * time.Hour)
	insertEvents(t, pool, 1, 91, 900, started, now.Add(-48*time.Hour), now.Add(-24*time.Hour), now.Add(-10*time.Minute))
	insertFlushedSessionRow(t, pool, 1, 91, 900, started, now.Add(-10*time.Minute), 4)

	memory := session.NewMemory(4, realClock{})
	restored, err := rehydrate.Run(context.Background(), pool, memory, now)
	if err != nil || restored != 1 {
		t.Fatalf("restored=%d err=%v", restored, err)
	}
	if result := touch(memory, 91, now); result.New || result.SessionID != 900 {
		t.Fatalf("long session split after restart: %+v", result)
	}
	snapshot := findSnapshot(t, memory.Dirty(10), 900)
	if !snapshot.Start.Equal(started) || snapshot.Pageviews != 5 {
		t.Fatalf("long session restored as start=%s pageviews=%d, want start=%s pageviews=5 (4 stored + this hit)", snapshot.Start, snapshot.Pageviews, started)
	}
}

// A session row flushed a little before the cutoff, with events after it that were never
// flushed, is still live and must keep its original start.
func TestSessionFlushedJustBeforeTheCutoffKeepsItsStart(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Microsecond)
	pool := migratedPool(t, now)
	started := now.Add(-3 * time.Hour)
	insertEvents(t, pool, 1, 92, 901, started, now.Add(-35*time.Minute), now.Add(-2*time.Minute))
	insertFlushedSessionRow(t, pool, 1, 92, 901, started, now.Add(-35*time.Minute), 2)

	memory := session.NewMemory(4, realClock{})
	restored, err := rehydrate.Run(context.Background(), pool, memory, now)
	if err != nil || restored != 1 {
		t.Fatalf("restored=%d err=%v", restored, err)
	}
	if result := touch(memory, 92, now); result.New || result.SessionID != 901 {
		t.Fatalf("session split after restart: %+v", result)
	}
	snapshot := findSnapshot(t, memory.Dirty(10), 901)
	if !snapshot.Start.Equal(started) || snapshot.Pageviews != 4 {
		t.Fatalf("restored start=%s pageviews=%d, want start=%s pageviews=4 (3 stored + this hit)", snapshot.Start, snapshot.Pageviews, started)
	}
}

// Sessions that went idle long ago are history, not live sessions, however old their events.
func TestFinishedSessionsAreNotRestored(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Microsecond)
	pool := migratedPool(t, now)
	insertEvents(t, pool, 1, 93, 902, now.Add(-50*time.Hour), now.Add(-49*time.Hour))
	insertFlushedSessionRow(t, pool, 1, 93, 902, now.Add(-50*time.Hour), now.Add(-49*time.Hour), 2)
	insertEvents(t, pool, 1, 94, 903, now.Add(-4*time.Minute))
	insertFlushedSessionRow(t, pool, 1, 94, 903, now.Add(-4*time.Minute), now.Add(-4*time.Minute), 1)

	memory := session.NewMemory(4, realClock{})
	restored, err := rehydrate.Run(context.Background(), pool, memory, now)
	if err != nil || restored != 1 {
		t.Fatalf("restored=%d err=%v, want exactly the live session", restored, err)
	}
	if result := touch(memory, 94, now); result.New || result.SessionID != 903 {
		t.Fatalf("live session not continued: %+v", result)
	}
	if result := touch(memory, 93, now); !result.New {
		t.Fatalf("finished session was resurrected: %+v", result)
	}
}

// The retention of the site changed during the visit. The visit row keeps the class of
// the first event, and it is older than the last events, as after a crash.
func TestAVisitAcrossAChangeOfRetentionIsRestoredOnce(t *testing.T) {
	now := time.Date(2026, 10, 7, 12, 0, 0, 0, time.UTC)
	pool := migratedPool(t, now)
	ctx := context.Background()
	start := now.Add(-20 * time.Minute)
	insertEvents(t, pool, 1, 5, 500, start, now.Add(-10*time.Minute), now.Add(-5*time.Minute))
	if _, err := pool.Exec(ctx, `UPDATE events SET retention_class = $1 WHERE ts > $2`, db.Ret365, start); err != nil {
		t.Fatal(err)
	}
	insertSessionRow(t, pool, 1, 5, 500, start, 1)
	memory := session.NewMemory(1, realClock{})
	restored, err := rehydrate.Run(ctx, pool, memory, now)
	if err != nil {
		t.Fatal(err)
	}
	result := touch(memory, 5, now)
	snapshots := memory.Dirty(10)
	if restored != 1 || len(snapshots) != 1 || result.SessionID != 500 {
		t.Fatalf("restored %d visits, hit in visit %d, to be stored: %+v; want visit 500 once", restored, result.SessionID, snapshots)
	}
	if got := snapshots[0]; got.Retention != db.Ret30 || got.Pageviews != 4 || !got.Start.Equal(start) {
		t.Errorf("visit = %+v, want class 30, 4 pageviews and the start %s", got, start)
	}
}

// The time on the pages of a visit is a sum of reports and can be more than an integer holds.
func TestVeryLongTimeOnPageSurvivesRestart(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Microsecond)
	pool := migratedPool(t, now)
	ctx := context.Background()
	insertEvents(t, pool, 1, 77, 500, now.Add(-10*time.Minute), now.Add(-8*time.Minute), now.Add(-5*time.Minute))
	insertSessionRow(t, pool, 1, 77, 500, now.Add(-10*time.Minute), 1)
	if _, err := pool.Exec(ctx, `update events set kind=2, engagement_ms=2147483647 where ts > $1`, now.Add(-9*time.Minute)); err != nil {
		t.Fatal(err)
	}
	memory := session.NewMemory(4, realClock{})
	if restored, err := rehydrate.Run(ctx, pool, memory, now); err != nil || restored != 1 {
		t.Fatalf("restored=%d err=%v", restored, err)
	}
	// Another report must not turn the sum around either.
	memory.Touch(session.Hit{SiteID: 1, Retention: db.Ret30, TS: now, LocalDay: salts.LocalDay(now, time.UTC), VisitorID: 77, Kind: 2, JoinOnly: true, EngagementMS: 9000})
	if got := findSnapshot(t, memory.Dirty(10), 500).EngagementMS; got != math.MaxInt32 {
		t.Fatalf("engagement %d ms, want %d", got, math.MaxInt32)
	}
}

func TestRestartRestoresRollingVisitorsAndIgnoresVitalsInVisit(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Minute).Add(10 * time.Second)
	pool := migratedPool(t, now)
	start := now.Add(-29*time.Minute - 20*time.Second)
	insertEvents(t, pool, 1, 77, 500, start, start.Add(time.Second))
	insertEvents(t, pool, 1, 78, 501, now.Add(-5*time.Second), now.Add(2*time.Minute))
	if _, err := pool.Exec(t.Context(), `
		insert into dict(kind,id,value) values(7,45,'Web Vitals');
		update events set kind=1,name_id=45,engagement_ms=1000 where path_id=2`); err != nil {
		t.Fatal(err)
	}
	m := session.NewMemory(2, nil)
	if n, err := rehydrate.Run(t.Context(), pool, m, now); err != nil || n != 2 {
		t.Fatalf("restored %d: %v", n, err)
	}
	s, ok := m.JoinSnapshot(session.Hit{SiteID: 1, VisitorID: 77, TS: now})
	if !ok || !s.Bounce || s.Events != 0 || s.EngagementMS != 0 || !s.Last.Equal(start) {
		t.Fatalf("visit after restart: %+v", s)
	}
	poll := realtime.RichSnapshot(m, 1, now)
	stream := m.LiveSnapshots([]session.LiveQuery{{SiteID: 1}}, realtime.LiveWindow, now)[0]
	if len(poll.RecentActivity) != 2 || len(stream.Recent) != 2 || poll.VisitorsLast30m != 2 || stream.VisitorsLast30m != 2 || len(poll.VisitorsPerMinute) != 30 || len(stream.VisitorsPerMinute) != 30 || poll.VisitorsPerMinute[29].Visitors != 1 || stream.VisitorsPerMinute[29].Visitors != 1 {
		t.Fatalf("after restart poll=%+v stream=%+v", poll, stream)
	}
}

func TestRestartIgnoresSessionlessRenewals(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Second)
	pool := migratedPool(t, now)
	for visitor := int64(1); visitor <= 3; visitor++ {
		insertEvents(t, pool, 1, visitor, 0, now.Add(-time.Minute))
	}
	if _, err := pool.Exec(t.Context(), `insert into dict(kind,id,value) values(7,46,'Stripe: Renewal');
		update events set kind=1,name_id=46,revenue_micros=1000000,revenue_currency='USD'`); err != nil {
		t.Fatal(err)
	}
	m := session.NewMemory(2, nil)
	if n, err := rehydrate.Run(t.Context(), pool, m, now); err != nil || n != 0 {
		t.Fatalf("restored %d sessions: %v", n, err)
	}
	if got := realtime.RichSnapshot(m, 1, now); got.ActiveVisitors != 0 || got.VisitorsLast30m != 0 || len(got.RecentActivity) != 0 {
		t.Fatalf("renewals created activity: %+v", got)
	}
}

func TestRestartPreservesStoredEntryAndVisitKey(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Microsecond)
	pool := migratedPool(t, now)
	start := now.Add(-time.Minute)
	insertEvents(t, pool, 1, 91, 900, start.Add(-time.Second), start)
	insertSessionRow(t, pool, 1, 91, 900, start, 2)
	if _, err := pool.Exec(t.Context(), "update sessions set entry_path=2"); err != nil {
		t.Fatal(err)
	}
	m := session.NewMemory(4, realClock{})
	if _, err := rehydrate.Run(t.Context(), pool, m, now); err != nil {
		t.Fatal(err)
	}
	touch(m, 91, now)
	if got := findSnapshot(t, m.Dirty(10), 900); got.Entry != 2 || !got.Start.Equal(start) {
		t.Fatalf("visit: %+v", got)
	}
}

func TestRestartQueuesAnEntryRecoveredFromEvents(t *testing.T) {
	now := time.Now().UTC().Truncate(time.Microsecond)
	pool := migratedPool(t, now)
	start := now.Add(-time.Minute)
	insertEvents(t, pool, 1, 91, 900, start, now)
	insertSessionRow(t, pool, 1, 91, 900, start, 0)
	if _, err := pool.Exec(t.Context(), `update sessions set entry_path=0,exit_path=0,events=1;
 update events set kind=1 where path_id=1`); err != nil {
		t.Fatal(err)
	}
	m := session.NewMemory(4, realClock{})
	if _, err := rehydrate.Run(t.Context(), pool, m, now); err != nil {
		t.Fatal(err)
	}
	if got := findSnapshot(t, m.Dirty(10), 900); got.Entry != 2 || got.Pageviews != 1 {
		t.Fatalf("visit: %+v", got)
	}
}

func TestRestartFlushesMissingAndBehindVisitsWithoutAnotherHit(t *testing.T) {
	ctx := t.Context()
	now := time.Date(2026, 10, 7, 12, 0, 0, 0, time.UTC)
	pool := migratedPool(t, now)
	start := now.Add(-time.Minute)
	insertEvents(t, pool, 1, 91, 900, start)
	insertEvents(t, pool, 1, 92, 901, start, start)
	insertSessionRow(t, pool, 1, 92, 901, start, 1)
	insertEvents(t, pool, 1, 93, 902, start)
	insertSessionRow(t, pool, 1, 93, 902, start, 1)
	if _, err := pool.Exec(ctx, `update events set kind=1,name_id=46 where session_id=900 or path_id=2`); err != nil {
		t.Fatal(err)
	}
	m := session.NewMemory(4, realClock{})
	if n, err := rehydrate.Run(ctx, pool, m, now); err != nil || n != 3 {
		t.Fatalf("restored %d visits: %v", n, err)
	}
	dirty := m.Dirty(10)
	if len(dirty) != 2 {
		t.Fatalf("want only the missing and behind visits, got %+v", dirty)
	}
	if s := findSnapshot(t, dirty, 900); s.Events != 1 || s.Pageviews != 0 || s.Entry != 0 || !s.Start.Equal(start) || !s.Last.Equal(start) {
		t.Fatalf("event-only visit: %+v", s)
	}
	if s := findSnapshot(t, dirty, 901); s.Events != 1 || s.Pageviews != 1 || s.Bounce || !s.Last.Equal(start) {
		t.Fatalf("visit with an unflushed event: %+v", s)
	}
}

func TestRestartClosesEventOnlyVisitWithoutAnotherHit(t *testing.T) {
	ctx := t.Context()
	now := time.Date(2026, 10, 7, 12, 0, 0, 0, time.UTC)
	pool := migratedPool(t, now)
	insertEvents(t, pool, 1, 91, 900, now.Add(-time.Minute))
	if _, err := pool.Exec(ctx, `update events set kind=1,name_id=46`); err != nil {
		t.Fatal(err)
	}
	m := session.NewMemory(1, realClock{})
	if _, err := rehydrate.Run(ctx, pool, m, now); err != nil {
		t.Fatal(err)
	}
	runCtx, cancel := context.WithCancel(ctx)
	cancel()
	if err := writer.New(pool, m, 10, time.Hour, time.Hour).Run(runCtx); err != nil {
		t.Fatal(err)
	}
	stats, err := closer.CloseDay(ctx, pool, []int32{1}, now.Truncate(24*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if stats.Sessions != 1 || stats.Custom != 1 {
		t.Fatalf("closed %d visits and %d custom events, want one of each", stats.Sessions, stats.Custom)
	}
	m = session.NewMemory(1, realClock{})
	if _, err := rehydrate.Run(ctx, pool, m, now); err != nil {
		t.Fatal(err)
	}
	if dirty := m.Dirty(10); len(dirty) != 0 {
		t.Fatalf("queued the stored visit again: %+v", dirty)
	}
}

func TestRestartKeepsStoredExitWhenOnlyEventCountIsBehind(t *testing.T) {
	now := time.Date(2026, 10, 7, 12, 0, 0, 0, time.UTC)
	pool := migratedPool(t, now)
	start := now.Add(-time.Minute)
	insertSessionRow(t, pool, 1, 91, 900, start, 1)
	insertEvents(t, pool, 1, 91, 900, start)
	if _, err := pool.Exec(t.Context(), `update events set kind=1,name_id=46`); err != nil {
		t.Fatal(err)
	}
	m := session.NewMemory(1, realClock{})
	if _, err := rehydrate.Run(t.Context(), pool, m, now); err != nil {
		t.Fatal(err)
	}
	if s := findSnapshot(t, m.Dirty(10), 900); s.Pageviews != 1 || s.Events != 1 || s.Exit != 1 {
		t.Fatalf("merged visit: %+v", s)
	}
}
