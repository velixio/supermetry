package datapurge

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/closer"
	"supermetry/internal/db"
)

// failForGood runs the purge until its last attempt, with deletes from table refused.
//
// Rows of the visits that it could not delete stay, and its days wait to be closed again.
func failForGood(t *testing.T, pool *pgxpool.Pool, id int64, table string) {
	t.Helper()
	ctx := context.Background()
	exec := func(sql string) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	exec(`create or replace function refuse() returns trigger language plpgsql as $$ begin raise exception 'refused by the test'; end $$`)
	exec(`create trigger refuse before delete on ` + table + ` for each row execute function refuse()`)
	for range maxAttempts + 1 {
		if statusOf(t, pool, id) == statusFailed {
			break
		}
		exec(`update data_purge_requests set settle_after=now()-interval '1 second' where status in ('pending','settling')`)
		if err := NewWorker(pool, nil).RunOnce(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if status := statusOf(t, pool, id); status != statusFailed {
		t.Fatalf("status = %q, want failed", status)
	}
	exec(`drop trigger refuse on ` + table)
}

// A purge that failed for good has deleted visits that the next one cannot find any more.
func TestPurgeAskedForAgainFinishesAFailedOne(t *testing.T) {
	day := time.Date(2026, 10, 9, 0, 0, 0, 0, time.UTC)
	same := Input{From: day, To: day, Source: "spam.test"}
	for name, c := range map[string]struct {
		again Input
		takes bool
	}{
		"the same":        {same, true},
		"in capitals":     {Input{From: day, To: day, Source: "SPAM.test"}, true},
		"more days":       {Input{From: day.AddDate(0, 0, -3), To: day.AddDate(0, 0, 3), Source: "spam.test"}, true},
		"other days":      {Input{From: day.AddDate(0, 0, 1), To: day.AddDate(0, 0, 3), Source: "spam.test"}, false},
		"another source":  {Input{From: day, To: day, Source: "other.test"}, false},
		"only a country":  {Input{From: day, To: day, Source: "spam.test", Country: "US"}, false},
		"another country": {Input{From: day, To: day, Country: "BR"}, false},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			pool, site, _ := newFixture(t)
			// Closing refuses a day with pages that its events do not have.
			if _, err := pool.Exec(ctx, `delete from verified_page_sessions`); err != nil {
				t.Fatal(err)
			}
			if _, err := closer.CloseDay(ctx, pool, []int32{site}, day); err != nil {
				t.Fatal(err)
			}
			count := func(sql string) (n int) {
				t.Helper()
				if err := pool.QueryRow(ctx, sql).Scan(&n); err != nil {
					t.Fatal(err)
				}
				return n
			}
			const visits, rollup = `select count(*) from sessions_closed`, `select coalesce(sum(visits),0) from rollup_day`
			const known = `select count(*) from data_purge_sessions k join data_purge_requests r on r.id=k.request_id where r.status='failed'`
			if count(visits) != 2 || count(rollup) != 2 {
				t.Fatalf("%d visits, %d in the totals before the purge, want 2", count(visits), count(rollup))
			}
			// What the failed purge leaves of its visit.
			if _, err := pool.Exec(ctx, `insert into verified_page_sessions(site_id,day,session_id,visitor_id,path_id,path_policy_id,path_sanitizer_version,pageviews) values ($1,$2,1,10,1,'policy',1,1)`, site, day); err != nil {
				t.Fatal(err)
			}
			same := same
			same.SiteID, same.RequestedBy = site, "user:1"
			failed, err := Create(ctx, pool, same)
			if err != nil {
				t.Fatal(err)
			}
			failForGood(t, pool, failed.ID, "verified_page_sessions")
			if count(visits) != 1 || count(known) != 1 {
				t.Fatalf("%d visits left, %d known, want 1 and 1", count(visits), count(known))
			}

			c.again.SiteID, c.again.RequestedBy = site, "user:1"
			again, err := Create(ctx, pool, c.again)
			if err != nil {
				t.Fatal(err)
			}
			runToDone(t, pool, NewWorker(pool, nil), again.ID)
			wantTotal, wantKnown, wantPages := 1, 0, 0
			if !c.takes {
				wantTotal, wantKnown, wantPages = 2, 1, 1
			}
			if got := count(rollup); got != wantTotal {
				t.Errorf("%d visits in the totals, want %d", got, wantTotal)
			}
			if got := count(known); got != wantKnown {
				t.Errorf("%d visits of the failed purge are known, want %d", got, wantKnown)
			}
			if got := count(`select count(*) from verified_page_sessions where session_id=1`); got != wantPages {
				t.Errorf("%d pages of the deleted visit, want %d", got, wantPages)
			}
			if got := count(visits); got != 1 {
				t.Errorf("%d visits, want the other one", got)
			}
		})
	}
}

// Nobody has to ask again for right totals: they count the visits that are left, wherever the
// purge has ended.
func TestFailedPurgeLeavesTotalsOfTheVisitsLeft(t *testing.T) {
	day := time.Date(2026, 10, 9, 0, 0, 0, 0, time.UTC)
	for table, left := range map[string]int{"events": 2, "sessions": 1, "sessions_closed": 1, "verified_page_sessions": 1, "custom_closed": 1, "rollup_day": 1} {
		t.Run(table, func(t *testing.T) {
			ctx := context.Background()
			pool, site, _ := newFixture(t)
			for _, sql := range []string{
				// Two visits, each with a verified page and a custom event.
				`update events set path_id=1,path_policy_id='policy',path_sanitizer_version=1`,
				`insert into events(site_id,retention_class,local_day,ts,visitor_id,session_id,kind,name_id,path_id) select site_id,retention_class,local_day,ts,visitor_id,session_id,1,1,1 from events`,
			} {
				if _, err := pool.Exec(ctx, sql); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := closer.CloseDay(ctx, pool, []int32{site}, day); err != nil {
				t.Fatal(err)
			}
			request, err := Create(ctx, pool, Input{SiteID: site, From: day, To: day, Source: "spam.test", RequestedBy: "user:1"})
			if err != nil {
				t.Fatal(err)
			}
			failForGood(t, pool, request.ID, table)
			var dirty int
			if err := pool.QueryRow(ctx, `select count(*) from dirty_day where site_id=$1 and day=$2`, site, day).Scan(&dirty); err != nil || dirty != 1 {
				t.Fatalf("%d days wait to be closed again, %v", dirty, err)
			}
			if _, err := closer.CloseDay(ctx, pool, []int32{site}, day); err != nil {
				t.Fatal(err)
			}
			state := func() (visits, total int) {
				t.Helper()
				if err := pool.QueryRow(ctx, `select (select count(*) from sessions_closed),(select coalesce(sum(visits),0) from rollup_day)`).Scan(&visits, &total); err != nil {
					t.Fatal(err)
				}
				return visits, total
			}
			if visits, total := state(); visits != left || total != left {
				t.Errorf("%d visits, %d in the totals, want %d", visits, total, left)
			}

			request, err = Create(ctx, pool, Input{SiteID: site, From: day, To: day, Source: "spam.test", RequestedBy: "user:1"})
			if err != nil {
				t.Fatal(err)
			}
			runToDone(t, pool, NewWorker(pool, nil), request.ID)
			if visits, total := state(); visits != 1 || total != 1 {
				t.Errorf("asked again: %d visits, %d in the totals, want 1", visits, total)
			}
			var rest int
			if err := pool.QueryRow(ctx, `select (select count(*) from events where session_id=1)+(select count(*) from sessions where session_id=1)+
				(select count(*) from verified_page_sessions where session_id=1)+(select count(*) from custom_closed where session_id=1)`).Scan(&rest); err != nil || rest != 0 {
				t.Errorf("asked again: %d rows of the deleted visit, %v", rest, err)
			}
		})
	}
}

// Two days have a purged visit each, and another one that stays. Purges fail for good after
// they have deleted the closed visits. The failed ones and those asked for next cover the
// days in different parts: all days of a list are closed again, also of visits taken over.
func TestDaysOfFailedPurgesAskedForInOtherParts(t *testing.T) {
	first := time.Date(2026, 10, 9, 0, 0, 0, 0, time.UTC)
	second := first.AddDate(0, 0, 4) // no neighbour, whose day would be closed again as well
	type part struct{ from, to time.Time }
	whole := []part{{first, second}}
	halves := []part{{first, first}, {second, second}}
	for name, c := range map[string]struct {
		failed, again []part
		againFails    bool
		known         int // visits of failed purges
	}{
		"a whole one, then its halves":            {failed: whole, again: halves},
		"halves, then a wider one":                {failed: halves, again: whole},
		"halves, then a wider one that fails too": {failed: halves, again: whole, againFails: true, known: 2},
		"a whole one, then one that fails too":    {failed: whole, again: whole, againFails: true, known: 2},
	} {
		t.Run(name, func(t *testing.T) {
			ctx := context.Background()
			pool, site, spam := newFixture(t)
			if err := db.EnsurePartitions(ctx, pool, second.AddDate(0, 0, -1), second.AddDate(0, 0, 2)); err != nil {
				t.Fatal(err)
			}
			exec := func(sql string, args ...any) {
				t.Helper()
				if _, err := pool.Exec(ctx, sql, args...); err != nil {
					t.Fatal(err)
				}
			}
			var google int32
			if err := pool.QueryRow(ctx, `select id from dict where value='Google'`).Scan(&google); err != nil {
				t.Fatal(err)
			}
			insertSession(t, pool, site, 3, 30, second.Add(10*time.Hour), spam, "US")
			insertSession(t, pool, site, 4, 40, second.Add(11*time.Hour), google, "IN")
			exec(`update events set path_id=1,path_policy_id='policy',path_sanitizer_version=1`)
			closeAll := func() { // as the job does with the days that wait
				t.Helper()
				for _, day := range []time.Time{first, second} {
					if _, err := closer.CloseDay(ctx, pool, []int32{site}, day); err != nil {
						t.Fatal(err)
					}
				}
			}
			closeAll()
			text := func(sql string) (value string) {
				t.Helper()
				if err := pool.QueryRow(ctx, sql).Scan(&value); err != nil {
					t.Fatal(err)
				}
				return value
			}
			const dirty = `select coalesce(string_agg(day::text,' ' order by day),'') from dirty_day`
			const totals = `select string_agg(visits::text,' ' order by day) from rollup_day`
			const bothDays = "2026-10-09 2026-10-13"
			if got := text(totals); got != "2 2" {
				t.Fatalf("visits in the totals before: %s", got)
			}
			ask := func(p part) int64 {
				t.Helper()
				request, err := Create(ctx, pool, Input{SiteID: site, From: p.from, To: p.to, Source: "spam.test", RequestedBy: "user:1"})
				if err != nil {
					t.Fatal(err)
				}
				return request.ID
			}

			for _, p := range c.failed {
				failForGood(t, pool, ask(p), "verified_page_sessions")
			}
			if got := text(dirty); got != bothDays {
				t.Fatalf("days that wait after the failed purges: %q", got)
			}
			closeAll()
			if waits, got := text(dirty), text(totals); waits != "" || got != "1 1" {
				t.Fatalf("after the failed purges: %q wait, visits in the totals %s, want 1 1", waits, got)
			}

			// Totals that are wrong until the days are closed again.
			exec(`update rollup_day set visits=2`)
			for _, p := range c.again {
				if c.againFails {
					failForGood(t, pool, ask(p), "verified_page_sessions")
				} else {
					runToDone(t, pool, NewWorker(pool, nil), ask(p))
				}
			}
			if c.againFails {
				if got := text(dirty); got != bothDays {
					t.Errorf("days that wait after the last purge: %q", got)
				}
				closeAll()
			}
			if got := text(totals); got != "1 1" {
				t.Errorf("visits in the totals: %s, want 1 1", got)
			}
			var pages, known int
			if err := pool.QueryRow(ctx, `select (select count(*) from verified_page_sessions where session_id in (1,3)),
				(select count(*) from data_purge_sessions k join data_purge_requests r on r.id=k.request_id where r.status='failed')`).Scan(&pages, &known); err != nil || pages != 0 || known != c.known {
				t.Errorf("%d pages of purged visits left and %d visits known, %v; want 0 and %d", pages, known, err, c.known)
			}

			// Whatever is left goes when the whole is asked for.
			runToDone(t, pool, NewWorker(pool, nil), ask(whole[0]))
			if err := pool.QueryRow(ctx, `select (select count(*) from verified_page_sessions where session_id in (1,3)),(select count(*) from sessions_closed)`).Scan(&pages, &known); err != nil || pages != 0 || known != 2 {
				t.Errorf("at the end: %d pages of purged visits, %d visits, %v; want 0 and 2", pages, known, err)
			}
			if got := text(totals); got != "1 1" {
				t.Errorf("visits in the totals at the end: %s, want 1 1", got)
			}
		})
	}
}

// After a purge that failed for good its days are closed as usual: a visit that came late is
// counted, and nothing of the purged one, also when the raw data has expired.
func TestDaysOfAFailedPurgeAreClosedAsUsual(t *testing.T) {
	ctx := context.Background()
	day := time.Date(2026, 10, 9, 0, 0, 0, 0, time.UTC)
	const totals = `select concat_ws(' ', (select sum(visits) from rollup_day),
		(select sum(pageviews) from verified_page_day where path_id=0), (select count(*) from verified_page_sessions where session_id=1),
		(select count(*) from custom_closed where session_id=1), (select count(*) from custom_closed), (select count(*) from dirty_day))`
	fail := func(t *testing.T, table string) (*pgxpool.Pool, int32, func(string)) {
		t.Helper()
		pool, site, _ := newFixture(t)
		for _, sql := range []string{
			`update events set path_id=1,path_policy_id='policy',path_sanitizer_version=1`,
			`insert into events(site_id,retention_class,local_day,ts,visitor_id,session_id,kind,name_id,path_id) select site_id,retention_class,local_day,ts,visitor_id,session_id,1,1,1 from events`,
		} {
			if _, err := pool.Exec(ctx, sql); err != nil {
				t.Fatal(err)
			}
		}
		check := func(want string) {
			t.Helper()
			if _, err := closer.CloseDay(ctx, pool, []int32{site}, day); err != nil {
				t.Fatal(err)
			}
			var got string
			if err := pool.QueryRow(ctx, totals).Scan(&got); err != nil || got != want {
				t.Errorf("visits, page views, pages and custom events of the purged visit, custom events, waiting days = %s, %v; want %s", got, err, want)
			}
		}
		check("2 2 1 1 2 0")
		request, err := Create(ctx, pool, Input{SiteID: site, From: day, To: day, Source: "spam.test", RequestedBy: "user:1"})
		if err != nil {
			t.Fatal(err)
		}
		failForGood(t, pool, request.ID, table)
		return pool, site, check
	}
	for _, table := range []string{"events", "sessions", "sessions_closed", "verified_page_sessions", "custom_closed"} {
		t.Run("late visit/"+table, func(t *testing.T) {
			pool, site, check := fail(t, table)
			before, after := "1 1 0 0 1 0", "2 1 0 0 1 0"
			if table == "events" { // the purge has deleted nothing
				before, after = "2 2 1 1 2 0", "3 2 1 1 2 0"
			}
			check(before)
			for _, sql := range []string{
				`insert into events(site_id,retention_class,local_day,ts,visitor_id,session_id,kind) values ($1,30,$2::date,$3::timestamptz,50,5,0)`,
				`insert into sessions(site_id,retention_class,session_id,visitor_id,start,last,local_day) values ($1,30,5,50,$3::timestamptz,$3::timestamptz,$2::date)`,
			} {
				if _, err := pool.Exec(ctx, sql, site, day.Format(time.DateOnly), day.Add(12*time.Hour)); err != nil {
					t.Fatal(err)
				}
			}
			check(after)
			if _, err := pool.Exec(ctx, `delete from data_purge_sessions`); err != nil {
				t.Fatal(err)
			}
			check(after)
		})
	}
	for _, table := range []string{"verified_page_sessions", "custom_closed"} {
		t.Run("expired day/"+table, func(t *testing.T) {
			pool, _, check := fail(t, table)
			for _, raw := range []string{"events", "sessions"} {
				if _, err := pool.Exec(ctx, `delete from `+raw); err != nil {
					t.Fatal(err)
				}
			}
			check("1 1 0 0 1 0")
		})
	}
}
