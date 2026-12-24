package writer

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/db"
	"supermetry/internal/health"
	"supermetry/internal/privacy"
	"supermetry/internal/session"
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

// A visit that waits for a day close gives its other locks back, so events that are
// compared with the deletions, too, get their turn.
func TestALateVisitDoesNotHoldUpEventsDuringADayClose(t *testing.T) {
	pool, w, closing, today := lateFixture(t, 100)
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	at, received := today.Add(-time.Hour), time.Now().Add(-time.Hour)
	stored := make(chan error, 1)
	go func() {
		_, err := w.storeVisits(ctx, []session.Snapshot{{SiteID: 1, SessionID: 1, VisitorID: 1, Retention: db.Ret30,
			Start: at, Last: at, LocalDay: today.AddDate(0, 0, -1), Pageviews: 1, Received: received}})
		for err == nil && len(w.lateVisits) != 0 {
			if err = w.storeLateVisits(ctx); errors.Is(err, errDayClosing) {
				err = waitBackoff(ctx, initialBackoff)
			}
		}
		stored <- err
	}()
	time.Sleep(50 * time.Millisecond)
	w.Enqueue(reliabilityEvent(today))
	batch := w.take(nil, <-w.ch)
	batch[0].received = received
	for again := true; again; again = len(w.late) != 0 {
		w.lateAgain = time.Time{}
		var err error
		if batch, err = w.storeEvents(ctx, batch, w.copyEvents); err != nil {
			t.Fatal(err)
		}
	}
	waitForEvents(t, pool, today, 1)
	select {
	case err := <-stored:
		t.Fatalf("the visit did not wait: %v", err)
	default:
	}
	if err := closing.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-stored; err != nil {
		t.Fatal(err)
	}
	var visits int
	if err := pool.QueryRow(ctx, `select count(*) from sessions`).Scan(&visits); err != nil || visits != 1 {
		t.Fatalf("%d visits, %v", visits, err)
	}
}

// takenOnce is a memory of visits that gives them to the writer once.
type takenOnce struct {
	session.Store
	visits []session.Snapshot
}

func (s *takenOnce) Dirty(int) []session.Snapshot {
	visits := s.visits
	s.visits = nil
	return visits
}

func waitForVisits(t *testing.T, pool *pgxpool.Pool, want string) {
	t.Helper()
	var got string
	for deadline := time.Now().Add(20 * time.Second); time.Now().Before(deadline); time.Sleep(10 * time.Millisecond) {
		if err := pool.QueryRow(context.Background(), `select coalesce(string_agg(session_id::text,' ' order by session_id),'') from sessions`).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got == want {
			return
		}
	}
	t.Fatalf("visits %q, want %q", got, want)
}

// Each day close takes longer than the writer waits for the lock, and the next one
// follows at once.
func TestVisitsAreStoredBetweenManyDayCloses(t *testing.T) {
	pool, w, closing, today := lateFixture(t, 100)
	w.dayCloseLockWait, w.sessionFlush = 50*time.Millisecond, 10*time.Millisecond
	visit := func(id int64, day time.Time) session.Snapshot {
		return session.Snapshot{SiteID: 1, SessionID: id, VisitorID: id, Retention: db.Ret30, Start: day, Last: day, LocalDay: day, Pageviews: 1}
	}
	w.sess = &takenOnce{visits: []session.Snapshot{visit(1, today.AddDate(0, 0, -1)), visit(2, today)}}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- w.runSessions(ctx) }()
	waitForVisits(t, pool, "2")

	closes := make(chan error, 1)
	go func() {
		var err error
		for err == nil && ctx.Err() == nil {
			err = pgx.BeginFunc(context.Background(), pool, func(tx pgx.Tx) error {
				_, err := tx.Exec(context.Background(), `select pg_advisory_xact_lock($1)`, dayCloseLockID)
				time.Sleep(130 * time.Millisecond)
				return err
			})
		}
		closes <- err
	}()
	time.Sleep(50 * time.Millisecond)
	if err := closing.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	waitForVisits(t, pool, "1 2")
	cancel()
	if err := errors.Join(<-done, <-closes); err != nil {
		t.Fatal(err)
	}
	if len(w.lateVisits) != 0 {
		t.Errorf("%d visits still wait", len(w.lateVisits))
	}
}

func TestVisitsThatWaitForADayCloseAreLimitedAndCounted(t *testing.T) {
	_, w, _, today := lateFixture(t, 100)
	ctx := context.Background()
	yesterday := today.AddDate(0, 0, -1)
	visits := make([]session.Snapshot, maxWaitingSessions+3)
	for i := range visits {
		visits[i] = session.Snapshot{SiteID: 1, SessionID: int64(i), Retention: db.Ret30, Start: yesterday, Last: yesterday, LocalDay: yesterday}
	}
	left := PoisonDropped.Load()
	for range 2 { // the same visits again are no new ones
		if pending, err := w.storeVisits(ctx, append([]session.Snapshot{}, visits[3:]...)); err != nil || len(pending) != 0 {
			t.Fatalf("%d pending, %v", len(pending), err)
		}
	}
	if got := PoisonDropped.Load() - left; got != 0 || len(w.lateVisits) != maxWaitingSessions {
		t.Fatalf("%d left out, %d wait", got, len(w.lateVisits))
	}
	if _, err := w.storeVisits(ctx, append([]session.Snapshot{}, visits[:3]...)); err != nil {
		t.Fatal(err)
	}
	if got := PoisonDropped.Load() - left; got != 3 || len(w.lateVisits) != maxWaitingSessions || w.lateVisits[0].SessionID != 6 {
		t.Errorf("%d left out, %d wait, the first is %d; want 3, the oldest", got, len(w.lateVisits), w.lateVisits[0].SessionID)
	}
	if err := w.storeLateVisits(ctx); !errors.Is(err, errDayClosing) || len(w.lateVisits) != maxWaitingSessions {
		t.Errorf("%v, %d wait", err, len(w.lateVisits))
	}

	// A stop counts them.
	abandoned := ShutdownAbandoned.Load()
	w.lateVisits, w.sess = w.lateVisits[:5], &takenOnce{}
	if err := w.shutdownSessions(nil); err == nil {
		t.Error("the stop says that everything is stored")
	}
	if got := ShutdownAbandoned.Load() - abandoned; got != 5 {
		t.Errorf("%d visits counted as lost, want 5", got)
	}
}

// An event of site 2 waits for a partition that cannot be made. A visit of another site
// that waited over a minute is stored nevertheless, and at a stop, for which the events
// need all of their time, the visit of that event is stored too.
func TestVisitsWaitOnlyForTheirOwnEvents(t *testing.T) {
	pool, w, _ := deletionFixture(t)
	t.Cleanup(func() { health.SetWriterProblem("event rows without a partition", health.WriterFine) })
	w.flushEvery, w.sessionFlush, w.sess = 10*time.Millisecond, 10*time.Millisecond, &takenOnce{}
	w.eventRows.create = func(ctx context.Context, _ partition) error {
		<-ctx.Done()
		return ctx.Err()
	}
	now := time.Now().UTC()
	missing := now.AddDate(0, 0, -5)
	w.Enqueue(Event{Hit: session.Hit{SiteID: 2, Retention: db.Ret30, LocalDay: utcDay(missing), TS: missing, VisitorID: 2}, SessionID: 2})
	for site := int32(1); site <= 2; site++ {
		w.lateVisits = append(w.lateVisits, session.Snapshot{SiteID: site, SessionID: int64(site), VisitorID: 1, Retention: db.Ret30,
			Start: now, Last: now, LocalDay: utcDay(now), Pageviews: 1, Received: now.Add(-time.Hour)})
	}
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	events, visits := make(chan error, 1), make(chan error, 1)
	go func() { events <- w.runEvents(ctx, w.copyEvents) }()
	go func() { visits <- w.runSessions(ctx) }()
	waitForVisits(t, pool, "1")
	time.Sleep(300 * time.Millisecond)
	waitForVisits(t, pool, "1") // the other one waits for its event
	stop()
	if err := <-visits; err != nil {
		t.Errorf("visits at the stop: %v", err)
	}
	waitForVisits(t, pool, "1 2")
	if err := <-events; err == nil {
		t.Error("the event without a partition is not reported")
	}
}

func TestVisitsThatWaitLongForEventsAreInTheLogOnce(t *testing.T) {
	log := recordLog(t)
	w := New(nil, nil, 10, time.Second, time.Second)
	w.Enqueue(Event{SessionID: 1})
	w.lateVisits = []session.Snapshot{{SessionID: 1, Received: time.Now().Add(-time.Hour)}}
	look := func(want int) {
		t.Helper()
		if err := w.storeLateVisits(context.Background()); !errors.Is(err, errDayClosing) || len(w.lateVisits) != 1 {
			t.Fatalf("%d visits wait, %v", len(w.lateVisits), err)
		}
		if got := strings.Count(log.String(), "visits wait until their events are stored"); got != want {
			t.Errorf("%d lines in the log, want %d", got, want)
		}
	}
	look(0)
	w.eventsAwaited = time.Now().Add(-2 * visitsWaitQuietly)
	look(1)
	look(1)
}

// After an outage, events of today are compared with the deletions. One that is
// covered needs the lock of the day close, too.
func TestCoveredEventsOfTodayDoNotHoldUpOthersDuringADayClose(t *testing.T) {
	pool, w, closing, today := lateFixture(t, 100)
	ctx := context.Background()
	w.SetTrackingPolicy(privacy.Identified, reliabilityRegistry{site: sites.Site{ID: 1, PublicID: "site", TZ: time.UTC, ProfilesEnabled: true}})
	if _, err := pool.Exec(ctx, `
insert into orgs(id,name,slug) overriding system value values(1,'Org','org');
insert into sites(id,org_id,public_id,name,timezone,retention_class) overriding system value values(1,1,'writer000001','Site','UTC',30);
insert into profile_erasure_requests(site_id,profile_id,external_hash,status,requested_by,completed_at) values (1,7,sha256('customer-1'),'done','user:1',now()-interval '10 minutes')`); err != nil {
		t.Fatal(err)
	}
	send := func(visit int64, name string) {
		event := reliabilityEvent(today)
		event.SessionID, event.ProfileExternalID = visit, name
		w.Enqueue(event)
	}
	send(1, "customer-1")
	send(2, "")
	batch := w.take(w.take(nil, <-w.ch), <-w.ch)
	for i := range batch {
		batch[i].received = time.Now().Add(-time.Hour)
	}
	writes := 0
	write := func(ctx context.Context, events []Event) error {
		writes++
		return w.copyEvents(ctx, events)
	}
	if left, err := w.storeEvents(ctx, batch, write); err != nil || len(left) != 0 || len(w.late) != 2 || writes > 2 {
		t.Fatalf("%d left, %d wait, %d writes, %v", len(left), len(w.late), writes, err)
	}
	send(3, "")
	if left, err := w.storeEvents(ctx, w.take(nil, <-w.ch), write); err != nil || len(left) != 0 {
		t.Fatalf("%d left, %v", len(left), err)
	}
	waitForEvents(t, pool, today, 1)
	if err := closing.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	w.lateAgain = time.Time{}
	if _, err := w.storeEvents(ctx, nil, write); err != nil {
		t.Fatal(err)
	}
	var visits string
	if err := pool.QueryRow(ctx, `select string_agg(session_id::text,' ' order by session_id) from events`).Scan(&visits); err != nil || visits != "2 3" || len(w.late) != 0 || len(w.slots) != 0 {
		t.Fatalf("events of %q, %d wait, %d places taken, %v", visits, len(w.late), len(w.slots), err)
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
	done, err := w.retryEvents(context.Background(), context.Background(), batch, func(_ context.Context, part []Event) error {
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
	if err != nil || done != len(batch) || len(stored) != 996 || PoisonDropped.Load()-before != 4 || writes > 120 {
		t.Fatalf("%d done, %d stored, %d refused, %d writes, %v", done, len(stored), PoisonDropped.Load()-before, writes, err)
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
