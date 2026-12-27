package demo

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"supermetry/internal/platform/authz"
	"supermetry/internal/platform/store"
	"supermetry/internal/privacy"
	"supermetry/internal/realtime"
	"supermetry/internal/replay"
	"supermetry/internal/session"
	"supermetry/internal/sites"
	"supermetry/internal/synth"
	"supermetry/internal/writer"
)

type demoClock struct {
	mu  sync.RWMutex
	now time.Time
}

func (c *demoClock) Now() time.Time {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.now
}

func (c *demoClock) Set(now time.Time) {
	c.mu.Lock()
	c.now = now
	c.mu.Unlock()
}

type liveFixture struct {
	*seedFixture
	clock    *demoClock
	sessions *session.Memory
	stop     context.CancelFunc
	done     chan error
}

func newLiveFixture(t *testing.T, now time.Time) *liveFixture {
	t.Helper()
	seed := newSeedFixture(t)
	clock := &demoClock{now: now}
	sessions := session.NewMemory(4, clock)
	liveWriter := writer.New(seed.data.Pool, sessions, demoQueueSize, 5*time.Millisecond, 5*time.Millisecond)
	liveWriter.SetClock(clock)
	liveWriter.SetTrackingPolicy(privacy.Identified, seed.registry)
	ctx, stop := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- liveWriter.Run(ctx) }()

	seed.service.deps.Now = clock.Now
	seed.service.deps.Sessions = sessions
	seed.service.deps.Activity = sessions
	seed.service.deps.Writer = liveWriter
	t.Cleanup(func() {
		seed.service.Close()
		stop()
		if err := <-done; err != nil {
			t.Errorf("close live writer: %v", err)
		}
	})
	return &liveFixture{seedFixture: seed, clock: clock, sessions: sessions, stop: stop, done: done}
}

func TestTickShowsRealtime(t *testing.T) {
	day := time.Date(2026, 10, 10, 0, 0, 0, 0, time.UTC)
	model := synth.NewDemo(synth.DemoConfig{Seed: 123, TZ: time.UTC, Visitors: 40, Anchor: day})
	visits := model.Visits(day, day.AddDate(0, 0, 1))
	if len(visits) == 0 {
		t.Fatal("demo model returned no visits")
	}
	start := visits[len(visits)/2].Start.Add(-15 * time.Minute)
	f := newLiveFixture(t, start)
	site := f.create("UTC")
	if err := f.data.Pool.QueryRow(context.Background(), `update sites set demo_viewed_at=$2 where id=$1 returning id`, site.ID, start).Scan(new(int32)); err != nil {
		t.Fatal(err)
	}

	f.clock.Set(start.Add(15*time.Minute + time.Microsecond))
	if err := f.service.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	now := f.clock.Now()
	snapshot := realtime.RichSnapshot(f.sessions, site.ID, now)
	if snapshot.ActiveVisitors == 0 {
		t.Fatal("realtime active visitors = 0")
	}
	var liveThrough time.Time
	if err := f.data.Pool.QueryRow(context.Background(), `select demo_live_through from sites where id=$1`, site.ID).Scan(&liveThrough); err != nil {
		t.Fatal(err)
	}
	if !liveThrough.Equal(now) {
		t.Fatalf("demo_live_through = %s, want %s", liveThrough, now)
	}
}

func TestTickGapBackfillOnce(t *testing.T) {
	start := time.Date(2026, 10, 10, 12, 0, 0, 0, time.UTC)
	f := newLiveFixture(t, start)
	site := f.create("UTC")
	ctx := context.Background()
	before := eventCount(t, f, site.ID)

	f.clock.Set(start.Add(50 * time.Hour))
	now := f.clock.Now()
	if _, err := f.data.Pool.Exec(ctx, `update sites set demo_viewed_at=$2 where id=$1`, site.ID, now); err != nil {
		t.Fatal(err)
	}
	if err := f.service.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	wantAdded := generatedHitCount(f.service, site.ID, start, now)
	waitForEventCount(t, f, site.ID, before+wantAdded)
	if err := f.service.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	waitForEventCount(t, f, site.ID, before+wantAdded)

	var closedDays int
	if err := f.data.Pool.QueryRow(ctx, `
		select count(distinct day) from day_close
		where site_id=$1 and day in ('2026-10-10'::date,'2026-10-11'::date) and status='done'`, site.ID).Scan(&closedDays); err != nil {
		t.Fatal(err)
	}
	if closedDays != 2 {
		t.Fatalf("newly closed days = %d, want 2", closedDays)
	}
	var sessions, distinctSessions int
	if err := f.data.Pool.QueryRow(ctx, `
		select count(*),count(distinct session_id) from sessions where site_id=$1`, site.ID).Scan(&sessions, &distinctSessions); err != nil {
		t.Fatal(err)
	}
	if sessions != distinctSessions {
		t.Fatalf("sessions = %d, distinct session ids = %d", sessions, distinctSessions)
	}
}

func TestTickDoesNotDuplicateAfterLiveThroughUpdateFailure(t *testing.T) {
	start := time.Date(2026, 10, 10, 12, 0, 0, 0, time.UTC)
	f := newLiveFixture(t, start)
	site := f.create("UTC")
	ctx := context.Background()
	before := eventCount(t, f, site.ID)
	now := start.Add(20 * time.Minute)
	if _, err := f.data.Pool.Exec(ctx, `update sites set demo_viewed_at=$2 where id=$1`, site.ID, now); err != nil {
		t.Fatal(err)
	}
	f.clock.Set(now)
	wantErr := errors.New("live cursor unavailable")
	failed := false
	f.service.deps.SetLiveThrough = func(ctx context.Context, siteID int32, at time.Time) error {
		if !failed {
			failed = true
			return wantErr
		}
		return store.SetDemoLiveThrough(ctx, f.data.Pool, siteID, at)
	}
	if err := f.service.Tick(ctx); !errors.Is(err, wantErr) {
		t.Fatalf("first Tick error = %v, want cursor failure", err)
	}
	wantAdded := generatedHitCount(f.service, site.ID, start, now)
	waitForEventCount(t, f, site.ID, before+wantAdded)
	if err := f.service.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	waitForEventCount(t, f, site.ID, before+wantAdded)
}

func TestTickContinuesAfterOneSiteFails(t *testing.T) {
	start := time.Date(2026, 10, 10, 12, 0, 0, 0, time.UTC)
	f := newLiveFixture(t, start)
	first := f.create("UTC")
	var secondOrg int64
	if err := f.data.Pool.QueryRow(context.Background(), `insert into orgs(name,slug) values ('Second demo','second-demo') returning id`).Scan(&secondOrg); err != nil {
		t.Fatal(err)
	}
	second, err := f.service.Create(context.Background(), authz.Principal{OrgID: secondOrg, Role: authz.RoleOwner}, secondOrg, "UTC")
	if err != nil {
		t.Fatal(err)
	}
	f.service.Wait()
	now := start.Add(20 * time.Minute)
	if _, err := f.data.Pool.Exec(context.Background(), `update sites set demo_viewed_at=$2 where id=any($1)`, []int32{first.ID, second.ID}, now); err != nil {
		t.Fatal(err)
	}
	f.clock.Set(now)
	wantErr := errors.New("first site failed")
	f.service.deps.SetLiveThrough = func(ctx context.Context, siteID int32, at time.Time) error {
		if siteID == first.ID {
			return wantErr
		}
		return store.SetDemoLiveThrough(ctx, f.data.Pool, siteID, at)
	}
	if err := f.service.Tick(context.Background()); !errors.Is(err, wantErr) {
		t.Fatalf("Tick error = %v, want first-site failure", err)
	}
	var secondThrough time.Time
	if err := f.data.Pool.QueryRow(context.Background(), `select demo_live_through from sites where id=$1`, second.ID).Scan(&secondThrough); err != nil {
		t.Fatal(err)
	}
	if !secondThrough.Equal(now) {
		t.Fatalf("second site live through = %s, want %s", secondThrough, now)
	}
}

func TestTickSkipsUnviewed(t *testing.T) {
	start := time.Date(2026, 10, 10, 12, 0, 0, 0, time.UTC)
	f := newLiveFixture(t, start)
	site := f.create("UTC")
	ctx := context.Background()
	old := start.Add(-3*time.Hour - time.Nanosecond)
	if _, err := f.data.Pool.Exec(ctx, `update sites set demo_viewed_at=$2 where id=$1`, site.ID, old); err != nil {
		t.Fatal(err)
	}
	before := eventCount(t, f, site.ID)
	f.clock.Set(start.Add(15 * time.Minute))
	if err := f.service.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	if got := eventCount(t, f, site.ID); got != before {
		t.Fatalf("events = %d, want unchanged %d", got, before)
	}
	var liveThrough time.Time
	if err := f.data.Pool.QueryRow(ctx, `select demo_live_through from sites where id=$1`, site.ID).Scan(&liveThrough); err != nil {
		t.Fatal(err)
	}
	if !liveThrough.Equal(start) {
		t.Fatalf("demo_live_through = %s, want %s", liveThrough, start)
	}
}

func TestViewedThrottled(t *testing.T) {
	start := time.Date(2026, 10, 10, 12, 0, 0, 0, time.UTC)
	f := newLiveFixture(t, start)
	site := f.create("UTC")
	f.service.Viewed(site.ID)
	f.clock.Set(start.Add(time.Minute))
	f.service.Viewed(site.ID)

	var viewedAt time.Time
	if err := f.data.Pool.QueryRow(context.Background(), `select demo_viewed_at from sites where id=$1`, site.ID).Scan(&viewedAt); err != nil {
		t.Fatal(err)
	}
	if !viewedAt.Equal(start) {
		t.Fatalf("demo_viewed_at = %s, want first touch %s", viewedAt, start)
	}
	job := f.service.Job()
	if job.Name != "demo-live" || job.Every != 15*time.Second || job.Run == nil {
		t.Fatalf("job = %#v", job)
	}
}

func TestLiveVisitsUseVisitBoundariesForSessions(t *testing.T) {
	start := time.Date(2026, 10, 12, 12, 0, 0, 0, time.UTC)
	f := newLiveFixture(t, start)
	site := f.create("UTC")
	ctx := context.Background()
	visits := []synth.DemoVisit{
		{Start: start, VisitorKey: 77, Replay: true, Host: "www.demo.example", Hits: []synth.DemoHit{{Kind: 0, Path: "/"}}},
		{Start: start.Add(5 * time.Minute), VisitorKey: 77, Host: "www.demo.example", Hits: []synth.DemoHit{{Kind: 0, Path: "/pricing"}}},
	}
	before := eventCount(t, f, site.ID)
	if err := f.service.writeLive(ctx, mustDemoSite(t, f, site.ID), visits, start.Add(10*time.Minute)); err != nil {
		t.Fatal(err)
	}
	waitForEventCount(t, f, site.ID, before+len(visits))
	deadline := time.Now().Add(5 * time.Second)
	for {
		var sessions int
		if err := f.data.Pool.QueryRow(ctx, `select count(distinct session_id) from events where site_id=$1 and ts >= $2`, site.ID, start).Scan(&sessions); err != nil {
			t.Fatal(err)
		}
		var rows, replays int
		if err := f.data.Pool.QueryRow(ctx, `
			select count(distinct s.session_id), count(distinct r.session_id)
			from events e join sessions s using(site_id, session_id)
			left join replay_sessions r using(site_id, session_id)
			where e.site_id=$1 and e.ts >= $2`, site.ID, start).Scan(&rows, &replays); err != nil {
			t.Fatal(err)
		}
		if sessions == len(visits) && rows == len(visits) && replays == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("live sessions = %d, rows = %d, want %d of each and one replay, got %d replays", sessions, rows, len(visits), replays)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestTickDropsPendingVisitsForDeletedSite(t *testing.T) {
	start := time.Date(2026, 10, 10, 12, 0, 0, 0, time.UTC)
	f := newLiveFixture(t, start)
	site := f.create("UTC")
	f.service.busyPending[site.ID] = []pendingVisit{{visit: synth.DemoVisit{Start: start}}}
	if _, err := f.data.Pool.Exec(context.Background(), `update sites set deleted_at=now() where id=$1`, site.ID); err != nil {
		t.Fatal(err)
	}
	if err := f.registry.Invalidate(); err != nil {
		t.Fatal(err)
	}
	if err := f.service.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(f.service.busyPending) != 0 {
		t.Fatalf("busy pending visits after delete = %#v", f.service.busyPending)
	}
}

func TestBusyVisitsFillRealtimeOnce(t *testing.T) {
	now := time.Date(2026, 10, 11, 0, 2, 37, 0, time.UTC).In(time.FixedZone("project", -4*3600))
	const siteID = 7
	sessions := session.NewMemory(2, nil)
	service := New(Deps{Sessions: sessions})
	t.Cleanup(service.Close)
	model := synth.NewDemo(synth.DemoConfig{Seed: 123, TZ: now.Location(), Anchor: now})
	target := synth.BusyTarget(now)
	visits := service.busyVisits(siteID, model, now, true, target)
	for _, visit := range visits {
		for _, hit := range visit.Hits {
			at := visit.Start.Add(hit.Offset)
			if !at.After(now) && hit.Name != "Web Vitals" {
				sessions.RecordActivity(session.Activity{SiteID: siteID, Timestamp: at, VisitorID: int64(visit.VisitorKey), Kind: hit.Kind})
			}
		}
	}
	snapshot := realtime.RichSnapshot(sessions, siteID, now)
	if snapshot.ActiveVisitors != target || snapshot.VisitorsLast30m != len(visits) || len(visits) <= target {
		t.Fatalf("live = %d, last 30 minutes = %d, want %d live among %d distinct visits", snapshot.ActiveVisitors, snapshot.VisitorsLast30m, target, len(visits))
	}
	for _, bucket := range snapshot.VisitorsPerMinute {
		if bucket.Visitors == 0 {
			t.Errorf("no visitors at %v", bucket.Minute)
		}
	}
	if got := service.busyVisits(siteID, model, now, true, 0); len(got) != 0 {
		t.Fatalf("watching again added %d visits", len(got))
	}
	if got := service.busySeq[siteID]; got != uint64(target) {
		t.Fatalf("history advanced live sequence to %d, want %d", got, target)
	}
}

func TestTickBusyWhileWatched(t *testing.T) {
	tz, err := time.LoadLocation("Asia/Kolkata")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 10, 11, 3, 0, 0, 0, tz)
	f := newLiveFixture(t, now)
	site := f.create("Asia/Kolkata")
	ctx := context.Background()

	f.service.Heartbeat(site.ID)
	if err := f.service.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	assertRealtimeRange(t, f, site.ID, now)
	snapshot := realtime.RichSnapshot(f.sessions, site.ID, now)
	stream := f.sessions.LiveSnapshots([]session.LiveQuery{{SiteID: site.ID, Details: true}}, realtime.LiveWindow, now)[0]
	for name, devices := range map[string][]session.ActiveValue{"poll": snapshot.Devices, "stream": stream.Details.Devices} {
		ranked := 0
		for _, device := range devices {
			ranked += device.Visitors
		}
		if ranked != snapshot.VisitorsLast30m || ranked <= snapshot.ActiveVisitors {
			t.Fatalf("%s ranked %d visitors after history fill, want %d including earlier visits (%d live)", name, ranked, snapshot.VisitorsLast30m, snapshot.ActiveVisitors)
		}
	}
	waitForRecentEvents(t, f, site.ID, now.Add(-5*time.Minute))

	for tick := 1; tick <= 6; tick++ {
		now = now.Add(15 * time.Second)
		f.clock.Set(now)
		if tick%2 == 0 {
			f.service.Heartbeat(site.ID)
		}
		if err := f.service.Tick(ctx); err != nil {
			t.Fatal(err)
		}
		assertRealtimeRange(t, f, site.ID, now)
	}
	waitForNoDuplicateEvents(t, f, site.ID)
}

func TestTickBusyUsesDistinctKeysWithinOneBucket(t *testing.T) {
	now := time.Date(2026, 10, 11, 12, 0, 0, 0, time.UTC)
	f := newLiveFixture(t, now)
	site := f.create("UTC")
	ctx := context.Background()
	f.service.Heartbeat(site.ID)
	if err := f.service.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	firstKeys := make(map[uint64]struct{})
	for _, pending := range f.service.busyPending[site.ID] {
		firstKeys[pending.visit.VisitorKey] = struct{}{}
	}
	if len(firstKeys) == 0 {
		t.Fatal("first busy tick retained no in-progress visits")
	}
	f.sessions.Expire(now.Add(session.IdleTimeout + time.Hour))

	if err := f.service.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	newVisits := 0
	for _, pending := range f.service.busyPending[site.ID] {
		if pending.visit.Start.Before(now.Add(-15 * time.Second)) {
			continue
		}
		newVisits++
		if _, reused := firstKeys[pending.visit.VisitorKey]; reused {
			t.Fatalf("busy visitor key %d was reused within one scheduler bucket", pending.visit.VisitorKey)
		}
	}
	if newVisits == 0 {
		t.Fatal("second busy tick created no replacement visits")
	}
	waitForNoDuplicateEvents(t, f, site.ID)
}

func TestTickBusyStopsWhenNotWatched(t *testing.T) {
	tz, err := time.LoadLocation("Asia/Kolkata")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 10, 11, 3, 0, 0, 0, tz)
	f := newLiveFixture(t, now)
	site := f.create("Asia/Kolkata")
	ctx := context.Background()
	f.service.Heartbeat(site.ID)
	if err := f.service.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	waitForRecentEvents(t, f, site.ID, now.Add(-5*time.Minute))
	before := settledBusyEventCount(t, f, site.ID)

	now = now.Add(heartbeatTTL + time.Second)
	f.clock.Set(now)
	if err := f.service.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	if len(f.service.busyPending[site.ID]) != 0 {
		t.Fatalf("busy pending after heartbeat expiry = %d, want 0", len(f.service.busyPending[site.ID]))
	}
	time.Sleep(20 * time.Millisecond)
	if got := busyEventCount(t, f, site.ID); got != before {
		t.Fatalf("busy events after heartbeat expiry = %d, want unchanged %d", got, before)
	}

	now = now.Add(5*time.Minute + time.Second)
	f.clock.Set(now)
	if err := f.service.Tick(ctx); err != nil {
		t.Fatal(err)
	}
	if active := realtime.RichSnapshot(f.sessions, site.ID, now).ActiveVisitors; active >= 10 {
		t.Fatalf("realtime active visitors after watching stopped = %d, want below 10", active)
	}
}

func mustDemoSite(t *testing.T, f *liveFixture, siteID int32) sites.Site {
	t.Helper()
	site, err := f.service.site(siteID)
	if err != nil {
		t.Fatal(err)
	}
	return site
}

func eventCount(t *testing.T, f *liveFixture, siteID int32) int {
	t.Helper()
	var count int
	if err := f.data.Pool.QueryRow(context.Background(), `select count(*) from events where site_id=$1`, siteID).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

func waitForEventCount(t *testing.T, f *liveFixture, siteID int32, want int) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		if got := eventCount(t, f, siteID); got == want {
			return
		} else if got > want || time.Now().After(deadline) {
			t.Fatalf("events = %d, want %d", got, want)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func waitForRecentEvents(t *testing.T, f *liveFixture, siteID int32, after time.Time) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		var count int
		if err := f.data.Pool.QueryRow(context.Background(), `select count(*) from events where site_id=$1 and ts>$2`, siteID, after).Scan(&count); err != nil {
			t.Fatal(err)
		}
		if count > 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatal("no recent busy events reached the database")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func waitForNoDuplicateEvents(t *testing.T, f *liveFixture, siteID int32) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		var duplicates int
		if err := f.data.Pool.QueryRow(context.Background(), `
			select count(*) from (
				select session_id,ts,kind from events where site_id=$1
				group by session_id,ts,kind having count(*) > 1
			) duplicated`, siteID).Scan(&duplicates); err != nil {
			t.Fatal(err)
		}
		if duplicates == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("duplicate event groups = %d", duplicates)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// settledBusyEventCount waits until the writer has stored the whole tick: no new events for half a second.
func settledBusyEventCount(t *testing.T, f *liveFixture, siteID int32) int {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	count, since := busyEventCount(t, f, siteID), time.Now()
	for time.Since(since) < 500*time.Millisecond {
		if time.Now().After(deadline) {
			t.Fatalf("events still arrive after 10 s: %d", count)
		}
		time.Sleep(20 * time.Millisecond)
		if got := busyEventCount(t, f, siteID); got != count {
			count, since = got, time.Now()
		}
	}
	return count
}

func busyEventCount(t *testing.T, f *liveFixture, siteID int32) int {
	t.Helper()
	var count int
	if err := f.data.Pool.QueryRow(context.Background(), `
		select count(*) from events where site_id=$1 and visitor_id >= $2`,
		siteID, int64(uint64(1)<<62),
	).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

func assertRealtimeRange(t *testing.T, f *liveFixture, siteID int32, now time.Time) {
	t.Helper()
	active := realtime.RichSnapshot(f.sessions, siteID, now).ActiveVisitors
	if active < 10 || active > 24 {
		t.Fatalf("realtime active visitors = %d, want 10..24", active)
	}
}

func generatedHitCount(service *Service, siteID int32, from, to time.Time) int {
	site, _ := service.deps.Registry.Site(siteID)
	anchor := time.Date(from.In(site.TZ).Year(), from.In(site.TZ).Month(), from.In(site.TZ).Day(), 0, 0, 0, 0, site.TZ)
	model := synth.NewDemo(synth.DemoConfig{Seed: service.deps.Seed, TZ: site.TZ, Visitors: service.deps.Visitors, Anchor: anchor})
	gapEnd := to.Add(-5 * time.Minute)
	count := 0
	for _, visit := range model.Visits(from, gapEnd) {
		count += len(visit.Hits)
	}
	for _, visit := range model.Visits(gapEnd, to) {
		for _, hit := range visit.Hits {
			if !visit.Start.Add(hit.Offset).After(to) {
				count++
			}
		}
	}
	return count
}

func TestLiveWebVitalsDoNotCountAsActivity(t *testing.T) {
	start := time.Date(2026, 10, 12, 12, 0, 0, 0, time.UTC)
	f := newLiveFixture(t, start)
	site := f.create("UTC")
	visits := []synth.DemoVisit{{Start: start, VisitorKey: 77, Host: "www.demo.example", Hits: []synth.DemoHit{
		{Kind: 0, Path: "/", Offset: time.Second},
		{Kind: 1, Path: "/", Name: "Web Vitals", Offset: time.Minute},
	}}}
	if err := f.service.writeLive(t.Context(), mustDemoSite(t, f, site.ID), visits, start.Add(2*time.Minute)); err != nil {
		t.Fatal(err)
	}
	got := f.sessions.RealtimeSnapshot(site.ID, start.Add(2*time.Minute))
	if got.Pageviews != 1 || len(got.Events) != 0 {
		t.Fatalf("live demo activity: %+v", got)
	}
}

func TestTickPreservesUnrelatedSessions(t *testing.T) {
	now := time.Date(2026, 10, 11, 12, 0, 0, 0, time.UTC)
	f := newLiveFixture(t, now)
	site := f.create("UTC")
	real := site.ID + 1
	hit := session.Hit{SiteID: real, VisitorID: 77, PathID: 1, LocalDay: localMidnight(now, time.UTC), TS: now.Add(-20 * time.Minute)}
	first := f.sessions.Touch(hit)
	f.sessions.RecordActivity(session.Activity{SiteID: real, Timestamp: hit.TS, VisitorID: hit.VisitorID})
	f.service.Heartbeat(site.ID)
	if err := f.service.Tick(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := realtime.RichSnapshot(f.sessions, real, now).VisitorsLast30m; got != 1 {
		t.Fatalf("real visitors after demo tick = %d, want 1", got)
	}
	hit.TS = now
	if next := f.sessions.Touch(hit); next.SessionID != first.SessionID {
		t.Fatalf("demo tick split session %d into %d", first.SessionID, next.SessionID)
	}
}

func TestBusyVisitsStayInLocalDay(t *testing.T) {
	tz := time.FixedZone("project", 5*3600+45*60)
	midnight := time.Date(2026, 10, 11, 0, 0, 0, 0, tz)
	model := synth.NewDemo(synth.DemoConfig{Seed: 123, TZ: tz, Anchor: midnight})
	s := New(Deps{Sessions: session.NewMemory(2, nil)})
	t.Cleanup(s.Close)
	for _, elapsed := range []time.Duration{0, 3 * time.Second, 10 * time.Minute} {
		now := midnight.Add(elapsed)
		for _, warm := range []bool{true, false} {
			visits := s.busyVisits(7, model, now, warm, synth.BusyTarget(now))
			if len(visits) < synth.BusyTarget(now) {
				t.Fatal("missing live visits")
			}
			for _, v := range visits {
				if v.Start.Before(midnight) || v.Start.After(now) {
					t.Fatalf("visit at %v outside [%v, %v]", v.Start, midnight, now)
				}
			}
		}
	}
}

func TestRenewedWatchFillsRecentMinutesWithinLimit(t *testing.T) {
	now := time.Date(2026, 10, 11, 12, 0, 37, 0, time.UTC)
	model := synth.NewDemo(synth.DemoConfig{Seed: 123, Anchor: now})
	target := synth.BusyTarget(now)
	for extra := 0; extra <= 2; extra++ {
		sessions := session.NewMemory(2, nil)
		s := New(Deps{Sessions: sessions})
		t.Cleanup(s.Close)
		for i := range target + extra {
			sessions.RecordActivity(session.Activity{SiteID: 7, VisitorID: int64(i + 1), Timestamp: now.Add(-4 * time.Minute)})
		}
		for _, v := range s.busyVisits(7, model, now, true, -extra) {
			for _, h := range v.Hits {
				at := v.Start.Add(h.Offset)
				if !at.After(now) && h.Name != "Web Vitals" {
					sessions.RecordActivity(session.Activity{SiteID: 7, VisitorID: int64(v.VisitorKey), Kind: h.Kind, Timestamp: at})
				}
			}
		}
		snapshot := realtime.RichSnapshot(sessions, 7, now)
		if snapshot.ActiveVisitors > target+2 {
			t.Fatalf("live visitors = %d, target %d", snapshot.ActiveVisitors, target)
		}
		if extra < 2 {
			for _, bucket := range snapshot.VisitorsPerMinute {
				if bucket.Visitors == 0 {
					t.Errorf("target + %d: missing minute %v", extra, bucket.Minute)
				}
			}
		}
	}
}

func TestBusyVisitorsAfterRestartAndRenewal(t *testing.T) {
	now := time.Date(2026, 10, 11, 0, 0, 1, 0, time.UTC)
	model := synth.NewDemo(synth.DemoConfig{Seed: 123, Anchor: now})
	seen := make(map[uint64]bool)
	for range 2 {
		s := New(Deps{Sessions: session.NewMemory(2, nil)})
		t.Cleanup(s.Close)
		for range 2 {
			visits := s.busyVisits(7, model, now, true, 10)
			if len(visits) != 10 {
				t.Fatalf("got %d visits at midnight, want 10", len(visits))
			}
			for _, visit := range visits {
				if seen[visit.VisitorKey] {
					t.Fatal("reused a live visitor after restarting or renewing the watch")
				}
				seen[visit.VisitorKey] = true
			}
			now = now.Add(time.Second)
		}
	}
}

func TestLocalMidnightAtClockChange(t *testing.T) {
	for _, tc := range []struct {
		zone  string
		first time.Time
	}{
		{"America/Santiago", time.Date(2026, 9, 6, 4, 0, 0, 0, time.UTC)},
		{"America/Havana", time.Date(2026, 11, 1, 4, 0, 0, 0, time.UTC)},
	} {
		t.Run(tc.zone, func(t *testing.T) {
			loc, err := time.LoadLocation(tc.zone)
			if err != nil {
				t.Fatal(err)
			}
			for _, elapsed := range []time.Duration{10 * time.Minute, 70 * time.Minute} {
				at := tc.first.Add(elapsed)
				if got := localMidnight(at, loc); !got.Equal(tc.first) {
					t.Fatalf("day of %v starts at %v, want %v", at.In(loc), got, tc.first.In(loc))
				}
			}
		})
	}
}

func TestFallingBusyTargetLetsVisitorsAgeOut(t *testing.T) {
	now := time.Date(2026, 10, 11, 18, 0, 0, 0, time.UTC)
	sessions := session.NewMemory(2, nil)
	s := New(Deps{Sessions: sessions})
	t.Cleanup(s.Close)
	site := sites.Site{ID: 7, TZ: time.UTC}
	s.watched[site.ID] = now
	s.busyWatching[site.ID] = true
	previous := synth.BusyTarget(now.Add(-time.Minute)) + 1
	if previous <= synth.BusyTarget(now)+2 {
		t.Fatal("expected a drop of more than two visitors")
	}
	for i := range previous {
		sessions.RecordActivity(session.Activity{SiteID: site.ID, VisitorID: int64(i + 1), Timestamp: now.Add(-time.Minute)})
	}
	if err := s.writeBusy(context.Background(), site, synth.NewDemo(synth.DemoConfig{Anchor: now}), now); err != nil {
		t.Fatal(err)
	}
	if got := realtime.RichSnapshot(sessions, site.ID, now).ActiveVisitors; got != previous {
		t.Fatalf("live after target drop = %d, want %d", got, previous)
	}
	if got := realtime.RichSnapshot(sessions, site.ID, now.Add(realtime.LiveWindow)).ActiveVisitors; got != 0 {
		t.Fatalf("still live after window = %d", got)
	}
}

type failingReplayStore struct {
	replay.BlobStore
	keys []string
}

func (b *failingReplayStore) Append(ctx context.Context, key string, r io.Reader) (int64, error) {
	b.keys = append(b.keys, key)
	if len(b.keys) == 2 || b.BlobStore == nil {
		return 0, io.ErrShortWrite
	}
	return b.BlobStore.Append(ctx, key, r)
}

func TestLiveReplayRetriesOnlyFailedRecording(t *testing.T) {
	now := time.Date(2026, 10, 12, 12, 0, 0, 0, time.UTC)
	f := newLiveFixture(t, now)
	site := mustDemoSite(t, f, f.create("UTC").ID)
	store := &failingReplayStore{BlobStore: f.service.deps.Blobs}
	f.service.deps.Blobs = store
	before := eventCount(t, f, site.ID)
	visit := synth.DemoVisit{Start: now, VisitorKey: 77, Replay: true, Host: "www.demo.example", Hits: []synth.DemoHit{{Path: "/"}}}
	other := visit
	other.VisitorKey++
	if err := f.service.writeLive(t.Context(), site, []synth.DemoVisit{visit, other}, now); !errors.Is(err, io.ErrShortWrite) {
		t.Fatalf("write error = %v", err)
	}
	if err := f.service.writeLive(t.Context(), site, nil, now.Add(demoJobInterval)); err != nil {
		t.Fatal(err)
	}
	if len(store.keys) != 3 || store.keys[0] == store.keys[1] || store.keys[1] != store.keys[2] {
		t.Fatalf("expected only the second recording to be retried, got %v", store.keys)
	}
	if len(f.service.pending[site.ID]) != 0 {
		t.Fatal("completed visits still pending")
	}
	waitForEventCount(t, f, site.ID, before+2)
}

func TestCloseBoundsSeedWaitAndSkipsLateRecordings(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		store := &failingReplayStore{}
		s := New(Deps{Blobs: store, Index: replay.NewIndexWriter(nil, time.Second, nil)})
		start := time.Now()
		s.pending[1] = []pendingVisit{{
			visit: synth.DemoVisit{Start: start, Replay: true, Hits: []synth.DemoHit{{Path: "/"}, {Offset: time.Hour}}},
			next:  1, sessionID: 42, localDay: start,
		}}
		s.wg.Go(func() { time.Sleep(6 * time.Second) })
		s.Close()
		if elapsed := time.Since(start); elapsed >= 5*time.Second {
			t.Errorf("Close took %s", elapsed)
		}
		s.Wait()
		synctest.Wait()
		if len(store.keys) != 0 {
			t.Fatal("started a recording after the shutdown deadline")
		}
	})
}

func TestLiveReplayWaitsForLastHit(t *testing.T) {
	blobs, err := replay.NewDiskStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	s := Service{deps: Deps{Blobs: blobs, Index: replay.NewIndexWriter(nil, time.Second, nil)}}
	start := time.Date(2026, 10, 12, 23, 59, 0, 0, time.UTC)
	pending := pendingVisit{
		visit: synth.DemoVisit{Start: start, Replay: true, Hits: []synth.DemoHit{{Path: "/"}, {Kind: 2, Offset: 2 * time.Minute}}},
		next:  1, sessionID: 42, localDay: start,
	}
	key := replay.SessionKey(1, pending.localDay, pending.sessionID)
	if err := s.writeLiveReplay(t.Context(), 1, &pending); err != nil {
		t.Fatal(err)
	}
	if _, err := blobs.Size(t.Context(), key); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("unfinished replay on disk: %v", err)
	}
	pending.next++
	if err := s.writeLiveReplay(t.Context(), 1, &pending); err != nil {
		t.Fatal(err)
	}
	if size, err := blobs.Size(t.Context(), key); err != nil || size == 0 {
		t.Fatalf("completed replay size %d: %v", size, err)
	}
}

func TestHistoryReplayStopsAtCutoff(t *testing.T) {
	start := time.Date(2026, 10, 12, 23, 59, 0, 0, time.UTC)
	recording := demoReplay{visit: synth.DemoVisit{Start: start, Hits: []synth.DemoHit{
		{Path: "/"}, {Kind: 2, Offset: 30 * time.Second}, {Path: "/next", Offset: time.Minute},
	}}}
	recording.trimAfter(start.Add(30 * time.Second))
	if got := len(recording.visit.Hits); got != 2 {
		t.Fatalf("recording has %d hits, want both hits up to and including cutoff", got)
	}
}

func TestInterruptedLiveReplay(t *testing.T) {
	for _, reason := range []string{"heartbeat", "shutdown", "busy shutdown"} {
		t.Run(reason, func(t *testing.T) {
			blobs, err := replay.NewDiskStore(t.TempDir())
			if err != nil {
				t.Fatal(err)
			}
			start := time.Date(2026, 10, 12, 23, 59, 0, 0, time.UTC)
			now := start.Add(time.Minute)
			s := New(Deps{Blobs: blobs, Index: replay.NewIndexWriter(nil, time.Second, nil), Now: func() time.Time { return now }})
			p := pendingVisit{visit: synth.DemoVisit{Start: start, Replay: true, Hits: []synth.DemoHit{
				{Path: "/"}, {Kind: 2, Offset: 30 * time.Second}, {Path: "/future", Offset: 2 * time.Minute}, {Path: "/later", Offset: 3 * time.Minute},
			}}, next: 2, sessionID: 42, localDay: start}
			if reason == "shutdown" {
				p.next++
				s.pending[1] = []pendingVisit{p}
			} else {
				s.busyPending[1] = []pendingVisit{p}
			}
			if reason == "heartbeat" {
				if err := s.writeBusy(t.Context(), sites.Site{ID: 1}, nil, now); err != nil {
					t.Fatal(err)
				}
			} else {
				s.Close()
			}
			key := replay.SessionKey(1, start, 42)
			p.visit.Hits = p.visit.Hits[:2]
			file, err := blobs.Open(t.Context(), key)
			if err != nil {
				t.Fatal(err)
			}
			defer file.Close()
			got, err := io.ReadAll(file)
			if err != nil {
				t.Fatal(err)
			}
			if !bytes.Equal(got, synth.DemoRecording(p.visit)) {
				t.Fatal("recording does not match the first two hits")
			}
		})
	}
}
