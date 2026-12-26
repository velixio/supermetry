package closer_test

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/closer"
	"supermetry/internal/db"
	"supermetry/internal/testpg"
)

// Closed days without visits cost next to nothing in a rebuild, also beside a
// site that has nearly all visits of the month.
func TestDaysWithoutVisitsAreNotSearchedOneByOne(t *testing.T) {
	for _, path := range []struct {
		name string
		run  func(t *testing.T, pool *pgxpool.Pool)
	}{
		{"recompute", func(t *testing.T, pool *pgxpool.Pool) {
			if days, err := closer.RecomputeRollups(context.Background(), pool); err != nil || days != 30 {
				t.Fatalf("recompute = %d days, %v, want 30", days, err)
			}
		}},
		{"backfill", func(t *testing.T, pool *pgxpool.Pool) {
			ctx := context.Background()
			if _, err := pool.Exec(ctx, `delete from rollup_state`); err != nil {
				t.Fatal(err)
			}
			storeRollupLayout(t, pool, legacyLayout, 0)
			progress, err := closer.NewRollupBackfill(pool, currentLayout, nil).Run(ctx)
			if err != nil || progress.Running || progress.DaysDone != 32 || progress.TotalDays != 32 {
				t.Fatalf("backfill = %+v, %v, want finished 32/32", progress, err)
			}
		}},
	} {
		t.Run(path.name, func(t *testing.T) {
			ctx := context.Background()
			shared, _ := testpg.New(t)
			if err := db.Migrate(ctx, shared); err != nil {
				t.Fatal(err)
			}
			// One connection without parallel workers, so that its own counters
			// hold everything the rebuild reads.
			config := shared.Config()
			config.MaxConns = 1
			pool, err := pgxpool.NewWithConfig(ctx, config)
			if err != nil {
				t.Fatal(err)
			}
			defer pool.Close()
			// Site 1 has 400 visits a day, site 2 one visit in the month, and site
			// 3 only a page that was recorded without a visit.
			for _, sql := range []string{
				`set max_parallel_workers_per_gather = 0`,
				// As on a large table, the visits do not fit into a hash in memory.
				`set work_mem = '64kB'`,
				`create table sessions_closed_202610 partition of sessions_closed for values from ('2026-10-01') to ('2026-11-01')`,
				`create table verified_page_sessions_202610 partition of verified_page_sessions for values from ('2026-10-01') to ('2026-11-01')`,
				`create table verified_page_day_202610 partition of verified_page_day for values from ('2026-10-01') to ('2026-11-01')`,
				`create table rollup_day_202610 partition of rollup_day for values from ('2026-10-01') to ('2026-11-01')`,
				`create table rollup_day_dim_202610 partition of rollup_day_dim for values from ('2026-10-01') to ('2026-11-01')`,
				`insert into sessions_closed(site_id,day,visitor_id,session_id,started_at,pageviews,custom,duration_ms,engagement_ms,vd_n,flags,seq,seq_engage,seq_scroll,country,device)
				 select site, day, n, n, day+interval '10 h', 1, 0, 1000, 500, 1, 255, '{7}', '{0}', '{0}', 'IN', 1
				 from (select 1 as site, date '2026-10-01'+d as day, d*1000+v as n from generate_series(0,29) d, generate_series(1,400) v
				       union all select 2, '2026-10-05', 1) visits`,
				`insert into verified_page_sessions(site_id,day,session_id,visitor_id,path_id,path_policy_id,path_sanitizer_version,pageviews) values (3,'2026-10-06',1,1,1,'p',1,1)`,
				`insert into day_close(site_id,day,status,version) select site_id, day, 'done', 1 from (select site_id, day from sessions_closed union select site_id, day from verified_page_sessions) visited`,
				`analyze`,
			} {
				if _, err := pool.Exec(ctx, sql); err != nil {
					t.Fatalf("%s: %v", sql, err)
				}
			}
			pagesRead := func() (pages int64) {
				t.Helper()
				if _, err := pool.Exec(ctx, `select pg_stat_force_next_flush()`); err != nil {
					t.Fatal(err)
				}
				if err := pool.QueryRow(ctx, `select heap_blks_read+heap_blks_hit from pg_statio_user_tables where relid='sessions_closed_202610'::regclass`).Scan(&pages); err != nil {
					t.Fatal(err)
				}
				return pages
			}
			measure := func() int64 {
				before := pagesRead()
				path.run(t, pool)
				return pagesRead() - before
			}

			without := measure()
			if without == 0 {
				t.Fatal("the rebuild read no page of the visits, so this test measures nothing")
			}
			if _, err := pool.Exec(ctx, `insert into day_close(site_id,day,status,version) select site, date '2026-10-01'+d, 'done', 1 from generate_series(2,20) site, generate_series(0,29) d on conflict do nothing`); err != nil {
				t.Fatal(err)
			}
			if _, err := pool.Exec(ctx, `analyze day_close`); err != nil {
				t.Fatal(err)
			}
			with := measure()
			t.Logf("pages of the visits read: %d, with 568 days without visits %d", without, with)
			if with > without+without/10 {
				t.Fatalf("568 closed days without visits raise the pages read from %d to %d", without, with)
			}
		})
	}
}
