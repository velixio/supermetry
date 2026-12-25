package datapurge

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/db"
	"supermetry/internal/dict"
	"supermetry/internal/shownerror"
	"supermetry/internal/testpg"
)

func TestInputValidation(t *testing.T) {
	day := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
	for name, in := range map[string]Input{
		"no filter":      {From: day, To: day},
		"reversed range": {From: day.AddDate(0, 0, 1), To: day, Source: "x.test"},
		"missing range":  {Source: "x.test"},
		"too long":       {From: day, To: day.AddDate(2, 0, 0), Source: "x.test"},
		"bad country":    {From: day, To: day, Country: "USA"},
		"digit country":  {From: day, To: day, Country: "U1"},
	} {
		if _, err := in.Normalized(); !errors.Is(err, ErrInvalid) {
			t.Errorf("%s: error=%v, want ErrInvalid", name, err)
		}
	}
	got, err := Input{From: day, To: day, Country: " in "}.Normalized()
	if err != nil || got.Country != "IN" {
		t.Fatalf("country filter = %+v, %v", got, err)
	}
}

func TestWorkerDeletesMatchingSessionsOnly(t *testing.T) {
	pool, siteID, spamSource := newFixture(t)
	ctx := context.Background()
	day := time.Date(2026, 10, 9, 0, 0, 0, 0, time.UTC)

	request, err := Create(ctx, pool, Input{SiteID: siteID, From: day, To: day, Source: "SPAM.test", RequestedBy: "user:1"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Create(ctx, pool, Input{SiteID: siteID, From: day, To: day, Country: "US", RequestedBy: "user:1"}); !errors.Is(err, ErrBusy) {
		t.Fatalf("second active purge error=%v, want ErrBusy", err)
	}
	worker := NewWorker(pool, nil)
	if err := worker.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if status := statusOf(t, pool, request.ID); status != statusSettle {
		t.Fatalf("after first pass status=%q, want settling", status)
	}
	// A session that arrived after the first pass is picked up by the second.
	insertSession(t, pool, siteID, 3, 30, day.Add(time.Hour), spamSource, "BR")
	if _, err := pool.Exec(ctx, `update data_purge_requests set settle_after=now()-interval '1 second' where id=$1`, request.ID); err != nil {
		t.Fatal(err)
	}
	if err := worker.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if status := statusOf(t, pool, request.ID); status != statusDone {
		t.Fatalf("final status=%q, want done", status)
	}
	var kept, sessions, closed, custom, verified, deleted int
	for table, target := range map[string]*int{"events": &kept, "sessions": &sessions, "sessions_closed": &closed, "custom_closed": &custom, "verified_page_sessions": &verified} {
		if err := pool.QueryRow(ctx, `select count(*) from `+table+` where site_id=$1`, siteID).Scan(target); err != nil {
			t.Fatal(err)
		}
	}
	if kept != 1 || sessions != 1 || closed != 1 || custom != 1 || verified != 1 {
		t.Fatalf("remaining events=%d sessions=%d closed=%d custom=%d verified=%d, want one of each (the Google session)", kept, sessions, closed, custom, verified)
	}
	if err := pool.QueryRow(ctx, `select sessions_deleted from data_purge_requests where id=$1`, request.ID).Scan(&deleted); err != nil || deleted != 2 {
		t.Fatalf("sessions_deleted=%d err=%v, want 2", deleted, err)
	}
	var audits int
	if err := pool.QueryRow(ctx, `select count(*) from audit_log where action='site.data_purged'`).Scan(&audits); err != nil || audits != 1 {
		t.Fatalf("audit rows=%d err=%v, want 1", audits, err)
	}
	if err := worker.RunOnce(ctx); err != nil {
		t.Fatalf("idle run: %v", err)
	}
	// Its visits stay known for two days, for events that had to wait in the writer.
	for _, passed := range []time.Duration{47 * time.Hour, 49 * time.Hour} {
		worker.now = func() time.Time { return time.Now().Add(passed) }
		if err := worker.RunOnce(ctx); err != nil {
			t.Fatal(err)
		}
		var known int
		if err := pool.QueryRow(ctx, `select count(*) from data_purge_sessions`).Scan(&known); err != nil || (known > 0) != (passed < keepSessions) {
			t.Errorf("after %v: %d known visits, %v", passed, known, err)
		}
	}
	// Those of a purge that failed for good stay for 30 days, see correctFailedPurges.
	if _, err := pool.Exec(ctx, `
		with failed as (
			insert into data_purge_requests(site_id,from_day,to_day,country,status,requested_by,updated_at)
			select 1,current_date,current_date,'US','failed','user:1',now()-age*interval '1 hour' from unnest(array[719,721]) age returning id)
		insert into data_purge_sessions(request_id,session_id,visitor_id,local_day,first_ts,last_ts) select id,id,1,current_date,now(),now() from failed`); err != nil {
		t.Fatal(err)
	}
	worker.now = time.Now
	worker.forgotten = time.Time{}
	if err := worker.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	var known int
	if err := pool.QueryRow(ctx, `select count(*) from data_purge_sessions`).Scan(&known); err != nil || known != 1 {
		t.Errorf("%d known visits of failed purges, %v; want 1", known, err)
	}
}

func TestWorkerCountryFilterAndUnknownSource(t *testing.T) {
	pool, siteID, _ := newFixture(t)
	ctx := context.Background()
	day := time.Date(2026, 10, 9, 0, 0, 0, 0, time.UTC)
	worker := NewWorker(pool, nil)

	// A source that was never seen deletes nothing and still completes.
	unknown, err := Create(ctx, pool, Input{SiteID: siteID, From: day, To: day, Source: "never-seen.test", RequestedBy: "user:1"})
	if err != nil {
		t.Fatal(err)
	}
	runToDone(t, pool, worker, unknown.ID)
	var sessions int
	if err := pool.QueryRow(ctx, `select count(*) from sessions where site_id=$1`, siteID).Scan(&sessions); err != nil || sessions != 2 {
		t.Fatalf("sessions after unknown source = %d err=%v, want 2", sessions, err)
	}

	byCountry, err := Create(ctx, pool, Input{SiteID: siteID, From: day, To: day, Country: "us", RequestedBy: "user:1"})
	if err != nil {
		t.Fatal(err)
	}
	runToDone(t, pool, worker, byCountry.ID)
	if err := pool.QueryRow(ctx, `select count(*) from sessions where site_id=$1 and country='US'`, siteID).Scan(&sessions); err != nil || sessions != 0 {
		t.Fatalf("US sessions left = %d err=%v", sessions, err)
	}
	if err := pool.QueryRow(ctx, `select count(*) from sessions where site_id=$1`, siteID).Scan(&sessions); err != nil || sessions != 1 {
		t.Fatalf("sessions left = %d err=%v, want the IN one", sessions, err)
	}
}

// The purged session was the visitor's first of the day, and raw events are
// gone: the visitor's other session has to keep counting it as a visitor.
func TestWorkerKeepsVisitorTotalsAfterRawExpiry(t *testing.T) {
	pool, siteID, spam := newFixture(t)
	ctx := context.Background()
	day := time.Date(2026, 10, 9, 0, 0, 0, 0, time.UTC)
	for _, table := range []string{"events", "sessions", "sessions_closed", "custom_closed", "verified_page_sessions"} {
		if _, err := pool.Exec(ctx, `delete from `+table); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := pool.Exec(ctx, `
		insert into sessions_closed(site_id,day,visitor_id,session_id,started_at,source_id,entry_path,exit_path,pageviews,custom,duration_ms,engagement_ms,vd_n,flags,seq,seq_engage,seq_scroll)
		values ($1,$2,10,1,$3,$4,1,1,1,0,0,0,2,255,'{7}','{0}','{0}'),
		       ($1,$2,10,2,$3::timestamptz+interval '1 hour',0,1,1,1,0,0,0,2,2,'{6}','{0}','{0}')`, siteID, day, day.Add(8*time.Hour), spam); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `insert into day_close(site_id,day,status,version,rows) values ($1,$2,'done',1,2)`, siteID, day); err != nil {
		t.Fatal(err)
	}
	request, err := Create(ctx, pool, Input{SiteID: siteID, From: day, To: day, Source: "spam.test", RequestedBy: "user:1"})
	if err != nil {
		t.Fatal(err)
	}
	runToDone(t, pool, NewWorker(pool, nil), request.ID)
	var visitors, visits, pathVisitors int
	if err := pool.QueryRow(ctx, `
		select visitors,visits,(select visitors from rollup_day_dim where site_id=$1 and day=$2 and dim=1 and value_id=1)
		from rollup_day where site_id=$1 and day=$2`, siteID, day).Scan(&visitors, &visits, &pathVisitors); err != nil {
		t.Fatal(err)
	}
	if visitors != 1 || visits != 1 || pathVisitors != 1 {
		t.Fatalf("visitors=%d visits=%d path visitors=%d, want 1/1/1", visitors, visits, pathVisitors)
	}
}

func TestFailedPurgeText(t *testing.T) {
	pool, siteID, _ := newFixture(t)
	ctx := context.Background()
	var log bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&log, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	day := time.Date(2026, 10, 9, 0, 0, 0, 0, time.UTC)
	request, err := Create(ctx, pool, Input{SiteID: siteID, From: day, To: day, Country: "US", RequestedBy: "user:1"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `alter table data_purge_sessions rename to data_purge_sessions_away`); err != nil {
		t.Fatal(err)
	}
	worker := NewWorker(pool, nil)
	worker.forgotten = time.Now() // the hourly clean-up uses the table too
	if err := worker.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	var shown string
	if err := pool.QueryRow(ctx, `select last_error from data_purge_requests where id=$1`, request.ID).Scan(&shown); err != nil {
		t.Fatal(err)
	}
	if shown != shownerror.Text || !strings.Contains(log.String(), "data_purge_sessions") {
		t.Fatalf("last error %q, log %q; want the cause only in the log", shown, log.String())
	}
}

// Another transaction updates the rows while a batch waits for them. The
// statement then finds them and skips them, so the next batch has to get them.
func TestWorkerDeletesRowsChangedUnderIt(t *testing.T) {
	for table, column := range map[string]string{"events": "scroll_pct", "sessions": "engagement_ms", "sessions_closed": "engagement_ms",
		"custom_closed": "path_id", "verified_page_sessions": "pageviews"} {
		t.Run(table, func(t *testing.T) {
			pool, siteID, _ := newFixture(t)
			ctx := context.Background()
			day := time.Date(2026, 10, 9, 0, 0, 0, 0, time.UTC)
			request, err := Create(ctx, pool, Input{SiteID: siteID, From: day, To: day, Source: "spam.test", RequestedBy: "user:1"})
			if err != nil {
				t.Fatal(err)
			}
			tx, err := pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(ctx) }()
			if tag, err := tx.Exec(ctx, `update `+table+` set `+column+`=coalesce(`+column+`,0)+1 where session_id=1`); err != nil || tag.RowsAffected() != 1 {
				t.Fatalf("change %s: %v %v", table, tag, err)
			}
			done := make(chan error, 1)
			go func() { done <- NewWorker(pool, nil).RunOnce(ctx) }()
			for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(5 * time.Millisecond) {
				var waiting bool
				if err := pool.QueryRow(ctx, `select exists(select 1 from pg_stat_activity where $1::integer=any(pg_blocking_pids(pid)))`, tx.Conn().PgConn().PID()).Scan(&waiting); err != nil {
					t.Fatal(err)
				}
				if waiting {
					break
				}
				if time.Now().After(deadline) {
					t.Fatal("the purge never waited for the other transaction")
				}
			}
			if err := tx.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			var purged, kept int
			if err := pool.QueryRow(ctx, `select count(*) filter (where session_id=1),count(*) filter (where session_id=2) from `+table).Scan(&purged, &kept); err != nil {
				t.Fatal(err)
			}
			if status := statusOf(t, pool, request.ID); status != statusSettle || purged != 0 || kept != 1 {
				t.Fatalf("status %s, %d rows of the purged and %d of the other session, want none and 1", status, purged, kept)
			}
		})
	}
}

// Rows that stay locked cost one attempt at a time, each after a longer pause.
func TestWorkerWaitsLongerAfterEachFailedAttempt(t *testing.T) {
	pool, siteID, _ := newFixture(t)
	ctx := context.Background()
	day := time.Date(2026, 10, 9, 0, 0, 0, 0, time.UTC)
	request, err := Create(ctx, pool, Input{SiteID: siteID, From: day, To: day, Source: "spam.test", RequestedBy: "user:1"})
	if err != nil {
		t.Fatal(err)
	}
	worker := NewWorker(pool, nil)
	worker.lockTimeout = 50 * time.Millisecond
	run := func() {
		t.Helper()
		if err := worker.RunOnce(ctx); err != nil {
			t.Fatal(err)
		}
	}
	lock := func() (release func()) {
		t.Helper()
		tx, err := pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = tx.Rollback(ctx) })
		if _, err := tx.Exec(ctx, `select 1 from events where session_id=1 for update`); err != nil {
			t.Fatal(err)
		}
		return func() { _ = tx.Rollback(ctx) }
	}
	expect := func(status string, attempts int, pause float64) {
		t.Helper()
		var got string
		var n int
		var wait float64
		if err := pool.QueryRow(ctx, `select status,attempts,coalesce(extract(epoch from settle_after-updated_at),0)::float8 from data_purge_requests where id=$1`, request.ID).Scan(&got, &n, &wait); err != nil {
			t.Fatal(err)
		}
		if got != status || n != attempts || wait != pause {
			t.Fatalf("status %s after %d attempts, next in %g s; want %s, %d, %g s", got, n, wait, status, attempts, pause)
		}
	}
	due := func() {
		t.Helper()
		if _, err := pool.Exec(ctx, `update data_purge_requests set settle_after=now()-interval '1 second' where id=$1`, request.ID); err != nil {
			t.Fatal(err)
		}
	}

	release := lock()
	run()
	expect(statusPending, 1, 5)
	run() // not due yet
	expect(statusPending, 1, 5)
	due()
	run()
	expect(statusPending, 2, 10)
	release()
	due()
	run()
	if got := statusOf(t, pool, request.ID); got != statusSettle {
		t.Fatalf("status %s once the rows are free, want settling", got)
	}

	// The second pass keeps its place, and the last attempt ends the request.
	insertSession(t, pool, siteID, 1, 10, day.Add(10*time.Hour), 0, "US")
	lock()
	due()
	run()
	expect(statusSettle, 3, 20) // the pass that worked is no attempt
	run()
	expect(statusSettle, 3, 20)
	due()
	run()
	expect(statusSettle, 4, 40)
	due()
	run()
	expect(statusFailed, 5, 0)
}

func runToDone(t *testing.T, pool *pgxpool.Pool, worker *Worker, id int64) {
	t.Helper()
	ctx := context.Background()
	for i := 0; i < 3 && statusOf(t, pool, id) != statusDone; i++ {
		if _, err := pool.Exec(ctx, `update data_purge_requests set settle_after=now()-interval '1 second' where id=$1 and status='settling'`, id); err != nil {
			t.Fatal(err)
		}
		if err := worker.RunOnce(ctx); err != nil {
			t.Fatal(err)
		}
	}
	if status := statusOf(t, pool, id); status != statusDone {
		t.Fatalf("request %d status=%q, want done", id, status)
	}
}

func statusOf(t *testing.T, pool *pgxpool.Pool, id int64) string {
	t.Helper()
	var status string
	if err := pool.QueryRow(context.Background(), `select status from data_purge_requests where id=$1`, id).Scan(&status); err != nil {
		t.Fatal(err)
	}
	return status
}

// newFixture creates a site with two sessions on 2026-10-09: one from
// spam.test in the US (session 1) and one from Google in India (session 2).
func newFixture(t *testing.T) (*pgxpool.Pool, int32, int32) {
	t.Helper()
	pool, _ := testpg.New(t)
	ctx := context.Background()
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	day := time.Date(2026, 10, 9, 0, 0, 0, 0, time.UTC)
	if err := db.EnsurePartitions(ctx, pool, day.AddDate(0, 0, -1), day.AddDate(0, 0, 2)); err != nil {
		t.Fatal(err)
	}
	var orgID int64
	if err := pool.QueryRow(ctx, `insert into orgs(name,slug) values ('Purge','purge') returning id`).Scan(&orgID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `insert into users(email,name,password_hash) values ('purge@example.test','Purge','x')`); err != nil {
		t.Fatal(err)
	}
	var siteID int32
	if err := pool.QueryRow(ctx, `insert into sites(org_id,public_id,name,timezone,retention_class) values ($1,'purgesite001','Purge','UTC',30) returning id`, orgID).Scan(&siteID); err != nil {
		t.Fatal(err)
	}
	var spam, google int32
	if err := pool.QueryRow(ctx, `insert into dict(kind,value) values ($1,'spam.test') returning id`, int16(dict.Source)).Scan(&spam); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `insert into dict(kind,value) values ($1,'Google') returning id`, int16(dict.Source)).Scan(&google); err != nil {
		t.Fatal(err)
	}
	insertSession(t, pool, siteID, 1, 10, day.Add(10*time.Hour), spam, "US")
	insertSession(t, pool, siteID, 2, 20, day.Add(11*time.Hour), google, "IN")
	return pool, siteID, spam
}

func insertSession(t *testing.T, pool *pgxpool.Pool, siteID int32, sessionID, visitorID int64, at time.Time, source int32, country string) {
	t.Helper()
	ctx := context.Background()
	day := at.Truncate(24 * time.Hour)
	for _, statement := range []struct {
		sql  string
		args []any
	}{
		{`insert into events(site_id,retention_class,local_day,ts,visitor_id,session_id,kind) values ($1,30,$2::date,$3::timestamptz,$4,$5,0)`, []any{siteID, day, at, visitorID, sessionID}},
		{`insert into sessions(site_id,retention_class,session_id,visitor_id,start,last,local_day,source_id,country) values ($1,30,$2,$3,$4,$4,$5,$6,$7)`, []any{siteID, sessionID, visitorID, at, day, source, country}},
		{`insert into sessions_closed(site_id,day,visitor_id,session_id,pageviews,custom,duration_ms,engagement_ms,vd_n,flags,seq,seq_engage,seq_scroll,source_id,country,started_at) values ($1,$2,$3,$4,1,1,0,0,1,0,'{}','{}','{}',$5,$6,$7)`, []any{siteID, day, visitorID, sessionID, source, country, at}},
		{`insert into custom_closed(site_id,day,visitor_id,name_id,path_id,session_id) values ($1,$2,$3,1,1,$4)`, []any{siteID, day, visitorID, sessionID}},
		{`insert into verified_page_sessions(site_id,day,session_id,visitor_id,path_id,path_policy_id,path_sanitizer_version,pageviews) values ($1,$2,$3,$4,1,'policy',1,1)`, []any{siteID, day, sessionID, visitorID}},
	} {
		if _, err := pool.Exec(ctx, statement.sql, statement.args...); err != nil {
			t.Fatalf("seed session %d: %v", sessionID, err)
		}
	}
}
