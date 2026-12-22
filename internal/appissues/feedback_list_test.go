package appissues_test

import (
	"context"
	"testing"
	"time"

	"supermetry/internal/appissues"
)

const (
	taggedEvent = "dddddddddddddddddddddddddddddddd"
	plainEvent  = "eeeeeeeeeeeeeeeeeeeeeeeeeeeeeeee"
)

func (f fixture) exec(t *testing.T, sql string, args ...any) {
	t.Helper()
	if _, err := f.pool.Exec(context.Background(), sql, args...); err != nil {
		t.Fatal(err)
	}
}

func deref(s *string) string {
	if s == nil {
		return "<nil>"
	}
	return *s
}

func TestFeedbackShowsTheReleaseAndEnvironmentOfItsEvent(t *testing.T) {
	f := newFixture(t)
	at := testNow.Add(-time.Hour)
	for _, id := range []string{taggedEvent, plainEvent} {
		f.event(t, id, f.issue, at)
		f.eventBody(t, 7, id, at)
	}
	f.exec(t, `update app_events set release = '2.1.0', environment = 'staging' where event_id = $1`, taggedEvent)
	// The same event ID in another project must not be read.
	f.eventBody(t, 8, lateEvent, at)
	f.exec(t, `insert into app_events(site_id,ts,received_at,event_id,issue_id,kind,release) values (8,$1,$1,$2,null,'error','other project')`, at, lateEvent)
	if err := appissues.NewFeedbackWriter(f.pool, 0).Write(context.Background(), []appissues.FeedbackItem{
		{SiteID: 7, At: testNow, EventID: taggedEvent, Message: "tagged"},
		{SiteID: 7, At: testNow, EventID: plainEvent, Message: "plain"},
		{SiteID: 7, At: testNow, EventID: lateEvent, Message: "unknown"},
	}); err != nil {
		t.Fatal(err)
	}
	list, err := f.svc.Feedback(context.Background(), 7, appissues.FeedbackQuery{})
	if err != nil || len(list) != 3 {
		t.Fatalf("list = %+v %v", list, err)
	}
	want := map[string][3]string{"tagged": {"Title", "2.1.0", "staging"}, "plain": {"Title", "1", "<nil>"}, "unknown": {"<nil>", "<nil>", "<nil>"}}
	for _, fb := range list {
		if got := [3]string{deref(fb.IssueTitle), deref(fb.Release), deref(fb.Environment)}; got != want[fb.Message] {
			t.Errorf("%s = %v, want %v", fb.Message, got, want[fb.Message])
		}
	}
}

func TestFeedbackFollowsAMergedIssue(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	at := testNow.Add(-time.Hour)
	f.event(t, taggedEvent, f.issue, at)
	f.eventBody(t, 7, taggedEvent, at)
	if err := appissues.NewFeedbackWriter(f.pool, 0).Write(ctx, []appissues.FeedbackItem{{SiteID: 7, At: testNow, EventID: taggedEvent, Message: "broken"}}); err != nil {
		t.Fatal(err)
	}
	if err := f.svc.Merge(ctx, 7, f.other, []int64{f.issue}, f.actor); err != nil {
		t.Fatal(err)
	}
	for _, issue := range []int64{0, f.other, f.issue} {
		list, err := f.svc.Feedback(ctx, 7, appissues.FeedbackQuery{IssueID: issue})
		if err != nil || len(list) != 1 || list[0].IssueID == nil || *list[0].IssueID != f.other || deref(list[0].Release) != "1" {
			t.Errorf("issue %d: list = %+v %v", issue, list, err)
		}
	}
}
