package datapurge

import (
	"context"
	"fmt"
	"reflect"
	"strconv"
	"testing"
	"time"

	"supermetry/internal/appfixture"
	"supermetry/internal/approllup"
	"supermetry/internal/db"
)

// The purge of a country corrects the active installs of an old day, which the
// recomputes only raise.
func TestPurgeCorrectsActiveInstallsOfOldDays(t *testing.T) {
	ctx := context.Background()
	p := appfixture.NewProduct(t, "UTC")
	if _, err := p.Pool.Exec(ctx, `insert into users(id,email,name,password_hash) overriding system value values (901,'purge-app@example.test','Purge','x')`); err != nil {
		t.Fatal(err)
	}
	day := time.Date(2026, 10, 6, 0, 0, 0, 0, time.UTC)
	if err := db.EnsurePartitions(ctx, p.Pool, day.AddDate(0, 0, -1), day.AddDate(0, 0, 3)); err != nil {
		t.Fatal(err)
	}
	hit := func(install, country string, hour int) appfixture.ProductHit {
		return appfixture.ProductHit{Install: install, Country: country, At: day.Add(time.Duration(hour) * time.Hour), Screen: "/home", Platform: "ios"}
	}
	p.Add(t, hit("A", "DE", 8), hit("B", "US", 9), hit("C", "US", 10), hit("D", "US", 11), hit("B", "US", 33))
	// C has another visit from DE on that day, with one event; the one of D has lost its events.
	if _, err := p.Pool.Exec(ctx, `insert into events(site_id,retention_class,local_day,ts,visitor_id,session_id,kind,country)
values (7,90,$1::timestamptz::date,$1::timestamptz+interval '20 hours',$2,555,0,'DE')`, day, p.Visitor("C")); err != nil {
		t.Fatal(err)
	}
	for session, install := range map[int64]string{555: "C", 666: "D"} {
		if _, err := p.Pool.Exec(ctx, `insert into sessions_closed(site_id,day,visitor_id,session_id,pageviews,custom,duration_ms,engagement_ms,vd_n,flags,seq,seq_engage,seq_scroll,country,started_at)
values (7,$1::timestamptz::date,$2,$3,1,0,0,0,1,0,'{}','{}','{}','DE',$1::timestamptz+interval '20 hours')`, day, p.Visitor(install), session); err != nil {
			t.Fatal(err)
		}
	}
	now := day.AddDate(0, 0, 10)
	recompute := func() {
		t.Helper()
		if _, err := approllup.RecomputeAll(ctx, p.Pool, now); err != nil {
			t.Fatal(err)
		}
	}
	screens := func(day string) map[string]int { return activeScreens(t, p, day) }
	recompute()
	if got, want := screens("2026-10-06"), map[string]int{"A": 1, "B": 1, "C": 2, "D": 1}; !reflect.DeepEqual(got, want) {
		t.Fatalf("screens before the purge = %v, want %v", got, want)
	}

	request, err := Create(ctx, p.Pool, Input{SiteID: p.SiteID, From: day, To: day, Country: "US", RequestedBy: "user:901"})
	if err != nil {
		t.Fatal(err)
	}
	runToDone(t, p.Pool, NewWorker(p.Pool, nil), request.ID)
	for _, when := range []string{"after the purge", "after a recompute"} {
		if got, want := screens("2026-10-06"), map[string]int{"A": 1, "C": 1, "D": 1}; !reflect.DeepEqual(got, want) {
			t.Fatalf("screens %s = %v, want %v", when, got, want)
		}
		if got, want := screens("2026-10-07"), map[string]int{"B": 1}; !reflect.DeepEqual(got, want) {
			t.Fatalf("screens of the next day %s = %v, want %v", when, got, want)
		}
		recompute()
	}
}

// activeScreens returns the stored screens of the installs A to D on a day.
func activeScreens(t *testing.T, p *appfixture.Product, day string) map[string]int {
	t.Helper()
	got := map[string]int{}
	for _, install := range []string{"A", "B", "C", "D"} {
		var n int
		if err := p.Pool.QueryRow(context.Background(), `select coalesce(max(screens),0) from app_active_day where site_id=7 and day=$1::date and visitor_id=$2`, day, p.Visitor(install)).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n > 0 {
			got[install] = n
		}
	}
	return got
}

func wantScreens(t *testing.T, p *appfixture.Product, when, day string, want map[string]int) {
	t.Helper()
	if got := activeScreens(t, p, day); !reflect.DeepEqual(got, want) {
		t.Fatalf("screens of %s %s = %v, want %v", day, when, got, want)
	}
}

// newPurgeApp has the installs A from DE and B from the US on 6 and 7 October, counted
// ten days later.
func newPurgeApp(t *testing.T, zone string) (*appfixture.Product, time.Time) {
	t.Helper()
	ctx := context.Background()
	p := appfixture.NewProduct(t, zone)
	if _, err := p.Pool.Exec(ctx, `insert into users(id,email,name,password_hash) overriding system value values (901,'purge-app@example.test','Purge','x')`); err != nil {
		t.Fatal(err)
	}
	day := time.Date(2026, 10, 6, 0, 0, 0, 0, time.UTC)
	for _, hours := range []int{12, 36} {
		at := time.Date(2026, 10, 6, hours, 0, 0, 0, p.Loc)
		p.Add(t, appfixture.ProductHit{Install: "A", Country: "DE", At: at, Screen: "/home", Platform: "ios"},
			appfixture.ProductHit{Install: "B", Country: "US", At: at, Screen: "/home", Platform: "ios"})
	}
	return p, day
}

func recomputeActive(t *testing.T, p *appfixture.Product, day time.Time) {
	t.Helper()
	if _, err := approllup.RecomputeAll(context.Background(), p.Pool, day.AddDate(0, 0, 10)); err != nil {
		t.Fatal(err)
	}
}

func createPurge(t *testing.T, p *appfixture.Product, from, to time.Time) int64 {
	t.Helper()
	request, err := Create(context.Background(), p.Pool, Input{SiteID: p.SiteID, From: from, To: to, Country: "US", RequestedBy: "user:901"})
	if err != nil {
		t.Fatal(err)
	}
	return request.ID
}

// settleNow lets the second pass begin, and runs it with a new worker, as after a restart.
func settleNow(t *testing.T, p *appfixture.Product, id int64) {
	t.Helper()
	if _, err := p.Pool.Exec(context.Background(), `update data_purge_requests set settle_after=now()-interval '1 second' where id=$1 and status='settling'`, id); err != nil {
		t.Fatal(err)
	}
	if err := NewWorker(p.Pool, nil).RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
}

// refuseSecondDay makes the correction of 7 October fail until the returned function runs.
func refuseSecondDay(t *testing.T, p *appfixture.Product) (allow func()) {
	t.Helper()
	exec := func(sql string) {
		t.Helper()
		if _, err := p.Pool.Exec(context.Background(), sql); err != nil {
			t.Fatal(err)
		}
	}
	exec(`create function refuse_second_day() returns trigger language plpgsql as $$ begin
  if old.day = '2026-10-07' then raise exception 'refused by the test'; end if;
  return old;
end $$`)
	exec(`create trigger refuse_second_day before delete on app_active_day for each row execute function refuse_second_day()`)
	return func() { exec(`drop trigger refuse_second_day on app_active_day`) }
}

func TestPurgeContinuesItsCorrectionAfterAStop(t *testing.T) {
	p, day := newPurgeApp(t, "UTC")
	recomputeActive(t, p, day)
	both, first := map[string]int{"A": 1, "B": 1}, map[string]int{"A": 1}
	allow := refuseSecondDay(t, p)
	id := createPurge(t, p, day, day.AddDate(0, 0, 1))
	if err := NewWorker(p.Pool, nil).RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	if status := statusOf(t, p.Pool, id); status != statusSettle {
		t.Fatalf("status after the first pass = %q", status)
	}
	wantScreens(t, p, "after the first pass", "2026-10-06", both)

	settleNow(t, p, id) // stops between the two days
	if status := statusOf(t, p.Pool, id); status != statusSettle {
		t.Fatalf("status after the stop = %q", status)
	}
	wantScreens(t, p, "after the stop", "2026-10-06", first)
	wantScreens(t, p, "after the stop", "2026-10-07", both)

	allow()
	settleNow(t, p, id)
	if status := statusOf(t, p.Pool, id); status != statusDone {
		t.Fatalf("status at the end = %q", status)
	}
	wantScreens(t, p, "at the end", "2026-10-06", first)
	wantScreens(t, p, "at the end", "2026-10-07", first)
}

// The visits of the failed purge are gone, so the new one finds none of its own.
func TestPurgeCorrectsWhatAFailedOneLeft(t *testing.T) {
	p, day := newPurgeApp(t, "UTC")
	recomputeActive(t, p, day)
	allow := refuseSecondDay(t, p)
	failed := createPurge(t, p, day, day.AddDate(0, 0, 1))
	// The first pass succeeds and is no attempt. Each one after it fails.
	for attempts := range maxAttempts + 1 {
		settleNow(t, p, failed)
		var got string
		if err := p.Pool.QueryRow(context.Background(), `select concat_ws(' ',status,attempts,last_error is not null) from data_purge_requests where id=$1`, failed).Scan(&got); err != nil {
			t.Fatal(err)
		}
		status := statusSettle
		if attempts == maxAttempts {
			status = statusFailed
		}
		if want := fmt.Sprintf("%s %d %.1s", status, attempts, strconv.FormatBool(attempts > 0)); got != want {
			t.Fatalf("after %d failed passes = %q, want %q", attempts, got, want)
		}
	}
	wantScreens(t, p, "after the failure", "2026-10-07", map[string]int{"A": 1, "B": 1})

	// Another purge does not fail because of the old one.
	runToDone(t, p.Pool, NewWorker(p.Pool, nil), createPurge(t, p, day, day))
	wantScreens(t, p, "after a purge that could not correct it", "2026-10-07", map[string]int{"A": 1, "B": 1})
	if left := knownVisits(t, p, failed); left != 1 {
		t.Fatalf("%d visits of the failed purge are known, want the one of the other day", left)
	}

	allow()
	runToDone(t, p.Pool, NewWorker(p.Pool, nil), createPurge(t, p, day, day))
	for _, date := range []string{"2026-10-06", "2026-10-07"} {
		wantScreens(t, p, "after the new purge", date, map[string]int{"A": 1})
	}
	if left := knownVisits(t, p, failed); left != 0 {
		t.Fatalf("%d visits of the failed purge are still known", left)
	}
}

func knownVisits(t *testing.T, p *appfixture.Product, purge int64) (count int) {
	t.Helper()
	if err := p.Pool.QueryRow(context.Background(), `select count(*) from data_purge_sessions where request_id=$1`, purge).Scan(&count); err != nil {
		t.Fatal(err)
	}
	return count
}

func TestWorkerForgetsTheVisitsOfAFailedPurge(t *testing.T) {
	p, day := newPurgeApp(t, "UTC")
	recomputeActive(t, p, day)
	refuseSecondDay(t, p)
	failed := createPurge(t, p, day, day.AddDate(0, 0, 1))
	for range maxAttempts + 1 { // the first pass succeeds, and only failed ones count
		settleNow(t, p, failed)
	}
	worker := NewWorker(p.Pool, nil)
	for _, passed := range []time.Duration{keepFailedSessions - time.Hour, keepFailedSessions + time.Hour} {
		worker.now = func() time.Time { return time.Now().Add(passed) }
		if err := worker.RunOnce(context.Background()); err != nil {
			t.Fatal(err)
		}
		if known := knownVisits(t, p, failed); (known > 0) != (passed < keepFailedSessions) {
			t.Errorf("after %v: %d known visits", passed, known)
		}
	}
}

// A visit from the US goes on after midnight in New York. The day in UTC is another one.
func TestPurgeCorrectsBothDaysOfAVisitAcrossMidnight(t *testing.T) {
	ctx := context.Background()
	p, day := newPurgeApp(t, "America/New_York")
	late := time.Date(2026, 10, 6, 23, 50, 0, 0, p.Loc)
	p.Add(t, appfixture.ProductHit{Install: "C", Country: "US", At: late, Screen: "/home", Platform: "ios"})
	if _, err := p.Pool.Exec(ctx, `insert into events(site_id,retention_class,local_day,ts,visitor_id,session_id,kind,country)
select site_id,retention_class,'2026-10-07',$2,visitor_id,session_id,0,'US' from sessions where site_id=7 and visitor_id=$1`, p.Visitor("C"), late.Add(20*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if _, err := p.Pool.Exec(ctx, `update sessions set last=$2 where site_id=7 and visitor_id=$1`, p.Visitor("C"), late.Add(20*time.Minute)); err != nil {
		t.Fatal(err)
	}
	recomputeActive(t, p, day)
	for _, date := range []string{"2026-10-06", "2026-10-07"} {
		wantScreens(t, p, "before the purge", date, map[string]int{"A": 1, "B": 1, "C": 1})
	}
	runToDone(t, p.Pool, NewWorker(p.Pool, nil), createPurge(t, p, day, day))
	wantScreens(t, p, "after the purge", "2026-10-06", map[string]int{"A": 1})
	wantScreens(t, p, "after the purge", "2026-10-07", map[string]int{"A": 1, "B": 1})
}

// A purge finds no visits on a day without single visits. An install that was active there
// stays, also on the day after, where its visit could have gone on.
func TestPurgeLeavesTheInstallsOfDaysWithoutVisits(t *testing.T) {
	ctx := context.Background()
	for name, tt := range map[string]struct {
		marked string
		want   map[string]map[string]int
	}{
		"no day":         {"", map[string]map[string]int{"2026-10-06": {"A": 1}, "2026-10-07": {"A": 1}}},
		"the first day":  {"2026-10-06", map[string]map[string]int{"2026-10-06": {"A": 1, "B": 1}, "2026-10-07": {"A": 1, "B": 1}}},
		"the second day": {"2026-10-07", map[string]map[string]int{"2026-10-06": {"A": 1}, "2026-10-07": {"A": 1, "B": 1, "C": 1}}},
	} {
		t.Run(name, func(t *testing.T) {
			p, day := newPurgeApp(t, "UTC")
			p.Add(t, appfixture.ProductHit{Install: "C", Country: "US", At: day.Add(35 * time.Hour), Screen: "/home", Platform: "ios"}) // only on the 7th
			recomputeActive(t, p, day)
			if _, err := p.Pool.Exec(ctx, `insert into day_close(site_id,day,status,version,detail_removed_at) select 7,d::date,'done',1,case when d=$1 then now() end from unnest(array['2026-10-06','2026-10-07']) d`, tt.marked); err != nil {
				t.Fatal(err)
			}
			id := createPurge(t, p, day, day.AddDate(0, 0, 1))
			if err := NewWorker(p.Pool, nil).RunOnce(ctx); err != nil {
				t.Fatal(err)
			}
			settleNow(t, p, id)
			if status := statusOf(t, p.Pool, id); status != "done" {
				t.Fatalf("purge is %q", status)
			}
			for day, want := range tt.want {
				wantScreens(t, p, "after the purge", day, want)
			}
		})
	}
}
