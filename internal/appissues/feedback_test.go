package appissues_test

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"supermetry/internal/appissues"
	"supermetry/internal/db"
	"supermetry/internal/dropstats"
	"supermetry/internal/lateerase"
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

// A report has the hash of its writer, or else that of the user of its event, never
// that of another project's event.
func TestFeedbackKeepsTheHashOfTheUser(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	own, users := strings.Repeat("o", 32), strings.Repeat("u", 32)
	stored := func(id string, site int32) {
		t.Helper()
		f.event(t, id, f.issue, testNow)
		f.exec(t, `update app_events set user_hash = $1, site_id = $2 where event_id = $3`, []byte(users), site, id)
		f.eventBody(t, site, id, testNow)
	}
	stored("known", 7)
	stored("foreign", 8)
	w := appissues.NewFeedbackWriter(f.pool, 0)
	if err := w.Write(ctx, []appissues.FeedbackItem{
		{SiteID: 7, At: testNow, EventID: "known", Message: "from the event"},
		{SiteID: 7, At: testNow, EventID: "known", UserHash: []byte(own), Message: "own before the event"},
		{SiteID: 7, At: testNow, EventID: "foreign", Message: "event of another project"},
		{SiteID: 7, At: testNow, EventID: "late", Message: "late event"},
		{SiteID: 7, At: testNow, EventID: "late", UserHash: []byte(own), Message: "own and late event"},
		{SiteID: 7, At: testNow, UserHash: []byte(own), Message: "own without event"},
		{SiteID: 7, At: testNow, Message: "nothing known"},
	}); err != nil {
		t.Fatal(err)
	}
	tick, _ := runFeedback(t, w) // after Write, which is not for two at once
	stored("late", 7)
	// The reports of testNow count as kept for long: the search begins when they are stored.
	tick(time.Now().Add(3 * time.Second))
	for message, want := range map[string]string{
		"from the event": users, "own before the event": own, "event of another project": "", "late event": users,
		"own and late event": own, "own without event": own, "nothing known": "",
	} {
		var got []byte
		if err := f.pool.QueryRow(ctx, `select user_hash from app_feedback where message = $1`, message).Scan(&got); err != nil || string(got) != want {
			t.Errorf("%s: hash %q, want %q (%v)", message, got, want, err)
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

func TestLateFeedbackOfAnErasedUserIsLeftOut(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	user := []byte(strings.Repeat("u", 32))
	f.exec(t, `insert into app_erasure_requests(site_id,user_hash,status,requested_by,completed_at) values (7,$1,'done','user:1',now())`, user)
	late, now := time.Now().Add(-10*time.Minute), time.Now()
	if err := appissues.NewFeedbackWriter(f.pool, 0).Write(ctx, []appissues.FeedbackItem{
		{SiteID: 7, At: late, Message: "late", UserHash: user},
		{SiteID: 7, At: late, Message: "nobody"},
		{SiteID: 7, At: late, Message: "other", UserHash: []byte(strings.Repeat("o", 32))},
		{SiteID: 7, At: now, Message: "new", UserHash: user},
	}); err != nil {
		t.Fatal(err)
	}
	var stored string
	if err := f.pool.QueryRow(ctx, `select string_agg(message,' ' order by message) from app_feedback`).Scan(&stored); err != nil || stored != "new nobody other" {
		t.Fatalf("stored: %s, %v", stored, err)
	}
}

func TestLateFeedbackWithoutAUserIsLeftOutWithItsErasedEvent(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	hash := []byte(strings.Repeat("u", 32))
	now := time.Now()
	late := now.Add(-10 * time.Minute)
	for _, id := range []string{"erased", "body", "user"} {
		f.event(t, id, f.issue, late)
	}
	f.eventBody(t, 7, "body", late)                                                                        // it never had a user: an erasure takes the body too
	f.exec(t, `update app_events set user_hash=$1 where event_id='user'`, []byte(strings.Repeat("o", 32))) // someone else
	reports := func(suffix string, at time.Time) (items []appissues.FeedbackItem) {
		for _, id := range []string{"erased", "body", "user", "unknown", ""} {
			items = append(items, appissues.FeedbackItem{SiteID: 7, At: at, Message: id + suffix, EventID: id})
		}
		return items
	}
	stored := func() (messages string) {
		t.Helper()
		if err := f.pool.QueryRow(ctx, `select coalesce(string_agg(message,' ' order by message),'') from app_feedback`).Scan(&messages); err != nil {
			t.Fatal(err)
		}
		f.exec(t, `delete from app_feedback`)
		return messages
	}
	write := func(items []appissues.FeedbackItem) {
		t.Helper()
		if err := appissues.NewFeedbackWriter(f.pool, 0).Write(ctx, items); err != nil {
			t.Fatal(err)
		}
	}
	all := "- body- erased- unknown- user-"
	write(reports("-", late))
	if got := stored(); got != all {
		t.Fatalf("without an erasure: %s", got)
	}
	f.exec(t, `insert into app_erasure_requests(site_id,user_hash,status,requested_by,created_at,completed_at) values (7,$1,'done','user:1',$2,now())`, hash, late.Add(-time.Hour))
	write(reports("-", late))
	if got := stored(); got != all {
		t.Fatalf("after an erasure before the reports: %s", got)
	}
	f.exec(t, `update app_erasure_requests set created_at=now()`)
	write(append(reports("-", late), reports("+", now)...))
	if got := stored(); got != "+ - body+ body- unknown+ unknown- user+ user-" {
		t.Fatalf("after the erasure of a user: %s", got)
	}
	f.exec(t, `delete from app_erasure_requests`)
	f.exec(t, `insert into profile_erasure_requests(site_id,profile_id,external_hash,status,requested_by) values (7,1,$1,'pending','user:1')`, hash)
	f.exec(t, `update app_events set install_hash=$1 where event_id='user'`, hash)
	write(reports("-", late))
	if got := stored(); got != "- body- unknown- user-" {
		t.Fatalf("during the erasure of an install: %s", got)
	}
}

// The erasure is running, and the event still has its user: the report is compared by it.
func TestLateFeedbackIsComparedByTheUserOfItsEvent(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	alice, bob, phone := []byte(strings.Repeat("a", 32)), []byte(strings.Repeat("b", 32)), []byte(strings.Repeat("p", 32))
	late := time.Now().Add(-10 * time.Minute)
	for id, user := range map[string][]byte{"alice": alice, "bob": bob, "phone": bob} {
		f.event(t, id, f.issue, late)
		f.eventBody(t, 7, id, late)
		f.exec(t, `update app_events set user_hash=$1 where event_id=$2`, user, id)
	}
	f.exec(t, `update app_events set install_hash=$1 where event_id='phone'`, phone)
	f.exec(t, `insert into app_erasure_requests(site_id,user_hash,status,requested_by) values (7,$1,'pending','user:1')`, alice)
	f.exec(t, `insert into profile_erasure_requests(site_id,profile_id,external_hash,status,requested_by)
values (7,1,sha256(convert_to('i:'||encode($1::bytea,'hex'),'UTF8')),'pending','user:1')`, phone)
	var items []appissues.FeedbackItem
	for _, id := range []string{"alice", "bob", "phone"} {
		items = append(items, appissues.FeedbackItem{SiteID: 7, At: late, Message: id + "-late", EventID: id},
			appissues.FeedbackItem{SiteID: 7, At: time.Now(), Message: id + "-new", EventID: id})
	}
	if err := appissues.NewFeedbackWriter(f.pool, 0).Write(ctx, items); err != nil {
		t.Fatal(err)
	}
	var stored string
	if err := f.pool.QueryRow(ctx, `select string_agg(message,' ' order by message) from app_feedback`).Scan(&stored); err != nil || stored != "alice-new bob-late bob-new phone-new" {
		t.Fatalf("stored: %s, %v", stored, err)
	}
}

// An erasure deletes the reports about the events of the user, whoever wrote them. A late one
// is treated the same, and the reports about other events stay.
func TestLateFeedbackOfAnotherUserIsLeftOutWithTheErasedEvent(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	alice, bob := []byte(strings.Repeat("a", 32)), []byte(strings.Repeat("b", 32))
	late := time.Now().Add(-10 * time.Minute)
	for _, event := range []struct {
		id   string
		user []byte
		body bool
	}{
		{"alice", alice, true}, {"cleared", nil, false},
		{"bob", bob, true}, {"bob-no-body", bob, false}, {"anonymous", nil, true},
	} {
		f.event(t, event.id, f.issue, late)
		f.exec(t, `update app_events set user_hash=$1 where event_id=$2`, event.user, event.id)
		if event.body {
			f.eventBody(t, 7, event.id, late)
		}
	}
	f.exec(t, `insert into app_erasure_requests(site_id,user_hash,status,requested_by) values (7,$1,'pending','user:1')`, alice)
	items := []appissues.FeedbackItem{{SiteID: 7, At: late, Message: "no-event", UserHash: bob}}
	for _, id := range []string{"alice", "cleared", "bob", "bob-no-body", "anonymous"} {
		items = append(items, appissues.FeedbackItem{SiteID: 7, At: late, Message: id, EventID: id, UserHash: bob})
	}
	if err := appissues.NewFeedbackWriter(f.pool, 0).Write(ctx, items); err != nil {
		t.Fatal(err)
	}
	var stored string
	if err := f.pool.QueryRow(ctx, `select string_agg(message,' ' order by message collate "C") from app_feedback`).Scan(&stored); err != nil || stored != "anonymous bob bob-no-body no-event" {
		t.Fatalf("stored: %s, %v", stored, err)
	}
}

// A new report about an event that has lost its person already is left out, because no erasure
// would find it. That needs an erasure whose request is newer than the event. Reports about
// new events are stored, also if their details are not there yet.
func TestNewFeedbackAboutAClearedEventIsLeftOut(t *testing.T) {
	user, install := []byte(strings.Repeat("a", 32)), []byte(strings.Repeat("p", 32))
	now := time.Now()
	before, request := now.Add(-20*time.Minute), now.Add(-10*time.Minute)
	for name, erasure := range map[string]string{
		"user, done":       `insert into app_erasure_requests(site_id,user_hash,status,requested_by,created_at,completed_at) values (7,null,'done','user:1',$1,now())`,
		"user, running":    `insert into app_erasure_requests(site_id,user_hash,status,requested_by,created_at) values (7,sha256('someone'),'running','user:1',$1)`,
		"install, done":    `insert into profile_erasure_requests(site_id,profile_id,external_hash,status,requested_by,created_at,completed_at) values (7,1,sha256('someone'),'done','user:1',$1,now())`,
		"install, running": `insert into profile_erasure_requests(site_id,profile_id,external_hash,status,requested_by,created_at) values (7,1,sha256('someone'),'running','user:1',$1)`,
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			f.exec(t, erasure, request)
			var items []appissues.FeedbackItem
			for _, event := range []struct {
				id      string
				arrived time.Time
				named   bool // it still has its user and install
				body    bool
			}{
				{"cleared", before, false, false}, {"named", before, true, false}, {"details", before, false, true},
				{"after the request", request.Add(time.Minute), false, false}, {"just now", now, false, false},
			} {
				f.event(t, event.id, f.issue, event.arrived)
				if event.named {
					f.exec(t, `update app_events set user_hash=$1, install_hash=$2 where event_id=$3`, user, install, event.id)
				}
				if event.body {
					f.eventBody(t, 7, event.id, event.arrived)
				}
			}
			for _, id := range []string{"cleared", "named", "details", "after the request", "just now", "unknown"} {
				items = append(items, appissues.FeedbackItem{SiteID: 7, At: now, Message: id, EventID: id})
			}
			items = append(items, appissues.FeedbackItem{SiteID: 7, At: now, Message: "cleared, of another user", EventID: "cleared", UserHash: user},
				appissues.FeedbackItem{SiteID: 7, At: now, Message: "no event"}, appissues.FeedbackItem{SiteID: 8, At: now, Message: "other project", EventID: "cleared"})
			if err := appissues.NewFeedbackWriter(f.pool, 0).Write(t.Context(), items); err != nil {
				t.Fatal(err)
			}
			var stored string
			if err := f.pool.QueryRow(t.Context(), `select string_agg(message,', ' order by message collate "C") from app_feedback`).Scan(&stored); err != nil ||
				stored != "after the request, details, just now, named, no event, other project, unknown" {
				t.Errorf("stored: %s, %v", stored, err)
			}
		})
	}
}

// The same if the report has waited, as in an outage: the erasure is older than the report,
// but newer than the event.
func TestLateFeedbackAboutAClearedEventIsLeftOut(t *testing.T) {
	user := []byte(strings.Repeat("a", 32))
	now := time.Now()
	for name, erasure := range map[string]string{
		"user":    `insert into app_erasure_requests(site_id,user_hash,status,requested_by,created_at,completed_at) values (7,null,'done','user:1',$1,$2)`,
		"install": `insert into profile_erasure_requests(site_id,profile_id,external_hash,status,requested_by,created_at,completed_at) values (7,1,sha256('someone'),'done','user:1',$1,$2)`,
	} {
		for _, waited := range []time.Duration{0, 5 * time.Minute, time.Hour} {
			t.Run(name+", "+waited.String(), func(t *testing.T) {
				f := newFixture(t)
				f.exec(t, erasure, now.Add(-2*time.Hour), now.Add(-110*time.Minute))
				var items []appissues.FeedbackItem
				for id, arrived := range map[string]time.Time{"cleared": now.Add(-3 * time.Hour), "details": now.Add(-3 * time.Hour), "after": now.Add(-100 * time.Minute)} {
					f.event(t, id, f.issue, arrived)
					items = append(items, appissues.FeedbackItem{SiteID: 7, At: now.Add(-waited), Message: id, EventID: id})
				}
				f.eventBody(t, 7, "details", now.Add(-3*time.Hour))
				items = append(items, appissues.FeedbackItem{SiteID: 7, At: now.Add(-waited), Message: "cleared, of another user", EventID: "cleared", UserHash: user},
					appissues.FeedbackItem{SiteID: 7, At: now.Add(-waited), Message: "unknown", EventID: "unknown"},
					appissues.FeedbackItem{SiteID: 7, At: now.Add(-waited), Message: "no event"})
				if err := appissues.NewFeedbackWriter(f.pool, 0).Write(t.Context(), items); err != nil {
					t.Fatal(err)
				}
				var stored string
				if err := f.pool.QueryRow(t.Context(), `select string_agg(message,', ' order by message collate "C") from app_feedback`).Scan(&stored); err != nil ||
					stored != "after, details, no event, unknown" {
					t.Errorf("stored: %s, %v", stored, err)
				}
			})
		}
	}
}

// The queries for the events of reports open no partition that is older than these events,
// also with a plan that does not know the parameters.
func TestFeedbackOpensNoOldPartitions(t *testing.T) {
	f := newFixture(t)
	now := time.Now()
	if err := db.EnsureAppEventPartitions(t.Context(), f.pool, now.AddDate(0, -6, 0), now.AddDate(0, 1, 0)); err != nil {
		t.Fatal(err)
	}
	items := []appissues.FeedbackItem{{SiteID: 7, At: now, EventID: "a"}, {SiteID: 8, At: now.Add(-time.Hour), EventID: "b"}}
	oldest := now.Add(-49 * time.Hour).UTC().Format("200601")
	partition := regexp.MustCompile(` on (app_event\w*?_(\d{6})\w*)`)
	conn, err := f.pool.Acquire(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Release()
	for _, mode := range []string{"force_custom_plan", "force_generic_plan"} {
		if _, err := conn.Exec(t.Context(), `set plan_cache_mode=`+mode); err != nil {
			t.Fatal(err)
		}
		for name, query := range map[string]string{"cleared": appissues.ClearedEventsSQL, "late": appissues.LateEventsSQL} {
			rows, _ := conn.Query(t.Context(), `explain `+query, appissues.EventsOf(items)...)
			lines, err := pgx.CollectRows(rows, pgx.RowTo[string])
			if err != nil {
				t.Fatal(err)
			}
			plan := strings.Join(lines, "\n")
			read := partition.FindAllStringSubmatch(plan, -1)
			if len(read) < 2 {
				t.Errorf("%s, %s: no partitions of both tables in the plan:\n%s", name, mode, plan)
			}
			for _, p := range read {
				if p[2] < oldest {
					t.Errorf("%s, %s: opens %s:\n%s", name, mode, p[1], plan)
				}
			}
		}
	}
	if _, err := conn.Exec(t.Context(), `reset plan_cache_mode`); err != nil {
		t.Fatal(err)
	}
}

// The database can be away when the server starts.
func TestFeedbackOfAnEarlierRunIsLoadedLater(t *testing.T) {
	f := newFixture(t)
	at := time.Now()
	if err := appissues.NewFeedbackWriter(f.pool, 0).Write(t.Context(), []appissues.FeedbackItem{{SiteID: 7, At: at, EventID: lateEvent, Message: "broken"}}); err != nil {
		t.Fatal(err)
	}
	f.event(t, lateEvent, f.issue, at)
	f.eventBody(t, 7, lateEvent, at)
	f.exec(t, `alter table app_feedback rename to app_feedback_away`)
	w := appissues.NewFeedbackWriter(f.pool, 0)
	tick, stop := runFeedback(t, w)
	tick(at) // after the first try
	f.exec(t, `alter table app_feedback_away rename to app_feedback`)
	tick(at.Add(2 * time.Minute))
	tick(at.Add(3 * time.Minute))
	if got, _ := f.feedbackIssue(t, lateEvent); got != f.issue {
		t.Errorf("issue = %d, want %d", got, f.issue)
	}
	stop()
	if n := w.Waiting(); n != 0 {
		t.Errorf("%d reports still wait", n)
	}
}

// While a late event of the project is being stored without its details, a late report about
// an event waits and is stored afterwards, though its first attempts ran out of time. Other
// reports do not wait, and reports do not wait for each other.
func TestOnlyLateReportsAboutEventsWait(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	hold := func(lock func(context.Context, pgx.Tx, []int32) error) pgx.Tx {
		t.Helper()
		tx, err := f.pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = tx.Rollback(ctx) })
		if err := lock(ctx, tx, []int32{7}); err != nil {
			t.Fatal(err)
		}
		return tx
	}
	count := func() (n int) {
		t.Helper()
		if err := f.pool.QueryRow(ctx, `select count(*) from app_feedback`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	late := time.Now().Add(-10 * time.Minute)
	about := appissues.FeedbackItem{SiteID: 7, At: late, Message: "late", EventID: "unknown"}
	short, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	w := appissues.NewFeedbackWriter(f.pool, 0)

	reports := hold(lateerase.LockReports)
	if err := w.Write(short, []appissues.FeedbackItem{about}); err != nil {
		t.Fatalf("beside another report: %v", err)
	}
	if err := reports.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	event := hold(lateerase.LockEvents)
	if err := w.Write(short, []appissues.FeedbackItem{
		{SiteID: 7, At: time.Now(), Message: "new", EventID: "unknown"},
		{SiteID: 7, At: late, Message: "about no event", UserHash: []byte(strings.Repeat("u", 32))},
	}); err != nil {
		t.Fatalf("beside an event: %v", err)
	}
	if n := count(); n != 3 {
		t.Fatalf("%d reports are stored, want 3", n)
	}

	w = appissues.NewFeedbackWriter(f.pool, 0)
	w.SetFirstAttempt(100 * time.Millisecond)
	w.CountDrops(func(int32, time.Time, dropstats.Reason) { t.Error("a report is lost") })
	run, stop := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- w.Run(run) }()
	defer func() {
		stop()
		if err := <-done; err != nil {
			t.Error(err)
		}
	}()
	w.Add(about)
	time.Sleep(4 * time.Second) // a flush after two, then several attempts
	if n := count(); n != 3 {
		t.Fatalf("while the event is being stored: %d reports, want 3", n)
	}
	if err := event.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	for deadline := time.Now().Add(30 * time.Second); count() != 4; time.Sleep(20 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("after the event: %d reports, want 4", count())
		}
	}
}
