package sites

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/db"
	"supermetry/internal/rawclass"
	"supermetry/internal/testpg"
)

func TestLastEventAtBackfillsRetainedEventsOnlyOnce(t *testing.T) {
	pool, _ := testpg.New(t)
	ctx := context.Background()
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 10, 12, 12, 0, 0, 0, time.UTC)
	if err := db.EnsurePartitions(ctx, pool, now.AddDate(0, 0, -31), now.AddDate(0, 0, 1)); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `
insert into orgs(id,name,slug) overriding system value values(1,'Status','status');
insert into sites(id,org_id,public_id,name,timezone,retention_class) overriding system value values(1,1,'status000001','Status','UTC',30)`,
	); err != nil {
		t.Fatal(err)
	}
	retained := now.Add(-25 * time.Hour)
	if _, err := pool.Exec(ctx, `insert into events(site_id,retention_class,local_day,ts,visitor_id,session_id,kind) values(1,30,$1::timestamptz::date,$1,1,1,0)`, retained); err != nil {
		t.Fatal(err)
	}

	got, err := LastEventAt(ctx, pool, 1, db.Ret30, NewEventSearch())
	if err != nil {
		t.Fatal(err)
	}
	if got == nil || !got.Equal(retained) {
		t.Fatalf("backfilled last event=%v, want %s", got, retained)
	}

	newer := now.Add(-time.Hour)
	if _, err := pool.Exec(ctx, `insert into events(site_id,retention_class,local_day,ts,visitor_id,session_id,kind) values(1,30,$1::timestamptz::date,$1,2,2,0)`, newer); err != nil {
		t.Fatal(err)
	}
	got, err = LastEventAt(ctx, pool, 1, db.Ret30, NewEventSearch())
	if err != nil {
		t.Fatal(err)
	}
	if got == nil || !got.Equal(retained) {
		t.Fatalf("second lookup rescanned events: got %v, want stored %s", got, retained)
	}
}

// The last event of a site may be from before a change of its retention.
func TestLastEventAtAfterAChangeOfRetention(t *testing.T) {
	for name, change := range map[string]struct{ before, after db.RetentionClass }{
		"longer":  {db.Ret30, db.Ret365},
		"shorter": {db.Ret365, db.Ret30},
	} {
		t.Run(name, func(t *testing.T) {
			pool, _ := testpg.New(t)
			ctx := context.Background()
			if err := db.Migrate(ctx, pool); err != nil {
				t.Fatal(err)
			}
			last := time.Date(2026, 10, 12, 9, 0, 0, 0, time.UTC)
			if err := db.EnsurePartitions(ctx, pool, last, last.AddDate(0, 0, 1)); err != nil {
				t.Fatal(err)
			}
			if _, err := pool.Exec(ctx, `
insert into orgs(id,name,slug) overriding system value values(1,'Status','status');
insert into sites(id,org_id,public_id,name,timezone,retention_class) overriding system value values(1,1,'status000001','Status','UTC',30)`); err != nil {
				t.Fatal(err)
			}
			if _, err := pool.Exec(ctx, `insert into events(site_id,retention_class,local_day,ts,visitor_id,session_id,kind) values(1,$1,$2::timestamptz::date,$2,1,1,0)`, int16(change.before), last); err != nil {
				t.Fatal(err)
			}
			got, err := LastEventAt(ctx, pool, 1, change.after, NewEventSearch())
			if err != nil {
				t.Fatal(err)
			}
			if got == nil || !got.Equal(last) {
				t.Errorf("last event = %v, want %s", got, last)
			}
		})
	}
}

// A site that waits for its first event is asked about every few seconds. On a large
// server the search in all raw events must not hold that up, here behind a lock.
func TestLastEventAtDoesNotSearchTheEventsForLong(t *testing.T) {
	pool, _ := testpg.New(t)
	ctx := context.Background()
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	last := time.Date(2026, 10, 12, 9, 0, 0, 0, time.UTC)
	if err := db.EnsurePartitions(ctx, pool, last, last.AddDate(0, 0, 1)); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `
insert into orgs(id,name,slug) overriding system value values(1,'Status','status');
insert into sites(id,org_id,public_id,name,timezone,retention_class) overriding system value values(1,1,'status000001','Status','UTC',30),(2,1,'status000002','Waiting','UTC',30);
insert into sessions(site_id,retention_class,session_id,visitor_id,start,last,local_day) values(1,30,1,1,'2026-10-12 08:50Z','2026-10-12 09:00Z','2026-10-12')`); err != nil {
		t.Fatal(err)
	}
	// The classes are known already, so that only the search itself is measured.
	for site := range int32(2) {
		if _, err := rawclass.For(pool).Classes(ctx, site+1, db.Ret30); err != nil {
			t.Fatal(err)
		}
	}
	locked, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer locked.Rollback(ctx)
	if _, err := locked.Exec(ctx, `lock table events in access exclusive mode`); err != nil {
		t.Fatal(err)
	}
	short, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if got, err := LastEventAt(short, pool, 1, db.Ret30, NewEventSearch()); err != nil || got == nil || !got.Equal(last) {
		t.Errorf("last event of a site with visits = %v, %v; want %s", got, err, last)
	}
	if got, err := LastEventAt(short, pool, 2, db.Ret30, NewEventSearch()); err != nil || got != nil {
		t.Errorf("last event of a waiting site = %v, %v; want none", got, err)
	}
	var limit string
	if err := pool.QueryRow(ctx, `show statement_timeout`).Scan(&limit); err != nil || limit != "0" {
		t.Errorf("statement_timeout = %s, %v; want it unchanged", limit, err)
	}
}

// Lists of sites ask for each site that waits. They do not search the raw events each
// time, but show the first event at once.
func TestLastEventAtRemembersThatASiteWaits(t *testing.T) {
	pool, _ := testpg.New(t)
	ctx := context.Background()
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 10, 12, 9, 0, 0, 0, time.UTC)
	if err := db.EnsurePartitions(ctx, pool, at, at.AddDate(0, 0, 1)); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `
insert into orgs(id,name,slug) overriding system value values(1,'Status','status');
insert into sites(id,org_id,public_id,name,timezone,retention_class) overriding system value values(1,1,'status000001','Status','UTC',30),(2,1,'status000002','Other','UTC',30)`); err != nil {
		t.Fatal(err)
	}
	check := func(step string, siteID int32, want *time.Time) {
		t.Helper()
		got, err := LastEventAt(ctx, pool, siteID, db.Ret30, NewEventSearch())
		if err != nil || (got == nil) != (want == nil) || got != nil && !got.Equal(*want) {
			t.Errorf("%s: last event = %v, %v; want %v", step, got, err, want)
		}
	}
	check("no event", 1, nil)
	// Raw events alone show whether the search runs again; the writer also stores the row.
	if _, err := pool.Exec(ctx, `insert into events(site_id,retention_class,local_day,ts,visitor_id,session_id,kind) select site,30,$1::timestamptz::date,$1,1,1,0 from generate_series(1,2) site`, at); err != nil {
		t.Fatal(err)
	}
	check("shortly after", 1, nil)
	expectEventFound(t, pool, 2, at)

	first := at.Add(time.Minute)
	if _, err := pool.Exec(ctx, `insert into site_last_event(site_id,last_event_at) values(1,$1)`, first); err != nil {
		t.Fatal(err)
	}
	check("first event of the writer", 1, &first)

	if _, err := pool.Exec(ctx, `delete from site_last_event where site_id=1`); err != nil {
		t.Fatal(err)
	}
	waitingMu.Lock()
	waiting[waitingSite{pool, 1}] = time.Now()
	waitingMu.Unlock()
	expectEventFound(t, pool, 1, at)
}

// expectEventFound searches again if a search took longer than its limit, as it can on
// a busy machine.
func expectEventFound(t *testing.T, pool *pgxpool.Pool, siteID int32, want time.Time) {
	t.Helper()
	site := waitingSite{pool, siteID}
	if site.known(time.Now()) {
		t.Fatal("the site still counts as waiting")
	}
	for end := time.Now().Add(20 * time.Second); ; {
		got, err := LastEventAt(t.Context(), pool, siteID, db.Ret30, NewEventSearch())
		if err != nil {
			t.Fatal(err)
		}
		if got != nil {
			if !got.Equal(want) {
				t.Errorf("last event = %s, want %s", got, want)
			}
			return
		}
		if time.Now().After(end) {
			t.Fatal("no search finds the event")
		}
		waitingMu.Lock()
		delete(waiting, site)
		waitingMu.Unlock()
	}
}

func TestLastEventAtKeepsToTheTimeOfTheRequest(t *testing.T) {
	pool, _ := testpg.New(t)
	ctx := context.Background()
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 10, 12, 9, 0, 0, 0, time.UTC)
	if err := db.EnsurePartitions(ctx, pool, at, at.AddDate(0, 0, 1)); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `
insert into orgs(id,name,slug) overriding system value values(1,'Status','status');
insert into sites(id,org_id,public_id,name,timezone,retention_class) overriding system value values(1,1,'status000001','Status','UTC',30)`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `insert into events(site_id,retention_class,local_day,ts,visitor_id,session_id,kind) values(1,30,$1::timestamptz::date,$1,1,1,0)`, at); err != nil {
		t.Fatal(err)
	}
	if _, err := rawclass.For(pool).Classes(ctx, 1, db.Ret30); err != nil {
		t.Fatal(err)
	}
	site := waitingSite{pool, 1}
	look := func(step string, search *EventSearch, want *time.Time) {
		t.Helper()
		got, err := LastEventAt(ctx, pool, 1, db.Ret30, search)
		if err != nil || (got == nil) != (want == nil) || got != nil && !got.Equal(*want) {
			t.Errorf("%s: last event = %v, %v; want %v", step, got, err, want)
		}
		if site.known(time.Now()) {
			t.Errorf("%s: the site is remembered as waiting", step)
		}
	}
	look("no time left", &EventSearch{}, nil)

	locked, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer locked.Rollback(ctx)
	if _, err := locked.Exec(ctx, `lock table events in access exclusive mode`); err != nil {
		t.Fatal(err)
	}
	short := &EventSearch{left: eventsLimit / 2}
	look("a search cut short", short, nil)
	if short.left > eventsLimit/4 {
		t.Errorf("%s are left after a search that took nearly all", short.left)
	}
	if err := locked.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	expectEventFound(t, pool, 1, at)
}

func TestWaitingSitesAreForgotten(t *testing.T) {
	now := time.Now()
	old, recent := waitingSite{nil, 1}, waitingSite{nil, 2}
	old.remember(now.Add(-searchAgain))
	recent.remember(now)
	waitingMu.Lock()
	_, kept := waiting[old]
	waitingMu.Unlock()
	if kept || old.known(now) || !recent.known(now) {
		t.Errorf("expired entry kept: %t; known: %t and %t, want only the second", kept, old.known(now), recent.known(now))
	}
}
