package writer

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/db"
	"supermetry/internal/privacy"
	"supermetry/internal/sites"
	"supermetry/internal/testpg"
)

func lateFixture(t *testing.T, size int) (*pgxpool.Pool, *Writer, pgx.Tx, time.Time) {
	t.Helper()
	pool, _ := testpg.New(t)
	ctx := context.Background()
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	today := time.Date(2026, 11, 18, 0, 0, 0, 0, time.UTC)
	if err := db.EnsurePartitions(ctx, pool, today.AddDate(0, 0, -1), today.AddDate(0, 0, 1)); err != nil {
		t.Fatal(err)
	}
	w := New(pool, nil, size, 10*time.Millisecond, time.Hour)
	w.dayCloseLockWait = 20 * time.Millisecond
	w.SetClock(reliabilityClock{now: today.Add(12 * time.Hour)})
	w.SetTrackingPolicy(privacy.Anonymous, reliabilityRegistry{site: sites.Site{ID: 1, PublicID: "site", TZ: time.UTC}})
	closing, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = closing.Rollback(context.Background()) })
	if _, err := closing.Exec(ctx, `select pg_advisory_xact_lock($1)`, dayCloseLockID); err != nil {
		t.Fatal(err)
	}
	return pool, w, closing, today
}

func waitForEvents(t *testing.T, pool *pgxpool.Pool, day time.Time, want int) {
	t.Helper()
	var got int
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if err := pool.QueryRow(context.Background(), `select count(*) from events where local_day=$1`, day).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got == want {
			return
		}
	}
	t.Fatalf("%d events of %s, want %d", got, day.Format(time.DateOnly), want)
}

func TestLateEventsDoNotHoldUpOthersDuringADayClose(t *testing.T) {
	pool, w, closing, today := lateFixture(t, 100)
	yesterday := today.AddDate(0, 0, -1)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- w.runEvents(ctx, w.copyEvents) }()
	for i := range 30 {
		w.Enqueue(reliabilityEvent(yesterday))
		w.Enqueue(reliabilityEvent(today))
		if i%10 == 0 {
			time.Sleep(20 * time.Millisecond)
		}
	}
	waitForEvents(t, pool, today, 30)
	waitForEvents(t, pool, yesterday, 0)
	if _, err := closing.Exec(ctx, `insert into day_close(site_id,day,status,version) values(1,$1,'done',1)`, yesterday); err != nil {
		t.Fatal(err)
	}
	if err := closing.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	waitForEvents(t, pool, yesterday, 30)
	var dirty int
	if err := pool.QueryRow(ctx, `select count(*) from dirty_day where site_id=1 and day=$1`, yesterday).Scan(&dirty); err != nil || dirty != 1 {
		t.Fatalf("dirty days %d, %v", dirty, err)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if len(w.slots) != 0 || len(w.late) != 0 {
		t.Fatalf("%d places taken, %d late events left", len(w.slots), len(w.late))
	}
}

func TestShutdownWaitsForADayCloseWithLateEvents(t *testing.T) {
	pool, w, closing, today := lateFixture(t, 100)
	yesterday := today.AddDate(0, 0, -1)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- w.runEvents(ctx, w.copyEvents) }()
	for range 40 {
		w.Enqueue(reliabilityEvent(yesterday))
	}
	cancel()
	time.Sleep(200 * time.Millisecond)
	if err := closing.Commit(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	var stored int
	if err := pool.QueryRow(context.Background(), `select count(*) from events`).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if stored != 40 || len(w.slots) != 0 {
		t.Fatalf("stored %d, %d places taken", stored, len(w.slots))
	}
}

func TestADayThatEndsDuringAWriteMakesItsEventsLate(t *testing.T) {
	_, w, _, today := lateFixture(t, 10)
	w.Enqueue(reliabilityEvent(today))
	batch := w.take(nil, <-w.ch)
	batch, err := w.storeCurrent(context.Background(), context.Background(), batch, func(context.Context, []Event) error {
		w.SetClock(reliabilityClock{now: today.Add(25 * time.Hour)})
		return errDayClosing
	})
	if err != nil || len(batch) != 0 || len(w.late) != 1 || len(w.slots) != 1 {
		t.Fatalf("%d in the batch, %d late, %d places, %v", len(batch), len(w.late), len(w.slots), err)
	}
}

// A day close can take the lock between two parts of a batch with a refused
// row. No part may be written twice, and new events are still stored.
func TestADayCloseBetweenThePartsOfABatch(t *testing.T) {
	pool, w, closing, today := lateFixture(t, 100)
	yesterday := today.AddDate(0, 0, -1)
	if err := closing.Commit(context.Background()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	began := make(chan pgx.Tx, 1)
	writes := 0
	write := func(ctx context.Context, events []Event) error {
		if utcDay(events[0].LocalDay).Equal(yesterday) {
			// The first write is refused and the second one stores a part. Then
			// the day close begins.
			if writes++; writes == 3 {
				second, err := pool.Begin(context.Background())
				if err != nil {
					t.Error(err)
				} else if _, err = second.Exec(context.Background(), `select pg_advisory_xact_lock($1)`, dayCloseLockID); err != nil {
					t.Error(err)
				}
				began <- second
			}
		}
		return w.copyEvents(ctx, events)
	}
	for i := range 8 {
		event := reliabilityEvent(yesterday)
		if i == 6 {
			event.Country = "too long for the column"
		}
		w.Enqueue(event)
	}
	before := PoisonDropped.Load()
	done := make(chan error, 1)
	go func() { done <- w.runEvents(ctx, write) }()
	second := <-began
	defer func() { _ = second.Rollback(context.Background()) }()
	time.Sleep(100 * time.Millisecond)
	for range 5 {
		if !w.Enqueue(reliabilityEvent(today)) {
			t.Fatal("the writer refuses new events")
		}
	}
	waitForEvents(t, pool, today, 5)
	waitForEvents(t, pool, yesterday, 4)
	if err := second.Commit(context.Background()); err != nil {
		t.Fatal(err)
	}
	waitForEvents(t, pool, yesterday, 7)
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	waitForEvents(t, pool, yesterday, 7)
	if got := PoisonDropped.Load() - before; got != 1 || len(w.slots) != 0 {
		t.Fatalf("%d refused, %d places taken", got, len(w.slots))
	}
}

func TestRefusedRowsAreFoundWithoutWritingOthersTwice(t *testing.T) {
	w := New(nil, nil, 1, time.Hour, time.Hour)
	var batch []Event
	for i := range 1000 {
		batch = append(batch, Event{SessionID: int64(i)})
	}
	stored := map[int64]int{}
	writes, before := 0, PoisonDropped.Load()
	left, err := w.retryEvents(context.Background(), context.Background(), batch, func(_ context.Context, part []Event) error {
		if writes++; writes == 7 {
			return errors.New("connection lost")
		}
		for _, event := range part {
			if event.SessionID%250 == 3 {
				return &pgconn.PgError{Code: "22001"}
			}
		}
		for _, event := range part {
			stored[event.SessionID]++
		}
		return nil
	})
	if err != nil || len(left) != 0 || len(stored) != 996 || PoisonDropped.Load()-before != 4 || writes > 120 {
		t.Fatalf("%d left, %d stored, %d refused, %d writes, %v", len(left), len(stored), PoisonDropped.Load()-before, writes, err)
	}
	for id, times := range stored {
		if times != 1 {
			t.Fatalf("event %d stored %d times", id, times)
		}
	}
}

// Late events are written after the others, but describe an older state.
func TestALateIdentifyDoesNotReplaceNewerTraits(t *testing.T) {
	pool, w, closing, today := lateFixture(t, 100)
	site := sites.Site{ID: 1, PublicID: "site", TZ: time.UTC, ProfilesEnabled: true}
	w.SetTrackingPolicy(privacy.Identified, reliabilityRegistry{site: site})
	if _, err := pool.Exec(context.Background(), `
insert into orgs(id,name,slug) overriding system value values(1,'Org','org');
insert into sites(id,org_id,public_id,name,timezone,retention_class) overriding system value values(1,1,'writer000001','Site','UTC',30)`); err != nil {
		t.Fatal(err)
	}
	identify := func(day time.Time, traits map[string]string) {
		event := reliabilityEvent(day)
		event.ProfileExternalID, event.ProfileTraits = "customer", traits
		w.Enqueue(event)
	}
	yesterday := today.AddDate(0, 0, -1)
	identify(yesterday, map[string]string{"plan": "free", "team": "blue"})
	identify(today, map[string]string{"plan": "pro"})
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- w.runEvents(ctx, w.copyEvents) }()
	waitForEvents(t, pool, today, 1)
	if err := closing.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	waitForEvents(t, pool, yesterday, 1)
	var plan, team string
	if err := pool.QueryRow(ctx, `select traits->>'plan', traits->>'team' from profiles where external_id='customer'`).Scan(&plan, &team); err != nil {
		t.Fatal(err)
	}
	if plan != "pro" || team != "blue" {
		t.Fatalf("plan %q, team %q", plan, team)
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

func TestLateEventsAreDroppedOnlyWhenTheQueueIsNearlyFull(t *testing.T) {
	for _, tc := range []struct{ late, current, kept int }{{80, 0, 80}, {88, 0, 88}, {95, 0, 88}, {30, 70, 25}, {20, 80, 20}} {
		_, w, _, today := lateFixture(t, 100)
		for range tc.late {
			w.Enqueue(reliabilityEvent(today.AddDate(0, 0, -1)))
		}
		var batch []Event
		for range tc.late {
			batch = w.take(batch, <-w.ch)
		}
		for range tc.current {
			w.Enqueue(reliabilityEvent(today))
		}
		if _, err := w.storeEvents(context.Background(), batch, w.copyEvents); err != nil {
			t.Fatal(err)
		}
		if len(w.late) != tc.kept || len(w.slots) != tc.kept+tc.current {
			t.Errorf("%+v: kept %d, %d places taken", tc, len(w.late), len(w.slots))
		}
	}
}

func TestKeepNewerTraitsWithManyEventsOfOneProfile(t *testing.T) {
	w := New(nil, nil, 1, time.Hour, time.Hour)
	at := time.Date(2026, 11, 18, 0, 0, 0, 0, time.UTC)
	identify := func(ts time.Time, traits map[string]string) Event {
		event := Event{ProfileExternalID: "guest", ProfileTraits: traits}
		event.SiteID, event.TS = 1, ts
		return event
	}
	var batch []Event
	for i := range 5000 {
		batch = append(batch, identify(at.Add(time.Duration(i)*time.Second), map[string]string{"plan": "pro"}))
	}
	for range 50_000 {
		w.late = append(w.late, identify(at.Add(-time.Hour), map[string]string{"plan": "free", "team": "blue"}))
	}
	w.late = append(w.late, identify(at.Add(24*time.Hour), map[string]string{"plan": "later"}))
	start := time.Now()
	w.keepNewerTraits(batch)
	if took := time.Since(start); took > 2*time.Second {
		t.Errorf("took %s", took)
	}
	for i, event := range w.late {
		if _, plan := event.ProfileTraits["plan"]; plan != (i == 50_000) || (event.ProfileTraits["team"] == "blue") != (i < 50_000) {
			t.Fatalf("late event %d: %v", i, event.ProfileTraits)
		}
	}
}
