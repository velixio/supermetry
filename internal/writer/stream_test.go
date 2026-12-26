package writer

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"math/rand/v2"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/db"
	"supermetry/internal/dbretry"
	"supermetry/internal/health"
	"supermetry/internal/session"
	"supermetry/internal/testpg"
)

var (
	// The message is in the language of the server, and the detail quotes the row.
	errNoPartition  = &pgconn.PgError{Code: "23514", Routine: "ExecFindPartition", Message: "keine Partition gefunden", Detail: "visitor 4711"}
	errNoPermission = &pgconn.PgError{Code: "42501", Message: "keine Berechtigung", Detail: "visitor 4711"}
)

func recordLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var log bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&log, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	return &log
}

func TestOnlyMissingPermissionsAndPartitionsAreTriedAgain(t *testing.T) {
	for _, code := range []string{"42501", "42P01", "3F000"} {
		if isPermanentWriteError(&pgconn.PgError{Code: code}) {
			t.Errorf("a missing permission (%s) drops rows", code)
		}
	}
	if !missingPartition(fmt.Errorf("copy: %w", errNoPartition)) || missingPartition(&pgconn.PgError{Code: "23514", Routine: "ExecConstraints"}) {
		t.Error("a missing partition is not told from a check constraint")
	}
}

// Two days have no partition. One of them can be made.
func TestAMissingPartitionIsMade(t *testing.T) {
	log := recordLog(t)
	today := time.Now().UTC()
	w := New(nil, nil, 10, time.Millisecond, time.Hour)
	for id, at := range []time.Time{today, today.AddDate(0, 0, 1), today, today.AddDate(0, 0, 2), today.AddDate(0, 0, -40)} {
		w.Enqueue(Event{Hit: session.Hit{TS: at, Retention: db.Ret30}, SessionID: int64(id)})
	}
	exists, tries := map[partition]bool{}, map[partition]int{}
	w.eventRows.create = func(_ context.Context, p partition) error {
		if tries[p]++; p == rawPartition(db.Ret30, today.AddDate(0, 0, 2)) {
			return &pgconn.PgError{Code: "42P17"}
		}
		exists[p] = true
		return nil
	}
	ctx, stop := context.WithCancel(t.Context())
	defer stop()
	written := map[int64]int{}
	poison := PoisonDropped.Load()
	time.AfterFunc(10*time.Second, stop) // if a row is missing
	err := w.runEvents(ctx, func(_ context.Context, rows []Event) error {
		for i := range rows {
			if !exists[eventPartition(&rows[i])] {
				return errNoPartition
			}
		}
		for _, row := range rows {
			written[row.SessionID]++
		}
		if len(written) == 3 {
			stop()
		}
		return nil
	})
	if err != nil || fmt.Sprint(written) != "map[0:1 1:1 2:1]" || PoisonDropped.Load()-poison != 2 {
		t.Errorf("written %v, %d dropped, err = %v", written, PoisonDropped.Load()-poison, err)
	}
	for p, count := range tries {
		if count != 1 || p.day.Before(today.AddDate(0, 0, -30)) {
			t.Errorf("%d tries to make %s", count, p)
		}
	}
	for _, day := range []int{2, -40} {
		if name := "events_r30_" + today.AddDate(0, 0, day).Format("20060102"); !strings.Contains(log.String(), name) {
			t.Errorf("the log does not name %s", name)
		}
	}
	if strings.Contains(log.String(), "4711") {
		t.Errorf("the log quotes a row:\n%s", log)
	}
}

// Without the permission to write, all rows wait. Without the one to make a
// partition, only those that need it do.
func TestRowsWaitForAPermission(t *testing.T) {
	for name, partitionMissing := range map[string]bool{"to write": false, "to make a partition": true} {
		t.Run(name, func(t *testing.T) {
			log := recordLog(t)
			synctest.Test(t, func(t *testing.T) {
				today := time.Now().UTC()
				w := New(nil, nil, 10, 20*time.Millisecond, time.Hour)
				queue := func(id int64, day time.Time) {
					if !w.Enqueue(Event{Hit: session.Hit{TS: day, Retention: db.Ret30}, SessionID: id}) {
						t.Error("event rejected")
					}
				}
				queue(1, today)
				queue(2, today.AddDate(0, 0, -5))
				ctx, stop := context.WithCancel(t.Context())
				defer stop()
				given := time.Now().Add(150 * time.Second)
				late, exists := rawPartition(db.Ret30, today.AddDate(0, 0, -5)), !partitionMissing
				var tries atomic.Int32
				w.eventRows.create = func(_ context.Context, p partition) error {
					if tries.Add(1); p != late {
						t.Errorf("tries to make %s", p)
					}
					if time.Now().Before(given) {
						return errNoPermission
					}
					return nil
				}
				written := map[int64]time.Duration{}
				start := time.Now()
				time.AfterFunc(time.Minute, func() {
					if got := health.WriterProblem(); got != health.WriterPermission {
						t.Errorf("state after a minute: %s", got)
					}
					queue(3, today)
				})
				time.AfterFunc(time.Hour, stop)
				err := w.runEvents(ctx, func(_ context.Context, rows []Event) error {
					if !partitionMissing && time.Now().Before(given) {
						return errNoPermission
					}
					exists = exists || time.Now().After(given) && tries.Load() > 3
					for i := range rows {
						if !exists && eventPartition(&rows[i]) == late {
							return errNoPartition
						}
					}
					for _, row := range rows {
						written[row.SessionID] = time.Since(start)
					}
					if len(written) == 3 {
						stop()
					}
					return nil
				})
				if err != nil || len(written) != 3 || health.WriterProblem() != health.WriterFine || len(w.slots) != 0 {
					t.Errorf("written %v, state %s, %d places taken, err = %v", written, health.WriterProblem(), len(w.slots), err)
				}
				if partitionMissing && (written[1] > time.Second || written[3] > 61*time.Second || written[2] < 150*time.Second || tries.Load() != 4) {
					t.Errorf("the rows were written after %v, with %d tries to make the partition", written, tries.Load())
				}
			})
			texts := map[string]int{"cannot store rows and keeps trying": 1, "still cannot store rows": 2, "can store rows again": 1, "4711": 0}
			if partitionMissing {
				texts = map[string]int{"cannot make a partition for now": 1, "still cannot make a partition": 2, "no rows left that wait": 1, "cannot store": 0, "4711": 0}
			}
			for text, want := range texts {
				if got := strings.Count(log.String(), text); got != want {
					t.Errorf("%d times %q in the log, want %d:\n%s", got, text, want, log)
				}
			}
		})
	}
}

// Rows that wait for a partition never fill the queue: the oldest make room.
func TestWaitingRowsLeaveRoomInTheQueue(t *testing.T) {
	log := recordLog(t)
	synctest.Test(t, func(t *testing.T) {
		today := time.Now().UTC()
		late := today.AddDate(0, 0, -5)
		w := New(nil, nil, 10, 20*time.Millisecond, time.Hour)
		var exists atomic.Bool
		w.eventRows.create = func(context.Context, partition) error {
			if !exists.Load() {
				return &pgconn.PgError{Code: "55P03"}
			}
			return nil
		}
		ctx, stop := context.WithCancel(t.Context())
		var written []int64
		done := make(chan error, 1)
		go func() {
			done <- w.runEvents(ctx, func(_ context.Context, rows []Event) error {
				for _, row := range rows {
					if !exists.Load() && row.TS.Equal(late) {
						return errNoPartition
					}
				}
				for _, row := range rows {
					written = append(written, row.SessionID)
				}
				return nil
			})
		}()
		poison := PoisonDropped.Load()
		for id := range int64(40) {
			at := late
			if id%4 == 0 {
				at = today
			}
			if !w.Enqueue(Event{Hit: session.Hit{TS: at, Retention: db.Ret30}, SessionID: id}) {
				t.Errorf("event %d rejected", id)
			}
			time.Sleep(30 * time.Millisecond)
		}
		synctest.Wait()
		if len(written) != 10 || len(w.slots) != 5 || PoisonDropped.Load()-poison != 25 {
			t.Errorf("%d written, %d wait, %d left out; want 10, 5 and 25", len(written), len(w.slots), PoisonDropped.Load()-poison)
		}
		exists.Store(true)
		time.Sleep(2 * time.Minute)
		synctest.Wait()
		if got := fmt.Sprint(written[10:]); got != "[34 35 37 38 39]" || len(w.slots) != 0 {
			t.Errorf("then written: %s, %d places taken; want the newest five", got, len(w.slots))
		}
		stop()
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
	if got := strings.Count(log.String(), "because too many wait"); got < 1 || got > 3 {
		t.Errorf("%d lines about rows left out:\n%s", got, log)
	}
}

// Partitions appear at random times, some never, while the database goes away and
// rows are invalid: each other row is written once.
func TestRowsOfManyDaysAreWrittenOnce(t *testing.T) {
	recordLog(t)
	for seed := range uint64(200) {
		synctest.Test(t, func(t *testing.T) {
			random := rand.New(rand.NewPCG(seed, 2))
			today := time.Now().UTC()
			count := 1 + random.IntN(60)
			w := New(nil, nil, 200, time.Second, time.Hour)
			var mu sync.Mutex
			exists, possible := map[partition]bool{}, map[partition]time.Time{}
			w.eventRows.create = func(_ context.Context, p partition) error {
				mu.Lock()
				defer mu.Unlock()
				switch at := possible[p]; {
				case at.IsZero():
					return &pgconn.PgError{Code: "42P17"}
				case time.Now().Before(at):
					return errAway
				}
				exists[p] = true
				return nil
			}
			invalid, lost := map[int64]bool{}, map[int64]bool{}
			for id := range int64(count) {
				day := today.AddDate(0, 0, -random.IntN(6))
				p := rawPartition(db.Ret30, day)
				if _, ok := possible[p]; !ok {
					possible[p] = today.Add(time.Duration(random.IntN(600)) * time.Second)
					if random.IntN(6) == 0 {
						possible[p] = time.Time{}
					}
				}
				invalid[id], lost[id] = random.IntN(20) == 0, possible[p].IsZero()
				time.AfterFunc(time.Duration(random.IntN(300))*time.Second, func() {
					w.Enqueue(Event{Hit: session.Hit{TS: day, Retention: db.Ret30}, SessionID: id})
				})
			}
			ctx, stop := context.WithCancel(t.Context())
			defer stop()
			time.AfterFunc(20*time.Minute, stop)
			written, away := map[int64]int{}, 0
			err := w.runEvents(ctx, func(_ context.Context, rows []Event) error {
				mu.Lock()
				defer mu.Unlock()
				if away++; away%7 == 3 {
					return errAway
				}
				for i := range rows {
					if invalid[rows[i].SessionID] {
						return errInvalidRow
					}
					if !exists[eventPartition(&rows[i])] {
						return errNoPartition
					}
				}
				for _, row := range rows {
					written[row.SessionID]++
				}
				return nil
			})
			if err != nil || len(w.slots) != 0 {
				t.Fatalf("seed %d: %d places taken, err = %v", seed, len(w.slots), err)
			}
			for id := range int64(count) {
				if want := map[bool]int{true: 0, false: 1}[invalid[id] || lost[id]]; written[id] != want {
					t.Fatalf("seed %d: row %d was written %d times, want %d", seed, id, written[id], want)
				}
			}
		})
	}
}

// Neither a permission that never comes nor a partition that takes for ever may
// keep the server from stopping.
func TestAStopDoesNotWaitForAPermission(t *testing.T) {
	recordLog(t)
	for name, cause := range map[string]error{"permission": errNoPermission, "partition": errNoPartition} {
		t.Run(name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				w := New(nil, nil, 10, 20*time.Millisecond, time.Hour)
				for id := range int64(3) {
					w.Enqueue(Event{SessionID: id})
				}
				w.eventRows.create = func(ctx context.Context, _ partition) error {
					<-ctx.Done()
					return ctx.Err()
				}
				ctx, stop := context.WithCancel(t.Context())
				time.AfterFunc(time.Minute, stop)
				abandoned, started := ShutdownAbandoned.Load(), time.Now()
				err := w.runEvents(ctx, func(context.Context, []Event) error { return cause })
				if took := time.Since(started) - time.Minute; err == nil || took > shutdownTimeout+time.Second {
					t.Errorf("the stop took %v, err = %v", took, err)
				}
				if got := ShutdownAbandoned.Load() - abandoned; got != 3 {
					t.Errorf("%d rows counted as abandoned, want 3", got)
				}
			})
			for _, rows := range []string{"event rows", "event rows without a partition"} {
				health.SetWriterProblem(rows, health.WriterFine)
			}
		})
	}
}

// When the stop begins, the database is away, and a partition is missing too. The rows are
// stored when it is back in time, although the first attempts to make the partition failed.
func TestAStopWaitsForThePartitionWhileTheDatabaseIsAway(t *testing.T) {
	recordLog(t)
	synctest.Test(t, func(t *testing.T) {
		w := New(nil, nil, 10, 20*time.Millisecond, time.Hour)
		for id := range int64(3) {
			w.Enqueue(Event{SessionID: id})
		}
		var began time.Time
		away := func() bool { return began.IsZero() || time.Since(began) < 25*time.Second }
		made := false
		w.eventRows.create = func(context.Context, partition) error {
			if away() {
				return io.EOF
			}
			made = true
			return nil
		}
		ctx, stop := context.WithCancelCause(t.Context())
		w.running = ctx
		time.AfterFunc(time.Minute, func() {
			began = time.Now()
			stop(dbretry.StopBy(began.Add(32 * time.Second)))
		})
		stored := 0
		err := w.runEvents(ctx, func(_ context.Context, rows []Event) error {
			if !made {
				return errNoPartition
			}
			stored += len(rows)
			return nil
		})
		if took := time.Since(began); err != nil || stored != 3 || took > 30*time.Second {
			t.Errorf("stored %d of 3 after %s, %v", stored, took, err)
		}
	})
	for _, rows := range []string{"event rows", "event rows without a partition"} {
		health.SetWriterProblem(rows, health.WriterFine)
	}
}

// Rows are stored soon after the database is back during a stop, not only when a long pause ends.
func TestAStopTriesRowsWithShortPauses(t *testing.T) {
	recordLog(t)
	for away := 100 * time.Millisecond; away < 9*time.Second; away += 700 * time.Millisecond {
		synctest.Test(t, func(t *testing.T) {
			w := New(nil, nil, 10, 20*time.Millisecond, time.Hour)
			w.Enqueue(Event{SessionID: 1})
			ctx, stop := context.WithCancel(t.Context())
			back := time.Now().Add(time.Minute + away)
			var stored time.Time
			time.AfterFunc(time.Minute, stop)
			err := w.runEvents(ctx, func(context.Context, []Event) error {
				if time.Now().Before(back) {
					return io.EOF
				}
				stored = time.Now()
				return nil
			})
			if late := stored.Sub(back); err != nil || stored.IsZero() || late > 500*time.Millisecond {
				t.Errorf("away for %s: %v, stored %s after it was back", away, err, late)
			}
		})
	}
	health.SetWriterProblem("event rows", health.WriterFine)
}

// With PostgreSQL itself: the partitions of today are gone, and the role of the
// writer lacks a permission at first.
func TestTheWriterRepairsPartitionsInPostgreSQL(t *testing.T) {
	log := recordLog(t)
	pool, _ := testpg.New(t)
	ctx := context.Background()
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	today := time.Now().UTC().Truncate(24 * time.Hour)
	old := today.AddDate(0, 0, -40)
	event := func(id int64, class db.RetentionClass, at time.Time) Event {
		return Event{Hit: session.Hit{SiteID: 1, Retention: class, TS: at, LocalDay: today}, SessionID: id}
	}
	w := New(pool, nil, 10, time.Hour, time.Hour)
	batch := []Event{event(1, db.Ret30, today), event(2, db.Ret30, old), event(3, db.Ret365, old), event(4, db.RetForever, old)}
	if done, err := w.retryEvents(ctx, ctx, batch, w.copyEvents); err != nil || done != 4 {
		t.Fatalf("done = %d, err = %v", done, err)
	}
	if err := w.eventRows.finish(ctx, w.copyEvents); err != nil {
		t.Fatal(err)
	}
	check := func(sql, want string) {
		t.Helper()
		var got string
		if err := pool.QueryRow(ctx, sql).Scan(&got); err != nil || got != want {
			t.Errorf("%s = %q, %v; want %q", sql, got, err, want)
		}
	}
	check(`select string_agg(session_id::text, ' ' order by session_id) from events`, "1 3 4")
	if name := db.RawPartitionName("events", db.Ret30, old); !strings.Contains(log.String(), "partitions=["+name+"]") {
		t.Errorf("the log does not name %s:\n%s", name, log)
	}
	snapshot := session.Snapshot{SiteID: 1, SessionID: 1, Retention: db.Ret90, Start: today, Last: today, LocalDay: today}
	later := snapshot
	later.Pageviews = 7
	for _, rows := range [][]session.Snapshot{{snapshot}, {later}} { // both wait, and become one row
		if done, err := w.sessionRows.store(ctx, ctx, rows, w.upsertSessions); err != nil || done != 1 {
			t.Errorf("sessions: done = %d, err = %v", done, err)
		}
	}
	if err := w.sessionRows.finish(ctx, w.upsertSessions); err != nil {
		t.Error(err)
	}
	check(`select string_agg(pageviews::text, ' ') from sessions`, "7")
	cells := map[heatmapCell]int32{{siteID: 1, day: today}: 2, {siteID: 1, day: today.AddDate(-5, 0, 0)}: 7}
	poison := PoisonDropped.Load()
	for range 2 { // the clicks of both add up
		if err := writeHeatmaps(ctx, ctx, w.heatmapRows, maps.Clone(cells), w.upsertHeatmaps); err != nil {
			t.Error(err)
		}
	}
	if err := w.heatmapRows.finish(ctx, writeCells(w.upsertHeatmaps)); err != nil || PoisonDropped.Load()-poison != 2 {
		t.Errorf("heatmaps: %d invalid, err = %v", PoisonDropped.Load()-poison, err)
	}
	check(`select sum(clicks)::text from heatmap_cells`, "4")

	// Another session reads events for a long time, as pg_dump does. Only the late
	// event waits.
	dump, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := dump.Exec(ctx, `lock table events in access share mode`); err != nil {
		t.Fatal(err)
	}
	started := time.Now()
	mixed := []Event{event(11, db.Ret30, today.AddDate(0, 0, -20)), event(12, db.Ret30, today)}
	if done, err := w.retryEvents(ctx, ctx, mixed, w.copyEvents); err != nil || done != 2 || time.Since(started) > time.Second {
		t.Errorf("during a dump: done = %d after %v, err = %v", done, time.Since(started), err)
	}
	check(`select string_agg(session_id::text, ' ' order by session_id) from events where session_id>10`, "12")
	<-w.eventRows.round.done
	if err := w.eventRows.round.err; pgCode(err) != "55P03" {
		t.Errorf("making the partition during a dump: %v, want a lock timeout", err)
	}
	if err := dump.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	w.eventRows.advance()
	if err := w.eventRows.finish(ctx, w.copyEvents); err != nil {
		t.Error(err)
	}
	check(`select string_agg(session_id::text, ' ' order by session_id) from events where session_id>10`, "11 12")
	if _, err := pool.Exec(ctx, `delete from events where session_id>10`); err != nil {
		t.Fatal(err)
	}

	var role string
	if err := pool.QueryRow(ctx, `select 'supermetry_writer_test_'||pg_backend_pid()`).Scan(&role); err != nil {
		t.Fatal(err)
	}
	quoted := pgx.Identifier{role}.Sanitize()
	if _, err := pool.Exec(ctx, `create role `+quoted); err != nil {
		t.Skipf("this role cannot create another: %v", err)
	}
	t.Cleanup(func() {
		if _, err := pool.Exec(context.Background(), `drop owned by `+quoted+`; drop role `+quoted); err != nil {
			t.Error(err)
		}
	})
	config := pool.Config()
	config.ConnConfig.RuntimeParams["role"] = role
	restricted, err := pgxpool.NewWithConfig(ctx, config)
	if err != nil {
		t.Fatal(err)
	}
	defer restricted.Close()
	w = New(restricted, nil, 10, time.Hour, time.Hour)
	schema := func(statement string) {
		if _, err := pool.Exec(ctx, `do $$ begin execute format('`+statement+`', current_schema()); end $$`); err != nil {
			t.Error(err)
		}
	}
	soon := func(statement string) (done chan struct{}) {
		done = make(chan struct{})
		time.AfterFunc(time.Second, func() { defer close(done); schema(statement) })
		return done
	}
	schema("grant usage on schema %I to " + quoted)
	granted := soon("grant all on all tables in schema %I to " + quoted)
	if done, err := w.retryEvents(ctx, ctx, []Event{event(5, db.Ret30, today)}, w.copyEvents); err != nil || done != 1 {
		t.Errorf("done = %d, err = %v", done, err)
	}
	<-granted
	check(`select string_agg(session_id::text, ' ' order by session_id) from events`, "1 3 4 5")
	if !strings.Contains(log.String(), "permission denied") || !strings.Contains(log.String(), "can store rows again") {
		t.Errorf("the log does not say what happened:\n%s", log)
	}

	// Without the right to use the schema, the tables seem not to exist. A
	// connection that has used them before finds them all the same, so take new ones.
	schema("revoke usage on schema %I from " + quoted)
	restricted.Reset()
	log.Reset()
	granted = soon("grant usage on schema %I to " + quoted)
	if done, err := w.retryEvents(ctx, ctx, []Event{event(6, db.Ret30, today)}, w.copyEvents); err != nil || done != 1 {
		t.Errorf("without the schema: done = %d, err = %v", done, err)
	}
	<-granted
	check(`select string_agg(session_id::text, ' ' order by session_id) from events`, "1 3 4 5 6")
	if !strings.Contains(log.String(), "USAGE on the schema") || !strings.Contains(log.String(), "can store rows again") {
		t.Errorf("the log does not say that the schema may be the cause:\n%s", log)
	}
}

// Each round stops at the first lock. The next one starts with another partition.
func TestALockOnOneClassDoesNotHoldUpOthers(t *testing.T) {
	recordLog(t)
	day := time.Now()
	w := New(nil, nil, 10, time.Hour, time.Hour)
	s := w.eventRows
	made := map[db.RetentionClass]bool{}
	s.create = func(_ context.Context, p partition) error {
		if p.class == db.Ret30 || p.class == db.Ret365 {
			return &pgconn.PgError{Code: "55P03"}
		}
		made[p.class] = true
		return nil
	}
	for _, class := range []db.RetentionClass{db.Ret7, db.Ret30, db.Ret365, db.Ret90} {
		s.absent[rawPartition(class, day)] = true
	}
	for range 3 {
		s.next = time.Time{}
		s.advance()
		<-s.round.done
		s.advance() // takes the result and plans the next round for later
	}
	if !made[db.Ret7] || !made[db.Ret90] || len(s.absent) != 2 {
		t.Errorf("made %v, %d still missing", made, len(s.absent))
	}
	s.stop()
}
