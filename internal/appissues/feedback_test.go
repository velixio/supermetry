package appissues_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"supermetry/internal/appissues"
	"supermetry/internal/db"
)

func (f fixture) event(t *testing.T, id string, issue int64, ts time.Time) {
	t.Helper()
	if err := db.EnsureAppEventPartitions(context.Background(), f.pool, ts.AddDate(0, -1, 0), ts.AddDate(0, 1, 0)); err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(context.Background(), `insert into app_events(site_id,ts,received_at,event_id,issue_id,kind,level,release,platform,occurrences)
values (7,$1,$1,$2,$3,'error','error','1','web',1)`, ts, id, issue); err != nil {
		t.Fatal(err)
	}
}

// eventBody stores the detail row every SDK event has next to its event row.
func (f fixture) eventBody(t *testing.T, site int32, id string, ts time.Time) {
	t.Helper()
	ctx := context.Background()
	if err := db.EnsureAppEventPartitions(ctx, f.pool, ts.AddDate(0, -1, 0), ts.AddDate(0, 1, 0)); err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(ctx, `insert into app_event_bodies(site_id,ts,event_id,body) values ($1,$2,$3,'{}')`, site, ts, id); err != nil {
		t.Fatal(err)
	}
}

// runFeedback runs the writer on a hand-driven clock. A tick is taken only when
// the work of the one before is done, so tick(at) sends it twice and returns
// after a complete pass at that time.
func runFeedback(t *testing.T, w *appissues.FeedbackWriter) (tick func(time.Time), stop func()) {
	t.Helper()
	ch := make(chan time.Time)
	w.SetTick(ch)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- w.Run(ctx) }()
	tick = func(at time.Time) { ch <- at; ch <- at }
	var once sync.Once
	stop = func() {
		once.Do(func() {
			cancel()
			if err := <-done; err != nil {
				t.Error(err)
			}
		})
	}
	t.Cleanup(stop)
	return tick, stop
}

func (f fixture) feedbackIssue(t *testing.T, eventID string) (issue int64, stored bool) {
	t.Helper()
	err := f.pool.QueryRow(context.Background(), `select coalesce(issue_id, 0) from app_feedback where event_id = $1`, eventID).Scan(&issue)
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		t.Fatal(err)
	}
	return issue, err == nil
}

// store queues one report and ticks until it is written.
func (f fixture) store(t *testing.T, w *appissues.FeedbackWriter, tick func(time.Time), site int32, eventID string, at time.Time) {
	t.Helper()
	w.Add(appissues.FeedbackItem{SiteID: site, At: at, EventID: eventID, Message: "broken"})
	for range 1000 {
		tick(at)
		if _, ok := f.feedbackIssue(t, eventID); ok {
			return
		}
	}
	t.Fatal("report was not stored")
}

const lateEvent = "cccccccccccccccccccccccccccccccc"

// The report is written before its event and nothing else ever arrives.
func TestFeedbackIsLinkedWhenItsEventIsStoredLaterOnAQuietProject(t *testing.T) {
	for name, after := range map[string]time.Duration{"seconds": 3 * time.Second, "forty minutes": 40 * time.Minute} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			now := time.Now()
			w := appissues.NewFeedbackWriter(f.pool, 0)
			tick, stop := runFeedback(t, w)
			f.store(t, w, tick, 7, lateEvent, now)
			for at := time.Duration(0); at < after; at += time.Minute {
				tick(now.Add(at))
			}
			// The device was offline: its event is hours older than the report.
			f.event(t, lateEvent, f.issue, now.Add(-5*time.Hour))
			f.eventBody(t, 7, lateEvent, now.Add(-5*time.Hour))
			tick(now.Add(2*after + time.Minute))
			if got, _ := f.feedbackIssue(t, lateEvent); got != f.issue {
				t.Fatalf("issue = %d, want %d", got, f.issue)
			}
			if stop(); w.Waiting() != 0 {
				t.Fatalf("still waiting = %d", w.Waiting())
			}
		})
	}
}

func TestFeedbackIsLinkedAfterARestart(t *testing.T) {
	for name, age := range map[string]time.Duration{"recent": time.Second, "left from before": 20 * 24 * time.Hour} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			at := time.Now().Add(-age)
			if err := appissues.NewFeedbackWriter(f.pool, 0).Write(context.Background(), []appissues.FeedbackItem{{SiteID: 7, At: at, EventID: lateEvent, Message: "broken"}}); err != nil {
				t.Fatal(err)
			}
			f.event(t, lateEvent, f.issue, at)
			f.eventBody(t, 7, lateEvent, at)
			tick, _ := runFeedback(t, appissues.NewFeedbackWriter(f.pool, 0))
			tick(time.Now())
			if got, _ := f.feedbackIssue(t, lateEvent); got != f.issue {
				t.Fatalf("issue = %d, want %d", got, f.issue)
			}
		})
	}
}

// Many reports of one project whose events never come do not keep another
// project's report from its event, neither while running nor after a restart.
func TestFeedbackOfABusyProjectLeavesRoomForOthers(t *testing.T) {
	link := func(t *testing.T, f fixture, tick func(time.Time), now time.Time) {
		t.Helper()
		f.event(t, lateEvent, f.issue, now)
		f.eventBody(t, 7, lateEvent, now)
		for i := range 10 {
			tick(now.Add(time.Duration(i+1) * 5 * time.Second))
		}
		if got, _ := f.feedbackIssue(t, lateEvent); got != f.issue {
			t.Fatalf("issue = %d, want %d", got, f.issue)
		}
	}
	t.Run("running", func(t *testing.T) {
		f := newFixture(t)
		now := time.Now()
		w := appissues.NewFeedbackWriter(f.pool, 0)
		w.AddWaiting(8, 6000, now)
		tick, _ := runFeedback(t, w)
		f.store(t, w, tick, 7, lateEvent, now)
		link(t, f, tick, now)
	})
	t.Run("many busy projects", func(t *testing.T) {
		f := newFixture(t)
		now := time.Now()
		w := appissues.NewFeedbackWriter(f.pool, 0)
		for site := range int32(60) {
			w.AddWaiting(100+site, 300, now.Add(-3*time.Second))
		}
		tick, stop := runFeedback(t, w)
		f.store(t, w, tick, 7, lateEvent, now)
		for range 60 { // more than the list holds, 100 at a time
			tick(now)
		}
		link(t, f, tick, now)
		if stop(); w.Waiting() > 5000 {
			t.Fatalf("waiting = %d", w.Waiting())
		}
	})
	t.Run("restart", func(t *testing.T) {
		f := newFixture(t)
		now := time.Now()
		if _, err := f.pool.Exec(context.Background(), `insert into app_feedback(site_id, event_id, at, message)
select 8, md5(n::text), now(), 'broken' from generate_series(1, 1500) n
union all select 7, $1, now() - interval '1 minute', 'broken'`, lateEvent); err != nil {
			t.Fatal(err)
		}
		tick, _ := runFeedback(t, appissues.NewFeedbackWriter(f.pool, 0))
		link(t, f, tick, now)
	})
}

// A failed lookup does not use up the only try of an old report.
func TestFeedbackLinkIsTriedAgainAfterAnError(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	at := time.Now().Add(-10 * 24 * time.Hour)
	if err := appissues.NewFeedbackWriter(f.pool, 0).Write(ctx, []appissues.FeedbackItem{{SiteID: 7, At: at, EventID: lateEvent, Message: "broken"}}); err != nil {
		t.Fatal(err)
	}
	f.event(t, lateEvent, f.issue, at)
	f.eventBody(t, 7, lateEvent, at)
	tick, _ := runFeedback(t, appissues.NewFeedbackWriter(f.pool, 0))
	if _, err := f.pool.Exec(ctx, `alter table app_event_bodies rename to app_event_bodies_away`); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	tick(now)
	if _, err := f.pool.Exec(ctx, `alter table app_event_bodies_away rename to app_event_bodies`); err != nil {
		t.Fatal(err)
	}
	tick(now.Add(5 * time.Minute))
	if got, _ := f.feedbackIssue(t, lateEvent); got != f.issue {
		t.Fatalf("issue = %d, want %d", got, f.issue)
	}
}

// Another project's event with the same id is no match, and the search ends.
func TestFeedbackNeverLinksAcrossProjectsAndGivesUp(t *testing.T) {
	f := newFixture(t)
	now := time.Now()
	w := appissues.NewFeedbackWriter(f.pool, 0)
	tick, stop := runFeedback(t, w)
	f.store(t, w, tick, 8, lateEvent, now)
	f.event(t, lateEvent, f.issue, now)
	f.eventBody(t, 7, lateEvent, now)
	f.eventBody(t, 8, lateEvent, now)
	tick(now.Add(10 * time.Minute))
	tick(now.Add(2 * time.Hour))
	if got, _ := f.feedbackIssue(t, lateEvent); got != 0 {
		t.Fatalf("linked to issue %d of another project", got)
	}
	if stop(); w.Waiting() != 0 {
		t.Fatalf("still waiting = %d", w.Waiting())
	}
}

func TestFeedbackLinksToTheIssueOfItsEventAndKeepsUnknownUnlinked(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	f.event(t, "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", f.issue, testNow.Add(-time.Minute))
	f.eventBody(t, 7, "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", testNow.Add(-time.Minute))
	w := appissues.NewFeedbackWriter(f.pool, 0)
	hash := []byte("0123456789abcdef0123456789abcdef")
	err := w.Write(ctx, []appissues.FeedbackItem{
		{SiteID: 7, At: testNow, EventID: "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", EmailHash: hash, Message: "it broke", URL: "/checkout"},
		{SiteID: 7, At: testNow, EventID: "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", Message: "unknown event"},
		{SiteID: 7, At: testNow, Message: "no event at all"},
		{SiteID: 4040, At: testNow, Message: "site gone"},
	})
	if err != nil {
		t.Fatal(err)
	}
	list, err := f.svc.Feedback(ctx, 7, appissues.FeedbackQuery{})
	if err != nil || len(list) != 3 {
		t.Fatalf("list = %+v %v", list, err)
	}
	byMsg := map[string]appissues.Feedback{}
	for _, fb := range list {
		byMsg[fb.Message] = fb
		if fb.Name != nil {
			t.Errorf("name stored: %q", *fb.Name)
		}
	}
	if got := byMsg["it broke"]; got.IssueID == nil || *got.IssueID != f.issue || !got.HasContact || got.URL == nil || *got.URL != "/checkout" {
		t.Fatalf("linked = %+v", got)
	}
	if got := byMsg["unknown event"]; got.IssueID != nil || got.HasContact {
		t.Fatalf("unknown = %+v", got)
	}
	// The issue view lists only its own report; another site's issue is not found.
	own, err := f.svc.Feedback(ctx, 7, appissues.FeedbackQuery{IssueID: f.issue})
	if err != nil || len(own) != 1 || own[0].Message != "it broke" {
		t.Fatalf("issue list = %+v %v", own, err)
	}
	if _, err := f.svc.Feedback(ctx, 7, appissues.FeedbackQuery{IssueID: f.foreign}); err == nil {
		t.Fatal("foreign issue was readable")
	}
	// Reads never return the hash.
	var raw string
	if err := f.pool.QueryRow(ctx, `select count(*)::text from app_feedback where email_hash is not null`).Scan(&raw); err != nil || raw != "1" {
		t.Fatalf("hash rows = %s %v", raw, err)
	}
}

// An event is found by its body, whatever its age within two days, and not
// without one.
func TestFeedbackFindsTheEventByItsBody(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	now := time.Now()
	events := map[string]struct {
		age  time.Duration
		body bool
		want int64
	}{
		"old with body": {30 * time.Hour, true, f.issue},
		"without body":  {time.Minute, false, 0},
		"too old":       {50 * time.Hour, true, 0},
	}
	var items []appissues.FeedbackItem
	for id, e := range events {
		ts := now.Add(-e.age)
		f.event(t, id, f.issue, ts)
		if e.body {
			f.eventBody(t, 7, id, ts)
		}
		items = append(items, appissues.FeedbackItem{SiteID: 7, At: now, EventID: id, Message: id})
	}
	if err := appissues.NewFeedbackWriter(f.pool, 0).Write(ctx, items); err != nil {
		t.Fatal(err)
	}
	for id, e := range events {
		var issue int64
		if err := f.pool.QueryRow(ctx, `select coalesce(issue_id, 0) from app_feedback where event_id = $1`, id).Scan(&issue); err != nil || issue != e.want {
			t.Errorf("%s: issue %d, want %d (%v)", id, issue, e.want, err)
		}
	}
}

// Event ids come from the clients. One that another project has does not link a
// report to that project's issue.
func TestFeedbackDoesNotFindAnotherProjectsEvent(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	const id = "cccccccccccccccccccccccccccccccc"
	ts := testNow.Add(-time.Minute)
	f.event(t, id, f.foreign, ts)
	if _, err := f.pool.Exec(ctx, `update app_events set site_id = 8 where event_id = $1`, id); err != nil {
		t.Fatal(err)
	}
	f.eventBody(t, 8, id, ts)
	err := appissues.NewFeedbackWriter(f.pool, 0).Write(ctx, []appissues.FeedbackItem{
		{SiteID: 7, At: testNow, EventID: id, Message: "own"}, {SiteID: 8, At: testNow, EventID: id, Message: "theirs"},
	})
	if err != nil {
		t.Fatal(err)
	}
	for message, want := range map[string]int64{"own": 0, "theirs": f.foreign} {
		var issue int64
		if err := f.pool.QueryRow(ctx, `select coalesce(issue_id, 0) from app_feedback where message = $1`, message).Scan(&issue); err != nil || issue != want {
			t.Errorf("%s: issue %d, want %d (%v)", message, issue, want, err)
		}
	}
}

func TestFeedbackWriterQueueIsBounded(t *testing.T) {
	f := newFixture(t)
	w := appissues.NewFeedbackWriter(f.pool, 2)
	ok := 0
	for range 5 {
		if w.Add(appissues.FeedbackItem{SiteID: 7, At: testNow, Message: "x"}) {
			ok++
		}
	}
	if ok != 2 {
		t.Fatalf("accepted %d, want 2", ok)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- w.Run(ctx) }()
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	var n int
	if err := f.pool.QueryRow(context.Background(), `select count(*) from app_feedback`).Scan(&n); err != nil || n != 2 {
		t.Fatalf("flushed on shutdown = %d %v", n, err)
	}
	if w.Add(appissues.FeedbackItem{SiteID: 7, Message: strings.Repeat("y", 3)}) {
		t.Fatal("add after shutdown succeeded")
	}
}

func TestImpactCountsTheLast30DaysOnly(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	f.event(t, "i1", f.issue, testNow.Add(-time.Hour))
	f.event(t, "i2", f.issue, testNow.Add(-2*time.Hour))
	f.event(t, "i3", f.issue, testNow.AddDate(0, 0, -40))
	if _, err := f.pool.Exec(ctx, `update app_events set user_hash = case event_id when 'i1' then '\x01'::bytea else '\x02'::bytea end,
 session_hash = '\x0a', release = case event_id when 'i2' then '2' else '1' end where event_id in ('i1','i2','i3')`); err != nil {
		t.Fatal(err)
	}
	got, err := f.svc.Impact(ctx, 7, f.issue)
	if err != nil || got.Events != 2 || got.Users != 2 || got.Sessions != 1 || len(got.Releases) != 2 || len(got.Platforms) != 1 || got.Platforms[0].Value != "web" || got.Days != 30 {
		t.Fatalf("impact = %+v %v", got, err)
	}
	if _, err := f.svc.Impact(ctx, 7, f.foreign); err == nil {
		t.Fatal("foreign issue readable")
	}
}
