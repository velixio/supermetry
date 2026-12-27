package retention_test

import (
	"context"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/db"
	"supermetry/internal/retention"
	"supermetry/internal/testpg"
)

// whileDetaching runs detach, which detaches the partition concurrently, and calls then once
// PostgreSQL waits in the middle of it for a transaction that uses the partition. It returns
// the error of detach.
func whileDetaching(t *testing.T, pool *pgxpool.Pool, partition string, detach func(context.Context) error, then func(stop func())) error {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- detach(ctx) }()
	for deadline := time.Now().Add(20 * time.Second); ; time.Sleep(5 * time.Millisecond) {
		var pending bool
		if err := pool.QueryRow(ctx, `select exists(select 1 from pg_inherits where inhrelid=to_regclass($1) and inhdetachpending)`, partition).Scan(&pending); err != nil {
			t.Fatal(err)
		}
		if pending {
			break
		}
		select {
		case err := <-done:
			t.Fatalf("%s was not detached, or nothing held that up: %v", partition, err)
		default:
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s is not being detached", partition)
		}
	}
	then(cancel)
	return <-done
}

// stopDetach ends the connection of detach in the middle, while it waits for a reader.
func stopDetach(t *testing.T, pool *pgxpool.Pool, partition string, detach func(context.Context) error) {
	t.Helper()
	reader := use(t, pool, `select count(*) from `+partition)
	defer func() { _ = reader.Rollback(context.Background()) }() // before the next detach
	if err := whileDetaching(t, pool, partition, detach, func(stop func()) { stop() }); err == nil {
		t.Fatal("the detaching was not interrupted")
	}
}

// use runs sql in a transaction that stays open.
func use(t *testing.T, pool *pgxpool.Pool, sql string) pgx.Tx {
	t.Helper()
	tx, err := pool.Begin(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
	if _, err := tx.Exec(context.Background(), sql); err != nil {
		t.Fatal(err)
	}
	return tx
}

func partitionsOfFortyDays(t *testing.T) (*pgxpool.Pool, time.Time) {
	t.Helper()
	pool, _ := testpg.New(t)
	ctx := context.Background()
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 10, 7, 3, 0, 0, 0, time.UTC)
	if err := db.EnsurePartitions(ctx, pool, now.AddDate(0, 0, -40), now.AddDate(0, 0, 1)); err != nil {
		t.Fatal(err)
	}
	return pool, now
}

// PostgreSQL detaches no other partition of the table until the first one is finished.
func TestRunFinishesAPartitionThatAStoppedRunLeft(t *testing.T) {
	pool, now := partitionsOfFortyDays(t)
	ctx := context.Background()
	const first = "events_r30_20260828"
	stopDetach(t, pool, first, func(ctx context.Context) error {
		_, err := retention.Run(ctx, pool, now)
		return err
	})
	var marked bool
	if err := pool.QueryRow(ctx, `select obj_description(oid,'pg_class')=format('supermetry:retention:v1 %s events_r30 %s %s 2026-08-28 2026-08-29',
		relnamespace::oid,'events_r30'::regclass::oid,oid) from pg_class where oid=$1::text::regclass`, first).Scan(&marked); err != nil || !marked {
		t.Fatalf("missing committed mark after interruption: %v", err)
	}
	dropped, err := retention.Run(ctx, pool, now)
	if err != nil {
		t.Fatal(err)
	}
	if dropped[0] != first || !slices.Contains(dropped, "events_r30_20260829") || !containsPrefix(dropped, "sessions_r7_") {
		t.Errorf("dropped %v", dropped)
	}
	if exists(t, pool, first) {
		t.Errorf("%s is still there", first)
	}
	if dropped, err = retention.Run(ctx, pool, now); err != nil || len(dropped) != 0 {
		t.Errorf("the next run dropped %v, %v", dropped, err)
	}
}

// stopAt ends the run before the first statement that matches.
type stopAt struct{ *regexp.Regexp }

func (at stopAt) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if at.MatchString(data.SQL) {
		stopped, cancel := context.WithCancel(ctx)
		cancel()
		return stopped
	}
	return ctx
}

func (stopAt) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func stoppingPool(t *testing.T, pool *pgxpool.Pool, statement string) *pgxpool.Pool {
	t.Helper()
	config := pool.Config()
	config.ConnConfig.Tracer = stopAt{regexp.MustCompile(statement)}
	stopping, err := pgxpool.NewWithConfig(context.Background(), config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stopping.Close)
	return stopping
}

func TestRunDropsWhatAStoppedRunHasDetached(t *testing.T) {
	pool, now := partitionsOfFortyDays(t)
	ctx := context.Background()
	const detached, byHand, other = "events_r30_20260829", "sessions_r7_20260829", "events_copy_20260829"
	for _, sql := range []string{
		`alter table sessions_r7 detach partition ` + byHand,
		`create table ` + other + ` (like events)`,
	} {
		if _, err := pool.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := retention.Run(ctx, stoppingPool(t, pool, `^DROP TABLE.*`+detached), now); err == nil || !exists(t, pool, detached) {
		t.Fatalf("the run was not stopped: %v", err)
	}
	dropped, err := retention.Run(ctx, pool, now)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(dropped, detached) || exists(t, pool, detached) {
		t.Errorf("%s is still there; dropped %v", detached, dropped)
	}
	for _, kept := range []string{byHand, other} {
		if !exists(t, pool, kept) {
			t.Errorf("%s is gone, but no run has detached it", kept)
		}
	}
}

// An administrator can detach a partition to keep it, and that can stop half way, too.
func TestRunKeepsWhatSomebodyDetachedByHand(t *testing.T) {
	pool, now := partitionsOfFortyDays(t)
	ctx := context.Background()
	for _, sql := range []string{
		`create table if not exists replay_sessions_202609 partition of replay_sessions for values from ('2026-09-01 00:00+00') to ('2026-10-01 00:00+00')`,
		`create table if not exists heatmap_cells_202609 partition of heatmap_cells for values from ('2026-09-01') to ('2026-10-01')`,
		`insert into replay_sessions(site_id,session_id,started_at,last_seen_at,day,blob_key) values (1,1,'2026-09-05 10:00+00','2026-09-05 10:05+00','2026-09-05','key')`,
	} {
		if _, err := pool.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	const forever, expired = "events_rf_202609", "sessions_r7_20260910"
	kept := map[string]string{forever: "events_rf", "events_r365_20260920": "events_r365", "replay_sessions_202609": "replay_sessions", "heatmap_cells_202609": "heatmap_cells"}
	detach := func(partition, parent string) {
		t.Helper()
		stopDetach(t, pool, partition, func(ctx context.Context) error {
			_, err := pool.Exec(ctx, `alter table `+parent+` detach partition `+partition+` concurrently`)
			return err
		})
	}
	for partition, parent := range kept {
		detach(partition, parent)
	}
	detach(expired, "sessions_r7")
	kept[expired] = "sessions_r7"
	for run := range 2 {
		dropped, err := retention.Run(ctx, pool, now)
		if err != nil {
			t.Fatal(err)
		}
		if run == 0 && (slices.Contains(dropped, expired) || !slices.Contains(dropped, "sessions_r7_20260911") || !slices.Contains(dropped, "events_r7_20260910")) {
			t.Errorf("dropped %v, without the expired ones", dropped)
		}
		for partition := range kept {
			if !exists(t, pool, partition) || slices.Contains(dropped, partition) {
				t.Errorf("run %d: %s is gone", run, partition)
			}
		}
		// Data that never expires stays even with the mark.
		if _, err := pool.Exec(ctx, `comment on table `+forever+` is 'supermetry: expired, to be dropped'`); err != nil {
			t.Fatal(err)
		}
	}
	var pending int
	if err := pool.QueryRow(ctx, `select count(*) from pg_inherits where inhdetachpending`).Scan(&pending); err != nil || pending != 0 {
		t.Errorf("%d partitions are still half detached, %v", pending, err)
	}
}

// A month of recordings is dropped when it is empty. A recording can be saved in it meanwhile.
func TestRunKeepsARecordingThatIsSavedMeanwhile(t *testing.T) {
	const month = "replay_sessions_202608"
	const save = `insert into replay_sessions(site_id,session_id,started_at,last_seen_at,day,blob_key) values (1,1,'2026-08-05 10:00+00','2026-08-05 10:05+00','2026-08-05','key')`
	for _, stopped := range []bool{false, true} {
		t.Run(map[bool]string{false: "in one run", true: "after a stopped run"}[stopped], func(t *testing.T) {
			pool, now := partitionsOfFortyDays(t)
			ctx := context.Background()
			if _, err := pool.Exec(ctx, `create table if not exists `+month+` partition of replay_sessions for values from ('2026-08-01 00:00+00') to ('2026-09-01 00:00+00')`); err != nil {
				t.Fatal(err)
			}
			state := func() (text string) {
				t.Helper()
				if err := pool.QueryRow(ctx, `select concat_ws(', ', (select count(*) from replay_sessions)||' recordings',
					pg_get_expr(c.relpartbound,c.oid), obj_description(c.oid,'pg_class')) from pg_class c where c.oid=to_regclass($1)`, month).Scan(&text); err != nil {
					t.Fatal(err)
				}
				return text
			}
			empty := state()
			writer := use(t, pool, save)
			run := func(ctx context.Context) error {
				dropped, err := retention.Run(ctx, pool, now)
				if slices.Contains(dropped, month) {
					t.Error("the month is reported as dropped")
				}
				return err
			}
			err := whileDetaching(t, pool, month, run, func(stop func()) {
				if stopped {
					stop()
				}
				if err := writer.Commit(ctx); err != nil {
					t.Error(err)
				}
			})
			if (err != nil) != stopped {
				t.Fatalf("the run: %v", err)
			}
			for range 2 {
				if err := run(ctx); err != nil {
					t.Fatal(err)
				}
				if got, want := state(), strings.Replace(empty, "0 ", "1 ", 1); got != want {
					t.Errorf("%s, want %s", got, want)
				}
			}
			if _, err := pool.Exec(ctx, `delete from replay_sessions`); err != nil {
				t.Fatal(err)
			}
			if dropped, err := retention.Run(ctx, pool, now); err != nil || !slices.Contains(dropped, month) || exists(t, pool, month) {
				t.Errorf("the empty month is still there; dropped %v, %v", dropped, err)
			}
		})
	}
}

// A stopped run left the month detached, with its mark and a recording in it.
func TestRunAttachesAMonthWithRecordings(t *testing.T) {
	const month, other = "replay_sessions_202608", "recordings_of_august"
	const bounds = ` for values from ('2026-08-01 00:00+00') to ('2026-09-01 00:00+00')`
	const left, whole = "detached, 1 recordings, ", "attached, 1 recordings"
	setup := func(t *testing.T) (*pgxpool.Pool, time.Time, func(string)) {
		t.Helper()
		pool, now := partitionsOfFortyDays(t)
		ctx := context.Background()
		for _, sql := range []string{
			`create table if not exists ` + month + ` partition of replay_sessions` + bounds,
			`insert into replay_sessions(site_id,session_id,started_at,last_seen_at,day,blob_key) values (1,1,'2026-08-05 10:00+00','2026-08-05 10:05+00','2026-08-05','key')`,
			`alter table replay_sessions detach partition ` + month,
			`do $$ begin execute format('comment on table %I is %L', '` + month + `',
				(select format('supermetry:retention:v1 %s replay_sessions %s %s 2026-08-01 2026-09-01',
				 relnamespace::oid,'replay_sessions'::regclass::oid,oid) from pg_class where oid='` + month + `'::regclass)); end $$`,
		} {
			if _, err := pool.Exec(ctx, sql); err != nil {
				t.Fatal(err)
			}
		}
		var mark string
		if err := pool.QueryRow(ctx, `select obj_description($1::text::regclass,'pg_class')`, month).Scan(&mark); err != nil {
			t.Fatal(err)
		}
		check := func(want string) {
			if want == left {
				want += mark
			}
			t.Helper()
			var got string
			if err := pool.QueryRow(ctx, `select concat_ws(', ', case when c.relispartition then 'attached' else 'detached' end,
				(select count(*) from `+month+`)||' recordings', obj_description(c.oid,'pg_class')) from pg_class c where c.oid=to_regclass($1)`, month).Scan(&got); err != nil || got != want {
				t.Errorf("%s, %v; want %s", got, err, want)
			}
		}
		return pool, now, check
	}

	t.Run("an unbound comment cannot reattach recordings", func(t *testing.T) {
		pool, now, check := setup(t)
		if _, err := pool.Exec(t.Context(), `comment on table `+month+` is 'supermetry: expired, to be dropped'`); err != nil {
			t.Fatal(err)
		}
		if _, err := retention.Run(t.Context(), pool, now); err != nil {
			t.Fatal(err)
		}
		check(left + "supermetry: expired, to be dropped")
	})

	t.Run("stopped before the mark is gone", func(t *testing.T) {
		pool, now, check := setup(t)
		check(left)
		if _, err := retention.Run(context.Background(), stoppingPool(t, pool, `^COMMENT ON TABLE.*`+month+`.* IS NULL`), now); err == nil {
			t.Fatal("the run was not stopped")
		}
		check(left)
		if _, err := retention.Run(context.Background(), pool, now); err != nil {
			t.Fatal(err)
		}
		check(whole)
	})

	t.Run("the month has another partition", func(t *testing.T) {
		pool, now, check := setup(t)
		ctx := context.Background()
		for _, sql := range []string{
			`create table ` + other + ` partition of replay_sessions` + bounds,
			`insert into replay_sessions(site_id,session_id,started_at,last_seen_at,day,blob_key) values (1,2,'2026-08-06 10:00+00','2026-08-06 10:05+00','2026-08-06','other')`,
		} {
			if _, err := pool.Exec(ctx, sql); err != nil {
				t.Fatal(err)
			}
		}
		for run := range 2 {
			dropped, err := retention.Run(ctx, pool, now)
			if err != nil {
				t.Fatal(err)
			}
			if slices.Contains(dropped, month) || !exists(t, pool, other) || run == 0 && !slices.Contains(dropped, "events_r30_20260829") {
				t.Errorf("run %d dropped %v", run, dropped)
			}
			check(left)
		}
		// The server has not made the other one, so it stays when it is empty.
		if _, err := pool.Exec(ctx, `delete from `+other); err != nil {
			t.Fatal(err)
		}
		if dropped, err := retention.Run(ctx, pool, now); err != nil || slices.Contains(dropped, other) || !exists(t, pool, other) {
			t.Errorf("dropped %v, %v", dropped, err)
		}
		check(left)
		if _, err := pool.Exec(ctx, `alter table replay_sessions detach partition `+other); err != nil {
			t.Fatal(err)
		}
		if _, err := retention.Run(ctx, pool, now); err != nil {
			t.Fatal(err)
		}
		check(whole)
	})
}

// The server creates a month of recordings with dates, so it begins at midnight in the time
// zone of the database, east and west of UTC.
func TestRunHandlesMonthsOfRecordingsInEveryTimeZone(t *testing.T) {
	const month = "replay_sessions_202608"
	for zone, last := range map[string]string{
		"UTC":              "2026-08-31 23:30+00",
		"Asia/Kolkata":     "2026-08-31 18:00+00", // the month ends at 18:30 UTC
		"America/New_York": "2026-09-01 03:30+00", // at 04:00 UTC of the next day
	} {
		t.Run(zone, func(t *testing.T) {
			ctx := context.Background()
			direct, _ := testpg.New(t)
			pool := inTimeZone(t, direct, zone)
			if err := db.Migrate(ctx, pool); err != nil {
				t.Fatal(err)
			}
			now := time.Date(2026, 10, 7, 3, 0, 0, 0, time.UTC)
			if err := db.EnsureClosedPartitions(ctx, pool, now.AddDate(0, -2, 0), now); err != nil {
				t.Fatal(err)
			}
			months := func() (names string) {
				t.Helper()
				if err := pool.QueryRow(ctx, `select coalesce(string_agg(right(c.relname,6)||' '||pg_get_expr(c.relpartbound,c.oid),', ' order by c.relname),'')
					from pg_inherits i join pg_class c on c.oid=i.inhrelid where i.inhparent='replay_sessions'::regclass`).Scan(&names); err != nil {
					t.Fatal(err)
				}
				return names
			}
			var bounds string
			if err := pool.QueryRow(ctx, `select pg_get_expr(relpartbound,oid) from pg_class where oid=$1::text::regclass`, month).Scan(&bounds); err != nil {
				t.Fatal(err)
			}
			// A recording in the last hours of the month is saved while the month is removed.
			writer := use(t, pool, `insert into replay_sessions(site_id,session_id,started_at,last_seen_at,day,blob_key)
				values (1,1,'`+last+`','`+last+`','2026-08-31','key')`)
			run := func(ctx context.Context) error {
				_, err := retention.Run(ctx, pool, now)
				return err
			}
			if err := whileDetaching(t, pool, month, run, func(stop func()) {
				stop()
				if err := writer.Commit(ctx); err != nil {
					t.Error(err)
				}
			}); err == nil {
				t.Fatal("the run was not stopped")
			}
			if err := run(ctx); err != nil {
				t.Fatal(err)
			}
			got := months()
			if !strings.Contains(got, "202608 "+bounds) || !strings.Contains(got, "202610") {
				t.Errorf("after the run: %s; want 202608 %s and 202610", got, bounds)
			}
			// West of UTC September ends in October, and one more run is needed for it.
			if left := strings.Contains(got, "202609"); left != (zone == "America/New_York") {
				t.Errorf("after the run: %s", got)
			}
			var shown int
			if err := pool.QueryRow(ctx, `select count(*) from replay_sessions`).Scan(&shown); err != nil || shown != 1 {
				t.Errorf("%d recordings, %v; want 1", shown, err)
			}
			// The last hour of the month has a partition again.
			if _, err := pool.Exec(ctx, `insert into replay_sessions(site_id,session_id,started_at,last_seen_at,day,blob_key)
				values (1,2,$1::text::timestamptz,$1::text::timestamptz,'2026-08-31','key')`, last); err != nil {
				t.Error(err)
			}
			if _, err := pool.Exec(ctx, `delete from replay_sessions`); err != nil {
				t.Fatal(err)
			}
			if _, err := retention.Run(ctx, pool, now.AddDate(0, 1, 0)); err != nil {
				t.Fatal(err)
			}
			if got := months(); strings.Contains(got, "202608") || strings.Contains(got, "202609") || strings.Contains(got, "202610") != (zone == "America/New_York") {
				t.Errorf("a month later: %s", got)
			}
		})
	}
}

func inTimeZone(t *testing.T, pool *pgxpool.Pool, zone string) *pgxpool.Pool {
	t.Helper()
	config := pool.Config()
	config.ConnConfig.RuntimeParams["timezone"] = zone
	other, err := pgxpool.NewWithConfig(context.Background(), config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(other.Close)
	return other
}

// The time zone of the database is changed after a run was stopped. A recording from the end of
// the month is then outside of it, which must not hold up the other tables.
func TestRunGoesOnWhenARecordingIsOutsideItsMonth(t *testing.T) {
	const month, saved, other = "replay_sessions_202608", "2026-09-01 03:30+00", "events_r30_20260829"
	utc, now := partitionsOfFortyDays(t)
	newYork := inTimeZone(t, utc, "America/New_York")
	ctx := context.Background()
	for _, sql := range []string{
		`drop table if exists ` + month + `, replay_sessions_202609, replay_sessions_202610`,
		`create table ` + month + ` partition of replay_sessions for values from ('2026-08-01') to ('2026-09-01')`,
	} {
		if _, err := newYork.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	writer := use(t, newYork, `insert into replay_sessions(site_id,session_id,started_at,last_seen_at,day,blob_key)
		values (1,1,'`+saved+`','`+saved+`','2026-08-31','key')`)
	if err := whileDetaching(t, newYork, month, func(ctx context.Context) error {
		_, err := retention.Run(ctx, newYork, now)
		return err
	}, func(stop func()) {
		stop()
		if err := writer.Commit(ctx); err != nil {
			t.Error(err)
		}
	}); err == nil {
		t.Fatal("the run was not stopped")
	}
	// An expired partition that is still there shows that the run goes on.
	if _, err := utc.Exec(ctx, `create table if not exists `+other+` partition of events_r30 for values from ('2026-08-29 00:00+00') to ('2026-08-30 00:00+00')`); err != nil {
		t.Fatal(err)
	}
	attached := func() (yes bool) {
		t.Helper()
		var rows int
		if err := utc.QueryRow(ctx, `select relispartition,(select count(*) from `+month+`) from pg_class where oid=$1::text::regclass`, month).Scan(&yes, &rows); err != nil || rows != 1 {
			t.Fatalf("%d recordings, %v; want 1", rows, err)
		}
		return yes
	}
	for run := range 2 {
		dropped, err := retention.Run(ctx, utc, now)
		if err != nil {
			t.Fatalf("run %d: %v", run, err)
		}
		if run == 0 && !slices.Contains(dropped, other) || slices.Contains(dropped, month) || attached() {
			t.Errorf("run %d dropped %v; the month is attached: %t", run, dropped, attached())
		}
	}
	if _, err := retention.Run(ctx, newYork, now); err != nil {
		t.Fatal(err)
	}
	if !attached() {
		t.Error("the month is not attached again in its own time zone")
	}
}

func exists(t *testing.T, pool *pgxpool.Pool, table string) (found bool) {
	t.Helper()
	if err := pool.QueryRow(context.Background(), `select to_regclass($1) is not null`, table).Scan(&found); err != nil {
		t.Fatal(err)
	}
	return found
}

func TestRunKeepsDetachedRawRowsOfAnotherClass(t *testing.T) {
	for name, insert := range map[string]string{
		"events_r30_20260829":  "(site_id,retention_class,local_day,ts,visitor_id,session_id,kind) values (1,0,'2026-08-29','2026-08-29 12:00+00',1,1,0)",
		"sessions_r7_20260829": "(site_id,retention_class,local_day,start,last,visitor_id,session_id) values (1,0,'2026-08-29','2026-08-29 12:00+00','2026-08-29 12:00+00',1,1)",
	} {
		t.Run(name, func(t *testing.T) {
			pool, now := partitionsOfFortyDays(t)
			ctx := t.Context()
			if _, err := retention.Run(ctx, stoppingPool(t, pool, "^DROP TABLE.*"+name), now); err == nil {
				t.Fatal("drop was not interrupted")
			}
			if _, err := pool.Exec(ctx, `do $$ declare c record; begin
				for c in select conname from pg_constraint where conrelid='`+name+`'::regclass and contype='c' loop
					execute format('alter table `+name+` drop constraint %I',c.conname);
				end loop; end $$; insert into `+name+insert); err != nil {
				t.Fatal(err)
			}
			dropped, err := retention.Run(ctx, pool, now)
			if err != nil || slices.Contains(dropped, name) || !exists(t, pool, name) {
				t.Fatalf("dropped %v, %v", dropped, err)
			}
		})
	}
}

type beforeDropLock struct {
	change func()
}

func (b beforeDropLock) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.HasPrefix(data.SQL, "LOCK TABLE ONLY ") && strings.Contains(data.SQL, "events_r30_20260829") && strings.Contains(data.SQL, "ACCESS EXCLUSIVE") {
		b.change()
	}
	return ctx
}

func (beforeDropLock) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func TestFirstDropChecksDetachedRawRows(t *testing.T) {
	pool, now := partitionsOfFortyDays(t)
	ctx := t.Context()
	const name = "events_r30_20260829"
	config := pool.Config()
	changed := false
	config.ConnConfig.Tracer = beforeDropLock{change: func() {
		if _, err := pool.Exec(ctx, `do $$ declare c record; begin
			for c in select conname from pg_constraint where conrelid='events_r30_20260829'::regclass and contype='c' loop
				execute format('alter table events_r30_20260829 drop constraint %I',c.conname);
			end loop; end $$;
			insert into events_r30_20260829(site_id,retention_class,local_day,ts,visitor_id,session_id,kind)
			values (1,0,'2026-08-29','2026-08-29 12:00+00',1,1,0)`); err != nil {
			t.Fatal(err)
		}
		changed = true
	}}
	traced, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(traced.Close)
	dropped, err := retention.Run(ctx, traced, now)
	if err != nil || !changed || slices.Contains(dropped, name) || !exists(t, pool, name) {
		t.Fatalf("changed %t, dropped %v, %v", changed, dropped, err)
	}
}
