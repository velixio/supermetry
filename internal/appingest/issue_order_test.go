package appingest

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

// Two servers store events of the same issues of two projects at the same time, in opposite
// orders. They do not deadlock, and everything is stored and counted once.
func TestTwoServersStoreTheSameIssues(t *testing.T) {
	for _, issues := range []string{"new", "known", "resolved"} {
		for _, stopping := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s issues, stopping: %t", issues, stopping), func(t *testing.T) {
				pool, _, first := writerFixture(t)
				ctx := context.Background()
				execAll(t, pool, `insert into sites(id,org_id,public_id,name,timezone,retention_class,kind) overriding system value values(8,1,'appsite00002','App 2','UTC',30,'app')`)
				known := int64(0)
				firstSeen := testNow.Add(-time.Hour)
				if issues != "new" {
					known, firstSeen = 1, testNow.Add(-5*time.Hour)
					for _, site := range []int32{7, 8} {
						q := queued(fmt.Sprintf("known-%d", site), "fp", "1.0.0", firstSeen, 1)
						q.SiteID = site
						if err := first.flush(ctx, []Queued{q}); err != nil {
							t.Fatal(err)
						}
					}
				}
				if issues == "resolved" {
					execAll(t, pool, `update app_issues set status='resolved'`)
					execAll(t, pool, `insert into app_issue_activity(site_id,issue_id,at,kind,data) select site_id,id,$1,'status','{"from":"open","to":"resolved"}' from app_issues`, testNow.Add(-4*time.Hour))
				}
				lost, log := lostEvents(t), captureLog(t)
				resume := pauseBeforeCommit(t, pool, "app_issues")
				var stops []func()
				for server := range 2 {
					in := NewIntake(Config{QueueSize: 100})
					w := NewWriter(secondPool(t, pool), in, WriterConfig{BatchSize: 4, FlushEvery: time.Hour})
					var events []Queued
					for _, site := range []int32{7, 8} {
						for n := range 2 {
							q := queued(fmt.Sprintf("new-%d-%d-%d", server, site, n), "fp", "1.0.0", testNow.Add(-time.Hour), 3)
							q.SiteID, q.ReceivedAt = site, testNow.Add(-time.Hour)
							events = append(events, q)
						}
					}
					if server == 1 {
						slices.Reverse(events)
					}
					stops = append(stops, runWriter(t, w))
					accept(t, in, events)
				}
				// The first one has written an issue and pauses. The second one waits for it, or
				// has written another issue and pauses too: then they would deadlock.
				waitFor(t, func() bool {
					var n int
					if err := pool.QueryRow(ctx, `select count(*) from pg_stat_activity where datname=current_database() and wait_event_type='Lock'`).Scan(&n); err != nil {
						t.Fatal(err)
					}
					return n == 2
				})
				resume()
				if !stopping {
					waitFor(t, func() bool { return countOf(t, pool, "new") == 8 })
				}
				done := make(chan struct{})
				go func() { defer close(done); stops[0]() }()
				stops[1]()
				<-done
				if strings.Contains(log.String(), "app event write failed") {
					t.Errorf("a write failed: %s", log)
				}
				var got string
				if err := pool.QueryRow(ctx, `select string_agg(format('%s: %s, count %s, first %s, last %s, timeline %s, hashes %s, events %s/%s, no issue %s, marked %s', i.site_id, i.status, i.event_count,
	extract(epoch from $1::timestamptz-i.first_seen)::int, extract(epoch from $1::timestamptz-i.last_seen)::int,
	(select string_agg(kind,'+' order by kind) from app_issue_activity a where a.issue_id=i.id),
	(select count(*) from app_issue_hashes h where h.issue_id=i.id),
	(select count(*) from app_events e where e.issue_id=i.id), (select count(distinct event_id) from app_events e where e.issue_id=i.id),
	(select count(*) from app_events where issue_id is null), i.regressed_at is not null), E'\n' order by i.site_id) from app_issues i`, testNow).Scan(&got); err != nil {
					t.Fatal(err)
				}
				status, timeline := "open", "first_seen"
				if issues == "resolved" {
					status, timeline = "regressed", "first_seen+regressed+status"
				}
				var want []string
				for _, site := range []int32{7, 8} {
					want = append(want, fmt.Sprintf("%d: %s, count %d, first %d, last 3600, timeline %s, hashes 1, events %d/%d, no issue 0, marked %s", site, status, known+12,
						int(testNow.Sub(firstSeen).Seconds()), timeline, known+4, known+4, map[bool]string{true: "t", false: "f"}[issues == "resolved"]))
				}
				if got != strings.Join(want, "\n") {
					t.Errorf("stored:\n%s\nwant:\n%s", got, strings.Join(want, "\n"))
				}
				if lost() != 0 {
					t.Errorf("%d events are counted as lost", lost())
				}
			})
		}
	}
}

// The events of one server belong to an issue by a detour: it was merged into another one, or
// is found by the alias. The servers must still lock the issues in one order.
func TestTwoServersStoreMergedIssues(t *testing.T) {
	for _, detour := range []string{"merged", "alias"} {
		t.Run(detour, func(t *testing.T) {
			pool, _, first := writerFixture(t)
			ctx := context.Background()
			for _, fingerprint := range []string{"z", "m", "a"} {
				if fingerprint == "a" && detour == "alias" {
					continue
				}
				if err := first.flush(ctx, []Queued{queued("known-"+fingerprint, fingerprint, "1.0.0", testNow.Add(-5*time.Hour), 1)}); err != nil {
					t.Fatal(err)
				}
			}
			execAll(t, pool, `update app_issues set merged_into=(select id from app_issues where fingerprint='z') where fingerprint='a'`)
			log := captureLog(t)
			resume := pauseBeforeCommit(t, pool, "app_issues")
			for server, fingerprints := range [][]string{{"a", "m"}, {"m", "z"}} {
				in := NewIntake(Config{QueueSize: 100})
				w := NewWriter(secondPool(t, pool), in, WriterConfig{BatchSize: 2, FlushEvery: time.Hour})
				var events []Queued
				for _, fingerprint := range fingerprints {
					q := queued(fmt.Sprintf("new-%d-%s", server, fingerprint), fingerprint, "1.0.0", testNow.Add(-time.Hour), 1)
					if fingerprint == "a" && detour == "alias" {
						q.Event.GroupingAlias = "z"
					}
					events = append(events, q)
				}
				defer runWriter(t, w)()
				accept(t, in, events)
			}
			// As above: one waits for the other, or both have an issue and pause.
			waitFor(t, func() bool {
				var n int
				if err := pool.QueryRow(ctx, `select count(*) from pg_stat_activity where datname=current_database() and wait_event_type='Lock'`).Scan(&n); err != nil {
					t.Fatal(err)
				}
				return n == 2
			})
			resume()
			waitFor(t, func() bool { return countOf(t, pool, "new") == 4 })
			if strings.Contains(log.String(), "app event write failed") {
				t.Errorf("a write failed: %s", log)
			}
			var got string
			if err := pool.QueryRow(ctx, `select string_agg(format('%s %s', fingerprint, event_count), ', ' order by fingerprint) from app_issues where merged_into is null`).Scan(&got); err != nil {
				t.Fatal(err)
			}
			if want := "m 3, z 3"; got != want {
				t.Errorf("stored %s, want %s", got, want)
			}
		})
	}
}
