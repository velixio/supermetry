package platformhttp_test

import (
	"context"
	"crypto/sha256"
	"fmt"
	"net/http"
	"sync"
	"testing"
	"time"

	"supermetry/internal/appingest"
	"supermetry/internal/sites"
)

// The event writer and a change of several issues lock the issues in the same order, whatever
// their fingerprints are, so the change only waits. Nothing is lost or doubled.
func TestChangesOfSeveralIssuesMeetTheirEvents(t *testing.T) {
	for _, change := range []string{"bulk", "merge"} {
		t.Run(change, func(t *testing.T) {
			f := newAppIssuesFixture(t)
			ctx := t.Context()
			exec := func(sql string, args ...any) {
				t.Helper()
				if _, err := f.pool.Exec(ctx, sql, args...); err != nil {
					t.Fatal(err)
				}
			}
			waitFor := func(what, sql string) {
				t.Helper()
				for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(10 * time.Millisecond) {
					var done bool
					if err := f.pool.QueryRow(ctx, sql).Scan(&done); err != nil {
						t.Fatal(err)
					}
					if done {
						return
					}
					if time.Now().After(deadline) {
						t.Fatalf("not in time: %s", what)
					}
				}
			}
			const blocked = `select count(*)=%d from pg_stat_activity where datname=current_database() and wait_event_type='Lock'`
			deadlocks := func() (n int) {
				t.Helper()
				if err := f.pool.QueryRow(ctx, `select pg_stat_force_next_flush(), deadlocks from pg_stat_database where datname=current_database()`).Scan(nil, &n); err != nil {
					t.Fatal(err)
				}
				return n
			}
			ids := map[string]int64{}
			for _, fingerprint := range []string{"z", "a"} { // not in the order of the IDs
				var id int64
				if err := f.pool.QueryRow(ctx, `insert into app_issues(site_id,fingerprint,kind,first_seen,last_seen,event_count) values ($1,$2,'error',now(),now(),0) returning id`, f.siteID, fingerprint).Scan(&id); err != nil {
					t.Fatal(err)
				}
				ids[fingerprint] = id
			}
			exec(`insert into app_issue_webhooks(site_id,channel_ids,kinds) values ($1,'{1}','{resolved}')`, f.siteID)

			// The writer pauses when it has its first issue.
			exec(`create function pause() returns trigger language plpgsql as $$ begin perform pg_advisory_xact_lock_shared(4711,0); return null; end $$`)
			exec(`create trigger pause after insert on app_issues for each statement execute function pause()`)
			gate, err := f.pool.Acquire(ctx)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := gate.Exec(ctx, `select pg_advisory_lock(4711,0)`); err != nil {
				t.Fatal(err)
			}
			resume := sync.OnceFunc(func() {
				if _, err := gate.Exec(context.WithoutCancel(ctx), `select pg_advisory_unlock_all()`); err != nil {
					t.Error(err)
				}
				gate.Release()
			})
			intake := appingest.NewIntake(appingest.Config{})
			run, stop := context.WithCancel(ctx)
			stopped := make(chan error, 1)
			go func() {
				stopped <- appingest.NewWriter(f.pool, intake, appingest.WriterConfig{BatchSize: 2, FlushEvery: time.Hour}).Run(run)
			}()
			defer func() {
				resume()
				stop()
				if err := <-stopped; err != nil {
					t.Error(err)
				}
			}()
			site := sites.Site{ID: f.siteID, Kind: sites.KindApp, TZ: time.UTC, App: &sites.AppConfig{MaxReportAgeDays: 7, HashSecret: make([]byte, 32)}}
			for _, fingerprint := range []string{"a", "z"} {
				now := time.Now()
				if out := intake.Accept(site, "test", now, appingest.Event{ID: "new-" + fingerprint, TS: now, Kind: "error", Level: "error", Fingerprint: fingerprint, Occurrences: 1}); out.Reason != "" {
					t.Fatal(out.Reason)
				}
			}
			waitFor("the writer has an issue", fmt.Sprintf(blocked, 1))

			path, body := f.bulkPath(), fmt.Sprintf(`{"ids":[%d,%d],"change":{"status":"resolved"}}`, ids["a"], ids["z"])
			if change == "merge" {
				path, body = fmt.Sprintf("/api/private/sites/%d/app/issues/%d/merge", f.siteID, ids["z"]), fmt.Sprintf(`{"source_ids":[%d]}`, ids["a"])
			}
			type answer struct {
				status int
				text   string
				took   time.Duration
			}
			answered := make(chan answer, 1)
			go func() {
				began := time.Now()
				res := f.request(t, "editor", http.MethodPost, path, body)
				answered <- answer{res.Code, res.Body.String(), time.Since(began)}
			}()
			waitFor("the change waits for the writer", fmt.Sprintf(blocked, 2))
			resume()
			got := <-answered
			if n := deadlocks(); n != 0 {
				t.Errorf("%d transactions ended as a deadlock", n)
			}
			if got.status != http.StatusOK {
				t.Fatalf("the person sees status %d after %s: %s", got.status, got.took.Round(100*time.Millisecond), got.text)
			}
			waitFor("both events are stored", `select count(*)=2 from app_events where event_id like 'new-%'`)

			var state string
			if err := f.pool.QueryRow(ctx, `select string_agg(format('%s %s %s', fingerprint, status, coalesce((select fingerprint from app_issues t where t.id=i.merged_into),'-')), ', ' order by fingerprint)
				|| format('; events %s, timeline %s, webhooks %s, audit %s',
				(select string_agg(event_count::text,'+' order by fingerprint) from app_issues where fingerprint in ('a','z') and merged_into is null),
				(select string_agg(kind,'+') from app_issue_activity where kind in ('status','merged')),
				(select count(*) from app_issue_webhook_outbox), (select count(*) from audit_log where action in ('app.issues_bulk_updated','app.issues_merged')))
				from app_issues i where fingerprint in ('a','z')`).Scan(&state); err != nil {
				t.Fatal(err)
			}
			want := "a resolved -, z resolved -; events 1+1, timeline status+status, webhooks 2, audit 1"
			if change == "merge" {
				want = "a open z, z open -; events 2, timeline merged+merged, webhooks 0, audit 1"
			}
			if state != want {
				t.Errorf("%s\nwant %s", state, want)
			}
			t.Logf("answered after %s", got.took.Round(100*time.Millisecond))
		})
	}
}

// A deadlock with the event writer is still possible, for example with one that began before a
// merge. PostgreSQL then ends the change, and it is made again, with nothing doubled.
func TestChangesOfIssuesAreMadeAgainAfterADeadlock(t *testing.T) {
	f := newAppIssuesFixture(t)
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := f.pool.Exec(t.Context(), sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	var a, b int64
	for fingerprint, id := range map[string]*int64{"a": &a, "b": &b} {
		if err := f.pool.QueryRow(t.Context(), `insert into app_issues(site_id,fingerprint,kind,first_seen,last_seen,event_count) values ($1,$2,'error',now(),now(),0) returning id`, f.siteID, fingerprint).Scan(id); err != nil {
			t.Fatal(err)
		}
	}
	// The audit entry is the last write of each change. A sequence keeps its value after a rollback.
	exec(`create sequence tries`)
	exec(`create function deadlock() returns trigger language plpgsql as $$ begin
	if nextval('tries') = 1 then raise exception 'deadlock detected' using errcode = '40P01'; end if; return new; end $$`)
	exec(`create trigger deadlock before insert on audit_log for each row execute function deadlock()`)
	for _, change := range []struct{ name, path, body, kind string }{
		{"bulk", f.bulkPath(), fmt.Sprintf(`{"ids":[%d,%d],"change":{"status":"resolved"}}`, a, b), "status"},
		{"merge", fmt.Sprintf("/api/private/sites/%d/app/issues/%d/merge", f.siteID, a), fmt.Sprintf(`{"source_ids":[%d]}`, b), "merged"},
		{"unmerge", fmt.Sprintf("/api/private/sites/%d/app/issues/%d/unmerge", f.siteID, a), fmt.Sprintf(`{"hashes":["%x"]}`, sha256.Sum256([]byte("b"))), "unmerged"},
	} {
		exec(`alter sequence tries restart`)
		exec(`delete from audit_log`)
		if res := f.request(t, "editor", http.MethodPost, change.path, change.body); res.Code != http.StatusOK {
			t.Errorf("%s: the person sees status %d: %s", change.name, res.Code, res.Body.String())
			continue
		}
		var tries, audits, entries int
		if err := f.pool.QueryRow(t.Context(), `select (select last_value from tries), (select count(*) from audit_log), (select count(*) from app_issue_activity where kind=$1 and issue_id in ($2,$3))`, change.kind, a, b).Scan(&tries, &audits, &entries); err != nil {
			t.Fatal(err)
		}
		if tries != 2 || audits != 1 || entries != 2 {
			t.Errorf("%s: %d tries, %d audit entries, %d timeline entries; want 2, 1, 2", change.name, tries, audits, entries)
		}
	}
}
