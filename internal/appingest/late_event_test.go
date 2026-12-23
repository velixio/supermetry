package appingest

import (
	"context"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/appissues"
)

// resolveIssue resolves an issue the way a member does, at the time at.
func resolveIssue(t *testing.T, w *Writer, id int64, at time.Time, release *string) {
	t.Helper()
	ctx := context.Background()
	tx, err := w.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx) //nolint:errcheck
	status := "resolved"
	service := appissues.New(w.pool, func() time.Time { return at })
	if _, err := service.UpdateTx(ctx, tx, 7, []int64{id}, appissues.Actor{System: true}, appissues.Change{Status: &status, ResolvedInRelease: release}); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
}

// An event from before an issue was resolved does not reopen it, however late it
// is stored. An event from after that does, also when the clock of its sender is
// behind.
func TestOnlyEventsAfterTheResolutionReopenAnIssue(t *testing.T) {
	fix := "1.0.0"
	const day = 24 * time.Hour
	for name, c := range map[string]struct {
		happened, received time.Duration // from the resolution
		checked            bool          // the sender's clock was compared
		release            *string
		want               string
	}{
		"received before, stored after":               {happened: -time.Minute, received: -time.Second, want: "resolved"},
		"received before from a clock that is ahead":  {happened: time.Minute, received: -time.Second, want: "resolved"},
		"happened before, received soon after":        {happened: -time.Hour, received: time.Hour, want: "resolved"},
		"happened before, received days after":        {happened: -time.Hour, received: 3 * day, checked: true, want: "resolved"},
		"happened after":                              {happened: time.Minute, received: time.Minute, want: "regressed"},
		"happened after, clock checked":               {happened: time.Minute, received: 3 * day, checked: true, want: "regressed"},
		"a clock that is behind, more than a day on":  {happened: -time.Hour, received: day + time.Minute, want: "regressed"},
		"with a fix release the releases alone count": {happened: -time.Hour, received: time.Hour, release: &fix, want: "regressed"},
	} {
		t.Run(name, func(t *testing.T) {
			pool, _, w := writerFixture(t)
			ctx := context.Background()
			resolved := testNow.Add(-4 * day)
			if err := w.flush(ctx, []Queued{queued("first", "fp", "1.0.0", resolved.Add(-2*time.Hour), 1)}); err != nil {
				t.Fatal(err)
			}
			resolveIssue(t, w, readIssue(t, pool, "fp").ID, resolved, c.release)
			q := queued("late", "fp", "1.0.0", resolved.Add(c.happened), 1)
			q.ReceivedAt, q.Event.ClockChecked = resolved.Add(c.received), c.checked
			if err := w.flush(ctx, []Queued{q}); err != nil {
				t.Fatal(err)
			}
			issue := readIssue(t, pool, "fp")
			var rows int
			var marked bool
			if err := pool.QueryRow(ctx, `select count(*) filter (where kind = 'regressed'), (select regressed_at is not null from app_issues where id = $1)
from app_issue_activity where issue_id = $1`, issue.ID).Scan(&rows, &marked); err != nil {
				t.Fatal(err)
			}
			// Alerts, emails and webhooks follow regressed_at and the timeline.
			if back := c.want == "regressed"; issue.Status != c.want || marked != back || (rows == 1) != back {
				t.Errorf("status %q, regressed_at set %v, %d timeline rows; want %q", issue.Status, marked, rows, c.want)
			}
			if issue.EventCount != 2 {
				t.Errorf("%d events counted, want 2", issue.EventCount)
			}
		})
	}
}

// One new event among late ones reopens the issue, and after it was reopened and
// resolved again the last resolution counts.
func TestTheLastResolutionDecides(t *testing.T) {
	pool, _, w := writerFixture(t)
	ctx := context.Background()
	at := func(d time.Duration, id string) Queued {
		q := queued(id, "fp", "1.0.0", testNow.Add(d), 1)
		q.ReceivedAt = testNow.Add(d)
		return q
	}
	late := func(d time.Duration, id string) Queued {
		q := at(d, id)
		q.ReceivedAt = testNow
		return q
	}
	status := func(want string, batch ...Queued) {
		t.Helper()
		if err := w.flush(ctx, batch); err != nil {
			t.Fatal(err)
		}
		if got := readIssue(t, pool, "fp").Status; got != want {
			t.Fatalf("status %q, want %q", got, want)
		}
	}
	status("open", at(-9*time.Hour, "a"))
	id := readIssue(t, pool, "fp").ID
	resolveIssue(t, w, id, testNow.Add(-8*time.Hour), nil)
	status("regressed", late(-9*time.Hour, "b"), at(-7*time.Hour, "c"), late(-10*time.Hour, "d"))
	resolveIssue(t, w, id, testNow.Add(-6*time.Hour), nil)
	status("resolved", late(-7*time.Hour, "e")) // after the first resolution, before the second
	status("regressed", at(-5*time.Hour, "f"))
}

type releaseReads struct{ n atomic.Int32 }

func (r *releaseReads) TraceQueryStart(ctx context.Context, _ *pgx.Conn, q pgx.TraceQueryStartData) context.Context {
	if strings.Contains(q.SQL, "min(ts) from app_events") {
		r.n.Add(1)
	}
	return ctx
}

func (*releaseReads) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// When each release was first seen takes a read of all its events. Late events can
// come with every batch, so it is only read for an issue whose releases need it:
// versions tell their order themselves.
func TestReleasesAreReadOnlyForAFixRelease(t *testing.T) {
	version, pkg, hash := "2.0.0", "app@2.0.0", "b81e004"
	for name, c := range map[string]struct {
		release *string
		event   string
		want    int32
	}{
		"resolved without a release":           {nil, "3f2a9c1", 0},
		"resolved in a version":                {&version, "1.0.0", 0},
		"resolved in a version of the package": {&pkg, "app@1.0.0", 0},
		"resolved in a commit":                 {&hash, "3f2a9c1", 1},
	} {
		t.Run(name, func(t *testing.T) {
			pool, _, w := writerFixture(t)
			ctx := context.Background()
			if err := w.flush(ctx, []Queued{queued("first", "fp", c.event, testNow.Add(-2*time.Hour), 1), queued("fix", "other", hash, testNow.Add(-time.Hour), 1)}); err != nil {
				t.Fatal(err)
			}
			resolveIssue(t, w, readIssue(t, pool, "fp").ID, testNow.Add(-time.Hour), c.release)
			reads := &releaseReads{}
			config := pool.Config()
			config.ConnConfig.Tracer = reads
			traced, err := pgxpool.NewWithConfig(ctx, config)
			if err != nil {
				t.Fatal(err)
			}
			defer traced.Close()
			w.pool = traced
			late := queued("late", "fp", c.event, testNow.Add(-90*time.Minute), 1)
			late.ReceivedAt = testNow
			if err := w.flush(ctx, []Queued{late}); err != nil {
				t.Fatal(err)
			}
			if got := readIssue(t, pool, "fp").Status; got != "resolved" {
				t.Errorf("status %q, want resolved", got)
			}
			if got := reads.n.Load(); got != c.want {
				t.Errorf("the releases were read %d times, want %d", got, c.want)
			}
		})
	}
}
