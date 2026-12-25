package appingest

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/appattach"
	"supermetry/internal/db"
)

// storeDetails stores a body with an attachment whose event arrived at received.
func storeDetails(t *testing.T, pool *pgxpool.Pool, id string, ts, received time.Time) {
	t.Helper()
	b := testBody(7, id)
	b.TS, b.ReceivedAt = ts, received
	b.Files = []appattach.File{{Name: "log.txt", ContentType: "text/plain", Data: []byte("hi")}}
	if err := writeBodies(t, pool, b); err != nil {
		t.Fatal(err)
	}
}

func storeEvent(t *testing.T, pool *pgxpool.Pool, id string, ts time.Time) {
	t.Helper()
	execAll(t, pool, `insert into app_events(site_id,ts,received_at,event_id,kind) values (7,$1,now(),$2,'error')`, ts, id)
}

func shortSteps(t *testing.T, rows int) {
	step, pause := detailsStep, detailsPause
	detailsStep, detailsPause = rows, time.Millisecond
	t.Cleanup(func() { detailsStep, detailsPause = step, pause })
}

func TestDetailsWithoutAnEventAreDeleted(t *testing.T) {
	pool, _, w := writerFixture(t)
	ctx := context.Background()
	shortSteps(t, 2)
	now := time.Now().UTC().Truncate(time.Microsecond)
	old, days := now.Add(-detailsAge-time.Hour), 24*time.Hour
	lastMonth := now.AddDate(0, 0, -now.Day()-3)
	if err := db.EnsureAppEventPartitions(ctx, pool, now.AddDate(0, -3, 0), now.AddDate(0, 1, 0)); err != nil {
		t.Fatal(err)
	}
	for _, id := range []string{"a-event", "c-event", "e-event", "g-event"} {
		storeDetails(t, pool, id, old, old)
		storeEvent(t, pool, id, old)
	}
	for _, id := range []string{"b-alone", "d-alone", "f-alone", "h-alone"} {
		storeDetails(t, pool, id, old, old)
	}
	storeDetails(t, pool, "last-month", lastMonth, lastMonth)
	storeDetails(t, pool, "other-time", old, old) // the event of the same ID is another one
	storeEvent(t, pool, "other-time", old.Add(time.Second))
	storeDetails(t, pool, "device-was-offline", now.Add(-6*days), now.Add(-time.Hour)) // its event may still wait
	storeDetails(t, pool, "new", now, now)
	// Without a time of arrival, a body may be a report that was as old as reports can be.
	storeDetails(t, pool, "unknown-fresh", now.Add(-oldestReport-detailsAge+time.Hour), now)
	storeDetails(t, pool, "unknown-old", now.Add(-oldestReport-detailsAge-time.Hour), now)
	execAll(t, pool, `update app_event_bodies set received_at=null where event_id like 'unknown%'`)

	if err := w.DeleteDetailsWithoutEvent(ctx, now); err != nil {
		t.Fatal(err)
	}
	// Of bodies and of attachments.
	if got := bodyIDs(t, pool); got != "a-event c-event device-was-offline e-event g-event new unknown-fresh" {
		t.Fatalf("kept: %s", got)
	}
}

// An event that waits for so long is stored in the end, and then its details are there.
func TestDetailsStayWhileAnOldEventWaits(t *testing.T) {
	pool, _, w := writerFixture(t)
	ctx := context.Background()
	now := time.Now()
	old := now.Add(-detailsAge - time.Hour)
	storeDetails(t, pool, "waits", old, old)
	for _, held := range []struct {
		name           string
		batch, waiting []Queued
	}{
		{"in the batch", []Queued{{SiteID: 7, ReceivedAt: now}, {SiteID: 7, ReceivedAt: old}}, nil},
		{"refused", nil, []Queued{{SiteID: 7, ReceivedAt: old}}},
	} {
		w.waiting.putFront(held.waiting)
		w.noteOldest(held.batch)
		if err := w.DeleteDetailsWithoutEvent(ctx, now); err != nil {
			t.Fatal(err)
		}
		if got := bodyIDs(t, pool); got != "waits" {
			t.Fatalf("%s: kept %q", held.name, got)
		}
		w.waiting.takeAll()
	}
	w.noteOldest([]Queued{{SiteID: 7, ReceivedAt: now}})
	if err := w.DeleteDetailsWithoutEvent(ctx, now); err != nil {
		t.Fatal(err)
	}
	if got := bodyIDs(t, pool); got != "" {
		t.Fatalf("kept after the wait: %q", got)
	}
}

// The writer says by itself what it holds, also while the database is away.
func TestTheWriterNotesItsOldestEvent(t *testing.T) {
	pool, in, w := writerFixture(t)
	old := time.Now().Add(-detailsAge - time.Hour)
	execAll(t, pool, `alter table app_events rename to away`)
	in.ch <- Queued{SiteID: 7, ReceivedAt: old, Event: Event{ID: "waits", Kind: "error", TS: old}}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	w.shutdownLimit = 100 * time.Millisecond
	go func() { done <- w.Run(ctx) }()
	defer func() { cancel(); <-done }()
	for limit := time.Now().Add(20 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		if at := w.oldest.Load(); at != nil && at.Equal(old) {
			return
		}
		if time.Now().After(limit) {
			t.Fatal("the writer did not note the event")
		}
	}
}

// A server from before the migration writes bodies without the column.
func TestAnOlderServerStillStoresBodies(t *testing.T) {
	pool, _, _ := writerFixture(t)
	storeDetails(t, pool, "newer", time.Now(), time.Now().Add(-time.Minute))
	execAll(t, pool, `insert into app_event_bodies(site_id,ts,event_id,body,size) values (7,now(),'older','{}',2)`)
	var got string
	if err := pool.QueryRow(context.Background(), `select string_agg(event_id||' '||coalesce((now()-received_at>interval '50 seconds')::text,'unknown'),', ' order by event_id) from app_event_bodies`).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if got != "newer true, older unknown" {
		t.Fatalf("stored: %s", got)
	}
}

// The time of a step depends on neither how many events share one time nor the statistics,
// which a new table does not have yet.
func TestDetailsWithoutAnEventAreFoundQuickly(t *testing.T) {
	pool, _, w := writerFixture(t)
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Microsecond)
	old := now.Add(-detailsAge - time.Hour)
	if err := db.EnsureAppEventPartitions(ctx, pool, now.AddDate(0, -1, 0), now); err != nil {
		t.Fatal(err)
	}
	const events = 50_000
	for _, apart := range []string{"0", "n*0.01"} {
		for _, analyzed := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s seconds apart, analyzed %v", apart, analyzed), func(t *testing.T) {
				execAll(t, pool, `truncate app_events`)
				execAll(t, pool, `truncate app_event_bodies`)
				for _, table := range []string{"app_events", "app_event_bodies"} { // forget the statistics
					execAll(t, pool, `delete from pg_statistic where starelid in (select inhrelid from pg_inherits where inhparent=$1::regclass)`, table)
				}
				execAll(t, pool, `insert into app_events(site_id,ts,received_at,event_id,kind)
select 7,$1::timestamptz-`+apart+`*interval '1 second',$1,md5(n::text),'error' from generate_series(1,$2::int) n`, old, events)
				execAll(t, pool, `insert into app_event_bodies(site_id,ts,event_id,body,received_at) select site_id,ts,event_id,'{}',received_at from app_events`)
				execAll(t, pool, `delete from app_events where event_id in (select md5((n*100)::text) from generate_series(1,$1::int/100) n)`, events)
				if analyzed {
					execAll(t, pool, `analyze app_events`)
					execAll(t, pool, `analyze app_event_bodies`)
				}
				began := time.Now()
				if err := w.DeleteDetailsWithoutEvent(ctx, now); err != nil {
					t.Fatal(err)
				}
				took := time.Since(began)
				var bodies int
				if err := pool.QueryRow(ctx, `select count(*) from app_event_bodies`).Scan(&bodies); err != nil {
					t.Fatal(err)
				}
				if bodies != events-events/100 {
					t.Fatalf("%d bodies left, want %d", bodies, events-events/100)
				}
				t.Logf("took %s", took)
				if took > 30*time.Second { // it is about two; one read of the events for each body takes minutes
					t.Fatalf("took %s", took)
				}
			})
		}
	}
}

// A step that reaches the time limit is left out, and the job comes to its end.
func TestDetailsOfASlowStepAreLeft(t *testing.T) {
	pool, _, w := writerFixture(t)
	ctx := context.Background()
	shortSteps(t, 1)
	limit := detailsLimit
	detailsLimit = 200 * time.Millisecond
	t.Cleanup(func() { detailsLimit = limit })
	now := time.Now()
	old := now.Add(-detailsAge - time.Hour)
	for _, id := range []string{"a", "b", "c"} {
		storeDetails(t, pool, id, old, old)
	}
	// The deletion of b waits for this transaction, and so does nothing else.
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `select from app_event_bodies where event_id='b' for update`); err != nil {
		t.Fatal(err)
	}
	if err := w.DeleteDetailsWithoutEvent(ctx, now); err != nil {
		t.Fatal(err)
	}
	if got := bodyIDs(t, pool); got != "b" {
		t.Fatalf("kept %q, want b", got)
	}
	// Now no step can look for the events.
	if _, err := tx.Exec(ctx, `lock table app_events in access exclusive mode`); err != nil {
		t.Fatal(err)
	}
	if err := w.DeleteDetailsWithoutEvent(ctx, now); err != nil {
		t.Fatal(err)
	}
	if err := tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := w.DeleteDetailsWithoutEvent(ctx, now); err != nil {
		t.Fatal(err)
	}
	if got := bodyIDs(t, pool); got != "" {
		t.Fatalf("kept %q after the lock", got)
	}
}

// One slow body does not take the others of its step with it.
func TestAStepThatIsTooSlowIsMadeSmaller(t *testing.T) {
	pool, _, w := writerFixture(t)
	ctx := context.Background()
	shortSteps(t, 4)
	limit := detailsLimit
	detailsLimit = 300 * time.Millisecond
	t.Cleanup(func() { detailsLimit = limit })
	now := time.Now().UTC().Truncate(time.Microsecond)
	old := now.Add(-detailsAge - time.Hour)
	for i, id := range strings.Split("abcdefgh", "") {
		at := old.Add(-time.Duration(i) * time.Second)
		storeDetails(t, pool, id, at, at)
		if id == "c" {
			storeEvent(t, pool, id, at)
		}
	}
	execAll(t, pool, `alter table app_events rename to all_app_events`)
	execAll(t, pool, `create view app_events as select * from all_app_events where event_id<>'c' or pg_sleep(1) is not null`)
	if err := w.DeleteDetailsWithoutEvent(ctx, now); err != nil {
		t.Fatal(err)
	}
	if got := bodyIDs(t, pool); got != "c" {
		t.Fatalf("kept %q, want c", got)
	}
}

// Without statistics too, the next keys are read in the order of the index.
func TestFindingTheNextDetailsReadsOnlyThem(t *testing.T) {
	pool, _, w := writerFixture(t)
	ctx := context.Background()
	now := time.Now().UTC()
	from := time.Date(now.Year(), now.Month(), 1, 0, 0, 0, 0, time.UTC)
	if err := db.EnsureAppEventPartitions(ctx, pool, from, from.AddDate(0, 1, 0)); err != nil {
		t.Fatal(err)
	}
	execAll(t, pool, `insert into app_event_bodies(site_id,ts,event_id,body) select 7,$1::timestamptz+n*interval '1 second',md5(n::text),'{}' from generate_series(1,20000) n`, from)
	for name, sql := range map[string]string{"find": findBodiesSQL, "pass": passBodiesSQL} {
		var plan strings.Builder
		if err := w.detailsStatement(ctx, func(tx pgx.Tx) error {
			rows, err := tx.Query(ctx, `explain (costs off) `+sql, from, from.AddDate(0, 1, 0), 0, "", from, 100)
			if err != nil {
				return err
			}
			var line string
			_, err = pgx.ForEachRow(rows, []any{&line}, func() error {
				plan.WriteString(line + "\n")
				return nil
			})
			return err
		}); err != nil {
			t.Fatal(err)
		}
		if got := plan.String(); strings.Contains(got, "Bitmap") || strings.Contains(got, "Seq Scan") || !strings.Contains(got, "_pkey on app_event_bodies") {
			t.Errorf("%s:\n%s", name, got)
		}
	}
}
