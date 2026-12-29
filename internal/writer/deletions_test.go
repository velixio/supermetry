package writer

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/closer"
	"supermetry/internal/db"
	"supermetry/internal/dict"
	"supermetry/internal/privacy"
	"supermetry/internal/session"
	"supermetry/internal/sites"
	"supermetry/internal/testpg"
)

func deletionFixture(t *testing.T) (*pgxpool.Pool, *Writer, time.Time) {
	t.Helper()
	pool, _ := testpg.New(t)
	ctx := context.Background()
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	day := utcDay(time.Now()).AddDate(0, 0, -1)
	if err := db.EnsurePartitions(ctx, pool, day, day.AddDate(0, 0, 2)); err != nil {
		t.Fatal(err)
	}
	for _, sql := range []string{
		`insert into orgs(id,name,slug) overriding system value values (1,'Org','org')`,
		`insert into sites(id,org_id,public_id,name,timezone,retention_class) overriding system value values (1,1,'late00000001','Site','UTC',30)`,
	} {
		if _, err := pool.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	w := New(pool, nil, 10, time.Second, time.Second)
	w.dayCloseLockWait = time.Minute
	w.SetTrackingPolicy(privacy.Identified, reliabilityRegistry{site: sites.Site{ID: 1, PublicID: "late00000001", TZ: time.UTC, ProfilesEnabled: true}})
	return pool, w, day
}

// The event of a late visit is stored first, and the day is closed again before
// the visit follows.
func TestALateVisitReachesItsClosedDay(t *testing.T) {
	pool, w, day := deletionFixture(t)
	ctx := context.Background()
	at := day.Add(9 * time.Hour)
	closeDay := func(wantDirty, wantClosed int) {
		t.Helper()
		var dirty, closed int
		if err := pool.QueryRow(ctx, `select count(*) from dirty_day where site_id=1 and day=$1`, day).Scan(&dirty); err != nil {
			t.Fatal(err)
		}
		if _, err := closer.CloseDay(ctx, pool, []int32{1}, day); err != nil {
			t.Fatal(err)
		}
		if err := pool.QueryRow(ctx, `select count(*) from sessions_closed where site_id=1 and day=$1`, day).Scan(&closed); err != nil {
			t.Fatal(err)
		}
		if dirty != wantDirty || closed != wantClosed {
			t.Errorf("%d dirty days, %d closed visits; want %d, %d", dirty, closed, wantDirty, wantClosed)
		}
	}
	event := func(id int64) Event {
		return Event{Hit: session.Hit{SiteID: 1, Retention: db.Ret30, LocalDay: day, TS: at, VisitorID: id}, SessionID: id}
	}
	visit := func(id int64, day time.Time) session.Snapshot {
		return session.Snapshot{SiteID: 1, SessionID: id, VisitorID: id, Retention: db.Ret30, Start: at, Last: at, LocalDay: day, Pageviews: 1}
	}
	if err := w.copyEvents(ctx, []Event{event(1)}); err != nil {
		t.Fatal(err)
	}
	if err := w.upsertSessions(ctx, []session.Snapshot{visit(1, day)}); err != nil {
		t.Fatal(err)
	}
	closeDay(0, 1)
	if err := w.copyEvents(ctx, []Event{event(2)}); err != nil {
		t.Fatal(err)
	}
	closeDay(1, 1)
	if err := w.upsertSessions(ctx, []session.Snapshot{visit(2, day)}); err != nil {
		t.Fatal(err)
	}
	closeDay(1, 2)
	closeDay(0, 2)

	// Visits of today do not wait for a day that is being closed.
	closing, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer closing.Rollback(ctx)
	if _, err := closing.Exec(ctx, `select pg_advisory_xact_lock($1)`, dayCloseLockID); err != nil {
		t.Fatal(err)
	}
	short, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err := w.upsertSessions(short, []session.Snapshot{visit(3, utcDay(time.Now()))}); err != nil {
		t.Errorf("a visit of today: %v", err)
	}
}

func TestRowsThatWaitFollowDeletions(t *testing.T) {
	const spam, news = 101, 102
	hash := sha256.Sum256([]byte("customer-1"))
	now := time.Now()
	early, afterwards := now.Add(-time.Hour), now.Add(-2*time.Minute) // the deletions end between them

	for name, c := range map[string]struct {
		deletion         string
		events, sessions string // the visits that are left
	}{
		"purge by source":            {`insert into data_purge_requests(site_id,from_day,to_day,source,status,requested_by,completed_at) values (1,$1,$1,'SPAM.test','done','user:1',$2)`, "3 4 5 6", "3 4 5 6"},
		"purge by country, not over": {`insert into data_purge_requests(site_id,from_day,to_day,country,status,requested_by,settle_after) values (1,$1,$1,'BR','settling','user:1',$2)`, "1 2 4 5 6", "1 2 4 5 6"},
		"purge of another day":       {`insert into data_purge_requests(site_id,from_day,to_day,source,status,requested_by,completed_at) values (1,$1::date-3,$1::date-3,'spam.test','done','user:1',$2)`, "1 2 3 4 5 6", "1 2 3 4 5 6"},
		"purge that failed":          {`insert into data_purge_requests(site_id,from_day,to_day,source,status,requested_by,completed_at) values (1,$1,$1,'spam.test','failed','user:1',$2)`, "1 2 3 4 5 6", "1 2 3 4 5 6"},
		"erasure of a profile":       {`with t as (insert into profile_tombstones(site_id,external_hash,erased_at) select 1,$3,$2 where $1::date is not null) insert into profile_erasure_requests(site_id,profile_id,external_hash,status,requested_by,completed_at) values (1,7,$3,'done','user:1',$2)`, "1 2 3 5 6", "1 2 3 5 6"},
		"erasure of the whole site":  {`update sites set deleted_at=$2,erasure_started_at=$2 where id=1 and $1::date is not null`, "6", "6"},
		"no deletion":                {``, "1 2 3 4 5 6", "1 2 3 4 5 6"},
	} {
		t.Run(name, func(t *testing.T) {
			pool, w, day := deletionFixture(t)
			ctx := context.Background()
			at := day.Add(9 * time.Hour)
			if _, err := pool.Exec(ctx, `insert into dict(id,kind,value) overriding system value values ($1,$3,'spam.test'),($2,$3,'news.test')`, spam, news, int16(dict.Source)); err != nil {
				t.Fatal(err)
			}
			event := func(id int64, received time.Time) Event {
				return Event{Hit: session.Hit{SiteID: 1, Retention: db.Ret30, LocalDay: day, TS: at, VisitorID: id}, SessionID: id, received: received}
			}
			visit := func(id int64, source int32, country string, received time.Time) session.Snapshot {
				return session.Snapshot{SiteID: 1, SessionID: id, VisitorID: id, Retention: db.Ret30, Start: at, Last: at.Add(time.Minute), LocalDay: day,
					Source: source, Country: country, Received: received}
			}
			// Visits 1 and 2 came from the unwanted source, 3 from the country, and 4 is
			// of the profile. 5 came after the deletion, and 6 did not have to wait.
			customer := event(4, early)
			customer.ProfileExternalID = "customer-1"
			// Stored in time: an event of visit 1, and visit 4.
			if err := w.copyEvents(ctx, []Event{event(1, time.Time{})}); err != nil {
				t.Fatal(err)
			}
			if err := w.upsertSessions(ctx, []session.Snapshot{visit(4, news, "DE", time.Time{})}); err != nil {
				t.Fatal(err)
			}
			if _, err := closer.CloseDay(ctx, pool, []int32{1}, day); err != nil {
				t.Fatal(err)
			}
			if c.deletion != "" {
				args := []any{day, now.Add(-10 * time.Minute)}
				if name == "erasure of a profile" {
					args = append(args, hash[:])
				}
				if _, err := pool.Exec(ctx, c.deletion, args...); err != nil {
					t.Fatal(err)
				}
			}
			visits := []session.Snapshot{visit(1, spam, "DE", early), visit(2, spam, "DE", early), visit(3, news, "BR", early),
				visit(4, news, "DE", early), visit(5, spam, "DE", afterwards), visit(6, spam, "DE", now)}
			events := []Event{event(1, early), event(2, early), event(3, early), customer, event(5, afterwards), event(6, now)}
			// Events and visits can come in both orders.
			if err := w.upsertSessions(ctx, visits[:1]); err != nil {
				t.Fatal(err)
			}
			if err := w.copyEvents(ctx, events); err != nil {
				t.Fatal(err)
			}
			if err := w.upsertSessions(ctx, visits[1:]); err != nil {
				t.Fatal(err)
			}
			if name == "erasure of the whole site" {
				if err := w.upsertHeatmaps(ctx, map[heatmapCell]int32{{siteID: 1, day: day}: 1}); err != nil {
					t.Fatal(err)
				}
				// What was stored in time is left to the erasure.
				if _, err := pool.Exec(ctx, `with e as (delete from events where session_id=1) delete from sessions where session_id=4`); err != nil {
					t.Fatal(err)
				}
			}
			for sql, want := range map[string]string{
				`select coalesce(string_agg(distinct session_id::text,' '),'') from events`:   c.events,
				`select coalesce(string_agg(distinct session_id::text,' '),'') from sessions`: c.sessions,
				`select coalesce(sum(clicks),0)::text from heatmap_cells`:                     "0",
				`select count(*)::text from profiles`:                                         map[bool]string{true: "0", false: "1"}[name == "erasure of a profile" || name == "erasure of the whole site"],
			} {
				var got string
				if err := pool.QueryRow(ctx, sql).Scan(&got); err != nil || got != want {
					t.Errorf("%s = %q, %v; want %q", sql, got, err, want)
				}
			}
			if _, err := closer.CloseDay(ctx, pool, []int32{1}, day); err != nil {
				t.Fatal(err)
			}
			var closed string
			if err := pool.QueryRow(ctx, `select coalesce(string_agg(session_id::text,' ' order by session_id),'') from sessions_closed`).Scan(&closed); err != nil || closed != c.sessions {
				t.Errorf("closed visits = %q, %v; want %q", closed, err, c.sessions)
			}
		})
	}
}

// The deletion of a profile ended while rows waited in memory. Events and visits are
// stored by two loops, in any order.
func TestRowsThatWaitedFollowAProfileDeletion(t *testing.T) {
	const known, stranger, shared, found = 1, 2, 3, 4
	for name, c := range map[string]struct {
		ended       string // how long ago; the rows came an hour earlier
		visitsFirst bool
	}{
		"events first":                {"10 minutes", false},
		"visits first":                {"10 minutes", true},
		"visits first, six days late": {"6 days", true},
	} {
		t.Run(name, func(t *testing.T) {
			pool, w, day := deletionFixture(t)
			ctx := context.Background()
			at := day.Add(9 * time.Hour)
			event := func(id int64, person string) Event {
				return Event{Hit: session.Hit{SiteID: 1, Retention: db.Ret30, LocalDay: day, TS: at, VisitorID: id}, SessionID: id, ProfileExternalID: person}
			}
			visit := func(id int64, received time.Time) session.Snapshot {
				return session.Snapshot{SiteID: 1, SessionID: id, VisitorID: id, Retention: db.Ret30, Start: at, Last: at, LocalDay: day, Pageviews: 1, Received: received}
			}
			// Stored in time: a visit of two people that the deletion did not know as one of its own.
			if err := w.copyEvents(ctx, []Event{event(found, "customer-2"), event(found, ""), event(found, "customer-1")}); err != nil {
				t.Fatal(err)
			}
			if err := w.upsertSessions(ctx, []session.Snapshot{visit(found, time.Time{})}); err != nil {
				t.Fatal(err)
			}
			var request, person int64
			var received time.Time
			if err := pool.QueryRow(ctx, `insert into profile_erasure_requests(site_id,profile_id,external_hash,status,requested_by,completed_at)
				select 1,id,sha256('customer-1'),'done','user:1',now()-$1::text::interval from profiles where external_id='customer-1'
				returning id, profile_id, completed_at-interval '1 hour'`, c.ended).Scan(&request, &person, &received); err != nil {
				t.Fatal(err)
			}
			if _, err := pool.Exec(ctx, `insert into profile_erasure_sessions(request_id,session_id,visitor_id,local_day,first_ts,last_ts)
				select $1,id,id,$2,$3,$3 from unnest(array[1,3]) id`, request, day, at); err != nil {
				t.Fatal(err)
			}
			var batch []Event
			for _, e := range []Event{event(known, ""), event(stranger, ""), event(shared, ""), event(shared, "customer-2"), event(shared, "customer-1"), event(found, "customer-1")} {
				w.Enqueue(e)
				batch = w.take(batch, <-w.ch)
				batch[len(batch)-1].received = received
			}
			storeEvents := func() {
				t.Helper()
				if left, err := w.storeEvents(ctx, batch, w.copyEvents); err != nil || len(left)+len(w.late) != 0 {
					t.Fatalf("%d events left, %v", len(left)+len(w.late), err)
				}
			}
			visits := []session.Snapshot{visit(known, received), visit(stranger, received), visit(shared, received)}
			if !c.visitsFirst {
				storeEvents()
			}
			if _, err := w.storeVisits(ctx, visits); err != nil {
				t.Fatal(err)
			}
			if c.visitsFirst {
				if err := w.storeLateVisits(ctx); !errors.Is(err, errDayClosing) || len(w.lateVisits) != 3 {
					t.Fatalf("%d visits wait for their events, %v", len(w.lateVisits), err)
				}
				storeEvents()
			}
			if err := w.storeLateVisits(ctx); err != nil {
				t.Fatal(err)
			}
			var events, sessions string
			var erased int
			if err := pool.QueryRow(ctx, `select (select string_agg(distinct session_id::text,' ') from events), (select string_agg(session_id::text,' ' order by session_id) from sessions),
				(select count(*) from events where session_id<>2 and (profile_id is null or profile_id=$1))`, person).Scan(&events, &sessions, &erased); err != nil {
				t.Fatal(err)
			}
			if events != "2 3 4" || sessions != "2 3 4" || erased != 0 {
				t.Errorf("events of %q, visits %q, %d events of the deleted person; want 2 3 4 for both and none", events, sessions, erased)
			}
		})
	}
}

// The visit is stored and the deletion did not know it. While an event of another person
// waits for its partition, a late event of the deleted one arrives: the visit stays.
func TestAVisitStaysWhileAnEventOfSomeoneElseWaits(t *testing.T) {
	for name, c := range map[string]struct{ other, visits, events string }{
		"someone else": {"customer-2", "1", "1"},
		"nobody":       {"", "", ""},
	} {
		t.Run(name, func(t *testing.T) {
			pool, w, day := deletionFixture(t)
			ctx := context.Background()
			at := day.Add(9 * time.Hour)
			if err := w.upsertSessions(ctx, []session.Snapshot{{SiteID: 1, SessionID: 1, VisitorID: 1, Retention: db.Ret30, Start: at, Last: at, LocalDay: day, Pageviews: 1}}); err != nil {
				t.Fatal(err)
			}
			if _, err := pool.Exec(ctx, `insert into profile_erasure_requests(site_id,profile_id,external_hash,status,requested_by,completed_at)
				values (1,7,sha256('customer-1'),'done','user:1',now()-interval '10 minutes')`); err != nil {
				t.Fatal(err)
			}
			var batch []Event
			for _, person := range []string{c.other, "customer-1"} {
				w.Enqueue(Event{Hit: session.Hit{SiteID: 1, Retention: db.Ret30, LocalDay: day, TS: at, VisitorID: 1}, SessionID: 1, ProfileExternalID: person})
				batch = w.take(batch, <-w.ch)
				batch[len(batch)-1].received = time.Now().Add(-time.Hour)
			}
			w.eventRows.held = []Event{batch[0]}
			if _, err := w.storeEvents(ctx, []Event{batch[1]}, w.copyEvents); err != nil {
				t.Fatal(err)
			}
			expect := func(visits, events string) {
				t.Helper()
				var gotVisits, gotEvents string
				if err := pool.QueryRow(ctx, `select (select coalesce(string_agg(session_id::text,' '),'') from sessions),(select coalesce(string_agg(session_id::text,' '),'') from events)`).Scan(&gotVisits, &gotEvents); err != nil {
					t.Fatal(err)
				}
				if gotVisits != visits || gotEvents != events {
					t.Errorf("visits %q, events %q; want %q, %q", gotVisits, gotEvents, visits, events)
				}
			}
			expect(c.visits, "")
			w.eventRows.changed = true // the partition exists now
			if _, err := w.storeEvents(ctx, nil, w.copyEvents); err != nil {
				t.Fatal(err)
			}
			expect(c.visits, c.events)
			if len(w.slots) != 0 {
				t.Errorf("%d places taken", len(w.slots))
			}
		})
	}
}

// endedVisits remembers which visits the writer ended.
type endedVisits struct {
	takenOnce
	ended []int64
}

func (e *endedVisits) EndVisits(_ int32, visits []int64) []int64 {
	e.ended = append(e.ended, visits...)
	return visits
}

// The deletion knows the visit already, and this server has not heard of it yet. An event
// that waits ends the visit of a deleted person, but not that of someone else.
func TestAWaitingEventOfTheDeletedPersonDoesNotKeepTheVisit(t *testing.T) {
	for waiting, want := range map[string][]int64{"customer-1": {1}, "customer-2": nil} {
		t.Run(waiting, func(t *testing.T) {
			pool, w, day := deletionFixture(t)
			memory := &endedVisits{}
			w.sess = memory
			at := day.Add(9 * time.Hour)
			if _, err := pool.Exec(context.Background(), `with r as (
				insert into profile_erasure_requests(site_id,profile_id,external_hash,status,requested_by,completed_at)
				values (1,7,sha256('customer-1'),'done','user:1',now()-interval '10 minutes') returning id)
				insert into profile_erasure_sessions(request_id,session_id,visitor_id,local_day,first_ts,last_ts) select id,1,1,$1::date,$2,$2 from r`, day, at); err != nil {
				t.Fatal(err)
			}
			var batch []Event
			for _, person := range []string{waiting, ""} {
				w.Enqueue(Event{Hit: session.Hit{SiteID: 1, Retention: db.Ret30, LocalDay: day, TS: at, VisitorID: 1}, SessionID: 1, ProfileExternalID: person})
				batch = w.take(batch, <-w.ch)
				batch[len(batch)-1].received = time.Now().Add(-time.Hour)
			}
			w.eventRows.held = []Event{batch[0]}
			if _, err := w.storeEvents(context.Background(), []Event{batch[1]}, w.copyEvents); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(memory.ended, want) {
				t.Errorf("ended visits %v, want %v", memory.ended, want)
			}
		})
	}
}

// One visit of the batch is old already. The other becomes a minute old while the batch
// waits for a lock, and its event is not stored yet.
func TestAVisitThatBecomesLateWaitsForItsEvents(t *testing.T) {
	pool, w, day := deletionFixture(t)
	ctx := context.Background()
	closing, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer closing.Rollback(ctx)
	if _, err := closing.Exec(ctx, `select pg_advisory_xact_lock($1)`, dayCloseLockID); err != nil {
		t.Fatal(err)
	}
	w.Enqueue(Event{Hit: session.Hit{SiteID: 1}, SessionID: 2})
	now, at := time.Now(), day.Add(9*time.Hour)
	w.taken.Store(&takenEvents{to: now.Add(time.Hour), waiting: map[visitID]bool{{1, 2}: true}})
	var visits []session.Snapshot
	for id, received := range []time.Time{now.Add(-time.Hour), now.Add(2*time.Second - lateAfter)} {
		visits = append(visits, session.Snapshot{SiteID: 1, SessionID: int64(id + 1), VisitorID: 1, Retention: db.Ret30, Start: at, Last: at, LocalDay: day, Pageviews: 1, Received: received})
	}
	stored := make(chan error, 1)
	go func() { stored <- w.upsertSessions(ctx, visits) }()
	time.Sleep(3 * time.Second)
	if err := closing.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-stored; !errors.Is(err, errDayClosing) {
		t.Fatalf("the visit was compared before its event is stored: %v", err)
	}
	if err := w.upsertSessions(ctx, visits[:1]); err != nil {
		t.Errorf("the other visit: %v", err)
	}
}

// After a long outage, thousands of visits are compared with a deletion at once.
func TestManyWaitingVisitsAreComparedInOneSearch(t *testing.T) {
	pool, w, day := deletionFixture(t)
	ctx := context.Background()
	at, received := day.Add(9*time.Hour), time.Now().Add(-2*time.Hour)
	const visits = 5000
	if _, err := pool.Exec(ctx, `insert into profiles(id,site_id,external_id,first_seen_at,last_seen_at) overriding system value values (8,1,'customer-2',now(),now())`); err != nil {
		t.Fatal(err)
	}
	// Every second visit is someone else's, too.
	if _, err := pool.Exec(ctx, `insert into events(site_id,retention_class,local_day,ts,visitor_id,session_id,kind,profile_id)
		select 1,30,$1::date,$2::timestamptz,n,n%$3::int,0,case when n%2=0 then 8 end from generate_series(1,100000) n`, day, at, visits); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `with r as (insert into profile_erasure_requests(site_id,profile_id,external_hash,status,requested_by,completed_at)
			values (1,7,sha256('customer-1'),'done','user:1',now()-interval '1 hour') returning id)
		insert into profile_erasure_sessions(request_id,session_id,visitor_id,local_day,first_ts,last_ts)
		select r.id,n,n,$1::date,$2::timestamptz,$2::timestamptz from r, generate_series(0,$3::int-1) n`, day, at, visits); err != nil {
		t.Fatal(err)
	}
	var waited []session.Snapshot
	for id := range int64(visits) {
		waited = append(waited, session.Snapshot{SiteID: 1, SessionID: id, VisitorID: id, Retention: db.Ret30, Start: at, Last: at, LocalDay: day, Pageviews: 1, Received: received})
	}
	start := time.Now()
	if err := w.upsertSessions(ctx, waited); err != nil {
		t.Fatal(err)
	}
	if took := time.Since(start); took > 20*time.Second {
		t.Errorf("took %s", took)
	}
	var stored, odd int
	if err := pool.QueryRow(ctx, `select count(*), count(*) filter (where session_id%2=1) from sessions`).Scan(&stored, &odd); err != nil || stored != visits/2 || odd != 0 {
		t.Errorf("%d visits stored, %d of them only of the deleted person, %v; want %d and none", stored, odd, err, visits/2)
	}
}

// Nothing else of the site is left of that day, so closing it again keeps the
// closed rows that it finds.
func TestALateEventRemovesTheClosedRowsOfItsVisit(t *testing.T) {
	pool, w, day := deletionFixture(t)
	ctx := context.Background()
	at := day.Add(9 * time.Hour)
	hash := sha256.Sum256([]byte("customer-1"))
	event := Event{Hit: session.Hit{SiteID: 1, Retention: db.Ret30, LocalDay: day, TS: at, VisitorID: 1}, SessionID: 1}
	if err := w.copyEvents(ctx, []Event{event}); err != nil {
		t.Fatal(err)
	}
	if err := w.upsertSessions(ctx, []session.Snapshot{{SiteID: 1, SessionID: 1, VisitorID: 1, Retention: db.Ret30, Start: at, Last: at, LocalDay: day, Pageviews: 1}}); err != nil {
		t.Fatal(err)
	}
	if _, err := closer.CloseDay(ctx, pool, []int32{1}, day); err != nil {
		t.Fatal(err)
	}
	for _, sql := range []string{
		`insert into custom_closed(site_id,day,session_id,visitor_id,name_id,path_id) values (1,$1,1,1,1,1)`,
		`insert into verified_page_sessions(site_id,day,session_id,visitor_id,path_id,path_policy_id,path_sanitizer_version,pageviews) values (1,$1,1,1,1,'policy',1,1)`,
	} {
		if _, err := pool.Exec(ctx, sql, day); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := pool.Exec(ctx, `insert into profile_erasure_requests(site_id,profile_id,external_hash,status,requested_by,completed_at) values (1,7,$1,'done','user:1',now()-interval '10 minutes')`, hash[:]); err != nil {
		t.Fatal(err)
	}
	var invalidated int32
	w.SetQueryInvalidator(func(site int32) { invalidated = site })
	event.ProfileExternalID, event.received = "customer-1", time.Now().Add(-time.Hour)
	if err := w.copyEvents(ctx, []Event{event}); err != nil {
		t.Fatal(err)
	}
	if invalidated != 1 {
		t.Fatalf("invalidated site %d", invalidated)
	}
	if _, err := closer.CloseDay(ctx, pool, []int32{1}, day); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"events", "sessions", "sessions_closed", "custom_closed", "verified_page_sessions", "dirty_day"} {
		var left int
		if err := pool.QueryRow(ctx, `select count(*) from `+table).Scan(&left); err != nil || left != 0 {
			t.Errorf("%s has %d rows, %v; want none", table, left, err)
		}
	}
}

// The commits are slow, so that an event and its visit are stored at the same time.
func TestLateRowsOfOneVisitDoNotMissEachOther(t *testing.T) {
	pool, w, day := deletionFixture(t)
	ctx := context.Background()
	at, received := day.Add(9*time.Hour), time.Now().Add(-time.Hour)
	for _, sql := range []string{
		`insert into dict(id,kind,value) overriding system value values (101,` + strconv.Itoa(int(dict.Source)) + `,'spam.test')`,
		`create function slow_commit() returns trigger language plpgsql as $$ begin perform pg_sleep(0.02); return null; end $$`,
		`create constraint trigger slow_events after insert on events deferrable initially deferred for each row execute function slow_commit()`,
		`create constraint trigger slow_sessions after insert on sessions deferrable initially deferred for each row execute function slow_commit()`,
	} {
		if _, err := pool.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := pool.Exec(ctx, `insert into data_purge_requests(site_id,from_day,to_day,source,status,requested_by,completed_at) values (1,$1,$1,'spam.test','done','user:1',now()-interval '10 minutes')`, day); err != nil {
		t.Fatal(err)
	}
	for id := int64(1); id <= 60; id++ {
		stored := make(chan error, 2)
		go func() {
			time.Sleep(time.Duration(id%6) * 5 * time.Millisecond)
			stored <- w.copyEvents(ctx, []Event{{Hit: session.Hit{SiteID: 1, Retention: db.Ret30, LocalDay: day, TS: at, VisitorID: id}, SessionID: id, received: received}})
		}()
		go func() {
			time.Sleep(time.Duration(id/6%6) * 5 * time.Millisecond)
			stored <- w.upsertSessions(ctx, []session.Snapshot{{SiteID: 1, SessionID: id, VisitorID: id, Retention: db.Ret30, Start: at, Last: at, LocalDay: day, Source: 101, Pageviews: 1, Received: received}})
		}()
		for range 2 {
			if err := <-stored; err != nil {
				t.Fatal(err)
			}
		}
	}
	var events, visits int
	if err := pool.QueryRow(ctx, `select (select count(*) from events), (select count(*) from sessions)`).Scan(&events, &visits); err != nil || events != 0 || visits != 0 {
		t.Errorf("%d events and %d visits are left, %v; want none", events, visits, err)
	}
}

func TestRowsThatBecomeLateWhileTheyWaitFollowDeletions(t *testing.T) {
	pool, w, day := deletionFixture(t)
	ctx := context.Background()
	hash := sha256.Sum256([]byte("customer-1"))
	if _, err := pool.Exec(ctx, `insert into profile_erasure_requests(site_id,profile_id,external_hash,status,requested_by,completed_at) values (1,7,$1,'done','user:1',now())`, hash[:]); err != nil {
		t.Fatal(err)
	}
	closing, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer closing.Rollback(ctx)
	if _, err := closing.Exec(ctx, `select pg_advisory_xact_lock($1)`, dayCloseLockID); err != nil {
		t.Fatal(err)
	}
	received := time.Now().Add(2*time.Second - lateAfter)
	stored := make(chan error, 1)
	go func() {
		stored <- w.copyEvents(ctx, []Event{{Hit: session.Hit{SiteID: 1, Retention: db.Ret30, LocalDay: day, TS: day.Add(9 * time.Hour), VisitorID: 1}, SessionID: 1, ProfileExternalID: "customer-1", received: received}})
	}()
	time.Sleep(3 * time.Second)
	if err := closing.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-stored; err != nil {
		t.Fatal(err)
	}
	var events int
	if err := pool.QueryRow(ctx, `select count(*) from events`).Scan(&events); err != nil || events != 0 {
		t.Errorf("%d events are left, %v; want none", events, err)
	}
}

func TestALongVisitDoesNotCloseItsDayAgainAndAgain(t *testing.T) {
	pool, w, day := deletionFixture(t)
	ctx := context.Background()
	at := day.Add(23 * time.Hour)
	visit := func(id int64, minutes int) session.Snapshot {
		return session.Snapshot{SiteID: 1, SessionID: id, VisitorID: id, Retention: db.Ret30, Start: at, Last: at.Add(time.Duration(minutes) * time.Minute), LocalDay: day, Pageviews: 1}
	}
	closed := 0
	store := func(visits ...session.Snapshot) {
		t.Helper()
		if err := w.upsertSessions(ctx, visits); err != nil {
			t.Fatal(err)
		}
		var dirty int
		if err := pool.QueryRow(ctx, `select count(*) from dirty_day`).Scan(&dirty); err != nil {
			t.Fatal(err)
		}
		if dirty != 0 {
			closed++
			if _, err := closer.CloseDay(ctx, pool, []int32{1}, day); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := w.copyEvents(ctx, []Event{{Hit: session.Hit{SiteID: 1, Retention: db.Ret30, LocalDay: day, TS: at, VisitorID: 1}, SessionID: 1}}); err != nil {
		t.Fatal(err)
	}
	if _, err := closer.CloseDay(ctx, pool, []int32{1}, day); err != nil {
		t.Fatal(err)
	}
	for minutes := range 8 {
		store(visit(1, minutes))
	}
	if closed != 1 {
		t.Errorf("one visit closed its day %d times, want once", closed)
	}
	store(visit(1, 9), visit(2, 9)) // another visit is new to the day
	waited := visit(1, 10)
	waited.Received = time.Now().Add(-time.Hour)
	store(waited)
	if closed != 3 {
		t.Errorf("the day was closed %d times, want 3", closed)
	}
}

// The visit is still active on the server that finds out about its deletion.
func TestAVisitThatTheWriterAddsToADeletionEnds(t *testing.T) {
	pool, w, day := deletionFixture(t)
	ctx := context.Background()
	memory := session.NewMemory(1, nil)
	w.sess = memory
	at := time.Now().Add(-time.Hour)
	id := memory.Touch(session.Hit{SiteID: 1, Retention: db.Ret30, TS: at, LocalDay: utcDay(at), VisitorID: 1, Country: "BR"}).SessionID
	later := memory.Touch(session.Hit{SiteID: 1, Retention: db.Ret30, TS: at, LocalDay: utcDay(at), VisitorID: 2, Country: "BR"}).SessionID
	if _, err := pool.Exec(ctx, `insert into data_purge_requests(site_id,from_day,to_day,country,status,requested_by,created_at,updated_at,completed_at)
		values (1,$1,$1::date+1,'BR','done','user:1',$2,$2,now())`, day, at); err != nil {
		t.Fatal(err)
	}
	var waiting []session.Snapshot
	for _, visit := range memory.Dirty(10) {
		visit.Received = at
		if visit.SessionID == later { // it began after the request
			visit.Start = at.Add(10 * time.Minute)
			visit.Last = visit.Start
		}
		waiting = append(waiting, visit)
	}
	if err := w.upsertSessions(ctx, waiting); err != nil {
		t.Fatal(err)
	}
	var stored, known int64
	var changed bool
	if err := pool.QueryRow(ctx, `select (select sum(session_id) from sessions), (select sum(session_id) from data_purge_sessions), (select updated_at > created_at from data_purge_requests)`).
		Scan(&stored, &known, &changed); err != nil || stored != later || known != id || !changed {
		t.Errorf("stored %d, known to the deletion %d, changed %v, %v; want %d, %d, true", stored, known, changed, err, later, id)
	}
	hit := session.Hit{SiteID: 1, TS: at.Add(time.Minute)}
	for visitor, active := range map[int64]bool{1: false, 2: true} {
		hit.VisitorID = visitor
		if got := memory.Join(hit).SessionID != 0; got != active {
			t.Errorf("visitor %d has an active visit: %v, want %v", visitor, got, active)
		}
	}
}

// A purge finds visits that it does not know one by one, on one connection. From the
// sixth on, PostgreSQL would also plan for all partitions and lock them.
func TestLateVisitsLockOnlyThePartitionsOfTheirDays(t *testing.T) {
	pool, w, day := deletionFixture(t)
	ctx := context.Background()
	if err := db.EnsurePartitions(ctx, pool, day.AddDate(0, 0, -20), day); err != nil {
		t.Fatal(err)
	}
	for _, sql := range []string{
		`insert into dict(id,kind,value) overriding system value values (101,` + strconv.Itoa(int(dict.Source)) + `,'spam.test')`,
		`create table locks_seen(source text, partitions int)`,
		// Runs at the commit, when the transaction holds all its locks.
		`create function see_locks() returns trigger language plpgsql as $$ begin
		  insert into locks_seen select tg_table_name, count(distinct c.oid) from pg_locks l join pg_class c on c.oid=l.relation
		  where l.pid=pg_backend_pid() and l.locktype='relation' and l.database=(select oid from pg_database where datname=current_database())
		    and c.relispartition and c.relkind='r';
		  return null; end $$`,
		`create constraint trigger see_purge after insert on data_purge_sessions deferrable initially deferred for each row execute function see_locks()`,
		`create constraint trigger see_visit after insert on sessions deferrable initially deferred for each row execute function see_locks()`,
	} {
		if _, err := pool.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := pool.Exec(ctx, `insert into data_purge_requests(site_id,from_day,to_day,source,status,requested_by,completed_at) values (1,$1,$1,'spam.test','done','user:1',now()-interval '10 minutes')`, day); err != nil {
		t.Fatal(err)
	}
	at, received := day.Add(9*time.Hour), time.Now().Add(-time.Hour)
	var visits []session.Snapshot
	for id := int64(1); id <= 8; id++ {
		visits = append(visits, session.Snapshot{SiteID: 1, SessionID: id, VisitorID: id, Retention: db.Ret30, Start: at, Last: at, LocalDay: day, Source: 101, Pageviews: 1, Received: received})
	}
	if err := w.upsertSessions(ctx, visits); err != nil {
		t.Fatal(err)
	}
	// A visit of an earlier day that no deletion covers.
	if err := w.upsertSessions(ctx, []session.Snapshot{{SiteID: 1, SessionID: 9, VisitorID: 9, Retention: db.Ret30, Start: at, Last: at, LocalDay: day, Pageviews: 1}}); err != nil {
		t.Fatal(err)
	}
	// For the purge three days of events and visits in five retention classes, and up to
	// two months of three closed tables. For the visit only its own partition. There are
	// more than 150 partitions.
	for source, expected := range map[string]struct{ rows, partitions int }{"data_purge_sessions": {8, 36}, "sessions_r30_%": {1, 1}} {
		var seen, most int
		if err := pool.QueryRow(ctx, `select count(*), coalesce(max(partitions),0) from locks_seen where source like $1`, source).Scan(&seen, &most); err != nil {
			t.Fatal(err)
		}
		if seen != expected.rows || most == 0 || most > expected.partitions {
			t.Errorf("%s: %d rows seen, %d partitions locked; want %d, and 1 to %d", source, seen, most, expected.rows, expected.partitions)
		}
	}
	var known, left int
	if err := pool.QueryRow(ctx, `select (select count(*) from data_purge_sessions), (select count(*) from sessions)`).Scan(&known, &left); err != nil || known != 8 || left != 1 {
		t.Errorf("the purge knows %d visits and %d are left, %v; want 8 and 1", known, left, err)
	}
}

// A server without the database can go on with a visit after its deletion.
func TestRowsOfAKnownVisitAreLeftOutAfterTheDeletionToo(t *testing.T) {
	for name, deletion := range map[string]string{
		"purge": `with r as (insert into data_purge_requests(site_id,from_day,to_day,source,status,requested_by,completed_at)
			values (1,$1::date,$1::date,'spam.test','done','user:1',now()-interval '1 hour') returning id)
			insert into data_purge_sessions(request_id,session_id,visitor_id,local_day,first_ts,last_ts) select id,1,1,$1::date,$2,$2 from r`,
		"erasure of a profile": `with r as (insert into profile_erasure_requests(site_id,profile_id,external_hash,status,requested_by,completed_at)
			values (1,7,decode(repeat('01',32),'hex'),'done','user:1',now()-interval '1 hour') returning id)
			insert into profile_erasure_sessions(request_id,session_id,visitor_id,local_day,first_ts,last_ts) select id,1,1,$1::date,$2,$2 from r`,
		"erasure of a profile three days ago": `with r as (insert into profile_erasure_requests(site_id,profile_id,external_hash,status,requested_by,completed_at)
			values (1,7,decode(repeat('01',32),'hex'),'done','user:1',now()-interval '3 days') returning id)
			insert into profile_erasure_sessions(request_id,session_id,visitor_id,local_day,first_ts,last_ts) select id,1,1,$1::date,$2,$2 from r`,
	} {
		t.Run(name, func(t *testing.T) {
			pool, w, day := deletionFixture(t)
			ctx := context.Background()
			at, received := day.Add(9*time.Hour), time.Now().Add(-2*time.Minute)
			if _, err := pool.Exec(ctx, deletion, day, at); err != nil {
				t.Fatal(err)
			}
			var events []Event
			var visits []session.Snapshot
			for _, id := range []int64{1, 2} {
				events = append(events, Event{Hit: session.Hit{SiteID: 1, Retention: db.Ret30, LocalDay: day, TS: at, VisitorID: id}, SessionID: id, received: received})
				visits = append(visits, session.Snapshot{SiteID: 1, SessionID: id, VisitorID: id, Retention: db.Ret30, Start: at, Last: at.Add(time.Minute), LocalDay: day, Received: received})
			}
			if err := w.copyEvents(ctx, events); err != nil {
				t.Fatal(err)
			}
			if err := w.upsertSessions(ctx, visits); err != nil {
				t.Fatal(err)
			}
			for _, table := range []string{"events", "sessions"} {
				var got string
				if err := pool.QueryRow(ctx, `select coalesce(string_agg(session_id::text,' ' order by session_id),'') from `+table).Scan(&got); err != nil || got != "2" {
					t.Errorf("%s of the visits %q, %v; want only those of 2", table, got, err)
				}
			}
		})
	}
}

// Visit 1 of site 1 is in two purges and an erasure. Site 2 has a visit with the same ID.
func TestAVisitOfSeveralDeletionsIsFoundOnItsOwnSite(t *testing.T) {
	pool, w, day := deletionFixture(t)
	ctx := context.Background()
	at, received := day.Add(9*time.Hour), time.Now().Add(-2*time.Hour)
	for _, sql := range []string{
		`insert into sites(id,org_id,public_id,name,timezone,retention_class) overriding system value values (2,1,'late00000002','Site 2','UTC',30)`,
		`insert into dict(id,kind,value) overriding system value values (101,` + strconv.Itoa(int(dict.Source)) + `,'spam.test')`,
		// Both purges select the visit by its source, but only the first one knows it.
		`insert into data_purge_requests(id,site_id,from_day,to_day,source,status,requested_by,completed_at) overriding system value
			select id,1,current_date-3,current_date,'spam.test','done','user:1',now()-interval '1 hour' from generate_series(1,2) as id`,
		`insert into profile_erasure_requests(id,site_id,profile_id,external_hash,status,requested_by,completed_at) overriding system value
			values (1,1,7,decode(repeat('01',32),'hex'),'done','user:1',now()-interval '1 hour')`,
	} {
		if _, err := pool.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	for _, table := range []string{"data_purge_sessions", "profile_erasure_sessions"} {
		if _, err := pool.Exec(ctx, `insert into `+table+`(request_id,session_id,visitor_id,local_day,first_ts,last_ts) values (1,1,1,$1,$2,$2)`, day, at); err != nil {
			t.Fatal(err)
		}
	}
	var rows []lateRow
	for _, site := range []int32{1, 2} {
		rows = append(rows, lateRow{site: site, session: 1, visitor: 1, day: day, first: at, last: at, received: received, visit: true, source: 101})
	}
	found := map[string]int{}
	err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		deleted, err := findDeleted(ctx, tx, rows, func(i int) {
			if i != 0 {
				t.Errorf("row %d is covered, of the other site", i)
			}
		})
		for _, row := range deleted {
			found[fmt.Sprintf("%d %s %d %t", row.site, row.table, row.request, row.known)]++
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]int{"1 data_purge_sessions 1 true": 1, "1 data_purge_sessions 2 false": 1, "1 profile_erasure_sessions 1 true": 1}
	if !maps.Equal(found, want) {
		t.Errorf("found %v, want %v", found, want)
	}

	// Then the second purge knows the visit too, and it is not stored.
	if err := w.upsertSessions(ctx, []session.Snapshot{{SiteID: 1, SessionID: 1, VisitorID: 1, Retention: db.Ret30, Start: at, Last: at, LocalDay: day, Source: 101, Received: received}}); err != nil {
		t.Fatal(err)
	}
	var known, stored int
	if err := pool.QueryRow(ctx, `select (select count(*) from data_purge_sessions where session_id=1), (select count(*) from sessions)`).Scan(&known, &stored); err != nil || known != 2 || stored != 0 {
		t.Errorf("%d purges know the visit and %d visits are stored, %v; want 2 and 0", known, stored, err)
	}
}
