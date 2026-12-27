package closer_test

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/closer"
	"supermetry/internal/db"
	"supermetry/internal/retention"
	"supermetry/internal/testpg"
)

var (
	legacyRollupDimensions  = []int16{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11}
	currentRollupDimensions = []int16{1, 2, 3, 4, 5, 6, 7, 8, 9, 10, 11, 12, 13, 14, 15, 16, 17, 18}
	currentLayout           = closer.NewRollupLayout(currentRollupDimensions, append(closer.RollupCounterColumns(), "custom_closed.session_id", "sessions_closed.seq_at"))
	legacyLayout            = closer.NewRollupLayout(legacyRollupDimensions, append(closer.RollupCounterColumns(), "custom_closed.session_id", "sessions_closed.seq_at"))
)

func storeRollupLayout(t *testing.T, pool *pgxpool.Pool, layout closer.RollupLayout, done int) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), `
		insert into rollup_state(singleton, layout_version, dimension_set, counter_set,
		  days_done, total_days, started_at, finished_at)
		values (true, $1, $2, $3, $4, $4, now(), now())`,
		layout.Version(), layout.Dimensions, layout.Counters, done); err != nil {
		t.Fatal(err)
	}
}

func TestRollupBackfillDimensionChangeRebuildsOnlyNewDimensions(t *testing.T) {
	pool, _ := testpg.New(t)
	closeBackfillFixture(t, pool)
	ctx := context.Background()

	if _, err := pool.Exec(ctx, `
		create table expected_new_rollups as
		select * from rollup_day_dim where dim = any($1::int2[])`, []int16{12, 13, 14, 15, 16, 17, 18}); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `delete from rollup_day_dim where dim = any($1::int2[])`, []int16{12, 13, 14, 15, 16, 17, 18}); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `update rollup_day_dim set visitors=999 where site_id=1 and day='2026-10-07' and dim=2`); err != nil {
		t.Fatal(err)
	}
	storeRollupLayout(t, pool, legacyLayout, 0)

	backfill := closer.NewRollupBackfill(pool, currentLayout, nil)
	progress, err := backfill.Run(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if progress.Running || progress.DaysDone != 2 || progress.TotalDays != 2 {
		t.Fatalf("progress = %+v, want finished 2/2", progress)
	}

	var changed, difference int
	if err := pool.QueryRow(ctx, `select visitors from rollup_day_dim where site_id=1 and day='2026-10-07' and dim=2`).Scan(&changed); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `
		select count(*) from (
		  (select * from expected_new_rollups except select * from rollup_day_dim where dim=any($1::int2[]))
		  union all
		  (select * from rollup_day_dim where dim=any($1::int2[]) except select * from expected_new_rollups)
		) differences`, []int16{12, 13, 14, 15, 16, 17, 18}).Scan(&difference); err != nil {
		t.Fatal(err)
	}
	if changed != 999 {
		t.Fatalf("existing dimension visitors = %d, want preserved sentinel 999", changed)
	}
	if difference != 0 {
		t.Fatalf("selective backfill differs from full recompute by %d rows", difference)
	}
}

func TestRollupBackfillCounterChangeRunsFullRecompute(t *testing.T) {
	pool, _ := testpg.New(t)
	closeBackfillFixture(t, pool)
	ctx := context.Background()
	tables := []string{"rollup_day", "rollup_day_dim", "rollup_month_dim", "rollup_block_dim"}
	for _, table := range tables {
		if _, err := pool.Exec(ctx, `create table expected_`+table+` as select * from `+table); err != nil {
			t.Fatal(err)
		}
	}
	// Days closed before the engaged_n counter existed keep its default 0;
	// other counters may also be stale, so every row must be rebuilt.
	if _, err := pool.Exec(ctx, `
		update rollup_day_dim set engaged_n=0;
		update rollup_day_dim set visitors=999 where site_id=1 and dim=2;
		update rollup_day set pageviews=999 where site_id=2`); err != nil {
		t.Fatal(err)
	}
	withoutEngaged := closer.NewRollupLayout(currentRollupDimensions,
		slices.DeleteFunc(closer.RollupCounterColumns(), func(c string) bool { return c == "engaged_n" }))
	storeRollupLayout(t, pool, withoutEngaged, 0)

	progress, err := closer.NewRollupBackfill(pool, currentLayout, nil).Run(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if progress.Running || progress.DaysDone != 2 || progress.TotalDays != 2 {
		t.Fatalf("progress = %+v, want finished 2/2", progress)
	}
	for _, table := range tables {
		var difference int
		if err := pool.QueryRow(ctx, `
			select count(*) from (
			  (select * from expected_`+table+` except select * from `+table+`)
			  union all
			  (select * from `+table+` except select * from expected_`+table+`)
			) differences`).Scan(&difference); err != nil {
			t.Fatal(err)
		}
		if difference != 0 {
			t.Fatalf("%s differs from a full recompute by %d rows", table, difference)
		}
	}
	// Hand-computed: site 1 viewed paths 1 and 2, site 2 path 3, each with
	// positive engagement, so each path row counts one engaged session.
	var engaged, pathRows int
	if err := pool.QueryRow(ctx, `
		select coalesce(sum(engaged_n),0), count(*) from rollup_day_dim where dim=1`).Scan(&engaged, &pathRows); err != nil {
		t.Fatal(err)
	}
	if engaged != 3 || pathRows != 3 {
		t.Fatalf("path engaged_n=%d rows=%d, want 3 and 3", engaged, pathRows)
	}
	var version string
	if err := pool.QueryRow(ctx, `select layout_version from rollup_state where singleton and pending_layout_version is null`).Scan(&version); err != nil {
		t.Fatal(err)
	}
	if version != currentLayout.Version() {
		t.Fatalf("stored version = %q, want current %q", version, currentLayout.Version())
	}
}

func TestRollupBackfillRebuildsCustomSessionProjectionWhenRawDayIsComplete(t *testing.T) {
	pool, _ := testpg.New(t)
	loadFixture(t, pool)
	ctx := context.Background()
	if _, err := closer.CloseDay(ctx, pool, []int32{1}, utc(2026, 10, 7, 0, 0)); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `update custom_closed set session_id=null where site_id=1 and day='2026-10-07'`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `
insert into events(site_id,retention_class,local_day,ts,visitor_id,session_id,kind,name_id,path_id)
values (1,30,null,'2026-10-07 10:00:45Z',101,10,1,101,1)`); err != nil {
		t.Fatal(err)
	}
	var unaffectedSeq, unaffectedEngage []int32
	var unaffectedScroll []int16
	if err := pool.QueryRow(ctx, `
		select seq,seq_engage,seq_scroll from sessions_closed
		where site_id=1 and day='2026-10-07' and session_id=20`).Scan(
		&unaffectedSeq, &unaffectedEngage, &unaffectedScroll,
	); err != nil {
		t.Fatal(err)
	}
	oldLayout := closer.NewRollupLayout(currentRollupDimensions, closer.RollupCounterColumns())
	storeRollupLayout(t, pool, oldLayout, 0)

	if _, err := closer.NewRollupBackfill(pool, currentLayout, nil).Run(ctx); err != nil {
		t.Fatal(err)
	}
	var sessionID *int64
	if err := pool.QueryRow(ctx, `select session_id from custom_closed where site_id=1 and day='2026-10-07' and name_id=100`).Scan(&sessionID); err != nil {
		t.Fatal(err)
	}
	if sessionID == nil || *sessionID != 11 {
		t.Fatalf("custom session_id=%v, want 11 after projection backfill", sessionID)
	}
	var seq, seqEngage []int32
	var seqScroll []int16
	var seqAt []time.Time
	if err := pool.QueryRow(ctx, `
		select seq,seq_engage,seq_scroll,seq_at from sessions_closed
		where site_id=1 and day='2026-10-07' and session_id=10`).Scan(
		&seq, &seqEngage, &seqScroll, &seqAt,
	); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(seq, []int32{7, 11, -101}) {
		t.Fatalf("rebuilt seq=%v, want page flags preserved in [7 11 -101]", seq)
	}
	if !reflect.DeepEqual(seqEngage, []int32{1_000, 4_000, 0}) || !reflect.DeepEqual(seqScroll, []int16{25, 80, 0}) {
		t.Fatalf("rebuilt seq_engage=%v seq_scroll=%v, want aligned engagement and scroll", seqEngage, seqScroll)
	}
	if len(seqAt) != len(seq) || len(seqEngage) != len(seq) || len(seqScroll) != len(seq) {
		t.Fatalf("rebuilt sequence cardinalities seq=%d engage=%d scroll=%d at=%d, want all equal", len(seq), len(seqEngage), len(seqScroll), len(seqAt))
	}

	var gotUnaffectedSeq, gotUnaffectedEngage []int32
	var gotUnaffectedScroll []int16
	if err := pool.QueryRow(ctx, `
		select seq,seq_engage,seq_scroll from sessions_closed
		where site_id=1 and day='2026-10-07' and session_id=20`).Scan(
		&gotUnaffectedSeq, &gotUnaffectedEngage, &gotUnaffectedScroll,
	); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(gotUnaffectedSeq, unaffectedSeq) ||
		!reflect.DeepEqual(gotUnaffectedEngage, unaffectedEngage) ||
		!reflect.DeepEqual(gotUnaffectedScroll, unaffectedScroll) {
		t.Fatalf("unaffected session changed from seq=%v engage=%v scroll=%v to seq=%v engage=%v scroll=%v",
			unaffectedSeq, unaffectedEngage, unaffectedScroll,
			gotUnaffectedSeq, gotUnaffectedEngage, gotUnaffectedScroll)
	}
	if !reflect.DeepEqual(gotUnaffectedSeq, []int32{7}) ||
		!reflect.DeepEqual(gotUnaffectedEngage, []int32{0}) ||
		!reflect.DeepEqual(gotUnaffectedScroll, []int16{0}) {
		t.Fatalf("unaffected session seq=%v engage=%v scroll=%v, want [7]/[0]/[0]",
			gotUnaffectedSeq, gotUnaffectedEngage, gotUnaffectedScroll)
	}
	var rebuiltCustom int
	if err := pool.QueryRow(ctx, `select count(*) from custom_closed where site_id=1 and day='2026-10-07' and name_id=101`).Scan(&rebuiltCustom); err != nil {
		t.Fatal(err)
	}
	if rebuiltCustom != 1 {
		t.Fatalf("null-local_day custom rows=%d, want 1", rebuiltCustom)
	}

	type pathRollup struct {
		pathID       int32
		visitors     int64
		visits       int64
		pageviews    int64
		bounces      int64
		engagementMS int64
		scrollSum    int64
		scrollN      int64
	}
	rows, err := pool.Query(ctx, `
		select value_id,visitors,visits,pageviews,bounces,engagement_ms,scroll_sum,scroll_n
		from rollup_day_dim
		where site_id=1 and day='2026-10-07' and dim=1
		order by value_id`)
	if err != nil {
		t.Fatal(err)
	}
	rollups := make([]pathRollup, 0, 2)
	for rows.Next() {
		var rollup pathRollup
		if err := rows.Scan(&rollup.pathID, &rollup.visitors, &rollup.visits, &rollup.pageviews,
			&rollup.bounces, &rollup.engagementMS, &rollup.scrollSum, &rollup.scrollN); err != nil {
			rows.Close()
			t.Fatal(err)
		}
		rollups = append(rollups, rollup)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		t.Fatal(err)
	}
	rows.Close()
	wantRollups := []pathRollup{
		{pathID: 1, visitors: 2, visits: 2, pageviews: 2, bounces: 1, engagementMS: 1_000, scrollSum: 25, scrollN: 1},
		{pathID: 2, visitors: 1, visits: 1, pageviews: 1, engagementMS: 4_000, scrollSum: 80, scrollN: 1},
	}
	if !reflect.DeepEqual(rollups, wantRollups) {
		t.Fatalf("path rollups=%+v, want %+v", rollups, wantRollups)
	}
}

func TestRollupBackfillResumesAfterInterruption(t *testing.T) {
	pool, _ := testpg.New(t)
	closeBackfillFixture(t, pool)
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `delete from rollup_day_dim where dim >= 12`); err != nil {
		t.Fatal(err)
	}
	storeRollupLayout(t, pool, legacyLayout, 0)

	pauses := 0
	interrupted := closer.NewRollupBackfill(pool, currentLayout, func(context.Context) error {
		pauses++
		return context.Canceled
	})
	progress, err := interrupted.Run(ctx)
	if err != nil {
		t.Fatalf("cancelled backfill: %v", err)
	}
	if progress.DaysDone != 1 || !progress.Running || pauses != 1 {
		t.Fatalf("interrupted progress=%+v pauses=%d, want running 1/2 and one pause", progress, pauses)
	}

	resumed := closer.NewRollupBackfill(pool, currentLayout, nil)
	progress, err = resumed.Run(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if progress.Running || progress.DaysDone != 2 || progress.TotalDays != 2 {
		t.Fatalf("resumed progress = %+v, want finished 2/2", progress)
	}
	var rows int
	if err := pool.QueryRow(ctx, `select count(*) from rollup_day_dim where day='2026-10-07' and dim=12`).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if rows != 2 {
		t.Fatalf("browser-version rows after resume = %d, want one per site", rows)
	}
}

// leftTotals counts what is stored for a site besides its visits.
func leftTotals(t *testing.T, pool *pgxpool.Pool, site int32) map[string]int {
	t.Helper()
	left := map[string]int{}
	for _, table := range []string{"rollup_day", "rollup_day_dim", "rollup_month_dim", "rollup_month_done", "rollup_block_dim", "rollup_block_done", "cube_day", "visitor_day", "verified_page_day", "day_close"} {
		var rows int
		if err := pool.QueryRow(t.Context(), `select count(*) from `+table+` where site_id=$1`, site).Scan(&rows); err != nil {
			t.Fatal(err)
		}
		if rows != 0 {
			left[table] = rows
		}
	}
	return left
}

// An erase can end between two days of the backfill, which has listed its days before.
func TestRollupBackfillLeavesNothingOfAnErasedProject(t *testing.T) {
	for name, layout := range map[string]closer.RollupLayout{"some dimensions": legacyLayout, "everything": closer.NewRollupLayout(currentLayout.Dimensions, []string{"visitors"})} {
		t.Run(name, func(t *testing.T) {
			pool, _ := testpg.New(t)
			closeBackfillFixture(t, pool)
			storeRollupLayout(t, pool, layout, 0)
			erased := 0
			progress, err := closer.NewRollupBackfill(pool, currentLayout, func(ctx context.Context) error {
				if erased++; erased > 1 {
					return nil
				}
				return retention.Erase(ctx, pool, 2, 100, 0)
			}).Run(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if progress.Running || progress.DaysDone != 2 || erased == 0 {
				t.Fatalf("progress = %+v after %d erases, want finished 2/2", progress, erased)
			}
			if left := leftTotals(t, pool, 2); len(left) != 0 {
				t.Errorf("rows of the erased project: %v", left)
			}
			if left := leftTotals(t, pool, 1); left["rollup_block_done"] == 0 {
				t.Errorf("the other project has %v", left)
			}
		})
	}
}

// The erase of a project meets a day that is being rebuilt.
func TestEraseWaitsForADayThatIsRebuilt(t *testing.T) {
	pool, _ := testpg.New(t)
	closeBackfillFixture(t, pool)
	const gate = 4711
	if _, err := pool.Exec(t.Context(), `create function wait_at_gate() returns trigger language plpgsql as $$
		begin perform pg_advisory_xact_lock_shared(4711); return null; end $$;
		create trigger wait_at_gate after insert on rollup_block_done for each statement execute function wait_at_gate()`); err != nil {
		t.Fatal(err)
	}
	closed, err := pool.Begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer closed.Rollback(context.Background())
	if _, err := closed.Exec(t.Context(), `select pg_advisory_xact_lock($1)`, gate); err != nil {
		t.Fatal(err)
	}
	waiting := func(want int) {
		t.Helper()
		for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(10 * time.Millisecond) {
			var n int
			if err := pool.QueryRow(t.Context(), `select count(*) from pg_stat_activity where datname=current_database() and wait_event_type='Lock'`).Scan(&n); err != nil {
				t.Fatal(err)
			}
			if n == want {
				return
			}
			if time.Now().After(deadline) {
				t.Fatalf("%d connections wait, want %d", n, want)
			}
		}
	}
	rebuilt, erased := make(chan error, 1), make(chan error, 1)
	go func() { _, err := closer.RecomputeRollups(t.Context(), pool); rebuilt <- err }()
	waiting(1)
	go func() { erased <- retention.Erase(t.Context(), pool, 2, 100, 0) }()
	waiting(2)
	if err := closed.Rollback(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := errors.Join(<-rebuilt, <-erased); err != nil {
		t.Fatal(err)
	}
	if left := leftTotals(t, pool, 2); len(left) != 0 {
		t.Errorf("rows of the erased project: %v", left)
	}
}

func TestRollupBackfillNoOpWhenDimensionSetIsUnchanged(t *testing.T) {
	pool, _ := testpg.New(t)
	ctx := context.Background()
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	storeRollupLayout(t, pool, currentLayout, 7)
	backfill := closer.NewRollupBackfill(pool, currentLayout, func(context.Context) error {
		t.Fatal("unchanged dimension set performed work")
		return nil
	})

	progress, err := backfill.Run(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if progress.Running || progress.DaysDone != 7 || progress.TotalDays != 7 {
		t.Fatalf("progress = %+v, want preserved finished 7/7", progress)
	}
}

func TestRollupBackfillFreshInstallStoresDimensionSetWithoutWork(t *testing.T) {
	pool, _ := testpg.New(t)
	if err := db.Migrate(context.Background(), pool); err != nil {
		t.Fatal(err)
	}
	backfill := closer.NewRollupBackfill(pool, currentLayout, nil)

	progress, err := backfill.Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if progress.Running || progress.DaysDone != 0 || progress.TotalDays != 0 {
		t.Fatalf("progress = %+v, want finished 0/0", progress)
	}
	var stored []int16
	var counters []string
	var version string
	if err := pool.QueryRow(context.Background(), `
		select dimension_set, counter_set, layout_version from rollup_state where singleton`).Scan(
		&stored, &counters, &version); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(stored, currentRollupDimensions) || !reflect.DeepEqual(counters, currentLayout.Counters) {
		t.Fatalf("stored layout = %v %v, want %+v", stored, counters, currentLayout)
	}
	if version != currentLayout.Version() {
		t.Fatalf("stored layout version = %q, want %q", version, currentLayout.Version())
	}
}

func TestRollupBackfillShutdownCancelsPauseCleanly(t *testing.T) {
	pool, _ := testpg.New(t)
	closeBackfillFixture(t, pool)
	ctx, cancel := context.WithCancel(context.Background())
	backfill := closer.NewRollupBackfill(pool, currentLayout, func(ctx context.Context) error {
		cancel()
		<-ctx.Done()
		return ctx.Err()
	})

	progress, err := backfill.Run(ctx)
	if err != nil && !errors.Is(err, context.Canceled) {
		t.Fatalf("shutdown error = %v, want nil or context cancellation", err)
	}
	if progress.DaysDone != 1 || !progress.Running {
		t.Fatalf("shutdown progress = %+v, want resumable 1/2", progress)
	}
}

func TestRollupBackfillJobRunsOnStartup(t *testing.T) {
	job := closer.NewRollupBackfill(nil, currentLayout, nil).Job()
	if job.Name != "rollup-backfill" || !job.RunOnStart || job.Every != 5*time.Minute {
		t.Fatalf("job = %+v, want startup rollup-backfill every five minutes", job)
	}
}

func closeBackfillFixture(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	ctx := context.Background()
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `
		create table sessions_closed_202610 partition of sessions_closed
		  for values from ('2026-10-01') to ('2026-11-01');
		create table rollup_day_202610 partition of rollup_day
		  for values from ('2026-10-01') to ('2026-11-01');
		create table rollup_day_dim_202610 partition of rollup_day_dim
		  for values from ('2026-10-01') to ('2026-11-01');
		insert into sessions_closed (
		  site_id, day, visitor_id, session_id, started_at,
		  source_id, utm_source_id, medium_id, campaign_id, country,
		  region_id, city_id, browser_id, os_id, browser_ver_id, os_ver_id,
		  language_id, hostname_id, screen_bucket, device, entry_path, exit_path,
		  pageviews, custom, duration_ms, engagement_ms, vd_n, flags,
		  seq, seq_engage, seq_scroll
		) values
		  (1,'2026-10-07',101,1001,'2026-10-07 09:00Z',
		   10,11,12,13,'IN',61,71,20,30,21,31,41,51,2,1,1,2,
		   2,0,1000,500,1,255,'{7,11}','{100,200}','{25,80}'),
		  (2,'2026-10-07',201,2001,'2026-10-07 10:00Z',
		   110,111,112,113,'US',161,171,120,130,121,131,141,151,3,2,3,3,
		   1,0,2000,600,1,255,'{15}','{300}','{50}');
		insert into day_close(site_id,day,status,version,closed_at,rows,duration_ms)
		values (1,'2026-10-07','done',1,now(),1,1),
		       (2,'2026-10-07','done',1,now(),1,1)`); err != nil {
		t.Fatal(err)
	}
	if days, err := closer.RecomputeRollups(ctx, pool); err != nil {
		t.Fatal(err)
	} else if days != 1 {
		t.Fatalf("fixture full recompute days = %d, want 1", days)
	}
}
