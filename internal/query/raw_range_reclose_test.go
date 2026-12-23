package query

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"supermetry/internal/closer"
	"supermetry/internal/datapurge"
	"supermetry/internal/db"
	"supermetry/internal/profileerasure"
	"supermetry/internal/replay"
	"supermetry/internal/retention"
	"supermetry/internal/sites"
)

type fixedClock time.Time

func (c fixedClock) Now() time.Time { return time.Time(c) }

// Closing an expired day again, whatever the reason, must not make its lost
// visits look complete, neither for its own site nor for another one.
func TestRawStartSurvivesClosingExpiredDaysAgain(t *testing.T) {
	for zone, boundary := range map[string]string{"UTC": "2026-09-30", "America/New_York": "2026-09-30"} {
		t.Run(zone, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			engine := setupRawSite(t, rawSite{zone: zone, first: "2026-09-20", last: "2026-10-31", now: at("2026-10-31 12:00"), skipJobs: true})
			exec := func(sql string, args ...any) {
				t.Helper()
				if _, err := engine.pool.Exec(ctx, sql, args...); err != nil {
					t.Fatal(err)
				}
			}
			// The noon visits come from Brazil, and one visit of the first complete
			// day belongs to customer 2. The second site is a copy.
			exec(`update sessions set country='BR' where extract(hour from start at time zone 'UTC')=12`)
			exec(`update events set country='BR' where extract(hour from ts at time zone 'UTC')=12`)
			exec(`insert into profiles(id,site_id,external_id,first_seen_at,last_seen_at) overriding system value select 2,1,'cust-b',first_seen_at,last_seen_at from profiles where id=1`)
			exec(`update events set profile_id=2 where ts=$1::date::timestamp at time zone 'UTC'+interval '18 hours'`, boundary)
			exec(`insert into sites(id,org_id,public_id,name,timezone,retention_class,created_at) overriding system value
				select 2,1,'rawrange0002','Second',timezone,retention_class,created_at from sites where id=1`)
			exec(`insert into sessions select (jsonb_populate_record(s,'{"site_id":2}')).* from sessions s`)
			exec(`insert into events select (jsonb_populate_record(e,'{"site_id":2,"profile_id":null}')).* from events e`)
			location := mustLocation(t, zone)
			for day := dateForTest("2026-09-19"); day.Before(dateForTest("2026-10-31")); day = day.AddDate(0, 0, 1) {
				if _, err := closer.CloseDay(ctx, engine.pool, []int32{1, 2}, day); err != nil {
					t.Fatal(err)
				}
			}
			second := sites.Site{ID: 2, TZ: location, Retention: db.Ret30}
			first, _ := engine.registry.Site(1)
			engine.InvalidateSite(1)
			engine.InvalidateSite(2)

			from, to := dateForTest(boundary).AddDate(0, 0, -5), dateForTest(boundary).AddDate(0, 0, -1)
			visits := func() (count int) {
				t.Helper()
				if err := engine.pool.QueryRow(ctx, `select count(*) from sessions_closed where site_id=1 and started_at<'2026-09-30'`).Scan(&count); err != nil {
					t.Fatal(err)
				}
				return count
			}
			settle := func(table string) {
				exec(`update ` + table + ` set settle_after=now()-interval '1 second' where status='settling'`)
			}
			done := func(table string) {
				t.Helper()
				var status string
				if err := engine.pool.QueryRow(ctx, `select status from `+table).Scan(&status); err != nil || status != "done" {
					t.Fatalf("%s: status %q, %v", table, status, err)
				}
			}
			for _, action := range []struct {
				name       string
				partitions bool // the action itself creates raw partitions
				run        func(t *testing.T)
			}{
				{name: "close again", run: func(t *testing.T) {
					for day := from; !day.After(to); day = day.AddDate(0, 0, 1) {
						if _, err := closer.CloseDay(ctx, engine.pool, []int32{1}, day); err != nil {
							t.Fatal(err)
						}
					}
					engine.InvalidateSite(1)
					if got := visits(); got != 50 {
						t.Errorf("%d closed visits on ten UTC days, want 50", got)
					}
				}},
				{name: "purge", run: func(t *testing.T) {
					if _, err := datapurge.Create(ctx, engine.pool, datapurge.Input{SiteID: 1, From: from, To: to, Country: "BR", RequestedBy: "user:1"}); err != nil {
						t.Fatal(err)
					}
					worker := datapurge.NewWorker(engine.pool, engine.InvalidateSite)
					for range 2 {
						if err := worker.RunOnce(ctx); err != nil {
							t.Fatal(err)
						}
						settle("data_purge_requests")
					}
					done("data_purge_requests")
				}},
				{name: "delete a profile", run: func(t *testing.T) {
					store := profileerasure.New(engine.pool)
					if err := pgx.BeginFunc(ctx, engine.pool, func(tx pgx.Tx) error {
						_, err := store.CreateOrGetTx(ctx, tx, 1, 2, "cust-b", profileerasure.RequestedByUser(1))
						return err
					}); err != nil {
						t.Fatal(err)
					}
					blobs, err := replay.NewDiskStore(t.TempDir())
					if err != nil {
						t.Fatal(err)
					}
					worker := profileerasure.NewWorker(engine.pool, store, blobs, fixedClock(engine.now()), engine.InvalidateSite)
					for range 2 {
						if err := worker.RunOnce(ctx); err != nil {
							t.Fatal(err)
						}
						settle("profile_erasure_requests")
					}
					done("profile_erasure_requests")
				}},
				{name: "empty partitions", partitions: true, run: func(t *testing.T) {
					if err := db.EnsurePartitions(ctx, engine.pool, from, to.AddDate(0, 0, 1)); err != nil {
						t.Fatal(err)
					}
				}},
			} {
				// The hourly retention job runs before each action, not after it.
				if _, err := retention.Run(ctx, engine.pool, engine.now()); err != nil {
					t.Fatal(err)
				}
				t.Run(action.name, func(t *testing.T) {
					check := func(when string) {
						t.Helper()
						engine.rawMemo.partitions = nil // rawPartitionsTTL is over
						for _, site := range []sites.Site{first, second} {
							start, err := engine.rawStart(ctx, site, dateForTest("2026-01-01"))
							if err != nil || start.Format(time.DateOnly) != boundary {
								t.Errorf("%s: site %d is available from %s, %v; want %s", when, site.ID, start.Format(time.DateOnly), err, boundary)
							}
						}
					}
					raw := func() (count int) {
						t.Helper()
						if err := engine.pool.QueryRow(ctx, `select count(*) from pg_class where relispartition and relkind='r' and relname ~ '^(events|sessions)_r[0-9]'`).Scan(&count); err != nil {
							t.Fatal(err)
						}
						return count
					}
					check("before")
					partitions := raw()
					action.run(t)
					if got := raw(); !action.partitions && got != partitions {
						t.Errorf("%d raw partitions, %d before", got, partitions)
					}
					check("after")
					checkRawBoundary(t, engine, boundary, "", "2026-10-31")
				})
			}
		})
	}
}
