package profileerasure

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
)

// hold changes the app events with these IDs the way an issue merge does and
// keeps the transaction open.
func hold(t *testing.T, pool *pgxpool.Pool, ids ...string) pgx.Tx {
	t.Helper()
	ctx := context.Background()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(ctx) })
	tag, err := tx.Exec(ctx, `update app_events set issue_id=coalesce(issue_id,0)+1 where event_id=any($1)`, ids)
	if err != nil || tag.RowsAffected() != int64(len(ids)) {
		t.Fatalf("hold %v: %v %v", ids, tag, err)
	}
	return tx
}

// commitUnder starts run, waits until it is stuck behind tx, commits tx and
// waits for run.
func commitUnder(t *testing.T, pool *pgxpool.Pool, tx pgx.Tx, run func(context.Context) error) {
	t.Helper()
	ctx := context.Background()
	holder := tx.Conn().PgConn().PID()
	done := make(chan error, 1)
	go func() { done <- run(ctx) }()
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		var waiting bool
		if err := pool.QueryRow(ctx, `select exists(select 1 from pg_stat_activity where $1::integer=any(pg_blocking_pids(pid)))`, holder).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("the worker never waited for the other transaction")
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func (f linkedFixture) due(t *testing.T) {
	t.Helper()
	if _, err := f.pool.Exec(context.Background(), `update profile_erasure_requests set settle_after=now()-interval '1 second' where settle_after is not null`); err != nil {
		t.Fatal(err)
	}
}

func (f linkedFixture) expect(t *testing.T, id int64, status Status, named string) Request {
	t.Helper()
	got, err := f.store.Get(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	if left := f.named(t, "customer-1"); got.Status != status || left != named {
		t.Fatalf("status %s (%s), events with the hash %q; want %s and %q", got.Status, errorText(got.LastError), left, status, named)
	}
	return got
}

func TestWorkerClearsReportsChangedUnderIt(t *testing.T) {
	for name, held := range map[string][]string{"all rows": {"a", "b", "c"}, "one row": {"b"}} {
		t.Run(name, func(t *testing.T) {
			f := newLinkedFixture(t)
			request := f.request(t, f.siteID, f.profileID, "customer-1")
			worker := f.worker()
			reports := func(suffix string) (ids []string) {
				f.send(t, f.now, report(t, "a"+suffix, "customer-1"), report(t, "b"+suffix, "customer-1"), report(t, "c"+suffix, "customer-1"))
				for _, id := range held {
					ids = append(ids, id+suffix)
				}
				return ids
			}
			commitUnder(t, f.pool, hold(t, f.pool, reports("1")...), worker.RunOnce)
			f.expect(t, request.ID, StatusSettling, "")
			f.due(t)
			commitUnder(t, f.pool, hold(t, f.pool, reports("2")...), worker.RunOnce)
			if got := linkedCounts(f.expect(t, request.ID, StatusDone, "")); got != "6 0" {
				t.Errorf("counts = %q, want 6 anonymized", got)
			}
		})
	}
}

func TestWorkerRetriesWhenReportsStayLocked(t *testing.T) {
	f := newLinkedFixture(t)
	request := f.request(t, f.siteID, f.profileID, "customer-1")
	worker := f.worker()
	worker.lockTimeout = 50 * time.Millisecond
	run := func() {
		t.Helper()
		if err := worker.RunOnce(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	f.send(t, f.now, report(t, "a", "customer-1"))
	tx := hold(t, f.pool, "a")
	run()
	f.expect(t, request.ID, StatusPending, "a")
	if err := tx.Rollback(context.Background()); err != nil {
		t.Fatal(err)
	}
	f.due(t)
	run()
	f.expect(t, request.ID, StatusSettling, "")

	f.send(t, f.now, report(t, "b", "customer-1"))
	tx = hold(t, f.pool, "b")
	f.due(t)
	run()
	if got := f.expect(t, request.ID, StatusPending, "b"); got.Attempts != 2 {
		t.Fatalf("attempts = %d, want 2", got.Attempts)
	}
	if err := tx.Rollback(context.Background()); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		f.due(t)
		run()
	}
	if got := linkedCounts(f.expect(t, request.ID, StatusDone, "")); got != "2 0" {
		t.Errorf("counts = %q, want 2 anonymized", got)
	}
}

// skipUpdates makes every update of an app event find its row and leave it.
func skipUpdates(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), `create function skip() returns trigger language plpgsql as $$ begin return null; end $$;
		create trigger skip before update on app_events for each row execute function skip()`); err != nil {
		t.Fatal(err)
	}
}

func TestWorkerGivesUpOnReportsSkippedAgainAndAgain(t *testing.T) {
	f := newLinkedFixture(t)
	f.send(t, f.now, report(t, "a", "customer-1"))
	request := f.request(t, f.siteID, f.profileID, "customer-1")
	skipUpdates(t, f.pool)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := f.worker().RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if got := f.expect(t, request.ID, StatusPending, "a"); !strings.Contains(errorText(got.LastError), "still being changed") {
		t.Errorf("last error = %q", errorText(got.LastError))
	}
}

func TestWorkerClearsTheHashOfRequestsAnOlderServerFinished(t *testing.T) {
	f := newLinkedFixture(t)
	ctx := context.Background()
	request := f.request(t, f.siteID, f.profileID, "customer-1")
	if _, err := f.pool.Exec(ctx, `update profile_erasure_requests set status='done',completed_at=now()`); err != nil {
		t.Fatal(err)
	}
	job := f.worker().HashJob()
	if !job.RunOnStart || job.Every != time.Hour {
		t.Errorf("job = %+v, want it at the start and every hour", job)
	}
	if err := job.Run(ctx); err != nil {
		t.Fatal(err)
	}
	got, err := f.store.Get(ctx, request.ID)
	if err != nil || got.LinkedAppHash != nil || got.LinkedAppRecordsKept != nil {
		t.Fatalf("request = %+v %v, want no hash and unknown counts", got, err)
	}
}

// The first run is at the start of a server, which may have been off for days.
func TestWorkerForgetsTheVisitsSevenDaysAfterTheEnd(t *testing.T) {
	f := newWorkerFixture(t)
	ctx := context.Background()
	other := func(name, status, ended string) (id int64) {
		t.Helper()
		if err := f.pool.QueryRow(ctx, `insert into profile_erasure_requests(site_id,profile_id,external_hash,status,requested_by,completed_at)
			values ($1,1,sha256($2::text::bytea),$3,'user:1',now()-$4::text::interval) returning id`, f.siteID, name, status, ended).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	old, running := other("ended before", "done", "9 days"), other("fails", "failed", "9 days")
	worker := NewWorker(f.pool, f.store, f.blobs, fakeWorkerClock{now: f.now})
	finishErasure(t, f, worker)
	visit := func(request, session int64) {
		t.Helper()
		if _, err := f.pool.Exec(ctx, `insert into profile_erasure_sessions(request_id,session_id,visitor_id,local_day,first_ts,last_ts)
			values ($1,$2,1,current_date,now(),now())`, request, session); err != nil {
			t.Fatal(err)
		}
	}
	visit(old, 900)
	visit(running, 901)
	check := func(when string, want map[int64]bool) {
		t.Helper()
		if err := worker.HashJob().Run(ctx); err != nil {
			t.Fatal(err)
		}
		for request, kept := range want {
			var visits int
			if err := f.pool.QueryRow(ctx, `select count(*) from profile_erasure_sessions where request_id=$1`, request).Scan(&visits); err != nil || visits > 0 != kept {
				t.Errorf("%s: request %d has %d visits, %v; want some: %v", when, request, visits, err, kept)
			}
		}
	}
	check("at the end", map[int64]bool{f.request.ID: true, old: false, running: true})
	if _, err := f.pool.Exec(ctx, `update profile_erasure_requests set completed_at=completed_at-interval '6 days 23 hours' where id=$1`, f.request.ID); err != nil {
		t.Fatal(err)
	}
	check("nearly seven days later", map[int64]bool{f.request.ID: true, running: true})
	if _, err := f.pool.Exec(ctx, `update profile_erasure_requests set completed_at=completed_at-interval '1 hour 1 minute' where id=$1`, f.request.ID); err != nil {
		t.Fatal(err)
	}
	check("seven days later", map[int64]bool{f.request.ID: false, running: true})
	visit(f.request.ID, 902) // the writer found a late row
	check("an hour later", map[int64]bool{f.request.ID: false, running: true})
}

func TestAppWorkerClearsEventsChangedUnderIt(t *testing.T) {
	for name, held := range map[string][]string{"all rows": {"a", "b", "d"}, "one row": {"b"}} {
		t.Run(name, func(t *testing.T) {
			f := newAppFixture(t)
			r := f.create(t, 7, "alice")
			commitUnder(t, f.pool, hold(t, f.pool, held...), NewAppWorker(f.pool, f.store).RunOnce)
			got, err := f.store.GetForSite(context.Background(), r.ID, 7)
			if err != nil {
				t.Fatal(err)
			}
			if _, hashed := f.counts(t); got.Status != StatusDone || got.EventsAnonymized != 3 || hashed != 1 {
				t.Fatalf("request = %+v, events with a hash = %d, want only bob's", got, hashed)
			}
		})
	}
}

func TestAppWorkerRetriesWhenEventsStayLockedOrSkipped(t *testing.T) {
	for _, locked := range []bool{true, false} {
		f := newAppFixture(t)
		r := f.create(t, 7, "alice")
		w := NewAppWorker(f.pool, f.store)
		w.lockTimeout = 50 * time.Millisecond
		if locked {
			hold(t, f.pool, "a")
		} else {
			skipUpdates(t, f.pool)
		}
		if err := w.RunOnce(context.Background()); err != nil {
			t.Fatal(err)
		}
		got, err := f.store.GetForSite(context.Background(), r.ID, 7)
		if err != nil || got.Status != StatusPending || got.Attempts != 1 || got.LastError == nil {
			t.Fatalf("locked %t: request = %+v %v, want it back in the queue", locked, got, err)
		}
	}
}

// Another transaction updates rows of the profile while a batch waits for them.
// The statement then finds them and skips them; the next batch has to get them,
// also when the skipped batch was not full.
func TestWorkerErasesRowsChangedUnderIt(t *testing.T) {
	for _, table := range []string{"events", "sessions", "sessions_closed", "verified_page_sessions", "custom_closed", "replay_sessions"} {
		t.Run(table, func(t *testing.T) {
			fixture := newWorkerFixture(t)
			ctx := context.Background()
			column := map[string]string{"events": "scroll_pct", "sessions": "engagement_ms", "sessions_closed": "engagement_ms",
				"verified_page_sessions": "pageviews", "custom_closed": "path_id", "replay_sessions": "pages"}[table]
			tx, err := fixture.pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(ctx) }()
			if tag, err := tx.Exec(ctx, `update `+table+` set `+column+`=coalesce(`+column+`,0)+1`); err != nil || tag.RowsAffected() == 0 {
				t.Fatalf("change %s: %v %v", table, tag, err)
			}
			worker := NewWorker(fixture.pool, fixture.store, fixture.blobs, fakeWorkerClock{now: fixture.now})
			commitUnder(t, fixture.pool, tx, worker.RunOnce)
			var left int
			if err := fixture.pool.QueryRow(ctx, `select count(*) from `+table).Scan(&left); err != nil {
				t.Fatal(err)
			}
			if request, err := fixture.store.Get(ctx, fixture.request.ID); err != nil || request.Status != StatusSettling || left != 0 {
				t.Fatalf("status %s, %d rows left in %s, %v; want none after the first pass", request.Status, left, table, err)
			}
		})
	}
}
