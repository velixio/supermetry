package appissues_test

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"supermetry/internal/appissues"
	"supermetry/internal/dropstats"
	"supermetry/internal/testpg"
)

// feedbackOutage is a running writer whose database can be taken away.
type feedbackOutage struct {
	*appissues.FeedbackWriter
	fixture
	link *testpg.Link
	stop func()

	mu      sync.Mutex
	dropped []string
}

func startFeedback(t *testing.T, size int) *feedbackOutage {
	t.Helper()
	f := newFixture(t)
	pool, link := testpg.Linked(t, f.pool)
	o := &feedbackOutage{FeedbackWriter: appissues.NewFeedbackWriter(pool, size), fixture: f, link: link}
	o.CountDrops(func(site int32, _ time.Time, reason dropstats.Reason) {
		o.mu.Lock()
		defer o.mu.Unlock()
		o.dropped = append(o.dropped, fmt.Sprint(site, " ", reason == dropstats.AppNotStored))
	})
	o.SetStopLimit(4 * time.Second)
	ticks := make(chan time.Time)
	o.SetTick(ticks)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { _ = o.Run(ctx); close(done) }()
	go func() {
		for {
			select {
			case ticks <- time.Now():
				time.Sleep(10 * time.Millisecond)
			case <-done:
				return
			}
		}
	}()
	o.stop = func() { cancel(); <-done }
	t.Cleanup(o.stop)
	return o
}

func (o *feedbackOutage) add(t *testing.T, message string) {
	t.Helper()
	if !o.Add(appissues.FeedbackItem{SiteID: 7, At: time.Now(), Message: message}) {
		t.Fatal("not accepted")
	}
}

func (o *feedbackOutage) await(t *testing.T, want string) {
	t.Helper()
	var got string
	for end := time.Now().Add(20 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
		var stored, distinct int
		if err := o.pool.QueryRow(t.Context(), `select count(*), count(distinct message) from app_feedback`).Scan(&stored, &distinct); err != nil {
			t.Fatal(err)
		}
		if got = fmt.Sprintf("%d stored, %d distinct, lost %s", stored, distinct, o.drops()); got == want && o.Places() == 0 {
			return
		}
	}
	t.Fatalf("%s, %d places; want %s", got, o.Places(), want)
}

func (o *feedbackOutage) drops() string {
	o.mu.Lock()
	defer o.mu.Unlock()
	return "[" + strings.Join(o.dropped, ",") + "]"
}

func TestFeedbackWaitsForTheDatabase(t *testing.T) {
	o := startFeedback(t, 0)
	o.link.Set(true)
	for i := range 250 {
		o.add(t, fmt.Sprint("report ", i))
	}
	time.Sleep(2 * time.Second)
	o.link.Set(false)
	o.await(t, "250 stored, 250 distinct, lost []")
}

func TestKeptFeedbackCountsAgainstTheQueue(t *testing.T) {
	o := startFeedback(t, 5)
	o.link.Set(true)
	accepted := 0
	for i := range 20 {
		if o.Add(appissues.FeedbackItem{SiteID: 7, At: time.Now(), Message: fmt.Sprint("report ", i)}) {
			accepted++
		}
		time.Sleep(5 * time.Millisecond) // the writer takes some of them
	}
	if accepted != 5 {
		t.Errorf("accepted %d, want 5", accepted)
	}
	o.link.Set(false)
	o.await(t, "5 stored, 5 distinct, lost []")
}

// The commit arrived, but not its answer. The report still finds its event.
func TestFeedbackAfterAnUnclearCommitIsStoredOnceAndLinked(t *testing.T) {
	o := startFeedback(t, 0)
	o.link.Cut(testpg.Commit)
	now := time.Now()
	if !o.Add(appissues.FeedbackItem{SiteID: 7, At: now, EventID: lateEvent, Message: "about an event"}) {
		t.Fatal("not accepted")
	}
	o.await(t, "1 stored, 1 distinct, lost []")
	o.add(t, "about none")
	o.await(t, "2 stored, 2 distinct, lost []")
	if n := o.link.Cuts(); n != 1 {
		t.Fatalf("%d commits lost their answer", n)
	}
	o.event(t, lateEvent, o.issue, now)
	o.eventBody(t, 7, lateEvent, now)
	for end := time.Now().Add(20 * time.Second); ; time.Sleep(50 * time.Millisecond) {
		if issue, _ := o.feedbackIssue(t, lateEvent); issue == o.issue {
			return
		}
		if time.Now().After(end) {
			t.Fatal("not linked")
		}
	}
}

func TestStoppingFeedbackWriter(t *testing.T) {
	for name, back := range map[string]bool{"the database comes back": true, "it stays away": false} {
		t.Run(name, func(t *testing.T) {
			o := startFeedback(t, 0)
			o.link.Set(true)
			for i := range 3 {
				o.add(t, fmt.Sprint("report ", i))
			}
			if back {
				time.AfterFunc(2*time.Second, func() { o.link.Set(false) })
			}
			began := time.Now()
			o.stop()
			if back {
				o.await(t, "3 stored, 3 distinct, lost []")
			} else {
				o.await(t, "0 stored, 0 distinct, lost [7 true,7 true,7 true]")
			}
			if took := time.Since(began); took > 6*time.Second {
				t.Errorf("stopped after %s", took)
			}
		})
	}
}

func TestRefusedFeedbackIsLostAlone(t *testing.T) {
	o := startFeedback(t, 0)
	o.link.Set(true) // so that all of them are in one batch
	o.add(t, "a")
	time.Sleep(50 * time.Millisecond)
	for _, message := range []string{"b", "bad\x00", "c", "d"} {
		o.add(t, message)
	}
	o.link.Set(false)
	o.await(t, "4 stored, 4 distinct, lost [7 true]")
}

// An event is kept during an outage like its report, and can be stored after it.
func TestFeedbackKeptForLongStillLooksForItsEvent(t *testing.T) {
	f := newFixture(t)
	w := appissues.NewFeedbackWriter(f.pool, 0)
	received := time.Now().Add(-3 * time.Hour)
	if !w.Add(appissues.FeedbackItem{SiteID: 7, At: received, EventID: lateEvent, Message: "broken"}) {
		t.Fatal("not accepted")
	}
	tick, _ := runFeedback(t, w)
	for range 100 {
		tick(time.Now())
		if _, stored := f.feedbackIssue(t, lateEvent); stored {
			break
		}
	}
	tick(time.Now()) // not there yet
	f.event(t, lateEvent, f.issue, received)
	f.eventBody(t, 7, lateEvent, received)
	tick(time.Now().Add(time.Minute))
	if issue, _ := f.feedbackIssue(t, lateEvent); issue != f.issue {
		t.Errorf("linked to %d", issue)
	}
}

// On a slow database an attempt gets more time each time, or it would never succeed.
func TestFeedbackIsStoredByASlowDatabase(t *testing.T) {
	f := newFixture(t)
	f.exec(t, `create function slow() returns trigger language plpgsql as $$ begin perform pg_sleep(1); return new; end $$`)
	f.exec(t, `create trigger slow before insert on app_feedback for each row execute function slow()`)
	w := appissues.NewFeedbackWriter(f.pool, 0)
	w.SetFirstAttempt(300 * time.Millisecond)
	for i := range 2 {
		if !w.Add(appissues.FeedbackItem{SiteID: 7, At: time.Now(), Message: fmt.Sprint("report ", i)}) {
			t.Fatal("not accepted")
		}
	}
	tick, _ := runFeedback(t, w)
	go func() { // a tick can come before the writer has taken a report, so one or two are not enough
		for w.Places() > 0 {
			tick(time.Now())
		}
	}()
	for end := time.Now().Add(20 * time.Second); w.Places() > 0; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatal("not stored")
		}
	}
	var stored int
	if err := f.pool.QueryRow(t.Context(), `select count(*) from app_feedback`).Scan(&stored); err != nil || stored != 2 {
		t.Errorf("%d stored, %v", stored, err)
	}
}
