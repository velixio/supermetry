package profileerasure

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"supermetry/internal/closer"
	"supermetry/internal/db"
	"supermetry/internal/replay"
	"supermetry/internal/retention"
)

// closedVisit is one session of the closed-tier fixtures. Every path is a
// verified pageview; names are custom events after the pageviews.
type closedVisit struct {
	session, visitor int64
	start            time.Time
	profile          int64 // 0 is anonymous
	source           int32
	paths            []int32
	names            []int32
	day              time.Time // local day; zero is the UTC day of start
}

func insertClosedVisit(t *testing.T, fixture workerFixture, siteID int32, visit closedVisit) {
	t.Helper()
	ctx := context.Background()
	day := visit.day
	if day.IsZero() {
		day = visit.start.UTC().Truncate(24 * time.Hour)
	}
	var profile *int64
	if visit.profile != 0 {
		profile = &visit.profile
	}
	at := visit.start
	for _, path := range visit.paths {
		if _, err := fixture.pool.Exec(ctx, `
			insert into events(site_id,retention_class,local_day,ts,visitor_id,session_id,kind,path_id,source_id,country,profile_id,path_sanitizer_version,path_policy_id)
			values ($1,30,$2,$3,$4,$5,0,$6,$7,'IN',$8,1,'policy')`,
			siteID, day, at, visit.visitor, visit.session, path, visit.source, profile); err != nil {
			t.Fatal(err)
		}
		at = at.Add(time.Minute)
	}
	for _, name := range visit.names {
		if _, err := fixture.pool.Exec(ctx, `
			insert into events(site_id,retention_class,local_day,ts,visitor_id,session_id,kind,name_id,path_id,source_id,country,profile_id,props)
			values ($1,30,$2,$3,$4,$5,1,$6,$7,$8,'IN',$9,jsonb_build_object('session',$5::bigint))`,
			siteID, day, at, visit.visitor, visit.session, name, visit.paths[0], visit.source, profile); err != nil {
			t.Fatal(err)
		}
		at = at.Add(time.Minute)
	}
	if _, err := fixture.pool.Exec(ctx, `
		insert into sessions(site_id,retention_class,session_id,visitor_id,start,last,local_day,entry_path,exit_path,source_id,country,pageviews,events,bounce)
		values ($1,30,$2,$3,$4,$5,$6,$7,$8,$9,'IN',$10,$11,false)
		on conflict (site_id,start,session_id,retention_class) do update set
			last=greatest(sessions.last,excluded.last),
			pageviews=sessions.pageviews+excluded.pageviews,events=sessions.events+excluded.events,exit_path=excluded.exit_path`,
		siteID, visit.session, visit.visitor, visit.start, at.Add(-time.Minute), day,
		visit.paths[0], visit.paths[len(visit.paths)-1], visit.source, len(visit.paths), len(visit.names)); err != nil {
		t.Fatal(err)
	}
}

func addSite(t *testing.T, fixture workerFixture, publicID string) int32 {
	t.Helper()
	var siteID int32
	if err := fixture.pool.QueryRow(context.Background(), `
		insert into sites(org_id,public_id,name,timezone,retention_class)
		select org_id,$2,$2,'UTC',30 from sites where id=$1 returning id`, fixture.siteID, publicID).Scan(&siteID); err != nil {
		t.Fatal(err)
	}
	return siteID
}

func addProfile(t *testing.T, fixture workerFixture, siteID int32, externalID string) int64 {
	t.Helper()
	var profileID int64
	if err := fixture.pool.QueryRow(context.Background(), `
		insert into profiles(site_id,external_id,first_seen_at,last_seen_at)
		values ($1,$2,$3,$3) returning id`, siteID, externalID, fixture.now).Scan(&profileID); err != nil {
		t.Fatal(err)
	}
	return profileID
}

func closeFixtureDays(t *testing.T, fixture workerFixture, sites []int32, days ...time.Time) {
	t.Helper()
	for _, day := range days {
		if _, err := closer.CloseDay(context.Background(), fixture.pool, sites, day); err != nil {
			t.Fatal(err)
		}
	}
}

// expireRaw drops the raw partitions the way the retention job does.
func expireRaw(t *testing.T, fixture workerFixture, now time.Time, day time.Time) {
	t.Helper()
	ctx := context.Background()
	if _, err := retention.Run(ctx, fixture.pool, now); err != nil {
		t.Fatal(err)
	}
	var raw int
	if err := fixture.pool.QueryRow(ctx, `select (select count(*) from events where local_day=$1)+(select count(*) from sessions where local_day=$1)`, day).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	if raw != 0 {
		t.Fatalf("retention left %d raw rows of %s", raw, day.Format(time.DateOnly))
	}
}

func finishErasure(t *testing.T, fixture workerFixture, worker *Worker) {
	t.Helper()
	ctx := context.Background()
	for range 2 {
		if err := worker.RunOnce(ctx); err != nil {
			t.Fatal(err)
		}
		if _, err := fixture.pool.Exec(ctx, `update profile_erasure_requests set settle_after=now()-interval '1 second' where id=$1 and status='settling'`, fixture.request.ID); err != nil {
			t.Fatal(err)
		}
	}
	request, err := fixture.store.Get(ctx, fixture.request.ID)
	if err != nil {
		t.Fatal(err)
	}
	if request.Status != StatusDone {
		t.Fatalf("request=%+v last_error=%v, want done", request, errorText(request.LastError))
	}
}

// siteRows renders a table's rows of one site and day range without the
// columns that legitimately differ between two sites.
func siteRows(t *testing.T, fixture workerFixture, table, dateColumn string, siteID int32, from, to time.Time) string {
	t.Helper()
	rows, err := fixture.pool.Query(context.Background(), fmt.Sprintf(`
		select (to_jsonb(r)-'site_id'-'profile_id')::text from %s r
		where site_id=$1 and %s between $2 and $3 order by 1`,
		pgx.Identifier{table}.Sanitize(), pgx.Identifier{dateColumn}.Sanitize()), siteID, from, to)
	if err != nil {
		t.Fatal(err)
	}
	lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	return strings.Join(lines, "\n")
}

var closedTables = []struct{ table, date string }{
	{"sessions_closed", "day"}, {"custom_closed", "day"}, {"verified_page_sessions", "day"},
	{"verified_page_day", "day"}, {"cube_day", "day"}, {"visitor_day", "day"},
	{"rollup_day", "day"}, {"rollup_day_dim", "day"},
	{"rollup_block_dim", "start_day"}, {"rollup_month_dim", "month"},
}

// A profile's closed sessions outlive its raw events. Erasing it must leave
// the site exactly as if the profile had never visited, whichever visitor ID
// or first-of-day flags it shared with others.
func TestWorkerErasesClosedRowsAfterRawRetention(t *testing.T) {
	for _, batch := range []int{defaultWorkerBatchSize, 1} {
		t.Run(fmt.Sprintf("batch %d", batch), func(t *testing.T) {
			fixture := newWorkerFixture(t)
			ctx := context.Background()
			first := time.Date(2026, 8, 3, 0, 0, 0, 0, time.UTC)
			second := first.AddDate(0, 0, 1)
			if err := db.EnsurePartitions(ctx, fixture.pool, first.AddDate(0, 0, -1), second.AddDate(0, 0, 2)); err != nil {
				t.Fatal(err)
			}
			oracle := addSite(t, fixture, "eraseoracle1")
			for _, siteID := range []int32{fixture.siteID, oracle} {
				other := addProfile(t, fixture, siteID, "customer-2")
				visits := []closedVisit{
					// The same browser: a second person, then nobody known.
					{session: 1101, visitor: 110, start: first.Add(10 * time.Hour), profile: other, source: 1, paths: []int32{1, 3}, names: []int32{7}},
					{session: 1102, visitor: 110, start: first.Add(12 * time.Hour), source: 2, paths: []int32{2, 1}, names: []int32{8}},
					{session: 1200, visitor: 120, start: first.Add(13 * time.Hour), source: 1, paths: []int32{1}},
					{session: 2200, visitor: 220, start: second.Add(9 * time.Hour), profile: other, source: 2, paths: []int32{4}, names: []int32{7}},
				}
				if siteID == fixture.siteID {
					visits = append(visits,
						closedVisit{session: 1100, visitor: 110, start: first.Add(8 * time.Hour), profile: fixture.profileID, source: 1, paths: []int32{1, 2}, names: []int32{7}},
						closedVisit{session: 2100, visitor: 210, start: second.Add(8 * time.Hour), profile: fixture.profileID, source: 9, paths: []int32{5}, names: []int32{9}})
				}
				for _, visit := range visits {
					insertClosedVisit(t, fixture, siteID, visit)
				}
			}
			// A finished month keeps its own totals, which must shrink as well.
			if _, err := fixture.pool.Exec(ctx, `insert into rollup_month_done(site_id,month) select unnest($1::int[]),$2`, []int32{fixture.siteID, oracle}, first.AddDate(0, 0, -2)); err != nil {
				t.Fatal(err)
			}
			closeFixtureDays(t, fixture, []int32{fixture.siteID, oracle}, first, second)
			expireRaw(t, fixture, fixture.now, first)

			worker := NewWorker(fixture.pool, fixture.store, fixture.blobs, fakeWorkerClock{now: fixture.now})
			worker.batchSize = batch
			finishErasure(t, fixture, worker)

			for _, sessionID := range []int64{1100, 2100} {
				for _, table := range []string{"sessions_closed", "custom_closed", "verified_page_sessions"} {
					var left int
					if err := fixture.pool.QueryRow(ctx, `select count(*) from `+table+` where site_id=$1 and session_id=$2`, fixture.siteID, sessionID).Scan(&left); err != nil {
						t.Fatal(err)
					}
					if left != 0 {
						t.Errorf("%s still holds %d rows of erased session %d", table, left, sessionID)
					}
				}
			}
			for _, item := range closedTables {
				got := siteRows(t, fixture, item.table, item.date, fixture.siteID, first.AddDate(0, 0, -400), second)
				want := siteRows(t, fixture, item.table, item.date, oracle, first.AddDate(0, 0, -400), second)
				if want == "" {
					t.Errorf("%s holds no rows to compare", item.table)
				}
				if got != want {
					t.Errorf("%s after erasure:\n%s\nwant, as if the profile never visited:\n%s", item.table, got, want)
				}
			}
		})
	}
}

// Two people signed in one after the other within one session. Erasing one
// must keep the events that name the other, in the raw and the closed tier.
func TestWorkerKeepsOtherProfileInSharedSession(t *testing.T) {
	fixture := newWorkerFixture(t)
	ctx := context.Background()
	day := fixture.now.Truncate(24*time.Hour).AddDate(0, 0, -1)
	start := day.Add(9 * time.Hour)
	other := addProfile(t, fixture, fixture.siteID, "customer-2")
	insertClosedVisit(t, fixture, fixture.siteID, closedVisit{session: 500, visitor: 50, start: start, profile: fixture.profileID, source: 1, paths: []int32{1, 2}, names: []int32{7}})
	insertClosedVisit(t, fixture, fixture.siteID, closedVisit{session: 501, visitor: 50, start: start.Add(2 * time.Hour), profile: other, source: 1, paths: []int32{1}, names: []int32{7}})
	for minute, path := range []int32{3, 4} {
		if _, err := fixture.pool.Exec(ctx, `
			insert into events(site_id,retention_class,local_day,ts,visitor_id,session_id,kind,path_id,source_id,country,profile_id)
			values ($1,30,$2,$3,50,500,0,$4,1,'IN',$5)`, fixture.siteID, day, start.Add(time.Duration(10+minute)*time.Minute), path, other); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := fixture.pool.Exec(ctx, `update sessions set pageviews=4,exit_path=4,last=$2 where site_id=$1 and session_id=500`, fixture.siteID, start.Add(11*time.Minute)); err != nil {
		t.Fatal(err)
	}
	closeFixtureDays(t, fixture, []int32{fixture.siteID}, day)
	finishErasure(t, fixture, NewWorker(fixture.pool, fixture.store, fixture.blobs, fakeWorkerClock{now: fixture.now}))

	var events, foreign int
	if err := fixture.pool.QueryRow(ctx, `select count(*),count(*) filter (where profile_id is distinct from $2) from events where site_id=$1`, fixture.siteID, other).Scan(&events, &foreign); err != nil {
		t.Fatal(err)
	}
	if events != 4 || foreign != 0 {
		t.Errorf("events left=%d of others=%d, want the other profile's 4", events, foreign)
	}
	var entry, exit, pageviews, custom int
	var sequence []int32
	var profileID *int64
	if err := fixture.pool.QueryRow(ctx, `
		select entry_path,exit_path,pageviews,custom,seq,profile_id from sessions_closed
		where site_id=$1 and day=$2 and session_id=500`, fixture.siteID, day).Scan(&entry, &exit, &pageviews, &custom, &sequence, &profileID); err != nil {
		t.Fatal(err)
	}
	if entry != 3 || exit != 4 || pageviews != 2 || custom != 0 || fmt.Sprint(sequence) != "[15 19]" || profileID == nil || *profileID != other {
		t.Errorf("shared closed session entry=%d exit=%d pageviews=%d custom=%d seq=%v profile=%v", entry, exit, pageviews, custom, sequence, profileID)
	}
	var customRows, visitors, visits, views int
	if err := fixture.pool.QueryRow(ctx, `select count(*) from custom_closed where site_id=$1 and day=$2 and visitor_id=50 and session_id=501`, fixture.siteID, day).Scan(&customRows); err != nil {
		t.Fatal(err)
	}
	if err := fixture.pool.QueryRow(ctx, `select visitors,visits,pageviews from rollup_day where site_id=$1 and day=$2`, fixture.siteID, day).Scan(&visitors, &visits, &views); err != nil {
		t.Fatal(err)
	}
	if customRows != 1 || visitors != 1 || visits != 2 || views != 3 {
		t.Errorf("other profile: custom=%d visitors=%d visits=%d pageviews=%d, want 1/1/2/3", customRows, visitors, visits, views)
	}
}

// Custom events closed without a session only have the daily visitor ID. When
// another session shares it they may be another person's: keep them and record
// how many, instead of deleting them or reporting a complete erasure.
func TestWorkerKeepsAndReportsUnattributableCustomEvents(t *testing.T) {
	fixture := newWorkerFixture(t)
	ctx := context.Background()
	day := time.Date(2026, 8, 3, 0, 0, 0, 0, time.UTC)
	if err := db.EnsurePartitions(ctx, fixture.pool, day.AddDate(0, 0, -1), day.AddDate(0, 0, 2)); err != nil {
		t.Fatal(err)
	}
	other := addProfile(t, fixture, fixture.siteID, "customer-2")
	for _, visit := range []closedVisit{
		{session: 600, visitor: 60, start: day.Add(8 * time.Hour), profile: fixture.profileID, source: 1, paths: []int32{1}, names: []int32{7}},
		{session: 601, visitor: 60, start: day.Add(9 * time.Hour), profile: other, source: 1, paths: []int32{1}, names: []int32{7}},
		{session: 610, visitor: 61, start: day.Add(9 * time.Hour), profile: fixture.profileID, source: 1, paths: []int32{1}, names: []int32{7}},
	} {
		insertClosedVisit(t, fixture, fixture.siteID, visit)
	}
	closeFixtureDays(t, fixture, []int32{fixture.siteID}, day)
	if _, err := fixture.pool.Exec(ctx, `update custom_closed set session_id=null where site_id=$1 and day=$2`, fixture.siteID, day); err != nil {
		t.Fatal(err)
	}
	expireRaw(t, fixture, fixture.now, day)
	finishErasure(t, fixture, NewWorker(fixture.pool, fixture.store, fixture.blobs, fakeWorkerClock{now: fixture.now}))

	var shared, own int
	if err := fixture.pool.QueryRow(ctx, `
		select count(*) filter (where visitor_id=60),count(*) filter (where visitor_id=61)
		from custom_closed where site_id=$1 and day=$2`, fixture.siteID, day).Scan(&shared, &own); err != nil {
		t.Fatal(err)
	}
	if shared != 2 || own != 0 {
		t.Errorf("custom events of the shared visitor=%d of the profile's own=%d, want 2/0", shared, own)
	}
	assertCounts(t, fixture, 2, 0)
}

// A process can die after the first pass removed the profile row, which clears
// the link on closed sessions. The recorded session keys must carry the work.
func TestWorkerResumesClosedErasureAfterCrash(t *testing.T) {
	fixture := newWorkerFixture(t)
	ctx := context.Background()
	day := time.Date(2026, 8, 3, 0, 0, 0, 0, time.UTC)
	if err := db.EnsurePartitions(ctx, fixture.pool, day.AddDate(0, 0, -1), day.AddDate(0, 0, 2)); err != nil {
		t.Fatal(err)
	}
	for i := range int64(3) {
		insertClosedVisit(t, fixture, fixture.siteID, closedVisit{session: 700 + i, visitor: 70 + i, start: day.Add(time.Duration(8+i) * time.Hour), profile: fixture.profileID, source: 1, paths: []int32{1}, names: []int32{7}})
	}
	insertClosedVisit(t, fixture, fixture.siteID, closedVisit{session: 710, visitor: 80, start: day.Add(12 * time.Hour), source: 1, paths: []int32{1}})
	closeFixtureDays(t, fixture, []int32{fixture.siteID}, day)
	expireRaw(t, fixture, fixture.now, day)

	// Fail while the second closed session is being deleted.
	if _, err := fixture.pool.Exec(ctx, `
		create function reject_closed_delete() returns trigger language plpgsql as $$
		begin
			if old.session_id=701 then raise exception 'connection lost'; end if;
			return old;
		end
		$$;
		create trigger reject_closed_delete before delete on sessions_closed
		for each row execute function reject_closed_delete()`); err != nil {
		t.Fatal(err)
	}
	worker := NewWorker(fixture.pool, fixture.store, fixture.blobs, fakeWorkerClock{now: fixture.now})
	worker.batchSize = 1
	if err := worker.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	var recorded, left int
	if err := fixture.pool.QueryRow(ctx, `select
		(select count(*) from profile_erasure_sessions where request_id=$1 and session_id between 700 and 702),
		(select count(*) from sessions_closed where site_id=$2 and session_id between 700 and 702)`, fixture.request.ID, fixture.siteID).Scan(&recorded, &left); err != nil {
		t.Fatal(err)
	}
	if recorded != 3 || left == 0 {
		t.Fatalf("interrupted erasure recorded=%d left=%d, want 3 recorded and some left", recorded, left)
	}
	if _, err := fixture.pool.Exec(ctx, `drop trigger reject_closed_delete on sessions_closed`); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.pool.Exec(ctx, `delete from profiles where id=$1`, fixture.profileID); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.pool.Exec(ctx, `update profile_erasure_requests set settle_after=null where id=$1`, fixture.request.ID); err != nil {
		t.Fatal(err)
	}
	finishErasure(t, fixture, worker)
	var closed, custom, keys, visits int
	if err := fixture.pool.QueryRow(ctx, `select
		(select count(*) from sessions_closed where site_id=$1 and day=$2),
		(select count(*) from custom_closed where site_id=$1 and day=$2),
		(select count(*) from profile_erasure_sessions where request_id=$3),
		(select visits from rollup_day where site_id=$1 and day=$2)`, fixture.siteID, day, fixture.request.ID).Scan(&closed, &custom, &keys, &visits); err != nil {
		t.Fatal(err)
	}
	if closed != 1 || custom != 0 || keys == 0 || visits != 1 {
		t.Fatalf("closed=%d custom=%d keys=%d visits=%d, want only the anonymous session, and keys for seven days", closed, custom, keys, visits)
	}
}

// An erasure that failed for good after it deleted visits goes on with its own list, so the
// totals are right once it is asked for again, also for a profile that was created again.
func TestErasureAskedForAgainAfterAFailureCorrectsTheTotals(t *testing.T) {
	for _, how := range []string{"retry", "new request"} {
		t.Run(how, func(t *testing.T) {
			fixture := newWorkerFixture(t)
			ctx := context.Background()
			exec := func(sql string, args ...any) {
				t.Helper()
				if _, err := fixture.pool.Exec(ctx, sql, args...); err != nil {
					t.Fatal(err)
				}
			}
			day := time.Date(2026, 8, 3, 0, 0, 0, 0, time.UTC)
			if err := db.EnsurePartitions(ctx, fixture.pool, day.AddDate(0, 0, -1), day.AddDate(0, 0, 2)); err != nil {
				t.Fatal(err)
			}
			insertClosedVisit(t, fixture, fixture.siteID, closedVisit{session: 700, visitor: 70, start: day.Add(8 * time.Hour), profile: fixture.profileID, source: 1, paths: []int32{1}, names: []int32{7}})
			insertClosedVisit(t, fixture, fixture.siteID, closedVisit{session: 710, visitor: 80, start: day.Add(12 * time.Hour), source: 1, paths: []int32{1}})
			closeFixtureDays(t, fixture, []int32{fixture.siteID}, day)
			state := func(want string) {
				t.Helper()
				var got string
				if err := fixture.pool.QueryRow(ctx, `select format('%s: %s visits, %s in the totals', r.status,
					(select count(*) from sessions_closed where site_id=$1 and day=$2),(select visits from rollup_day where site_id=$1 and day=$2))
					from profile_erasure_requests r where r.id=$3`, fixture.siteID, day, fixture.request.ID).Scan(&got); err != nil {
					t.Fatal(err)
				}
				if got != want {
					t.Fatalf("%s, want %s", got, want)
				}
			}
			exec(`create function refuse() returns trigger language plpgsql as $$ begin raise exception 'refused by the test'; end $$`)
			exec(`create trigger refuse before delete on custom_closed for each row execute function refuse()`)
			worker := NewWorker(fixture.pool, fixture.store, fixture.blobs, fakeWorkerClock{now: fixture.now})
			for range 2 * maxAttempts {
				exec(`update profile_erasure_requests set settle_after=null where status='pending'`)
				if err := worker.RunOnce(ctx); err != nil {
					t.Fatal(err)
				}
			}
			state("failed: 1 visits, 2 in the totals")
			exec(`drop trigger refuse on custom_closed`)
			// Its days wait to be closed again, so the totals do not depend on the next request.
			if _, err := closer.CloseDay(ctx, fixture.pool, dirtySites(t, fixture, day), day); err != nil {
				t.Fatal(err)
			}
			state("failed: 1 visits, 1 in the totals")

			if err := pgx.BeginFunc(ctx, fixture.pool, func(tx pgx.Tx) error {
				if how == "retry" {
					return fixture.store.RetryTx(ctx, tx, fixture.request.ID)
				}
				if _, err := tx.Exec(ctx, `delete from profiles where id=$1`, fixture.profileID); err != nil {
					return err
				}
				var created int64
				if err := tx.QueryRow(ctx, `insert into profiles(site_id,external_id,first_seen_at,last_seen_at) values ($1,'customer-1',now(),now()) returning id`, fixture.siteID).Scan(&created); err != nil {
					return err
				}
				request, err := fixture.store.CreateOrGetTx(ctx, tx, fixture.siteID, created, "customer-1", RequestedByUser(1))
				if err == nil && request.ID != fixture.request.ID {
					t.Errorf("request %d, want the failed one", request.ID)
				}
				return err
			}); err != nil {
				t.Fatal(err)
			}
			finishErasure(t, fixture, worker)
			state("done: 1 visits, 1 in the totals")
		})
	}
}

func dirtySites(t *testing.T, fixture workerFixture, day time.Time) []int32 {
	t.Helper()
	var ids []int32
	if err := fixture.pool.QueryRow(context.Background(), `select coalesce(array_agg(site_id),'{}') from dirty_day where day=$1`, day).Scan(&ids); err != nil {
		t.Fatal(err)
	}
	return ids
}

// A request that fails since its server stopped too often leaves the same.
func TestErasureThatLostItsServerClosesTheDaysAgain(t *testing.T) {
	fixture := newWorkerFixture(t)
	ctx := context.Background()
	day := fixture.now.UTC().Truncate(24 * time.Hour)
	for _, sql := range []string{
		`insert into day_close(site_id,day,status,version,rows) select id,'2026-10-09','done',1,1 from sites`,
		`insert into profile_erasure_sessions(request_id,session_id,visitor_id,local_day,first_ts,last_ts) select id,100,10,'2026-10-09',now(),now() from profile_erasure_requests`,
	} {
		if _, err := fixture.pool.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct {
		attempts int
		status   Status
	}{{maxAttempts - 2, StatusRunning}, {maxAttempts - 1, StatusFailed}} {
		if _, err := fixture.pool.Exec(ctx, `update profile_erasure_requests set status='running',attempts=$1,updated_at=now()-interval '11 minutes'`, c.attempts); err != nil {
			t.Fatal(err)
		}
		requests, err := fixture.store.Claim(ctx, 1)
		if err != nil || len(requests) != 1 || requests[0].Status != c.status {
			t.Fatalf("claimed %+v, %v, want %s", requests, err, c.status)
		}
		if got := len(dirtySites(t, fixture, day)); (got == 1) != (c.status == StatusFailed) {
			t.Errorf("%s: %d days wait to be closed again", c.status, got)
		}
	}
}

// newYorkDay returns a fixture site in another time zone and a day of it that
// spans two UTC days, 04:00Z to 04:00Z.
func newYorkDay(t *testing.T) (workerFixture, time.Time, int64) {
	t.Helper()
	fixture := newWorkerFixture(t)
	day := time.Date(2026, 8, 3, 0, 0, 0, 0, time.UTC)
	if _, err := fixture.pool.Exec(context.Background(), `update sites set timezone='America/New_York' where id=$1`, fixture.siteID); err != nil {
		t.Fatal(err)
	}
	if err := db.EnsurePartitions(context.Background(), fixture.pool, day.AddDate(0, 0, -1), day.AddDate(0, 0, 3)); err != nil {
		t.Fatal(err)
	}
	return fixture, day, addProfile(t, fixture, fixture.siteID, "customer-2")
}

func dropRawDay(t *testing.T, fixture workerFixture, day time.Time) {
	t.Helper()
	for _, table := range []string{"events_r30_", "sessions_r30_"} {
		if _, err := fixture.pool.Exec(context.Background(), `drop table `+table+day.Format("20060102")); err != nil {
			t.Fatal(err)
		}
	}
}

// detachRawDay leaves the partitions of the day as tables of their own. With half the
// detaching stops in the middle, because a reader holds it up.
func detachRawDay(t *testing.T, fixture workerFixture, day time.Time, half bool) {
	t.Helper()
	ctx := context.Background()
	for _, parent := range []string{"events_r30", "sessions_r30"} {
		partition := parent + "_" + day.Format("20060102")
		detach := `alter table ` + parent + ` detach partition ` + partition
		if !half {
			if _, err := fixture.pool.Exec(ctx, detach); err != nil {
				t.Fatal(err)
			}
			continue
		}
		reader, err := fixture.pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		defer reader.Rollback(ctx)
		if _, err := reader.Exec(ctx, `select count(*) from `+partition); err != nil {
			t.Fatal(err)
		}
		// Stop it once it waits for the reader, and end the reader only when it has gone:
		// a detaching that still runs would finish.
		conn, err := fixture.pool.Acquire(ctx)
		if err != nil {
			t.Fatal(err)
		}
		pid := conn.Conn().PgConn().PID()
		detaching, stop := context.WithCancel(ctx)
		defer stop()
		stopped := make(chan error, 1)
		go func() {
			defer conn.Release()
			_, err := conn.Exec(detaching, detach+` concurrently`)
			stopped <- err
		}()
		until := func(what, sql string, args ...any) {
			t.Helper()
			for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(10 * time.Millisecond) {
				var reached bool
				if err := fixture.pool.QueryRow(ctx, sql, args...).Scan(&reached); err != nil {
					t.Fatal(err)
				}
				if reached {
					return
				}
				if time.Now().After(deadline) {
					t.Fatalf("%s: not after 30 seconds", what)
				}
			}
		}
		until("half detached", `select inhdetachpending from pg_inherits where inhrelid=$1::text::regclass`, partition)
		stop()
		if err := <-stopped; err == nil {
			t.Fatal("the detaching was not held up")
		}
		until("the detaching has gone", `select not exists(select from pg_stat_activity where pid=$1 and state='active')`, pid)
		if err := reader.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
		var pending bool
		if err := fixture.pool.QueryRow(ctx, `select inhdetachpending from pg_inherits where inhrelid=$1::text::regclass`, partition).Scan(&pending); err != nil || !pending {
			t.Fatalf("%s is half detached: %t, %v", partition, pending, err)
		}
	}
}

// The first half of the day has expired, so the day cannot be closed again from
// raw events. The other person's part of a shared session must survive anyway.
func TestWorkerKeepsSharedSessionOnHalfExpiredDay(t *testing.T) {
	for _, drop := range []bool{false, true} {
		t.Run(fmt.Sprintf("expired %t", drop), func(t *testing.T) {
			fixture, day, other := newYorkDay(t)
			ctx := context.Background()
			late := day.AddDate(0, 0, 1).Add(2 * time.Hour)
			for _, visit := range []closedVisit{
				{session: 1, visitor: 1, start: day.Add(15 * time.Hour), source: 1, paths: []int32{1}, day: day},
				{session: 2, visitor: 2, start: late, profile: fixture.profileID, source: 1, paths: []int32{5}, names: []int32{9}, day: day},
				{session: 2, visitor: 2, start: late.Add(5 * time.Minute), profile: other, source: 1, paths: []int32{1, 3}, names: []int32{7}, day: day},
			} {
				insertClosedVisit(t, fixture, fixture.siteID, visit)
			}
			// One session, not two rows: keep the first start.
			if _, err := fixture.pool.Exec(ctx, `delete from sessions where site_id=$1 and session_id=2 and start>$2`, fixture.siteID, late); err != nil {
				t.Fatal(err)
			}
			if _, err := fixture.pool.Exec(ctx, `update sessions set pageviews=3,events=2,exit_path=3,last=$2::timestamptz+interval '7 minutes' where site_id=$1 and session_id=2`, fixture.siteID, late); err != nil {
				t.Fatal(err)
			}
			closeFixtureDays(t, fixture, []int32{fixture.siteID}, day)
			if drop {
				dropRawDay(t, fixture, day)
			}
			finishErasure(t, fixture, NewWorker(fixture.pool, fixture.store, fixture.blobs, fakeWorkerClock{now: fixture.now}))

			var visitors, visits, pageviews, verified int
			if err := fixture.pool.QueryRow(ctx, `
				select visitors,visits,pageviews,(select pageviews from verified_page_day where site_id=$1 and day=$2 and path_id=0)
				from rollup_day where site_id=$1 and day=$2`, fixture.siteID, day).Scan(&visitors, &visits, &pageviews, &verified); err != nil {
				t.Fatal(err)
			}
			if visitors != 2 || visits != 2 || pageviews != 3 || verified != 3 {
				t.Errorf("visitors=%d visits=%d pageviews=%d verified=%d, want 2/2/3/3", visitors, visits, pageviews, verified)
			}
			var row string
			if err := fixture.pool.QueryRow(ctx, `
				select concat_ws(' ',profile_id=$3,pageviews,custom,entry_path,exit_path,flags,vd_n,duration_ms,seq)
				from sessions_closed where site_id=$1 and day=$2 and session_id=2`, fixture.siteID, day, other).Scan(&row); err != nil {
				t.Fatal(err)
			}
			if want := "t 2 1 1 3 255 1 420000 {7,15,-7}"; row != want {
				t.Errorf("shared closed session = %s, want %s", row, want)
			}
			var names []int32
			if err := fixture.pool.QueryRow(ctx, `select array_agg(name_id) from custom_closed where site_id=$1 and day=$2`, fixture.siteID, day).Scan(&names); err != nil {
				t.Fatal(err)
			}
			if fmt.Sprint(names) != "[7]" {
				t.Errorf("custom events=%v, want the other person's [7]", names)
			}
			if got := erasedMetadata(t, fixture)["sessions_erased"]; got != float64(1) {
				t.Errorf("sessions_erased=%v, want only the fixture's own session", got)
			}
			assertCounts(t, fixture, 0, 0)
		})
	}
}

// Without raw events a closed session belongs to the profile identified first.
// Erasing the second one leaves it alone, also when only the raw events of the
// first one have expired; erasing the first one removes it whole.
func TestWorkerFollowsClosedLabelWithoutRawEvents(t *testing.T) {
	fixture, day, other := newYorkDay(t)
	ctx := context.Background()
	midnight := day.AddDate(0, 0, 1)
	for _, visit := range []closedVisit{
		// Crosses midnight UTC: the other person before it, this profile after.
		{session: 10, visitor: 10, start: midnight.Add(-10 * time.Minute), profile: other, source: 1, paths: []int32{1}, names: []int32{7}, day: day},
		{session: 10, visitor: 10, start: midnight.Add(5 * time.Minute), profile: fixture.profileID, source: 1, paths: []int32{2}, day: day},
		{session: 11, visitor: 11, start: day.Add(12 * time.Hour), profile: fixture.profileID, source: 1, paths: []int32{1}, day: day},
		{session: 11, visitor: 11, start: day.Add(12*time.Hour + 5*time.Minute), profile: other, source: 1, paths: []int32{2}, day: day},
		// The other person first and no raw event of this profile left: nothing
		// tells any more that this profile was in it, so it and its recording stay.
		{session: 12, visitor: 12, start: day.Add(13 * time.Hour), profile: other, source: 1, paths: []int32{1}, day: day},
		// Nobody known.
		{session: 14, visitor: 14, start: day.Add(13 * time.Hour), source: 1, paths: []int32{1}, day: day},
	} {
		insertClosedVisit(t, fixture, fixture.siteID, visit)
	}
	for _, session := range []int64{10, 11, 12, 14} {
		addRecording(t, fixture, fixture.siteID, session, day, day.Add(14*time.Hour))
	}
	if _, err := fixture.pool.Exec(ctx, `delete from sessions where site_id=$1 and start in ($2,$3)`, fixture.siteID, midnight.Add(5*time.Minute), day.Add(12*time.Hour+5*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.pool.Exec(ctx, `update sessions set pageviews=2 where site_id=$1 and session_id in (10,11)`, fixture.siteID); err != nil {
		t.Fatal(err)
	}
	closeFixtureDays(t, fixture, []int32{fixture.siteID}, day)
	dropRawDay(t, fixture, day)
	finishErasure(t, fixture, NewWorker(fixture.pool, fixture.store, fixture.blobs, fakeWorkerClock{now: fixture.now}))

	var row string
	if err := fixture.pool.QueryRow(ctx, `select concat_ws(' ',
		(select array_agg(session_id order by session_id) from sessions_closed where site_id=$1 and day=$2),
		(select array_agg(session_id) from custom_closed where site_id=$1 and day=$2),
		(select array_agg(distinct session_id) from verified_page_sessions where site_id=$1 and day=$2),
		(select visits||'/'||pageviews from rollup_day where site_id=$1 and day=$2))`, fixture.siteID, day).Scan(&row); err != nil {
		t.Fatal(err)
	}
	if want := "{10,12,14} {10} {10,12,14} 3/4"; row != want {
		t.Errorf("closed, custom, verified, visits/pageviews = %s, want %s", row, want)
	}
	if got := erasedMetadata(t, fixture)["sessions_erased"]; got != float64(2) {
		t.Errorf("sessions_erased=%v, want 2: session 11 and the fixture's own", got)
	}
	if got := recordings(t, fixture, fixture.siteID); got != "[12 14]" {
		t.Errorf("recordings left=%s, want [12 14]", got)
	}
	assertCounts(t, fixture, 0, 1)
}

// Two people share a visit, and the raw events of the first one have expired. Erasing the
// second one leaves the closed visit and its pages. They must also stay when the day is closed
// again while a later visit still has raw events.
func TestClosingAgainKeepsWhatAnErasureLeft(t *testing.T) {
	expire := map[string]func(*testing.T, workerFixture, time.Time){
		"dropped":       dropRawDay,
		"detached":      func(t *testing.T, f workerFixture, day time.Time) { detachRawDay(t, f, day, false) },
		"half detached": func(t *testing.T, f workerFixture, day time.Time) { detachRawDay(t, f, day, true) },
	}
	for name, remove := range expire {
		for _, nextDay := range []bool{false, true} {
			t.Run(map[bool]string{false: "the closed visit", true: "its pages on the next day"}[nextDay]+", "+name, func(t *testing.T) {
				fixture, day, other := newYorkDay(t)
				ctx := context.Background()
				gone, closed, start := day, day, day.AddDate(0, 0, 1) // UTC midnight, 20:00 in New York
				if nextDay {
					gone, closed, start = day.AddDate(0, 0, 1), day.AddDate(0, 0, 1), start.Add(4*time.Hour) // midnight in New York
					insertClosedVisit(t, fixture, fixture.siteID, closedVisit{session: 10, visitor: 10, start: start.Add(-20 * time.Minute), profile: other, source: 1, paths: []int32{1}, day: day})
					insertClosedVisit(t, fixture, fixture.siteID, closedVisit{session: 10, visitor: 10, start: start.Add(2 * time.Minute), profile: other, source: 1, paths: []int32{1}, day: closed})
				} else {
					insertClosedVisit(t, fixture, fixture.siteID, closedVisit{session: 10, visitor: 10, start: start.Add(-20 * time.Minute), profile: other, source: 1, paths: []int32{1}, day: day})
				}
				insertClosedVisit(t, fixture, fixture.siteID, closedVisit{session: 10, visitor: 10, start: start.Add(5 * time.Minute), profile: fixture.profileID, source: 1, paths: []int32{2}, day: closed})
				later := closed.AddDate(0, 0, 1).Add(time.Hour)
				insertClosedVisit(t, fixture, fixture.siteID, closedVisit{session: 11, visitor: 11, start: later, source: 1, paths: []int32{1}, day: closed})
				// One visit has one row, that of its start.
				if _, err := fixture.pool.Exec(ctx, `delete from sessions where site_id=$1 and session_id=10 and start<>$2`, fixture.siteID, start.Add(-20*time.Minute)); err != nil {
					t.Fatal(err)
				}
				if nextDay { // the retention of the project was made longer during the visit
					if _, err := fixture.pool.Exec(ctx, `update events set retention_class=90 where site_id=$1 and session_id=10 and profile_id=$2`, fixture.siteID, fixture.profileID); err != nil {
						t.Fatal(err)
					}
				}
				closeFixtureDays(t, fixture, []int32{fixture.siteID}, day, closed)
				remove(t, fixture, gone)
				finishErasure(t, fixture, NewWorker(fixture.pool, fixture.store, fixture.blobs, fakeWorkerClock{now: fixture.now}))

				state := func() (text string) {
					t.Helper()
					if err := fixture.pool.QueryRow(ctx, `select concat_ws(', ',
					(select 'visits '||string_agg(session_id||'/'||pageviews,' ' order by session_id) from sessions_closed where site_id=$1 and day=$2),
					(select 'pages '||string_agg(session_id||'/'||path_id||'/'||pageviews,' ' order by session_id,path_id) from verified_page_sessions where site_id=$1 and day=$2),
					(select 'totals '||visits||'/'||pageviews from rollup_day where site_id=$1 and day=$2))`, fixture.siteID, closed).Scan(&text); err != nil {
						t.Fatal(err)
					}
					return text
				}
				left := state()
				if !strings.Contains(left, "10/1/1") {
					t.Fatalf("after the erasure: %s", left)
				}
				closeFixtureDays(t, fixture, []int32{fixture.siteID}, closed)
				if got := state(); got != left {
					t.Errorf("closed again: %s\nwant %s", got, left)
				}
			})
		}
	}
}

// addRecording stores a recording the way an upload does, without a profile.
func addRecording(t *testing.T, fixture workerFixture, siteID int32, session int64, day, at time.Time) {
	t.Helper()
	ctx := context.Background()
	key := replay.SessionKey(siteID, day, session)
	if _, err := fixture.blobs.Append(ctx, key, strings.NewReader("recording")); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.pool.Exec(ctx, `insert into replay_sessions(site_id,session_id,started_at,last_seen_at,day,bytes,pages,blob_key)
		values ($1,$2,$3,$3,$4,9,1,$5)`, siteID, session, at, day, key); err != nil {
		t.Fatal(err)
	}
}

func recordings(t *testing.T, fixture workerFixture, siteID int32) string {
	t.Helper()
	rows, err := fixture.pool.Query(context.Background(), `select session_id from replay_sessions where site_id=$1 order by 1`, siteID)
	if err != nil {
		t.Fatal(err)
	}
	sessions, err := pgx.CollectRows(rows, pgx.RowTo[int64])
	if err != nil {
		t.Fatal(err)
	}
	return fmt.Sprint(sessions)
}

// Recordings do not name the profile. The session ID has to lead to them, from
// raw events and, once those have expired, from the closed session.
func TestWorkerErasesRecordingsBySessionID(t *testing.T) {
	fixture, day, other := newYorkDay(t)
	ctx := context.Background()
	// 23:30 in New York is the next UTC day.
	evening := day.Add(27*time.Hour + 30*time.Minute)
	recent := fixture.now.Add(-2 * time.Hour)
	today := fixture.now.Truncate(24 * time.Hour)
	for _, visit := range []closedVisit{
		{session: 40, visitor: 40, start: day.Add(12 * time.Hour), profile: fixture.profileID, source: 1, paths: []int32{1}, day: day},
		{session: 41, visitor: 41, start: evening, profile: fixture.profileID, source: 1, paths: []int32{1}, day: day},
		{session: 42, visitor: 42, start: day.Add(12 * time.Hour), profile: other, source: 1, paths: []int32{1}, day: day},
		{session: 43, visitor: 43, start: recent, profile: fixture.profileID, source: 1, paths: []int32{1}, day: today},
	} {
		insertClosedVisit(t, fixture, fixture.siteID, visit)
		addRecording(t, fixture, fixture.siteID, visit.session, visit.day, visit.start.Add(time.Second))
	}
	closeFixtureDays(t, fixture, []int32{fixture.siteID}, day)
	// Closed sessions from before that column have no start time.
	if _, err := fixture.pool.Exec(ctx, `update sessions_closed set started_at=null where site_id=$1 and session_id=41`, fixture.siteID); err != nil {
		t.Fatal(err)
	}
	expireRaw(t, fixture, fixture.now, day)
	if got := recordings(t, fixture, fixture.siteID); got != "[40 41 42 43 100]" {
		t.Fatalf("recordings before erasure=%s", got)
	}
	finishErasure(t, fixture, NewWorker(fixture.pool, fixture.store, fixture.blobs, fakeWorkerClock{now: fixture.now}))

	if got := recordings(t, fixture, fixture.siteID); got != "[42]" {
		t.Errorf("recordings left=%s, want the other person's [42]", got)
	}
	for session, sessionDay := range map[int64]time.Time{40: day, 41: day, 42: day, 43: today} {
		reader, err := fixture.blobs.Open(ctx, replay.SessionKey(fixture.siteID, sessionDay, session))
		if err == nil {
			_ = reader.Close()
		}
		if left := err == nil; left != (session == 42) {
			t.Errorf("recording file of session %d left=%t err=%v", session, left, err)
		}
	}
}

// Session and visitor IDs are only unique within a site and near a day.
func TestWorkerLeavesSameIDsOfOtherSitesAndDays(t *testing.T) {
	fixture := newWorkerFixture(t)
	ctx := context.Background()
	day := time.Date(2026, 8, 3, 0, 0, 0, 0, time.UTC)
	if err := db.EnsurePartitions(ctx, fixture.pool, day.AddDate(0, 0, -5), day.AddDate(0, 0, 6)); err != nil {
		t.Fatal(err)
	}
	neighbour := addSite(t, fixture, "eraseother01")
	tenant := addProfile(t, fixture, neighbour, "customer-1")
	guest := addProfile(t, fixture, neighbour, "customer-2")
	other := addProfile(t, fixture, fixture.siteID, "customer-2")
	visit := func(siteID int32, session, visitor int64, at time.Time, profile int64, path int32) {
		insertClosedVisit(t, fixture, siteID, closedVisit{session: session, visitor: visitor, start: at, profile: profile, source: 1, paths: []int32{path}, names: []int32{7}})
	}
	morning := day.Add(8 * time.Hour)
	for siteID, people := range map[int32][2]int64{fixture.siteID: {fixture.profileID, other}, neighbour: {tenant, guest}} {
		visit(siteID, 30, 30, morning, people[0], 1)                       // expires, first of the visitor
		visit(siteID, 31, 30, morning.Add(time.Hour), people[1], 1)        // expires, second
		visit(siteID, 32, 32, fixture.now.Add(-2*time.Hour), people[0], 1) // raw and shared
		if _, err := fixture.pool.Exec(ctx, `insert into events(site_id,retention_class,local_day,ts,visitor_id,session_id,kind,path_id,profile_id)
			values ($1,30,$2::timestamptz::date,$2,32,32,0,2,$3)`, siteID, fixture.now.Add(-time.Hour), people[1]); err != nil {
			t.Fatal(err)
		}
	}
	for _, distance := range []int{-4, 4} {
		// Nobody known, so only the site and the day protect these rows.
		visit(fixture.siteID, 30, 30, morning.AddDate(0, 0, distance), 0, 3)
		visit(fixture.siteID, 33, 33, morning.AddDate(0, 0, distance), 0, 3)
	}
	visit(fixture.siteID, 33, 33, morning, fixture.profileID, 1)
	visit(neighbour, 33, 33, morning, 0, 1)
	visit(fixture.siteID, 34, 34, morning, fixture.profileID, 1)
	visit(neighbour, 34, 34, morning, 0, 1)
	visit(fixture.siteID, 35, 35, morning, fixture.profileID, 1)
	visit(neighbour, 35, 35, morning, 0, 1)
	// Shared only if the other site's events counted here.
	visit(fixture.siteID, 36, 36, fixture.now.Add(-2*time.Hour), fixture.profileID, 1)
	visit(neighbour, 36, 36, fixture.now.Add(-2*time.Hour), guest, 1)
	today := fixture.now.Truncate(24 * time.Hour)
	for _, at := range []time.Time{day.AddDate(0, 0, -4), day, day.AddDate(0, 0, 4)} {
		closeFixtureDays(t, fixture, []int32{fixture.siteID, neighbour}, at)
	}
	// The base fixture's verified page has no raw event to close the day from.
	if _, err := fixture.pool.Exec(ctx, `delete from verified_page_sessions where session_id=100`); err != nil {
		t.Fatal(err)
	}
	closeFixtureDays(t, fixture, []int32{fixture.siteID, neighbour}, today)
	// Old rows without a session, for both sites and all days.
	if _, err := fixture.pool.Exec(ctx, `update custom_closed set session_id=null where visitor_id in (30,34)`); err != nil {
		t.Fatal(err)
	}
	// Rows without a closed session of their own: only the IDs match.
	if _, err := fixture.pool.Exec(ctx, `delete from sessions_closed where session_id in (33,34) and not (site_id=$1 and day=$2)`, fixture.siteID, day); err != nil {
		t.Fatal(err)
	}
	for _, at := range []time.Time{morning.AddDate(0, 0, -4), morning.AddDate(0, 0, 4)} {
		if _, err := fixture.pool.Exec(ctx, `insert into replay_sessions(site_id,session_id,started_at,last_seen_at,day,bytes,pages,blob_key)
			values ($1,30,$2::timestamptz,$2,$2::date,1,1,$3)`, fixture.siteID, at, "other-day-"+at.Format(time.DateOnly)); err != nil {
			t.Fatal(err)
		}
	}
	expireRaw(t, fixture, fixture.now, day)

	tables := append([]struct{ table, date string }{{"events", "local_day"}, {"sessions", "local_day"}}, closedTables...)
	snapshot := func() map[string]string {
		rows := map[string]string{}
		for _, item := range tables {
			rows[item.table+" of the other site"] = siteRows(t, fixture, item.table, item.date, neighbour, day.AddDate(0, 0, -400), today)
			if item.date == "day" {
				for _, distance := range []int{-4, 4} {
					at := day.AddDate(0, 0, distance)
					rows[fmt.Sprintf("%s %+d days", item.table, distance)] = siteRows(t, fixture, item.table, item.date, fixture.siteID, at, at)
				}
			}
		}
		return rows
	}
	before := snapshot()
	finishErasure(t, fixture, NewWorker(fixture.pool, fixture.store, fixture.blobs, fakeWorkerClock{now: fixture.now}))
	for name, rows := range snapshot() {
		if rows != before[name] {
			t.Errorf("%s changed:\n%s\nwas:\n%s", name, rows, before[name])
		}
	}
	var unshared int
	if err := fixture.pool.QueryRow(ctx, `select count(*) from sessions where site_id=$1 and session_id=36`, fixture.siteID).Scan(&unshared); err != nil || unshared != 0 {
		t.Errorf("raw session 36 left=%d err=%v", unshared, err)
	}
	var replays int
	if err := fixture.pool.QueryRow(ctx, `select count(*) from replay_sessions where site_id=$1 and session_id=30`, fixture.siteID).Scan(&replays); err != nil || replays != 2 {
		t.Errorf("replays of other days=%d err=%v, want 2", replays, err)
	}
	var left int
	if err := fixture.pool.QueryRow(ctx, `select count(*) from sessions_closed where site_id=$1 and day=$2 and session_id=30`, fixture.siteID, day).Scan(&left); err != nil || left != 0 {
		t.Errorf("erased session left=%d err=%v", left, err)
	}
}

// Shared sessions are trimmed day by day, before any day is rebuilt.
func TestWorkerTrimsSharedSessionsOfEveryDay(t *testing.T) {
	fixture, day, other := newYorkDay(t)
	ctx := context.Background()
	for i := range int64(2) {
		start := day.AddDate(0, 0, int(i)).Add(9 * time.Hour)
		insertClosedVisit(t, fixture, fixture.siteID, closedVisit{session: 20 + i, visitor: 20 + i, start: start, profile: fixture.profileID, source: 1, paths: []int32{1}, names: []int32{7}})
		insertClosedVisit(t, fixture, fixture.siteID, closedVisit{session: 20 + i, visitor: 20 + i, start: start.Add(5 * time.Minute), profile: other, source: 1, paths: []int32{2}})
		if _, err := fixture.pool.Exec(ctx, `delete from sessions where site_id=$1 and start=$2`, fixture.siteID, start.Add(5*time.Minute)); err != nil {
			t.Fatal(err)
		}
		closeFixtureDays(t, fixture, []int32{fixture.siteID}, day.AddDate(0, 0, int(i)))
	}
	if _, err := fixture.store.Claim(ctx, 1); err != nil {
		t.Fatal(err)
	}
	// Each day commits separately. A separate connection must see the
	// first trim before the second day changes.
	sawFirst := false
	worker := NewWorker(fixture.pool, fixture.store, fixture.blobs, fakeWorkerClock{now: fixture.now}, func(site int32) {
		var trimmed int
		if err := fixture.pool.QueryRow(ctx, `select count(*) from profile_erasure_sessions
 where request_id=$1 and trimmed and session_id in (20,21)`, fixture.request.ID).Scan(&trimmed); err != nil {
			t.Fatal(err)
		}
		if site == fixture.siteID && trimmed == 1 {
			sawFirst = true
		}
	})
	if err := worker.eraseDatabaseRows(ctx, fixture.request); err != nil {
		t.Fatal(err)
	}
	if !sawFirst {
		t.Error("no invalidation after the first committed trim")
	}
	var rows string
	if err := fixture.pool.QueryRow(ctx, `
		select string_agg(concat_ws(' ',session_id,profile_id=$2,seq),', ' order by session_id)||', custom '||(select count(*) from custom_closed where site_id=$1 and session_id in (20,21))
		from sessions_closed where site_id=$1 and session_id in (20,21)`, fixture.siteID, other).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if want := "20 t {11}, 21 t {11}, custom 0"; rows != want {
		t.Errorf("closed sessions = %s, want %s", rows, want)
	}
}

// One visitor, three visits on one evening. The first names someone else first,
// but only for reading time, so nothing of it is left to store.
// The second runs past midnight, and someone else signs in during it. The third
// is that person's own. A late event of the erased person, stored after the
// deletion of their events, must not give the visit their name again.
func TestWorkerTrimsSharedSessionAcrossMidnight(t *testing.T) {
	fixture := newWorkerFixture(t)
	ctx := context.Background()
	day := fixture.now.Truncate(24*time.Hour).AddDate(0, 0, -2)
	next := day.AddDate(0, 0, 1)
	if err := db.EnsurePartitions(ctx, fixture.pool, day.AddDate(0, 0, -1), next.AddDate(0, 0, 3)); err != nil {
		t.Fatal(err)
	}
	oracle := addSite(t, fixture, "trimoracle01")
	for _, siteID := range []int32{fixture.siteID, oracle} {
		other := addProfile(t, fixture, siteID, "customer-2")
		event := func(session int64, at time.Time, kind int, path int32, profile int64) {
			t.Helper()
			if _, err := fixture.pool.Exec(ctx, `
				insert into events(site_id,retention_class,local_day,ts,visitor_id,session_id,kind,path_id,source_id,country,profile_id,path_sanitizer_version,path_policy_id,engagement_ms)
				values ($1,30,($2::timestamptz at time zone 'UTC')::date,$2,5,$3,$4::smallint,$5,1,'IN',$6,1,'policy',case when $4::smallint=2 then 500 else 0 end)`,
				siteID, at, session, kind, path, profile); err != nil {
				t.Fatal(err)
			}
		}
		session := func(id int64, start, last time.Time, entry, exit int32, pageviews, engagement int) {
			t.Helper()
			if _, err := fixture.pool.Exec(ctx, `
				insert into sessions(site_id,retention_class,session_id,visitor_id,start,last,local_day,entry_path,exit_path,source_id,country,pageviews,engagement_ms,bounce)
				values ($1,30,$2,5,$3,$4,$5,$6,$7,1,'IN',$8::integer,$9,$8::integer=1)`, siteID, id, start, last, day, entry, exit, pageviews, engagement); err != nil {
				t.Fatal(err)
			}
		}
		at := func(minutes int) time.Time { return next.Add(time.Duration(minutes) * time.Minute) }
		event(51, at(-5), 0, 2, other)
		event(51, at(5), 0, 3, other)
		event(52, at(-2), 0, 2, other)
		session(52, at(-2), at(-2), 2, 2, 1, 0)
		if siteID == oracle {
			// The start and the last activity of the shared visit stay.
			session(51, at(-10), at(5), 2, 3, 2, 0)
			continue
		}
		event(50, at(-60), 0, 2, fixture.profileID)
		event(50, at(-61), 2, 2, other)
		session(50, at(-61), at(-60), 2, 2, 1, 500)
		event(51, at(-10), 0, 1, fixture.profileID)
		event(51, at(4), 0, 4, fixture.profileID)
		session(51, at(-10), at(5), 1, 3, 4, 0)
	}
	sites := []int32{fixture.siteID, oracle}
	closeFixtureDays(t, fixture, sites, day, next)

	// The late event is there when the visit is trimmed.
	if _, err := fixture.pool.Exec(ctx, `
		create function late_event() returns trigger language plpgsql as $$
		begin
			if not exists (select 1 from events where session_id=51 and path_id=9) then
				insert into events(site_id,retention_class,local_day,ts,visitor_id,session_id,kind,path_id,source_id,country,profile_id)
				select site_id,30,local_day,ts-interval '1 minute',5,51,0,9,1,'IN',`+fmt.Sprint(fixture.profileID)+`
				from events where session_id=51 and path_id=2 and site_id=`+fmt.Sprint(fixture.siteID)+`;
			end if;
			return null;
		end $$;
		create trigger late_event after delete on sessions for each statement execute function late_event()`); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.store.Claim(ctx, 1); err != nil {
		t.Fatal(err)
	}
	worker := NewWorker(fixture.pool, fixture.store, fixture.blobs, fakeWorkerClock{now: fixture.now})
	if err := worker.eraseDatabaseRows(ctx, fixture.request); err != nil {
		t.Fatal(err)
	}
	var late int
	var label *string
	if err := fixture.pool.QueryRow(ctx, `
		select (select count(*) from events where site_id=$1 and path_id=9),
		       (select p.external_id from sessions_closed s join profiles p on p.id=s.profile_id where s.site_id=$1 and s.session_id=51)`,
		fixture.siteID).Scan(&late, &label); err != nil {
		t.Fatal(err)
	}
	if late != 1 || label == nil || *label != "customer-2" {
		t.Errorf("late events=%d, the visit names %v, want 1 and customer-2", late, errorText(label))
	}
	if _, err := fixture.pool.Exec(ctx, `drop trigger late_event on sessions`); err != nil {
		t.Fatal(err)
	}
	if err := worker.eraseDatabaseRows(ctx, fixture.request); err != nil {
		t.Fatal(err)
	}
	// Before any day is rebuilt, which a day without all raw events would not be.
	for _, item := range []struct{ table, date string }{{"sessions_closed", "day"}, {"verified_page_sessions", "day"}} {
		got := siteRows(t, fixture, item.table, item.date, fixture.siteID, day, next)
		want := siteRows(t, fixture, item.table, item.date, oracle, day, next)
		if want == "" || got != want {
			t.Errorf("%s after the trim:\n%s\nwant, as if the profile never visited:\n%s", item.table, got, want)
		}
	}
	if err := worker.rebuildAffectedDays(ctx, fixture.request); err != nil {
		t.Fatal(err)
	}
	for _, item := range closedTables[:8] {
		if item.table == "custom_closed" {
			continue
		}
		got := siteRows(t, fixture, item.table, item.date, fixture.siteID, day, next)
		want := siteRows(t, fixture, item.table, item.date, oracle, day, next)
		if want == "" || got != want {
			t.Errorf("%s after the rebuild:\n%s\nwant, as if the profile never visited:\n%s", item.table, got, want)
		}
	}
}

// Retention can remove the raw events after the shared sessions were listed.
// Nothing tells the people's parts apart then, so the session must stay.
func TestTrimLeavesSessionWithoutRawEvents(t *testing.T) {
	fixture, day, other := newYorkDay(t)
	ctx := context.Background()
	insertClosedVisit(t, fixture, fixture.siteID, closedVisit{session: 60, visitor: 60, start: day.Add(12 * time.Hour), profile: other, source: 1, paths: []int32{1}, names: []int32{7}, day: day})
	closeFixtureDays(t, fixture, []int32{fixture.siteID}, day)
	dropRawDay(t, fixture, day)
	before := siteRows(t, fixture, "sessions_closed", "day", fixture.siteID, day, day) + siteRows(t, fixture, "custom_closed", "day", fixture.siteID, day, day)
	if err := pgx.BeginFunc(ctx, fixture.pool, func(tx pgx.Tx) error {
		trimmed, err := closer.TrimClosedSessions(ctx, tx, fixture.siteID, fixture.profileID, day, []int64{60})
		if len(trimmed) != 0 {
			t.Errorf("trimmed %v, want nothing", trimmed)
		}
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if after := siteRows(t, fixture, "sessions_closed", "day", fixture.siteID, day, day) + siteRows(t, fixture, "custom_closed", "day", fixture.siteID, day, day); after != before || before == "" {
		t.Errorf("closed rows:\n%s\nwant:\n%s", after, before)
	}
}

// A day that was never closed, such as the current one, is not closed early.
func TestWorkerDoesNotCloseOpenDays(t *testing.T) {
	fixture := newWorkerFixture(t)
	ctx := context.Background()
	today := fixture.now.Truncate(24 * time.Hour)
	yesterday := today.AddDate(0, 0, -1)
	insertClosedVisit(t, fixture, fixture.siteID, closedVisit{session: 70, visitor: 70, start: yesterday.Add(9 * time.Hour), source: 1, paths: []int32{1}})
	insertClosedVisit(t, fixture, fixture.siteID, closedVisit{session: 71, visitor: 71, start: today.Add(9 * time.Hour), source: 1, paths: []int32{1}})
	closeFixtureDays(t, fixture, []int32{fixture.siteID}, yesterday)
	finishErasure(t, fixture, NewWorker(fixture.pool, fixture.store, fixture.blobs, fakeWorkerClock{now: fixture.now}))
	var days string
	if err := fixture.pool.QueryRow(ctx, `select concat((select string_agg(day||' v'||version,',') from day_close where site_id=$1),' dirty ',(select count(*) from dirty_day))`, fixture.siteID).Scan(&days); err != nil {
		t.Fatal(err)
	}
	if want := yesterday.Format(time.DateOnly) + " v2 dirty 0"; days != want {
		t.Errorf("closed days = %s, want %s", days, want)
	}
}

// Rebuilding years of days takes longer than a claim lasts.
func TestWorkerRenewsClaimForEveryRebuiltDay(t *testing.T) {
	fixture := newWorkerFixture(t)
	ctx := context.Background()
	if _, err := fixture.store.Claim(ctx, 1); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.pool.Exec(ctx, `
		insert into profile_erasure_sessions(request_id,session_id,visitor_id,local_day,first_ts,last_ts)
		select $1,g,g,'2026-08-01'::date+g*10,now(),now() from generate_series(0,2) g`, fixture.request.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.pool.Exec(ctx, `
		insert into day_close(site_id,day,status,version) select $1,'2026-08-01'::date+g*10,'done',1 from generate_series(0,2) g`, fixture.siteID); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.pool.Exec(ctx, `
		create table renewals(at timestamptz);
		create function record_renewal() returns trigger language plpgsql as $$
		begin insert into renewals values (new.updated_at); return new; end $$;
		create trigger record_renewal after update on profile_erasure_requests
		for each row execute function record_renewal()`); err != nil {
		t.Fatal(err)
	}
	if err := NewWorker(fixture.pool, fixture.store, fixture.blobs, fakeWorkerClock{now: fixture.now}).rebuildAffectedDays(ctx, fixture.request); err != nil {
		t.Fatal(err)
	}
	var renewals int
	if err := fixture.pool.QueryRow(ctx, `select count(*) from renewals`).Scan(&renewals); err != nil || renewals != 3 {
		t.Fatalf("claim renewals=%d err=%v, want one for each of 3 days", renewals, err)
	}
}

// assertCounts checks that the request and the audit entry report the same.
func assertCounts(t *testing.T, fixture workerFixture, customKept, sharedKept int64) {
	t.Helper()
	request, err := fixture.store.Get(context.Background(), fixture.request.ID)
	if err != nil {
		t.Fatal(err)
	}
	metadata := erasedMetadata(t, fixture)
	for _, count := range []struct {
		name string
		got  *int64
		want int64
	}{
		{"custom_events_kept", request.CustomEventsKept, customKept},
		{"shared_sessions_kept", request.SharedSessionsKept, sharedKept},
	} {
		if count.got == nil || *count.got != count.want || metadata[count.name] != float64(count.want) {
			t.Errorf("%s: request=%v audit=%v, want %d", count.name, count.got, metadata[count.name], count.want)
		}
	}
}

func erasedMetadata(t *testing.T, fixture workerFixture) map[string]any {
	t.Helper()
	var raw []byte
	if err := fixture.pool.QueryRow(context.Background(), `select metadata from audit_log where action='profile.erased' and target_id=$1`, fixture.profileID).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var metadata map[string]any
	if err := json.Unmarshal(raw, &metadata); err != nil {
		t.Fatal(err)
	}
	return metadata
}

// The site's retention went from 7 to 90 days on 30 September at 14:00 UTC, so
// the visits before that expired first. The deletion closes these days again and
// must take only its own visits out of them.
func TestWorkerKeepsExpiredVisitsAfterLongerRetention(t *testing.T) {
	for zone, midnight := range map[string]time.Duration{"UTC": 0, "America/New_York": 4 * time.Hour} {
		t.Run(zone, func(t *testing.T) {
			fixture := newWorkerFixture(t)
			ctx := context.Background()
			exec := func(sql string, args ...any) {
				t.Helper()
				if _, err := fixture.pool.Exec(ctx, sql, args...); err != nil {
					t.Fatal(err)
				}
			}
			changed := time.Date(2026, 9, 30, 14, 0, 0, 0, time.UTC)
			exec(`update sites set timezone=$2,retention_class=90 where id=$1`, fixture.siteID, zone)
			if err := db.EnsurePartitions(ctx, fixture.pool, changed.AddDate(0, 0, -4), changed.AddDate(0, 0, 3)); err != nil {
				t.Fatal(err)
			}
			// Day 28 has expired completely, day 30 in part. On both, visits 1 and 6
			// belong to the deleted person; on day 30 one of them is still raw, and
			// visit 3 reaches over the change.
			expired, partly := time.Date(2026, 9, 28, 0, 0, 0, 0, time.UTC), time.Date(2026, 9, 30, 0, 0, 0, 0, time.UTC)
			for _, day := range []time.Time{expired, partly} {
				for i := range int64(8) {
					start := day.Add(midnight + time.Duration(i)*3*time.Hour)
					if i == 3 {
						start = day.Add(14*time.Hour - 30*time.Second)
					}
					visit := closedVisit{session: int64(day.Day())*100 + i, visitor: int64(day.Day())*100 + i, start: start, source: 1, paths: []int32{1, 2}, names: []int32{7}, day: day}
					if i == 1 || i == 6 {
						visit.profile = fixture.profileID
					}
					insertClosedVisit(t, fixture, fixture.siteID, visit)
				}
			}
			exec(`update events set retention_class=case when ts<$2 then 7 else 90 end where site_id=$1 and ts<'2026-10-03'`, fixture.siteID, changed)
			exec(`update sessions set retention_class=case when start<$2 then 7 else 90 end where site_id=$1 and start<'2026-10-03'`, fixture.siteID, changed)
			closeFixtureDays(t, fixture, []int32{fixture.siteID}, expired, partly)
			if _, err := retention.Run(ctx, fixture.pool, time.Date(2026, 10, 9, 10, 0, 0, 0, time.UTC)); err != nil {
				t.Fatal(err)
			}
			for day, want := range map[time.Time]bool{expired: false, partly: true} {
				var raw bool
				if err := fixture.pool.QueryRow(ctx, `select exists(select 1 from events where site_id=$1 and local_day=$2)`, fixture.siteID, day).Scan(&raw); err != nil || raw != want {
					t.Fatalf("raw events on %s: %t %v, want %t", day.Format(time.DateOnly), raw, err, want)
				}
			}
			// An event that an app sends weeks later.
			exec(`insert into events(site_id,retention_class,local_day,ts,visitor_id,session_id,kind,name_id,path_id) values ($1,90,$2,$3,999,999,1,7,1)`, fixture.siteID, expired, expired.Add(12*time.Hour))
			exec(`insert into sessions(site_id,retention_class,session_id,visitor_id,start,last,local_day,events) values ($1,90,999,999,$3,$3,$2,1)`, fixture.siteID, expired, expired.Add(12*time.Hour))
			closeFixtureDays(t, fixture, []int32{fixture.siteID}, expired)

			check := func(when string, visits int) {
				t.Helper()
				for _, day := range []time.Time{expired, partly} {
					var got string
					if err := fixture.pool.QueryRow(ctx, `
						select concat_ws(' ',visitors,visits,pageviews,
						  (select concat_ws(' ',count(*),sum(pageviews),sum(custom),count(*) filter (where visitor_id%100 in (1,6))) from sessions_closed where site_id=$1 and day=$2),
						  (select count(*) from custom_closed where site_id=$1 and day=$2),
						  (select pageviews from verified_page_day where site_id=$1 and day=$2 and path_id=0))
						from rollup_day where site_id=$1 and day=$2`, fixture.siteID, day).Scan(&got); err != nil {
						t.Fatal(err)
					}
					want := fmt.Sprintf("%[1]d %[1]d %[2]d %[1]d %[2]d %[1]d %[3]d %[1]d %[2]d", visits, visits*2, visits-6)
					if got != want {
						t.Errorf("%s, %s: %s, want %s", when, day.Format(time.DateOnly), got, want)
					}
				}
			}
			check("before", 8)
			finishErasure(t, fixture, NewWorker(fixture.pool, fixture.store, fixture.blobs, fakeWorkerClock{now: fixture.now}))
			check("after", 6)
			var raw int
			if err := fixture.pool.QueryRow(ctx, `select (select count(*) from events where profile_id=$1)+(select count(*) from sessions where session_id%100 in (1,6))`, fixture.profileID).Scan(&raw); err != nil || raw != 0 {
				t.Errorf("%d raw rows of the person left, %v", raw, err)
			}
		})
	}
}

func TestSharedVisitRebuildIgnoresWebVitals(t *testing.T) {
	fixture := newWorkerFixture(t)
	ctx := t.Context()
	day := fixture.now.Truncate(24*time.Hour).AddDate(0, 0, -1)
	start := day.Add(9 * time.Hour)
	other := addProfile(t, fixture, fixture.siteID, "customer-2")
	insertClosedVisit(t, fixture, fixture.siteID, closedVisit{session: 500, visitor: 50, start: start, profile: fixture.profileID, source: 1, paths: []int32{1}})
	if _, err := fixture.pool.Exec(ctx, `insert into dict(kind,id,value) values(7,45,'Web Vitals')`); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.pool.Exec(ctx, `
		insert into events(site_id,retention_class,local_day,ts,visitor_id,session_id,kind,path_id,name_id,source_id,country,profile_id)
		values ($1,30,$2,$3,50,500,0,2,0,1,'IN',$5),($1,30,$2,$4,50,500,1,2,45,1,'IN',$5)`, fixture.siteID, day, start.Add(time.Minute), start.Add(2*time.Minute), other); err != nil {
		t.Fatal(err)
	}
	closeFixtureDays(t, fixture, []int32{fixture.siteID}, day)
	finishErasure(t, fixture, NewWorker(fixture.pool, fixture.store, fixture.blobs, fakeWorkerClock{now: fixture.now}))
	var raw, closed bool
	if err := fixture.pool.QueryRow(ctx, `select s.events=0 and s.bounce and s.last=$2, c.custom=0 and c.duration_ms=60000
		from sessions s join sessions_closed c using(site_id,session_id) where s.site_id=$1 and s.session_id=500`, fixture.siteID, start.Add(time.Minute)).Scan(&raw, &closed); err != nil {
		t.Fatal(err)
	}
	if !raw || !closed {
		t.Fatalf("visit rebuilt correctly: raw=%v closed=%v", raw, closed)
	}
}

func TestWorkerDropsVisitWithOnlyWebVitalsAfterErasure(t *testing.T) {
	fixture := newWorkerFixture(t)
	ctx := t.Context()
	day := fixture.now.Truncate(24*time.Hour).AddDate(0, 0, -1)
	start := day.Add(9 * time.Hour)
	other := addProfile(t, fixture, fixture.siteID, "customer-2")
	insertClosedVisit(t, fixture, fixture.siteID, closedVisit{session: 500, visitor: 50, start: start, profile: fixture.profileID, paths: []int32{1}})
	if _, err := fixture.pool.Exec(ctx, `insert into dict(kind,id,value) values(7,45,'Web Vitals')`); err != nil {
		t.Fatal(err)
	}
	if _, err := fixture.pool.Exec(ctx, `
		insert into events(site_id,retention_class,local_day,ts,visitor_id,session_id,kind,path_id,name_id,profile_id)
		values ($1,30,$2,$3,50,500,1,1,45,$4)`, fixture.siteID, day, start.Add(time.Minute), other); err != nil {
		t.Fatal(err)
	}
	check := func(stage string, want int) {
		t.Helper()
		var visits, vitals int
		if err := fixture.pool.QueryRow(ctx, `select
			(select count(*) from sessions_closed where site_id=$1 and session_id=500 and day=$2),
			(select count(*) from events where site_id=$1 and session_id=500 and profile_id=$3 and name_id=45)`,
			fixture.siteID, day, other).Scan(&visits, &vitals); err != nil {
			t.Fatal(err)
		}
		if visits != want || vitals != 1 {
			t.Errorf("%s: got %d closed visits and %d raw Web Vitals, want %d and 1", stage, visits, vitals, want)
		}
	}
	closeFixtureDays(t, fixture, []int32{fixture.siteID}, day)
	check("initial close", 1)
	finishErasure(t, fixture, NewWorker(fixture.pool, fixture.store, fixture.blobs, fakeWorkerClock{now: fixture.now}))
	check("after erasure", 0)
	closeFixtureDays(t, fixture, []int32{fixture.siteID}, day)
	check("after closing again", 0)
}
