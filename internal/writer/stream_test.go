package writer

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/db"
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

func TestRowsWaitForAPermission(t *testing.T) {
	for name, partitionMissing := range map[string]bool{"to write": false, "to make a partition": true} {
		t.Run(name, func(t *testing.T) {
			log := recordLog(t)
			synctest.Test(t, func(t *testing.T) {
				w := queueEvents(t, 3)
				ctx, stop := context.WithCancel(t.Context())
				defer stop()
				given := time.Now().Add(150 * time.Second)
				w.eventRows.create = func(context.Context, partition) error {
					if time.Now().Before(given) {
						return errNoPermission
					}
					partitionMissing = false
					return nil
				}
				written := 0
				time.AfterFunc(time.Minute, func() {
					if got := health.WriterProblem(); got != health.WriterPermission {
						t.Errorf("state after a minute: %s", got)
					}
				})
				err := w.runEvents(ctx, func(_ context.Context, rows []Event) error {
					if partitionMissing {
						return errNoPartition
					}
					if time.Now().Before(given) {
						return errNoPermission
					}
					written += len(rows)
					stop()
					return nil
				})
				if err != nil || written != 3 || health.WriterProblem() != health.WriterFine {
					t.Errorf("%d rows written, state %s, err = %v", written, health.WriterProblem(), err)
				}
			})
			for text, want := range map[string]int{"cannot store rows and keeps trying": 1, "still cannot store rows": 2, "can store rows again": 1, "4711": 0} {
				if got := strings.Count(log.String(), text); got != want {
					t.Errorf("%d times %q in the log, want %d:\n%s", got, text, want, log)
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
				w := queueEvents(t, 3)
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
			health.SetWriterProblem("event rows", health.WriterFine)
		})
	}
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
	done, err := w.retryEvents(ctx, ctx, batch, w.copyEvents)
	if err != nil || done != 4 {
		t.Fatalf("done = %d, err = %v", done, err)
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
	if done, _, err := writeRows(ctx, ctx, w.sessionRows, []session.Snapshot{snapshot}, sessionPartition, w.upsertSessions); err != nil || done != 1 {
		t.Errorf("sessions: done = %d, err = %v", done, err)
	}
	check(`select count(*)::text from sessions`, "1")
	cells := map[heatmapCell]int32{{siteID: 1, day: today}: 2, {siteID: 1, day: today.AddDate(-5, 0, 0)}: 7}
	if invalid, err := writeHeatmaps(ctx, ctx, w.heatmapRows, cells, w.upsertHeatmaps); err != nil || invalid != 1 {
		t.Errorf("heatmaps: %d invalid, err = %v", invalid, err)
	}
	check(`select sum(clicks)::text from heatmap_cells`, "2")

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
	later := func(statement string) (done chan struct{}) {
		done = make(chan struct{})
		time.AfterFunc(time.Second, func() { defer close(done); schema(statement) })
		return done
	}
	schema("grant usage on schema %I to " + quoted)
	granted := later("grant all on all tables in schema %I to " + quoted)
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
	granted = later("grant usage on schema %I to " + quoted)
	if done, err := w.retryEvents(ctx, ctx, []Event{event(6, db.Ret30, today)}, w.copyEvents); err != nil || done != 1 {
		t.Errorf("without the schema: done = %d, err = %v", done, err)
	}
	<-granted
	check(`select string_agg(session_id::text, ' ' order by session_id) from events`, "1 3 4 5 6")
	if !strings.Contains(log.String(), "USAGE on the schema") || !strings.Contains(log.String(), "can store rows again") {
		t.Errorf("the log does not say that the schema may be the cause:\n%s", log)
	}
}
