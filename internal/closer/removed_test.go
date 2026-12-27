package closer_test

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/closer"
	"supermetry/internal/testpg"
)

// finalDay is a closed day of site 1 with raw data gone and marked: its totals are final.
// Site 2 has the same day, which is not marked. left is a condition for the visits of
// site 1 that are still there.
func finalDay(t *testing.T, left string) (*pgxpool.Pool, time.Time) {
	t.Helper()
	pool, _ := testpg.New(t)
	loadFixture(t, pool)
	day := fixtureDays()[1]
	exec(t, pool, `update events set path_policy_id='policy', path_sanitizer_version=1 where kind=0;
		update sessions set utm_source_id=5, medium_id=6`)
	if _, err := closer.CloseDay(t.Context(), pool, []int32{1, 2}, day); err != nil {
		t.Fatal(err)
	}
	exec(t, pool, `delete from events; delete from sessions`)
	for _, table := range []string{"sessions_closed", "custom_closed", "verified_page_sessions"} {
		exec(t, pool, `delete from `+table+` where site_id=1 and not (`+left+`)`)
	}
	exec(t, pool, `update day_close set detail_removed_at=now(), version=version+1 where site_id=1`)
	return pool, day
}

func exec(t *testing.T, pool *pgxpool.Pool, sql string, args ...any) {
	t.Helper()
	if _, err := pool.Exec(t.Context(), sql, args...); err != nil {
		t.Fatalf("%s: %v", sql, err)
	}
}

// totalsOf returns everything that is stored about a site but its single visits.
func totalsOf(t *testing.T, pool *pgxpool.Pool, site int32) string {
	t.Helper()
	var all []string
	for _, table := range []string{"rollup_day", "rollup_day_dim", "rollup_block_dim", "rollup_month_dim", "cube_day", "visitor_day", "verified_page_day", "day_close"} {
		var rows string
		if err := pool.QueryRow(t.Context(), `select coalesce(string_agg(r::text, chr(10) order by r::text), 'none') from `+table+` r where site_id=$1`, site).Scan(&rows); err != nil {
			t.Fatal(err)
		}
		all = append(all, table+": "+rows)
	}
	return strings.Join(all, "\n")
}

func versionOf(t *testing.T, pool *pgxpool.Pool, site int32) (version int) {
	t.Helper()
	if err := pool.QueryRow(t.Context(), `select version from day_close where site_id=$1`, site).Scan(&version); err != nil {
		t.Fatal(err)
	}
	return version
}

func TestNoRebuildChangesFinalTotals(t *testing.T) {
	backfill := func(layout closer.RollupLayout) func(*testing.T, *pgxpool.Pool, time.Time) error {
		return func(t *testing.T, pool *pgxpool.Pool, _ time.Time) error {
			storeRollupLayout(t, pool, layout, 0)
			progress, err := closer.NewRollupBackfill(pool, currentLayout, nil).Run(t.Context())
			if err == nil && (progress.Running || progress.TotalDays != 1 || progress.DaysDone != 1) {
				t.Errorf("progress %+v, want one day done", progress)
			}
			return err
		}
	}
	for name, rebuild := range map[string]func(*testing.T, *pgxpool.Pool, time.Time) error{
		"close": func(t *testing.T, pool *pgxpool.Pool, day time.Time) error {
			_, err := closer.CloseDay(t.Context(), pool, []int32{1, 2}, day)
			return err
		},
		"close with a late event": func(t *testing.T, pool *pgxpool.Pool, day time.Time) error {
			exec(t, pool, `insert into events(site_id,retention_class,local_day,ts,visitor_id,session_id,kind,path_id) values (1,30,'2026-10-07','2026-10-07 10:00Z',900,90,0,1)`)
			exec(t, pool, `insert into sessions(site_id,retention_class,session_id,visitor_id,start,last,local_day,pageviews) values (1,30,90,900,'2026-10-07 10:00Z','2026-10-07 10:00Z','2026-10-07',1)`)
			_, err := closer.CloseDay(t.Context(), pool, []int32{1, 2}, day)
			return err
		},
		"recompute": func(t *testing.T, pool *pgxpool.Pool, _ time.Time) error {
			days, err := closer.RecomputeRollups(t.Context(), pool)
			if err == nil && days != 1 {
				t.Errorf("%d days, want 1", days)
			}
			return err
		},
		"backfill of new dimensions": backfill(legacyLayout),
		"full backfill":              backfill(closer.NewRollupLayout(currentRollupDimensions, []string{"visits"})),
		"backfill of utm_medium": func(t *testing.T, pool *pgxpool.Pool, _ time.Time) error {
			result, err := closer.BackfillUTMMedium(t.Context(), pool, 1, nil)
			if err == nil && (result.Sessions != 1 || result.RollupDays != 1) {
				t.Errorf("%+v, want one visit and one day", result)
			}
			return err
		},
	} {
		for rows, left := range map[string]string{"all removed": "false", "partly removed": "session_id=10"} {
			t.Run(name+", "+rows, func(t *testing.T) {
				pool, day := finalDay(t, left)
				before, other := totalsOf(t, pool, 1), versionOf(t, pool, 2)
				if !strings.Contains(before, "rollup_day: (1,") {
					t.Fatalf("the fixture has no totals:\n%s", before)
				}
				if err := rebuild(t, pool, day); err != nil {
					t.Fatal(err)
				}
				if after := totalsOf(t, pool, 1); after != before {
					t.Errorf("the final totals changed from\n%s\nto\n%s", before, after)
				}
				if version := versionOf(t, pool, 2); version == other {
					t.Error("the day of the other project was not rebuilt")
				}
			})
		}
	}
}

// The day was put on the list of days to close again, and is marked while CloseDay waits
// for the lock.
func TestCloseDaySeesADayThatWasJustMarked(t *testing.T) {
	pool, day := finalDay(t, "session_id=10")
	exec(t, pool, `update day_close set detail_removed_at=null, version=version+1`)
	exec(t, pool, `insert into dirty_day(site_id,day,reason) values (1,$1,'late_event')`, day)
	marking, err := pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer marking.Rollback(context.Background())
	if err := closer.LockRollupRefresh(t.Context(), marking); err != nil {
		t.Fatal(err)
	}
	if _, err := marking.Exec(t.Context(), `update day_close set detail_removed_at=now() where site_id=1`); err != nil {
		t.Fatal(err)
	}
	closed := make(chan error, 1)
	go func() {
		_, err := closer.CloseDay(context.Background(), pool, []int32{1}, day)
		closed <- err
	}()
	for waiting := false; !waiting; time.Sleep(5 * time.Millisecond) {
		if err := pool.QueryRow(t.Context(), `select exists(select 1 from pg_locks where locktype='advisory' and not granted and database=(select oid from pg_database where datname=current_database()) and pid in (select pid from pg_stat_activity where query like '%pg_advisory_xact_lock%'))`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
	}
	if err := marking.Commit(t.Context()); err != nil {
		t.Fatal(err)
	}
	before := totalsOf(t, pool, 1)
	if err := <-closed; err != nil {
		t.Fatal(err)
	}
	if after := totalsOf(t, pool, 1); after != before {
		t.Errorf("the final totals changed from\n%s\nto\n%s", before, after)
	}
	var dirty int
	if err := pool.QueryRow(t.Context(), `select count(*) from dirty_day`).Scan(&dirty); err != nil || dirty != 0 {
		t.Errorf("%d days are still to be closed again, %v", dirty, err)
	}
}

// A server from before the mark can still run next to a newer one. These are its
// statements, so they do not change with the ones of today.
func TestAnEarlierServerCannotChangeFinalTotals(t *testing.T) {
	pool, day := finalDay(t, "false")
	before := totalsOf(t, pool, 1)
	const markClosed = `
insert into day_close (site_id, day, status, version, closed_at, rows, duration_ms)
select wanted.site_id, $1, 'done', 1, clock_timestamp(),
       (select count(*) from sessions_closed s where s.site_id = wanted.site_id and s.day = $1)
       + (select count(*) from custom_closed c where c.site_id = wanted.site_id and c.day = $1),
       $3
from unnest($2::int[]) as wanted(site_id)
on conflict (site_id, day) do update set
  status = 'done',
  version = day_close.version + 1,
  closed_at = excluded.closed_at,
  rows = excluded.rows,
  duration_ms = excluded.duration_ms`
	for name, statement := range map[string]struct {
		sql  string
		args []any
	}{
		"closing":   {markClosed, []any{day, []int32{1}, 5}},
		"recompute": {`update day_close set version=version+1, closed_at=clock_timestamp() where day=$1 and site_id=any($2) and status='done'`, []any{day, []int32{1}}},
	} {
		err := pgx.BeginFunc(t.Context(), pool, func(tx pgx.Tx) error {
			for _, table := range []string{"rollup_day", "rollup_day_dim", "visitor_day", "cube_day", "verified_page_day"} {
				if _, err := tx.Exec(t.Context(), `delete from `+table+` where day=$1 and site_id=1`, day); err != nil {
					return err
				}
			}
			_, err := tx.Exec(t.Context(), statement.sql, statement.args...)
			return err
		})
		if err == nil || !strings.Contains(err.Error(), "the totals of day 2026-10-07 of site 1 are final") {
			t.Errorf("%s: %v", name, err)
		}
		if after := totalsOf(t, pool, 1); after != before {
			t.Errorf("%s: the final totals changed to\n%s", name, after)
		}
	}
	// A purge, an erasure and a late event put days on the list. The first two then close
	// the days that the statement returns.
	rows, err := pool.Query(t.Context(), `insert into dirty_day(site_id,day,reason) select site_id,day,'data_purge' from day_close
		on conflict (site_id,day) do update set reason=excluded.reason returning site_id`)
	if err != nil {
		t.Fatal(err)
	}
	if sites, err := pgx.CollectRows(rows, pgx.RowTo[int32]); err != nil || len(sites) != 1 || sites[0] != 2 {
		t.Errorf("days to close again: of sites %v, %v; want only site 2", sites, err)
	}
	// Other changes of the row stay possible.
	exec(t, pool, `update day_close set closed_at=now() where site_id=1`)
	exec(t, pool, `delete from day_close where site_id=1`)
}

// A day can be marked, and its record changed, in every week and every time zone of the
// database, also in one other than that of the server that has marked it.
func TestMarksInTheWeeksWhenTheClocksChange(t *testing.T) {
	pool, _ := testpg.New(t)
	for _, zone := range []string{"UTC", "Europe/Berlin", "America/New_York"} {
		conn, err := pool.Acquire(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		defer conn.Release()
		if _, err := conn.Exec(t.Context(), `select set_config('timezone', $1, false)`, zone); err != nil {
			t.Fatal(err)
		}
		// Records of another zone are there from the second round on.
		if _, err := conn.Exec(t.Context(), `update detail_removal_day set began_at=due_at`); err != nil {
			t.Errorf("begin in %s: %v", zone, err)
		}
		// The clocks change on 8 March, 29 March, 25 October and 1 November 2026.
		for at := time.Date(2026, 3, 1, 12, 0, 0, 0, time.UTC); at.Year() == 2026; at = at.AddDate(0, 0, 1) {
			// As MarkDetailsRemoved does it.
			if _, err := conn.Exec(t.Context(), `insert into detail_removal_day(site_id,day,marked_at,marked_by,due_at,version,program,checksum,marked_with,own_day)
				values ($3,$1,$2,'job',$2::timestamptz+$4::interval,1,'test','1:','{}',true)`, at, at, len(zone), closer.UnmarkTime); err != nil {
				t.Errorf("mark at %s in %s: %v", at.Format(time.DateOnly), zone, err)
			}
		}
	}
}

func TestWebVitalsInCountedSteps(t *testing.T) {
	pool, _ := testpg.New(t)
	loadFixture(t, pool)
	ctx := t.Context()
	day := fixtureDays()[1]
	// Visit 11 also has a purchase. Visit 20 counted Web Vitals in the old way.
	exec(t, pool, `insert into dict(kind,id,value) values (7,45,'Web Vitals'), (7,46,'Signup');
		update sessions set start='2026-10-07 23:59Z', last='2026-10-07 23:59Z' where session_id=30;
		update events set ts='2026-10-07 23:59Z' where session_id=30;
		insert into events(site_id,retention_class,local_day,ts,visitor_id,session_id,kind,name_id)
		select site_id,retention_class,local_day,last,visitor_id,session_id,1,45 from sessions where site_id=1;
		update sessions set events=1 where session_id=20;
		update events set local_day='2026-10-08', ts='2026-10-08 00:01Z' where session_id=30 and kind=1`)
	if _, err := closer.CloseDay(ctx, pool, []int32{1}, day); err != nil {
		t.Fatal(err)
	}
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		return closer.RepairVisitors(ctx, tx, 1, []time.Time{day}, []int64{100})
	}); err != nil {
		t.Fatal(err)
	}
	check := func(day time.Time, want int64) {
		t.Helper()
		if got, err := closer.NotCountedVisits(ctx, pool, 1, day); err != nil || got != want {
			t.Fatalf("%s: %d unproven visits, want %d, error %v", day, got, want, err)
		}
	}
	check(day, 0)
	// A late event fits the old count of 20 if Web Vitals are simply subtracted.
	exec(t, pool, `insert into events(site_id,retention_class,local_day,ts,visitor_id,session_id,kind,name_id)
		select site_id,retention_class,local_day,last,visitor_id,session_id,1,46 from sessions where session_id in (10,11,20)`)
	check(day, 3)
	storeRollupLayout(t, pool, closer.NewRollupLayout(currentRollupDimensions, closer.RollupCounterColumns()), 0)
	if _, err := closer.NewRollupBackfill(pool, currentLayout, nil).Run(ctx); err != nil {
		t.Fatal(err)
	}
	var rebuilt int
	if err := pool.QueryRow(ctx, `select count(*) from sessions_closed where -46=any(seq)`).Scan(&rebuilt); err != nil || rebuilt != 3 {
		t.Fatalf("late events rebuilt into %d visits, want 3, error %v", rebuilt, err)
	}
	check(day, 3)
	if err := closer.KeepProofs(ctx, pool, 1, day); err != nil {
		t.Fatal(err)
	}
	exec(t, pool, `delete from sessions_closed where session_id=30`)
	next := day.AddDate(0, 0, 1)
	check(next, 0)
	exec(t, pool, `insert into events select * from events where session_id=30 and kind=1`)
	check(next, 0) // A late measurement keeps no day.
	exec(t, pool, `insert into events(site_id,retention_class,local_day,ts,visitor_id,session_id,kind,name_id)
		select site_id,retention_class,local_day,ts,visitor_id,session_id,1,46 from events where session_id=30 and kind=1 limit 1`)
	check(next, 1)
}

func TestTrimVisitWithOnlyWebVitalsLeft(t *testing.T) {
	pool, _ := testpg.New(t)
	loadFixture(t, pool)
	ctx := t.Context()
	day := fixtureDays()[1]
	exec(t, pool, `insert into orgs(id,name,slug) overriding system value values (1,'Closer','closer');
		insert into sites(id,org_id,public_id,name,timezone,retention_class) overriding system value values (1,1,'closersite01','Closer','UTC',30);
		insert into profiles(id,site_id,external_id,first_seen_at,last_seen_at) overriding system value
		values (2,1,'other','2026-10-07 14:00Z','2026-10-07 14:01Z');
		insert into dict(kind,id,value) values (7,45,'Web Vitals');
		insert into events(site_id,retention_class,local_day,ts,visitor_id,session_id,kind,name_id,profile_id)
		values (1,30,'2026-10-07','2026-10-07 14:01Z',200,20,1,45,2)`)
	if _, err := closer.CloseDay(ctx, pool, []int32{1}, day); err != nil {
		t.Fatal(err)
	}
	exec(t, pool, `delete from events where session_id=20 and kind=0`)
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		if err := closer.LockRollupRefresh(ctx, tx); err != nil {
			return err
		}
		_, err := closer.TrimClosedSessions(ctx, tx, 1, 1, day, []int64{20})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	var left bool
	if err := pool.QueryRow(ctx, `select exists (select 1 from sessions_closed where session_id=20)`).Scan(&left); err != nil || left {
		t.Fatalf("visit left after its only page was erased: %v, error %v", left, err)
	}
}

func TestUnflaggedMixedVisitOverMidnight(t *testing.T) {
	pool, _ := testpg.New(t)
	loadFixture(t, pool)
	ctx := t.Context()
	day := fixtureDays()[1]
	next := day.AddDate(0, 0, 1)
	exec(t, pool, `insert into dict(kind,id,value) values (7,45,'Web Vitals'),(7,100,'Purchase');
		update sessions set start='2026-10-07 23:59Z', last='2026-10-07 23:59Z' where session_id=30;
		update events set ts='2026-10-07 23:59Z' where session_id=30;
		update sessions set start='2026-10-07 23:59Z', last='2026-10-08 00:01Z' where session_id=11;
		update events set local_day='2026-10-08', ts='2026-10-08 00:01Z' where session_id=11;
		update sessions set pageviews=1, entry_path=5, exit_path=5 where session_id=11;
		insert into events(site_id,retention_class,local_day,ts,visitor_id,session_id,kind,path_id)
		select site_id,retention_class,local_day,start,visitor_id,session_id,0,5 from sessions where session_id=11;
		insert into events(site_id,retention_class,local_day,ts,visitor_id,session_id,kind,name_id)
		select site_id,retention_class,local_day,start,visitor_id,session_id,1,45 from sessions where session_id=11`)
	if _, err := closer.CloseDay(ctx, pool, []int32{1}, day); err != nil {
		t.Fatal(err)
	}
	exec(t, pool, `update sessions_closed set seq=seq||array[-45], seq_at=seq_at||started_at,
		seq_engage=seq_engage||array[0], seq_scroll=seq_scroll||array[0::smallint] where session_id=11`)
	check := func(on time.Time, want int64) {
		t.Helper()
		if got, err := closer.NotCountedVisits(ctx, pool, 1, on); err != nil || got != want {
			t.Fatalf("%s: %d unproven visits, want %d, error %v", on, got, want, err)
		}
	}
	check(day, 0)
	check(next, 0)
	exec(t, pool, `update sessions_closed set duration_ms=0 where session_id=11`)
	check(next, 1)
	exec(t, pool, `update sessions_closed set duration_ms=120000 where session_id=11`)
	for _, change := range []string{
		"revenue_micros=0", "revenue_currency='EUR'", "props=null", "event_source_id=0", "name_id=45",
	} {
		exec(t, pool, `update custom_closed set `+change+` where session_id=11 and name_id=100`)
		check(day, 1)
		check(next, 1)
		exec(t, pool, `update custom_closed set revenue_micros=12345678, revenue_currency='USD', props='{"plan":"pro"}',
			event_source_id=11, name_id=100 where session_id=11 and revenue_currency is not null`)
	}
	if err := closer.KeepProofs(ctx, pool, 1, day); err != nil {
		t.Fatal(err)
	}
	exec(t, pool, `delete from sessions_closed where session_id=11; delete from custom_closed where session_id=11`)
	check(next, 0)
	exec(t, pool, `insert into events select * from events where session_id=11 and name_id=100`)
	check(next, 1)
}
