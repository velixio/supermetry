package appingest

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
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
	if strings.Contains(q.SQL, "select release, min(ts)") && strings.Contains(q.SQL, "from app_events where site_id") {
		r.n.Add(1)
	}
	return ctx
}

func (*releaseReads) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// When each release was first seen takes a read of all its events. Late events can
// come with every batch, so it is only read for an issue whose releases need it:
// versions tell their order themselves.
func TestReleasesAreReadOnlyForAFixRelease(t *testing.T) {
	version, pkg, hash, build := "2.0.0", "app@2.0.0", "b81e004", "app@2.0.0-b81e004"
	for name, c := range map[string]struct {
		release *string
		event   string
		want    int32
	}{
		"resolved without a release":           {nil, "3f2a9c1", 0},
		"resolved in a version":                {&version, "1.0.0", 0},
		"resolved in a version of the package": {&pkg, "app@1.0.0", 0},
		"resolved in a commit":                 {&hash, "3f2a9c1", 1},
		"resolved in a build with a commit":    {&build, "app@2.0.0-3f2a9c1", 1},
	} {
		t.Run(name, func(t *testing.T) {
			pool, _, w := writerFixture(t)
			ctx := context.Background()
			if err := w.flush(ctx, []Queued{queued("first", "fp", c.event, testNow.Add(-2*time.Hour), 1), queued("fix", "other", hash, testNow.Add(-time.Hour), 1), queued("fix2", "other", build, testNow.Add(-time.Hour), 1)}); err != nil {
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
			if c.want == 0 {
				return
			}

			// The next batches do not read again, for a minute.
			now := time.Now()
			w.oldBuilds.now = func() time.Time { return now }
			send := func(id, release string, want int32) {
				t.Helper()
				q := queued(id, "fp", release, testNow, 1)
				q.ReceivedAt = testNow
				if err := w.flush(ctx, []Queued{q}); err != nil {
					t.Fatal(err)
				}
				if got := reads.n.Load(); got != want {
					t.Errorf("%s: the releases were read %d times, want %d", id, got, want)
				}
			}
			send("again", c.event, 1)
			now = now.Add(2 * oldBuildsKept)
			send("later", c.event, 2)
			if got := readIssue(t, pool, "fp").Status; got != "resolved" {
				t.Errorf("status %q, want resolved", got)
			}
			// Another release is looked at, and so is the same one for another fix.
			first := c.event
			resolveIssue(t, w, readIssue(t, pool, "fp").ID, testNow, &first)
			send("other fix", c.event, 2)
			if got := readIssue(t, pool, "fp").Status; got != "regressed" {
				t.Errorf("status %q after another resolution, want regressed", got)
			}
			resolveIssue(t, w, readIssue(t, pool, "fp").ID, testNow, c.release)
			send("resolved again", c.event, 2) // still an old build
			send("new", c.event+"d", 3)
			if got := readIssue(t, pool, "fp").Status; got != "regressed" {
				t.Errorf("status %q after a new release, want regressed", got)
			}
		})
	}
}

// The decision for an issue that was resolved in the next release, with results
// that are written down here and not taken from the code.
func TestWhatReopensAnIssueResolvedInTheNextRelease(t *testing.T) {
	const day = 24 * time.Hour
	resolved := testNow.Add(-2 * day)
	type event struct {
		release            string
		happened, received time.Duration // before the resolution
	}
	seen := func(release string, before time.Duration) event { return event{release, before, before} }
	// Up to version 0.1.38 the names were stored cut to 64 bytes.
	long := func(n int) string {
		return fmt.Sprintf("com.example.a-rather-long-application-name-for-the-shop@build-%d-of-the-main-branch-7f3a", n)
	}
	cutInVersion := strings.Repeat("a", 58) + "@1.2.1" // of 1.2.10
	for name, c := range map[string]struct {
		before []event
		newest string // what "next release" stores
		gone   string // a release whose events from before the resolution are dropped
		in     event
		want   string
	}{
		"one package, a newer version":                  {[]event{seen("app@1.9.0", 5*day)}, "app@1.9.0", "", seen("app@2.0.0", -day), "regressed"},
		"one package, a late patch":                     {[]event{seen("app@1.2.0", 6*day), seen("app@2.0.0", 5*day)}, "app@2.0.0", "", seen("app@1.2.9", -day), "resolved"},
		"one package, four numbers, a late patch":       {[]event{seen("app@2.0.0.0", 5*day)}, "app@2.0.0.0", "", seen("app@1.2.3.4", -day), "resolved"},
		"one package, four numbers, a newer one":        {[]event{seen("app@1.2.3.4", 5*day)}, "app@1.2.3.4", "", seen("app@1.2.3.10", -day), "regressed"},
		"one package, the clock is behind":              {[]event{seen("app@1.9.0", 5*day)}, "app@1.9.0", "", event{"app@2.0.0", 9 * day, -day}, "regressed"},
		"one package, stored after a wait in the queue": {[]event{seen("app@1.9.0", 5*day)}, "app@1.9.0", "", event{"app@2.0.0", 9 * day, time.Minute}, "regressed"},
		"plain versions, the clock is behind":           {[]event{seen("1.9.0", 5*day)}, "1.9.0", "", event{"2.0.0", 9 * day, -day}, "regressed"},
		"an event without a release is no name":         {[]event{seen("app@1.9.0", 5*day), seen("", 6*day)}, "app@1.9.0", "", event{"app@2.0.0", 9 * day, -day}, "regressed"},
		"mixed, an old build with a plain version":      {[]event{seen("2.0.0", 7*day), seen("nightly", 6*day), seen("1.2.9", 5*day)}, "1.2.9", "", seen("2.0.0", -day), "resolved"},
		"mixed, an old build of a package":              {[]event{seen("app@2.0.0", 7*day), seen("web@1.0.0", 6*day), seen("app@1.2.9", 5*day)}, "app@1.2.9", "", seen("app@2.0.0", -day), "resolved"},
		"mixed, a newer version":                        {[]event{seen("2.0.0", 7*day), seen("nightly", 6*day), seen("1.2.9", 5*day)}, "1.2.9", "", seen("2.0.1", -day), "regressed"},
		"mixed, a newer version, clock behind":          {[]event{seen("2.0.0", 7*day), seen("nightly", 6*day), seen("1.2.9", 5*day)}, "1.2.9", "", event{"2.0.1", 9 * day, -day}, "regressed"},
		"mixed, a newer version, old events gone":       {[]event{seen("nightly", 6*day), seen("1.2.9", 5*day)}, "1.2.9", "1.2.9", event{"2.0.0", -day, -day}, "regressed"},
		"mixed, an old build, its old events gone":      {[]event{seen("2.0.0", 7*day), seen("nightly", 6*day), seen("1.2.9", 5*day)}, "1.2.9", "2.0.0", seen("2.0.0", -day), "regressed"},
		"other names, a later one":                      {[]event{seen("3f2a9c1", 5*day)}, "3f2a9c1", "", seen("b81e004", -day), "regressed"},
		"other names, an old build":                     {[]event{seen("b81e004", 6*day), seen("3f2a9c1", 5*day)}, "3f2a9c1", "", seen("b81e004", -day), "resolved"},
		"other names, the clock is behind":              {[]event{seen("3f2a9c1", 5*day)}, "3f2a9c1", "", event{"b81e004", 9 * day, -day}, "regressed"},
		"long names, an old build with its full name":   {[]event{seen(long(1)[:64], 6*day), seen(long(2)[:64], 5*day)}, long(2)[:64], "", seen(long(1), -day), "resolved"},
		"long names, the newest one with its full name": {[]event{seen(long(1)[:64], 6*day), seen(long(2)[:64], 5*day)}, long(2)[:64], "", seen(long(2), -day), "resolved"},
		"long names, a new build":                       {[]event{seen(long(1)[:64], 6*day), seen(long(2)[:64], 5*day)}, long(2)[:64], "", seen(long(3), -day), "regressed"},
		"long names, a new build, the clock is behind":  {[]event{seen(long(1)[:64], 6*day), seen(long(2)[:64], 5*day)}, long(2)[:64], "", event{long(3), 9 * day, -day}, "regressed"},
		"a version that was cut, an older one":          {[]event{seen(cutInVersion[:63]+"9", 6*day), seen(cutInVersion, 5*day)}, cutInVersion, "", seen(cutInVersion[:63]+"9", -day), "resolved"},
		"a version that was cut, a newer one":           {[]event{seen(cutInVersion[:63]+"9", 6*day), seen(cutInVersion, 5*day)}, cutInVersion, "", seen(cutInVersion[:61]+"3.0", -day), "regressed"},
		"commits after the version, a later one":        {[]event{seen("app@1.2.3-b81e004", 5*day)}, "app@1.2.3-b81e004", "", seen("app@1.2.3-3f2a9c1", -day), "regressed"},
		"commits after the version, an old build":       {[]event{seen("app@1.2.3-3f2a9c1", 6*day), seen("app@1.2.3-b81e004", 5*day)}, "app@1.2.3-b81e004", "", seen("app@1.2.3-3f2a9c1", -day), "resolved"},
		"commits after the version, the clock behind":   {[]event{seen("app@1.2.3-b81e004", 5*day)}, "app@1.2.3-b81e004", "", event{"app@1.2.3-3f2a9c1", 9 * day, -day}, "regressed"},
		"commits after a plain version":                 {[]event{seen("1.2.3-b81e004", 5*day)}, "1.2.3-b81e004", "", seen("1.2.3-3f2a9c1", -day), "regressed"},
		"git describe, the first build after a tag":     {[]event{seen("app@1.2.3", 5*day)}, "app@1.2.3", "", seen("app@1.2.3-5-g3f2a9c1", -day), "regressed"},
		"git describe, plain, the first after a tag":    {[]event{seen("1.2.3", 5*day)}, "1.2.3", "", seen("1.2.3-5-g3f2a9c1", -day), "regressed"},
		"git describe, a later build":                   {[]event{seen("app@1.2.3-9-g3f2a9c1", 5*day)}, "app@1.2.3-9-g3f2a9c1", "", seen("app@1.2.3-10-gb81e004", -day), "regressed"},
		"git describe, an old build":                    {[]event{seen("app@1.2.3-10-gb81e004", 6*day), seen("app@1.2.3-9-g3f2a9c1", 7*day)}, "app@1.2.3-10-gb81e004", "", seen("app@1.2.3-9-g3f2a9c1", -day), "resolved"},
		"git describe, a build of the version before":   {[]event{seen("app@1.2.3", 5*day)}, "app@1.2.3", "", seen("app@1.2.2-7-g3f2a9c1", -day), "resolved"},
		"a pre-release after its release":               {[]event{seen("app@1.2.3", 5*day)}, "app@1.2.3", "", seen("app@1.2.3-rc.1", -day), "resolved"},
		"a pre-release after its plain release":         {[]event{seen("1.2.3", 5*day)}, "1.2.3", "", seen("1.2.3-rc.1", -day), "resolved"},
		"a pre-release after builds with a commit":      {[]event{seen("app@1.2.3-3f2a9c1", 5*day)}, "app@1.2.3-3f2a9c1", "", seen("app@1.2.3-rc.1", -day), "regressed"},
		"the release after its pre-release":             {[]event{seen("app@1.2.3-rc.1", 5*day)}, "app@1.2.3-rc.1", "", seen("app@1.2.3", -day), "regressed"},
		"a later pre-release":                           {[]event{seen("1.2.3-rc2", 5*day)}, "1.2.3-rc2", "", seen("1.2.3-rc10", -day), "regressed"},
		"a commit of digits after a word":               {[]event{seen("1.2.3-next-1234567", 5*day)}, "1.2.3-next-1234567", "", seen("1.2.3-next-3f2a9c1", -day), "regressed"},
		"a commit of digits after a word, a package":    {[]event{seen("app@1.2.3-dev.7654321", 5*day)}, "app@1.2.3-dev.7654321", "", seen("app@1.2.3-dev.b81e004", -day), "regressed"},
		"another build of a plain version":              {[]event{seen("1.2.3+5", 5*day)}, "1.2.3+5", "", seen("1.2.3+6", -day), "resolved"},
		"the newest release itself":                     {[]event{seen("app@1.9.0", 5*day)}, "app@1.9.0", "", seen("app@1.9.0", -day), "resolved"},
	} {
		t.Run(name, func(t *testing.T) {
			pool, _, w := writerFixture(t)
			ctx := context.Background()
			at := func(id string, e event) Queued {
				q := queued(id, "fp", e.release, resolved.Add(-e.happened), 1)
				q.ReceivedAt = resolved.Add(-e.received)
				return q
			}
			var batch []Queued
			for i, e := range c.before {
				batch = append(batch, at(fmt.Sprint("before", i), e))
			}
			if err := w.flush(ctx, batch); err != nil {
				t.Fatal(err)
			}
			next := "next"
			resolveIssue(t, w, readIssue(t, pool, "fp").ID, resolved, &next)
			if got := readIssue(t, pool, "fp").ResolvedIn; got == nil || *got != c.newest {
				t.Fatalf("resolved in %v, want %q", got, c.newest)
			}
			if c.gone != "" {
				// Still in use: another issue gets an event right after the resolution.
				still := queued("still", "other", c.gone, resolved.Add(time.Hour), 1)
				still.ReceivedAt = still.Event.TS
				if err := w.flush(ctx, []Queued{still}); err != nil {
					t.Fatal(err)
				}
				if _, err := pool.Exec(ctx, `delete from app_events where release = $1 and ts < $2`, c.gone, resolved); err != nil {
					t.Fatal(err)
				}
			}
			if err := w.flush(ctx, []Queued{at("in", c.in)}); err != nil {
				t.Fatal(err)
			}
			if got := readIssue(t, pool, "fp").Status; got != c.want {
				t.Fatalf("status %q, want %q", got, c.want)
			}
		})
	}
}

// Retention can drop the older events of a release that is still in use. Then the
// newer release seems to be the older one.
func TestANewerVersionReopensAfterOldEventsAreGone(t *testing.T) {
	for _, names := range [][2]string{{"app@1.9.0", "app@2.0.0"}, {"1.9.0", "2.0.0"}} {
		pool, _, w := writerFixture(t)
		ctx := context.Background()
		old, newer := names[0], names[1]
		if err := w.flush(ctx, []Queued{queued("a", "fp", old, testNow.Add(-9*time.Hour), 1)}); err != nil {
			t.Fatal(err)
		}
		next := "next"
		resolveIssue(t, w, readIssue(t, pool, "fp").ID, testNow.Add(-8*time.Hour), &next)
		if err := w.flush(ctx, []Queued{queued("b", "other", newer, testNow.Add(-7*time.Hour), 1), queued("c", "other", old, testNow.Add(-6*time.Hour), 1)}); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `delete from app_events where ts < $1`, testNow.Add(-8*time.Hour)); err != nil {
			t.Fatal(err)
		}
		if err := w.flush(ctx, []Queued{queued("d", "fp", newer, testNow.Add(-time.Hour), 1)}); err != nil {
			t.Fatal(err)
		}
		if got := readIssue(t, pool, "fp").Status; got != "regressed" {
			t.Errorf("%s after %s: status %q, want regressed", newer, old, got)
		}
	}
}

func TestOldBuildsAreLimited(t *testing.T) {
	old := newOldBuilds()
	fix := "b81e004"
	for i := range int64(3 * maxOldBuilds) {
		g := &issueGroup{id: i, resolvedIn: &fix, releases: map[string]struct{}{"3f2a9c1": {}, fix: {}}}
		old.add([]oldBuild{oldBuildOf(g, "3f2a9c1")})
		if known := old.known([]*issueGroup{g, {id: i}}); !known[oldBuildOf(g, "3f2a9c1")] || len(known) != 1 || len(old.until) > maxOldBuilds {
			t.Fatalf("issue %d: %v, %d entries", i, known, len(old.until))
		}
	}
}

// oldBuildFixture has an issue that is resolved in 3f2a9c1, which came after b81e004.
// Without the times, the order of the characters would say the opposite.
func oldBuildFixture(t *testing.T) (*pgxpool.Pool, *Writer) {
	t.Helper()
	pool, _, w := writerFixture(t)
	fix := "3f2a9c1"
	if err := w.flush(context.Background(), []Queued{queued("old", "fp", "b81e004", testNow.Add(-2*time.Hour), 1), queued("fix", "other", fix, testNow.Add(-time.Hour), 1)}); err != nil {
		t.Fatal(err)
	}
	resolveIssue(t, w, readIssue(t, pool, "fp").ID, testNow.Add(-time.Hour), &fix)
	return pool, w
}

// The minute can end in the middle of a batch.
func TestAnOldBuildIsForgottenBetweenBatches(t *testing.T) {
	pool, w := oldBuildFixture(t)
	ctx := context.Background()
	start := time.Now()
	w.oldBuilds.now = func() time.Time { return start }
	send := func(id string, releases ...string) {
		t.Helper()
		var batch []Queued
		for _, r := range releases {
			batch = append(batch, queued(id+r, "fp", r, testNow, 1))
		}
		if err := w.flush(ctx, batch); err != nil {
			t.Fatal(err)
		}
		if got := readIssue(t, pool, "fp").Status; got != "resolved" {
			t.Fatalf("%s: status %q, want resolved", id, got)
		}
	}
	send("looks", "b81e004")
	calls := 0
	w.oldBuilds.now = func() time.Time {
		calls++
		if calls == 1 {
			return start.Add(oldBuildsKept - 1)
		}
		return start.Add(oldBuildsKept)
	}
	send("ends", "b81e004")
	if calls == 0 {
		t.Fatal("the clock was not read")
	}
	// It was not looked at, so it is not remembered for another minute.
	fix := "3f2a9c1"
	g := &issueGroup{id: readIssue(t, pool, "fp").ID, resolvedIn: &fix, releases: map[string]struct{}{"b81e004": {}}}
	if known := w.oldBuilds.known([]*issueGroup{g}); len(known) != 0 {
		t.Errorf("still known: %v", known)
	}
	send("looks again", "b81e004")
	if known := w.oldBuilds.known([]*issueGroup{g}); len(known) != 1 {
		t.Errorf("known after another look: %v", known)
	}
}

// failRegressTx fails when an issue is marked as regressed.
type failRegressTx struct{ pgx.Tx }

func (tx failRegressTx) Exec(ctx context.Context, sql string, args ...any) (pgconn.CommandTag, error) {
	if strings.Contains(sql, "'regressed'") {
		return pgconn.CommandTag{}, errors.New("injected: connection lost")
	}
	return tx.Tx.Exec(ctx, sql, args...)
}

// What a batch saw that was rolled back is not remembered: when it is written again,
// the answer can be another one.
func TestARolledBackBatchRemembersNoOldBuild(t *testing.T) {
	pool, w := oldBuildFixture(t)
	ctx := context.Background()
	other := NewWriter(pool, NewIntake(Config{QueueSize: 10}), WriterConfig{}) // a second server
	// The first attempt looks at the release for one issue and fails at the next one.
	if err := w.flush(ctx, []Queued{queued("z", "fp-z", "b81e004", testNow.Add(-2*time.Hour), 1)}); err != nil {
		t.Fatal(err)
	}
	resolveIssue(t, w, readIssue(t, pool, "fp-z").ID, testNow.Add(-time.Hour), nil)
	calls := 0
	w.runTx = func(ctx context.Context, fn func(pgx.Tx) error) error {
		calls++
		if calls > 1 {
			return pgx.BeginFunc(ctx, pool, fn)
		}
		err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error { return fn(failRegressTx{tx}) })
		if len(w.oldBuilds.until) != 0 {
			t.Errorf("remembered after a rollback: %v", w.oldBuilds.until)
		}
		// Meanwhile an older event of the fix arrives, so the new build is the later one.
		if err := other.flush(ctx, []Queued{queued("early", "other", "3f2a9c1", testNow.Add(-9*time.Hour), 1)}); err != nil {
			t.Error(err)
		}
		return err
	}
	batch := []Queued{queued("new", "fp", "c3d4e5f", testNow.Add(-90*time.Minute), 1), queued("new-z", "fp-z", "c3d4e5f", testNow, 1)}
	if err := w.flush(ctx, batch); err == nil {
		t.Fatal("expected an error")
	}
	if err := w.flush(ctx, batch); err != nil {
		t.Fatal(err)
	}
	if got := readIssue(t, pool, "fp").Status; calls != 2 || got != "regressed" {
		t.Errorf("after %d attempts: status %q, want regressed", calls, got)
	}

	// An unknown commit counts as none.
	fix := "3f2a9c1"
	resolveIssue(t, w, readIssue(t, pool, "fp").ID, testNow, &fix)
	w.runTx = func(ctx context.Context, fn func(pgx.Tx) error) error {
		if err := pgx.BeginFunc(ctx, pool, fn); err != nil {
			t.Error(err)
		}
		return errors.New("injected: reply lost after commit")
	}
	if err := w.flush(ctx, []Queued{queued("old build", "fp", "d4e5f6a", testNow.Add(-20*time.Hour), 1)}); err == nil {
		t.Error("expected an error")
	}
	if len(w.oldBuilds.until) != 0 {
		t.Errorf("remembered after an unknown commit: %v", w.oldBuilds.until)
	}
}
