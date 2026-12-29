package deletedvisits_test

import (
	"context"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/closer"
	"supermetry/internal/datapurge"
	"supermetry/internal/db"
	"supermetry/internal/deletedvisits"
	"supermetry/internal/privacy"
	"supermetry/internal/profileerasure"
	"supermetry/internal/profiletombstone"
	"supermetry/internal/replay"
	"supermetry/internal/session"
	"supermetry/internal/sites"
	"supermetry/internal/testpg"
	"supermetry/internal/writer"
)

const siteID, person = 1, "customer-1"

type registry struct{}

func (registry) ByPublicID(string) (sites.Site, bool) { return sites.Site{}, false }
func (registry) Site(id int32) (sites.Site, bool) {
	return sites.Site{ID: siteID, TZ: time.UTC, Retention: db.Ret30, ProfilesEnabled: true}, id == siteID
}
func (r registry) All() []sites.Site { site, _ := r.Site(siteID); return []sites.Site{site} }

// server is one Supermetry process: its own visits in memory, its own writer.
type server struct {
	sessions *memory
	writer   *writer.Writer
	names    *profiletombstone.Store
	follower *deletedvisits.Follower
}

// memory counts how often the writer took visits from it.
type memory struct {
	*session.Memory
	taken atomic.Int64
}

func (m *memory) Dirty(limit int) []session.Snapshot {
	visits := m.Memory.Dirty(limit)
	if len(visits) > 0 {
		m.taken.Add(1)
	}
	return visits
}

type fixture struct {
	pool    *pgxpool.Pool
	servers [2]server
	clock   time.Duration // how far the clock of the visitors is ahead
}

func setup(t *testing.T) *fixture {
	t.Helper()
	pool, _ := testpg.New(t)
	ctx := context.Background()
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	if err := db.EnsurePartitions(ctx, pool, now.AddDate(0, 0, -2), now.AddDate(0, 0, 2)); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `insert into orgs(id,name,slug) overriding system value values (1,'Visits','visits');
		insert into sites(id,org_id,public_id,name,timezone,retention_class) overriding system value values (1,1,'visitssite01','Visits','UTC',30)`); err != nil {
		t.Fatal(err)
	}
	f := &fixture{pool: pool}
	for i := range f.servers {
		s := &f.servers[i]
		s.sessions = &memory{Memory: session.NewMemory(4, nil)}
		s.writer = writer.New(pool, s.sessions, 100, 5*time.Millisecond, 5*time.Millisecond)
		s.names = profiletombstone.New(pool, nil)
		s.names.SetSessions(s.sessions)
		s.writer.SetProfileTombstones(s.names)
		s.writer.SetTrackingPolicy(privacy.Identified, registry{})
		s.follower = deletedvisits.New(pool, s.sessions, nil)
		ctx, stop := context.WithCancel(ctx)
		done := make(chan error, 1)
		go func() { done <- s.writer.Run(ctx) }()
		t.Cleanup(func() {
			stop()
			if err := <-done; err != nil {
				t.Error(err)
			}
		})
	}
	return f
}

// hit is one pageview, stored when it returns. It gives the id of the visit.
func (f *fixture) hit(t *testing.T, on int, visitor int64, country, name string) int64 {
	t.Helper()
	visit, at := f.send(t, on, visitor, country, name)
	f.stored(t, visit, at)
	return visit
}

// send does not wait until the hit is stored. It also gives the time of the hit.
func (f *fixture) send(t *testing.T, on int, visitor int64, country, name string) (int64, time.Time) {
	t.Helper()
	s := f.servers[on]
	now := time.Now().UTC().Add(f.clock)
	hit := session.Hit{SiteID: siteID, Retention: db.Ret30, TS: now, LocalDay: now.Truncate(24 * time.Hour), VisitorID: visitor, PathID: 1, Country: country}
	result := s.sessions.Touch(hit)
	if name != "" && (s.names.Contains(siteID, name) || !s.sessions.LinkProfile(siteID, result.SessionID, name)) {
		name = ""
	}
	if !s.writer.Enqueue(writer.Event{Hit: hit, SessionID: result.SessionID, ProfileExternalID: name}) {
		t.Fatal("the writer refused the event")
	}
	return result.SessionID, now.Truncate(time.Microsecond)
}

// stored waits until the hit at that time is stored.
func (f *fixture) stored(t *testing.T, visit int64, at time.Time) {
	t.Helper()
	for wait := time.Now().Add(20 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		var stored bool
		if err := f.pool.QueryRow(context.Background(), `select exists(select 1 from events where session_id=$1 and ts=$2)
			and exists(select 1 from sessions where session_id=$1 and last=$2)`, visit, at).Scan(&stored); err != nil {
			t.Fatal(err)
		}
		if stored {
			return
		}
		if time.Now().After(wait) {
			t.Fatal("the hit was not stored")
		}
	}
}

// look is what every server does every two seconds.
func (f *fixture) look(t *testing.T) {
	t.Helper()
	for _, s := range f.servers {
		if err := s.names.Poll(context.Background()); err != nil {
			t.Fatal(err)
		}
		if err := s.follower.Look(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
}

// pass runs one pass of the only request in table and returns its status.
func (f *fixture) pass(t *testing.T, table string, run func(context.Context) error) string {
	t.Helper()
	ctx := context.Background()
	if _, err := f.pool.Exec(ctx, `update `+table+` set settle_after=now()-interval '1 second' where status='settling'`); err != nil {
		t.Fatal(err)
	}
	if err := run(ctx); err != nil {
		t.Fatal(err)
	}
	var status string
	if err := f.pool.QueryRow(ctx, `select status from `+table).Scan(&status); err != nil {
		t.Fatal(err)
	}
	return status
}

func (f *fixture) rows(t *testing.T, visit int64) (events, pageviews int) {
	t.Helper()
	if err := f.pool.QueryRow(context.Background(), `select (select count(*) from events where session_id=$1),
		(select coalesce(sum(pageviews),0) from sessions where session_id=$1)`, visit).Scan(&events, &pageviews); err != nil {
		t.Fatal(err)
	}
	return events, pageviews
}

func (f *fixture) want(t *testing.T, what string, visit int64, hits int) {
	t.Helper()
	if events, pageviews := f.rows(t, visit); events != hits || pageviews != hits {
		t.Errorf("%s has %d events and %d pageviews, want %d", what, events, pageviews, hits)
	}
}

// requestedNow makes this moment the limit between the visits that a purge deletes
// and those that it keeps, which is otherwise some minutes after the request.
func (f *fixture) requestedNow(t *testing.T) {
	t.Helper()
	if _, err := f.pool.Exec(context.Background(), `update data_purge_requests set created_at=now()-$1::bigint*interval '1 second'`, int64(deletedvisits.ClockAhead/time.Second)); err != nil {
		t.Fatal(err)
	}
}

// requests creates a deletion of the visitors 10 and 20 and returns its worker.
var requests = map[string]func(*testing.T, *fixture) (table string, run func(context.Context) error){
	"data purge": func(t *testing.T, f *fixture) (string, func(context.Context) error) {
		today := time.Now().UTC().Truncate(24 * time.Hour)
		if _, err := datapurge.Create(context.Background(), f.pool, datapurge.Input{SiteID: siteID, From: today.AddDate(0, 0, -1), To: today.AddDate(0, 0, 1), Country: "US", RequestedBy: "user:1"}); err != nil {
			t.Fatal(err)
		}
		f.requestedNow(t)
		return "data_purge_requests", datapurge.NewWorker(f.pool, nil).RunOnce
	},
	"profile deletion": func(t *testing.T, f *fixture) (string, func(context.Context) error) {
		ctx := context.Background()
		var profile int64
		if err := f.pool.QueryRow(ctx, `select id from profiles where external_id=$1`, person).Scan(&profile); err != nil {
			t.Fatal(err)
		}
		store := profileerasure.New(f.pool)
		if err := pgx.BeginFunc(ctx, f.pool, func(tx pgx.Tx) error {
			if err := f.servers[0].names.RememberTx(ctx, tx, siteID, person); err != nil {
				return err
			}
			_, err := store.CreateOrGetTx(ctx, tx, siteID, profile, person, profileerasure.RequestedByUser(1))
			return err
		}); err != nil {
			t.Fatal(err)
		}
		blobs, err := replay.NewDiskStore(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		return "profile_erasure_requests", profileerasure.NewWorker(f.pool, store, blobs, nil).RunOnce
	},
}

// The visitors go on while their visits are deleted, one on the server that
// deletes and one on another. Nothing of the deleted visits comes back.
func TestDeletedVisitsStayDeletedWhileTheVisitorsGoOn(t *testing.T) {
	for name, create := range requests {
		t.Run(name, func(t *testing.T) {
			f := setup(t)
			visitors := map[int64]int{10: 0, 20: 1} // visitor and server
			deleted := map[int64]int64{}
			for visitor, on := range visitors {
				deleted[visitor] = f.hit(t, on, visitor, "US", person)
				f.hit(t, on, visitor, "US", person)
			}
			other := f.hit(t, 0, 30, "IN", "")
			table, run := create(t, f)
			f.look(t)
			if got := f.pass(t, table, run); got != "settling" {
				t.Fatalf("status %s after the first pass", got)
			}
			// This hit comes before the servers know, the next ones after.
			for visitor, on := range visitors {
				f.hit(t, on, visitor, "US", person)
			}
			f.look(t)
			next := map[int64]int64{}
			for visitor, on := range visitors {
				next[visitor] = f.hit(t, on, visitor, "US", person)
				if next[visitor] == deleted[visitor] {
					t.Errorf("visitor %d goes on with the deleted visit", visitor)
				}
			}
			if got := f.pass(t, table, run); got != "done" {
				t.Fatalf("status %s after the second pass", got)
			}
			f.look(t)
			for visitor, on := range visitors {
				if again := f.hit(t, on, visitor, "US", person); again != next[visitor] {
					t.Errorf("visitor %d has a third visit", visitor)
				}
				f.want(t, "the deleted visit", deleted[visitor], 0)
				f.want(t, "the visit after it", next[visitor], 2)
			}
			if again := f.hit(t, 0, 30, "IN", ""); again != other {
				t.Error("the visit of another visitor was ended")
			}
			f.want(t, "the visit of another visitor", other, 2)
			var profiles, named int
			if err := f.pool.QueryRow(context.Background(), `select (select count(*) from profiles),(select count(*) from events where profile_id is not null)`).Scan(&profiles, &named); err != nil {
				t.Fatal(err)
			}
			if name == "profile deletion" && (profiles != 0 || named != 0) {
				t.Errorf("%d profiles and %d named events after the deletion", profiles, named)
			}
		})
	}
}

// A visit that is stored only after the first pass is still active when the
// second one finds it. The servers get the time to end it.
func TestAVisitFoundInTheLastPassGetsAnotherOne(t *testing.T) {
	f := setup(t)
	table, run := requests["data purge"](t, f)
	if got := f.pass(t, table, run); got != "settling" {
		t.Fatalf("status %s", got)
	}
	late := f.hit(t, 1, 20, "US", "")
	f.requestedNow(t) // it began before
	if got := f.pass(t, table, run); got != "settling" {
		t.Fatalf("status %s, want another pass", got)
	}
	f.look(t)
	next := f.hit(t, 1, 20, "US", "")
	if got := f.pass(t, table, run); got != "done" {
		t.Fatalf("status %s after the last pass", got)
	}
	f.want(t, "the deleted visit", late, 0)
	f.want(t, "the visit after it", next, 1)
}

type endedVisits []int64

func (e *endedVisits) EndVisits(_ int32, ids []int64) []int64 {
	*e = append(*e, ids...)
	return ids
}

// A server that could not look for a while finds what finished meanwhile, once.
func TestFollowerFindsFinishedDeletionsAfterAPause(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	if _, err := f.pool.Exec(ctx, `
		insert into profile_erasure_requests(id,site_id,profile_id,external_hash,status,requested_by,completed_at,updated_at) overriding system value
		values (1,1,1,decode(repeat('01',32),'hex'),'done','user:1',now()-interval '1 hour',now()-interval '1 hour'),(2,1,2,decode(repeat('02',32),'hex'),'done','user:1',now()-interval '8 days',now()-interval '8 days'),(3,1,3,decode(repeat('03',32),'hex'),'done','user:1',now()-interval '6 days',now()-interval '6 days');
		insert into profile_erasure_sessions(request_id,session_id,visitor_id,local_day,first_ts,last_ts)
		values (1,100,1,current_date,now(),now()),(1,101,1,current_date-30,now()-interval '30 days',now()-interval '30 days'),(1,103,1,current_date-9,now()-interval '9 days',now()),(2,102,1,current_date,now(),now()),(3,104,1,current_date,now(),now())`); err != nil {
		t.Fatal(err)
	}
	var ended endedVisits
	follower := deletedvisits.New(f.pool, &ended, nil)
	for range 2 {
		if err := follower.Look(ctx); err != nil {
			t.Fatal(err)
		}
	}
	slices.Sort(ended)
	if !slices.Equal(ended, endedVisits{100, 103, 104}) {
		t.Errorf("ended %v, want the visits 100, 103 and 104 once", ended)
	}
}

// The second server does not reach the database until the deletion is finished.
// Then a hit is stored before it looks.
func TestAServerThatWasCutOffDeletesWhatItStored(t *testing.T) {
	for name, create := range requests {
		t.Run(name, func(t *testing.T) {
			f := setup(t)
			ctx := context.Background()
			f.look(t)
			deleted := f.hit(t, 1, 20, "US", person)
			table, run := create(t, f)
			for _, want := range []string{"settling", "done"} {
				if got := f.pass(t, table, run); got != want {
					t.Fatalf("status %s, want %s", got, want)
				}
				if err := f.servers[0].follower.Look(ctx); err != nil {
					t.Fatal(err)
				}
			}
			if back := f.hit(t, 1, 20, "US", ""); back != deleted {
				t.Fatal("the visit had ended already")
			}
			f.look(t)
			f.want(t, "the deleted visit", deleted, 0)
			next := f.hit(t, 1, 20, "US", "")
			f.look(t)
			f.want(t, "the visit after it", next, 1)
		})
	}
}

// The second server's writer has no database until the deletion is finished. It
// holds a hit when the server looks, and stores it afterwards.
func TestRowsThatTheWriterHeldWhenTheVisitEndedAreDeleted(t *testing.T) {
	for name, create := range requests {
		t.Run(name, func(t *testing.T) {
			f := setup(t)
			ctx := context.Background()
			cutOff := &f.servers[1]
			f.look(t)
			deleted := f.hit(t, 1, 20, "US", person)
			f.hit(t, 1, 20, "US", person)
			cutOff.writer.SetPool(nil)
			table, run := create(t, f)
			for _, want := range []string{"settling", "done"} {
				if got := f.pass(t, table, run); got != want {
					t.Fatalf("status %s, want %s", got, want)
				}
				if err := f.servers[0].follower.Look(ctx); err != nil {
					t.Fatal(err)
				}
			}
			before := cutOff.sessions.taken.Load()
			back, at := f.send(t, 1, 20, "US", "")
			if back != deleted {
				t.Fatal("the visit had ended already")
			}
			for wait := time.Now().Add(20 * time.Second); cutOff.sessions.taken.Load() == before; time.Sleep(5 * time.Millisecond) {
				if time.Now().After(wait) {
					t.Fatal("the writer did not take the visit")
				}
			}
			f.look(t)
			cutOff.writer.SetPool(f.pool)
			f.stored(t, deleted, at)
			next := f.hit(t, 1, 20, "US", "")
			if next == deleted {
				t.Fatal("the visit did not end")
			}
			// Time goes on.
			for _, s := range f.servers {
				s.follower.SetNow(func() time.Time { return time.Now().Add(2*time.Minute + time.Second) })
			}
			f.look(t)
			f.want(t, "the deleted visit", deleted, 0)
			f.want(t, "the visit after it", next, 1)
		})
	}
}

// The visits of a visitor whose clock is slow all seem to be from before the
// request. The deletion ends all the same, and its passes are no failed attempts.
func TestAPurgeEndsAlsoWithAWrongClock(t *testing.T) {
	for clock, passes := range map[time.Duration]int{-90 * time.Minute: 2 + deletedvisits.MaxExtraPasses, 4 * time.Minute: 3} {
		t.Run(clock.String(), func(t *testing.T) {
			f := setup(t)
			f.clock = clock
			first := f.hit(t, 0, 10, "US", "")
			table, run := requests["data purge"](t, f)
			if _, err := f.pool.Exec(context.Background(), `update data_purge_requests set created_at=now()`); err != nil {
				t.Fatal(err)
			}
			count := 0
			for status := ""; status != "done"; count++ {
				if count > 10 {
					t.Fatal("the purge does not end")
				}
				status = f.pass(t, table, run)
				f.look(t)
				if clock > 0 && count == 1 {
					// Time goes on: what begins now is after the request.
					if _, err := f.pool.Exec(context.Background(), `update data_purge_requests set created_at=created_at-interval '10 minutes'`); err != nil {
						t.Fatal(err)
					}
				}
				f.hit(t, 0, 10, "US", "")
			}
			if count != passes {
				t.Errorf("%d passes, want %d", count, passes)
			}
			f.want(t, "the visit from before the request", first, 0)
			var attempts int
			if err := f.pool.QueryRow(context.Background(), `select attempts from data_purge_requests`).Scan(&attempts); err != nil || attempts > 1 {
				t.Errorf("%d attempts, %v; want at most the last one", attempts, err)
			}
		})
	}
}

// someoneElse stores an event of another person in the visit.
func (f *fixture) someoneElse(t *testing.T, visit, visitor int64) {
	t.Helper()
	now := time.Now().UTC()
	if _, err := f.pool.Exec(context.Background(), `
		with other as (
			insert into profiles(site_id,external_id,first_seen_at,last_seen_at) values (1,'customer-2',$1,$1)
			on conflict (site_id,external_id) do update set last_seen_at=excluded.last_seen_at returning id
		)
		insert into events(site_id,retention_class,local_day,ts,visitor_id,session_id,kind,path_id,profile_id)
		select 1,30,$2::date,$1::timestamptz,$3::bigint,$4::bigint,0,1,id from other`, now, now.Truncate(24*time.Hour), visitor, visit); err != nil {
		t.Fatal(err)
	}
}

// Two people used the browser in one visit, and one of them was deleted while the second
// server was cut off. Only that person's part goes, also at the second delete.
func TestAServerThatWasCutOffLeavesTheVisitOfSomeoneElse(t *testing.T) {
	for name, held := range map[string]bool{"stored before the look": false, "held by the writer": true} {
		t.Run(name, func(t *testing.T) {
			f := setup(t)
			ctx := context.Background()
			cutOff := &f.servers[1]
			f.look(t)
			visit := f.hit(t, 1, 20, "US", person)
			f.someoneElse(t, visit, 20)
			table, run := requests["profile deletion"](t, f)
			for _, want := range []string{"settling", "done"} {
				if got := f.pass(t, table, run); got != want {
					t.Fatalf("status %s, want %s", got, want)
				}
				if err := f.servers[0].follower.Look(ctx); err != nil {
					t.Fatal(err)
				}
			}
			check := func(when string) {
				t.Helper()
				var others, rest, visits int
				if err := f.pool.QueryRow(ctx, `select count(*) filter (where p.external_id='customer-2'), count(*) filter (where p.external_id is distinct from 'customer-2'),
					(select count(*) from sessions where session_id=$1)
					from events e left join profiles p on p.id=e.profile_id where e.session_id=$1`, visit).Scan(&others, &rest, &visits); err != nil {
					t.Fatal(err)
				}
				if others != 1 || rest != 0 || visits != 1 {
					t.Errorf("%s: %d events of the other person, %d more and %d visits; want 1, 0 and 1", when, others, rest, visits)
				}
			}
			check("after the deletion")
			if !held {
				if back := f.hit(t, 1, 20, "US", ""); back != visit {
					t.Fatal("the visit had ended already")
				}
				f.look(t)
				check("after the look")
				return
			}
			cutOff.writer.SetPool(nil)
			before := cutOff.sessions.taken.Load()
			back, at := f.send(t, 1, 20, "US", "")
			if back != visit {
				t.Fatal("the visit had ended already")
			}
			for wait := time.Now().Add(20 * time.Second); cutOff.sessions.taken.Load() == before; time.Sleep(5 * time.Millisecond) {
				if time.Now().After(wait) {
					t.Fatal("the writer did not take the visit")
				}
			}
			f.look(t)
			cutOff.writer.SetPool(f.pool)
			f.stored(t, visit, at)
			cutOff.follower.SetNow(func() time.Time { return time.Now().Add(2*time.Minute + time.Second) })
			f.look(t)
			check("after the second delete")
		})
	}
}

// A purge covers the visit of the two people too, so all of it goes.
func TestAPurgeAlsoDeletesTheVisitOfSomeoneElse(t *testing.T) {
	f := setup(t)
	ctx := context.Background()
	f.look(t)
	visit := f.hit(t, 1, 20, "US", person)
	f.someoneElse(t, visit, 20)
	for _, name := range []string{"profile deletion", "data purge"} {
		table, run := requests[name](t, f)
		for _, want := range []string{"settling", "done"} {
			if got := f.pass(t, table, run); got != want {
				t.Fatalf("%s: status %s, want %s", name, got, want)
			}
			if err := f.servers[0].follower.Look(ctx); err != nil {
				t.Fatal(err)
			}
		}
	}
	if back := f.hit(t, 1, 20, "US", ""); back != visit {
		t.Fatal("the visit had ended already")
	}
	f.someoneElse(t, visit, 20)
	f.look(t)
	f.want(t, "the visit", visit, 0)
}

// While a day is being closed, the visits end all the same, and today's hits are stored.
// The rows go at the next look.
func TestALookDoesNotWaitWhileADayIsClosed(t *testing.T) {
	for name, create := range requests {
		t.Run(name, func(t *testing.T) {
			f := setup(t)
			ctx := context.Background()
			var invalidated int32
			f.servers[1].follower = deletedvisits.New(f.pool, f.servers[1].sessions, func(site int32) { invalidated = site })
			f.look(t)
			deleted := f.hit(t, 1, 20, "US", person)
			table, run := create(t, f)
			for _, want := range []string{"settling", "done"} {
				if got := f.pass(t, table, run); got != want {
					t.Fatalf("status %s, want %s", got, want)
				}
				if err := f.servers[0].follower.Look(ctx); err != nil {
					t.Fatal(err)
				}
			}
			if back := f.hit(t, 1, 20, "US", ""); back != deleted {
				t.Fatal("the visit had ended already")
			}
			closing, err := f.pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer closing.Rollback(ctx)
			if err := closer.LockRollupRefresh(ctx, closing); err != nil {
				t.Fatal(err)
			}
			started := time.Now()
			if err := f.servers[1].follower.Look(ctx); err != nil {
				t.Fatal(err)
			}
			if took := time.Since(started); took > 5*time.Second {
				t.Errorf("the look took %s", took)
			}
			next := f.hit(t, 1, 20, "US", "")
			if next == deleted {
				t.Error("the visit did not end")
			}
			if events, _ := f.rows(t, deleted); events != 1 {
				t.Errorf("%d events of the deleted visit while the day is closed, want 1", events)
			}
			if invalidated != 0 {
				t.Fatal("invalidated while blocked")
			}
			if err := closing.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			if err := f.servers[1].follower.Look(ctx); err != nil {
				t.Fatal(err)
			}
			if invalidated != siteID {
				t.Fatalf("invalidated site %d", invalidated)
			}
			f.want(t, "the deleted visit", deleted, 0)
			f.want(t, "the visit after it", next, 1)
		})
	}
}
