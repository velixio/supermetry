package appingest

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/appissues"
	"supermetry/internal/lateerase"
)

// secondPool is the pool of another server.
func secondPool(t *testing.T, pool *pgxpool.Pool) *pgxpool.Pool {
	t.Helper()
	other, err := pgxpool.NewWithConfig(context.Background(), pool.Config())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(other.Close)
	return other
}

// pauseBeforeCommit makes transactions that insert into the table wait after the insert
// until resume is called.
func pauseBeforeCommit(t *testing.T, pool *pgxpool.Pool, table string) (resume func()) {
	t.Helper()
	ctx := context.Background()
	execAll(t, pool, `create function pause() returns trigger language plpgsql as $$ begin perform pg_advisory_xact_lock_shared(4711,0); return null; end $$`)
	execAll(t, pool, `create trigger pause after insert on `+table+` for each statement execute function pause()`)
	gate, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := gate.Exec(ctx, `select pg_advisory_lock(4711,0)`); err != nil {
		t.Fatal(err)
	}
	resume = sync.OnceFunc(func() {
		if _, err := gate.Exec(ctx, `select pg_advisory_unlock_all()`); err != nil {
			t.Error(err)
		}
		gate.Release()
	})
	t.Cleanup(resume)
	return resume
}

// waitsFor returns when a transaction waits for an advisory lock with this first key, or
// when done is closed.
func waitsFor(t *testing.T, pool *pgxpool.Pool, class int, done <-chan struct{}) {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		var waiting bool
		if err := pool.QueryRow(context.Background(), `select exists(select from pg_locks where locktype='advisory' and not granted
			and classid::bigint=$1 and database=(select oid from pg_database where datname=current_database()))`, class).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting {
			return
		}
		select {
		case <-done:
			return
		default:
		}
		if time.Now().After(deadline) {
			t.Fatalf("nobody waits for a lock of %d", class)
		}
	}
}

func inBackground(t *testing.T, write func() error) (done chan struct{}) {
	t.Helper()
	done = make(chan struct{})
	go func() {
		defer close(done)
		if err := write(); err != nil {
			t.Error(err)
		}
	}()
	return done
}

func lateReport(site int32, event string) appissues.FeedbackItem {
	return appissues.FeedbackItem{SiteID: site, At: time.Now().Add(-10 * time.Minute), EventID: event, Message: event}
}

func lateEvent(site int32, id string, user []byte) Queued {
	q := queued(id, "fp", "1.0.0", time.Now().Add(-10*time.Minute), 1)
	q.SiteID, q.ReceivedAt, q.Event.UserHash = site, q.Event.TS, user
	return q
}

func storedPairs(t *testing.T, pool *pgxpool.Pool) (events, reports string) {
	t.Helper()
	if err := pool.QueryRow(context.Background(), `select
		(select coalesce(string_agg(event_id||case when user_hash is null then '' else ' with user' end,', ' order by event_id),'') from app_events),
		(select coalesce(string_agg(event_id,', ' order by event_id),'') from app_feedback)`).Scan(&events, &reports); err != nil {
		t.Fatal(err)
	}
	return events, reports
}

// A late event and the late report about it are stored at the same time, by one server or
// by two. Whichever comes first, the report goes with the event.
func TestALateEventAndItsReportTakeTurns(t *testing.T) {
	alice, bob := mac(make([]byte, 32), "alice"), mac(make([]byte, 32), "bob")
	const pairLocks, pause = 7469008, 4711
	for _, servers := range []int{1, 2} {
		for _, first := range []string{"event", "report"} {
			t.Run(fmt.Sprintf("%s first, servers: %d", first, servers), func(t *testing.T) {
				pool, _, events := writerFixture(t)
				reportPool := pool
				if servers == 2 {
					reportPool = secondPool(t, pool)
				}
				reports := appissues.NewFeedbackWriter(reportPool, 0)
				userErasure(t, pool, alice, "done")
				ctx := context.Background()
				writeEvents := func() error {
					return events.flush(ctx, []Queued{lateEvent(7, "of alice", alice), lateEvent(7, "of bob", bob)})
				}
				writeReports := func() error {
					return reports.Write(ctx, []appissues.FeedbackItem{lateReport(7, "of alice"), lateReport(7, "of bob"), lateReport(7, "unknown")})
				}
				table, one, two := "app_events", writeEvents, writeReports
				if first == "report" {
					table, one, two = "app_feedback", writeReports, writeEvents
				}
				resume := pauseBeforeCommit(t, pool, table)
				oneDone := inBackground(t, one)
				waitsFor(t, pool, pause, oneDone)
				twoDone := inBackground(t, two)
				if first == "event" {
					waitsFor(t, pool, pairLocks, twoDone)
				} else {
					time.Sleep(200 * time.Millisecond) // it waits in lateerase.Wait, which holds nothing
				}
				resume()
				<-oneDone
				<-twoDone
				if e, r := storedPairs(t, pool); e != "of alice, of bob with user" || r != "of bob, unknown" {
					t.Fatalf("events: %s; reports: %s", e, r)
				}
			})
		}
	}
}

// Two servers store late events and reports of two projects, in opposite orders.
func TestLateEventsAndReportsOfTwoServers(t *testing.T) {
	pool, _, _ := writerFixture(t)
	execAll(t, pool, `insert into sites(id,org_id,public_id,name,timezone,retention_class,kind) overriding system value values(8,1,'appsite00002','App 2','UTC',30,'app')`)
	execAll(t, pool, `insert into app_hash_secrets(site_id,secret) values (7,$1),(8,$1)`, make([]byte, 32))
	alice := mac(make([]byte, 32), "alice")
	userErasure(t, pool, alice, "done")
	execAll(t, pool, `insert into app_erasure_requests(site_id,user_hash,status,requested_by,completed_at) values (8,$1,'done','user:1',now())`, alice)
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	var eventWriters []*Writer
	var reportWriters []*appissues.FeedbackWriter
	for range 2 {
		server := secondPool(t, pool)
		eventWriters = append(eventWriters, NewWriter(server, NewIntake(Config{}), WriterConfig{}))
		reportWriters = append(reportWriters, appissues.NewFeedbackWriter(server, 0))
	}
	left := 0
	for round := range 40 {
		var writes []chan struct{}
		for server := range 2 {
			var events []Queued
			var reports []appissues.FeedbackItem
			for _, site := range []int32{7, 8} {
				events = append(events, lateEvent(site, fmt.Sprintf("%d-%d", round, server), alice))
				reports = append(reports, lateReport(site, fmt.Sprintf("%d-%d", round, 1-server)))
			}
			if server == 1 {
				slices.Reverse(events)
				slices.Reverse(reports)
			}
			writes = append(writes, inBackground(t, func() error { return eventWriters[server].flush(ctx, events) }),
				inBackground(t, func() error {
					time.Sleep(time.Duration(round%10) * 3 * time.Millisecond)
					return reportWriters[server].Write(ctx, reports)
				}))
		}
		for _, done := range writes {
			<-done
		}
		if t.Failed() {
			t.FailNow()
		}
		var n int
		if err := pool.QueryRow(ctx, `with gone as (delete from app_feedback returning 1) select count(*) from gone`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		if n > 0 {
			left++
		}
	}
	if left > 0 {
		t.Fatalf("reports about events of an erased user are left after %d of 40 rounds", left)
	}
}

// While others hold the lock of a project, a late event that needs it waits and is stored
// afterwards, though its first attempts ran out of time. Nothing else waits.
func TestOnlyLateEventsWithoutTheirDetailsWait(t *testing.T) {
	pool, in, w := writerFixture(t)
	alice, bob := mac(make([]byte, 32), "alice"), mac(make([]byte, 32), "bob")
	userErasure(t, pool, alice, "done")
	ctx := context.Background()
	holder, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Rollback(ctx) //nolint:errcheck // after the commit it does nothing
	if err := lateerase.LockReports(ctx, holder, []int32{7}); err != nil {
		t.Fatal(err)
	}
	fresh := lateEvent(7, "fresh", alice)
	fresh.ReceivedAt = time.Now()
	short, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := w.flush(short, []Queued{fresh, lateEvent(7, "late of bob", bob)}); err != nil {
		t.Fatalf("events that no erasure covers: %v", err)
	}

	lost := lostEvents(t)
	w.attemptLimit = 100 * time.Millisecond
	stop := runWriter(t, w)
	in.ch <- lateEvent(7, "of alice", alice)
	time.Sleep(3 * time.Second)
	if events, _ := storedPairs(t, pool); events != "fresh with user, late of bob with user" {
		t.Fatalf("while the lock is held: %s", events)
	}
	if err := holder.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		events, _ := storedPairs(t, pool)
		if events == "fresh with user, late of bob with user, of alice" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("after it: %s", events)
		}
	}
	if stop(); lost() != 0 {
		t.Fatalf("%d events are lost", lost())
	}
}

// The report is new, and its event has waited until after the erasure. Whichever is stored
// first, the report goes with the event, and a report about another event stays.
func TestANewReportGoesWithItsLateEvent(t *testing.T) {
	alice, bob := mac(make([]byte, 32), "alice"), mac(make([]byte, 32), "bob")
	for _, first := range []string{"event", "report"} {
		t.Run(first+" first", func(t *testing.T) {
			pool, _, events := writerFixture(t)
			userErasure(t, pool, alice, "done")
			ctx := context.Background()
			writes := []func() error{
				func() error {
					return events.flush(ctx, []Queued{lateEvent(7, "of alice", alice), lateEvent(7, "of bob", bob)})
				},
				func() error {
					var items []appissues.FeedbackItem
					for _, id := range []string{"of alice", "of bob"} {
						items = append(items, appissues.FeedbackItem{SiteID: 7, At: time.Now(), EventID: id, Message: id})
					}
					return appissues.NewFeedbackWriter(pool, 0).Write(ctx, items)
				},
			}
			if first == "report" {
				slices.Reverse(writes)
			}
			for _, write := range writes {
				if err := write(); err != nil {
					t.Fatal(err)
				}
			}
			if e, r := storedPairs(t, pool); e != "of alice, of bob with user" || r != "of bob" {
				t.Fatalf("events: %s; reports: %s", e, r)
			}
		})
	}
}
