package appissues_test

import (
	"context"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/alerts"
	"supermetry/internal/appissues"
	"supermetry/internal/appquery"
)

func (f mergeFixture) addMany(t *testing.T, id int64, n int) {
	t.Helper()
	if _, err := f.pool.Exec(t.Context(), `
insert into app_events(site_id, ts, received_at, event_id, issue_id, kind, fingerprint,
  occurrences, install_hash, user_hash, release, platform, runtime, tags)
select 7, $2::timestamptz + (g % 36000) * interval '1 second', $2, 'large-' || g, i.id,
  'crash', i.fingerprint, 2, sha256((g % 10000)::text::bytea), sha256((g % 100)::text::bytea),
  'large', 'web', 'Browser', '{"process":"main"}'
from app_issues i cross join generate_series(1, $3::int) g where i.id = $1`, id, day1, n); err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(t.Context(), `update app_issues set event_count = event_count + $2 where id = $1`, id, 2*n); err != nil {
		t.Fatal(err)
	}
}

type mergeTrace struct {
	t            *testing.T
	start        time.Time
	sql          string
	reads, moves int
}

func (m *mergeTrace) TraceQueryStart(ctx context.Context, _ *pgx.Conn, q pgx.TraceQueryStartData) context.Context {
	m.sql = strings.Join(strings.Fields(q.SQL), " ")
	m.start = time.Now()
	return ctx
}

func (m *mergeTrace) TraceQueryEnd(_ context.Context, _ *pgx.Conn, _ pgx.TraceQueryEndData) {
	m.t.Logf("%v  %.110s", time.Since(m.start), m.sql)
	if strings.Contains(m.sql, "issue_id") {
		m.reads += strings.Count(m.sql, "from app_events")
	}
	m.moves += strings.Count(m.sql, "update app_events")
}

func (f mergeFixture) tracedMerge(t *testing.T) *mergeTrace {
	t.Helper()
	ctx := t.Context()
	trace := &mergeTrace{t: t}
	cfg := f.pool.Config()
	cfg.MaxConns = 1
	cfg.ConnConfig.Tracer = trace
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	if err := pool.Ping(ctx); err != nil {
		t.Fatal(err)
	}
	svc := appissues.New(pool, func() time.Time { return testNow })
	start := time.Now()
	if err := svc.Merge(ctx, 7, f.b, []int64{f.a}, f.actor); err != nil {
		t.Fatal(err)
	}
	t.Logf("Merge: %v", time.Since(start))
	return trace
}

func TestMergeReadsIssueEventsTwiceAndMovesThemOnce(t *testing.T) {
	f := newMergeFixture(t)
	trace := f.tracedMerge(t)
	if trace.reads != 2 || trace.moves != 1 {
		t.Fatalf("issue event reads = %d, moves = %d", trace.reads, trace.moves)
	}
}

// With SUPERMETRY_TEST_DSN set, run SUPERMETRY_MERGE_MILLION=1 go test ./internal/appissues -run '^TestMergeMillion$' -count=1 -v
func TestMergeMillion(t *testing.T) {
	if os.Getenv("SUPERMETRY_MERGE_MILLION") != "1" {
		t.Skip("opt in to loading one million events")
	}
	for _, large := range []string{"source", "target"} {
		t.Run(large, func(t *testing.T) {
			f := newMergeFixture(t)
			id := f.a
			if large == "target" {
				id = f.b
			}
			f.addMany(t, id, 1000000)
			if _, err := f.pool.Exec(t.Context(), "analyze app_events"); err != nil {
				t.Fatal(err)
			}
			f.tracedMerge(t)
			if got := f.snap(t, f.b).count; got != 2000010 {
				t.Fatalf("count = %d", got)
			}
		})
	}
}

func TestMergePreservesHistoryWhenAnotherCounterIsBehind(t *testing.T) {
	f := newMergeFixture(t)
	f.exec(t, `update app_issues set event_count=0 where id=$1`, f.a)
	f.exec(t, `update app_issues set event_count=105 where id=$1`, f.b)
	if err := f.svc.Merge(t.Context(), 7, f.b, []int64{f.a, f.c}, f.actor); err != nil {
		t.Fatal(err)
	}
	if got := f.snap(t, f.b).count; got != 115 {
		t.Fatalf("merged count = %d, want 15 retained plus 100 older events", got)
	}
}

func TestMergeAgainAndSplitPreservesEventDetails(t *testing.T) {
	f := newMergeFixture(t)
	ctx := t.Context()
	f.addMany(t, f.a, 2000)
	f.exec(t, `update app_events set event_id=$1 where event_id='large-1'`, taggedEvent)
	f.eventBody(t, 7, taggedEvent, day1.Add(time.Second))
	if err := appissues.NewFeedbackWriter(f.pool, 0).Write(ctx, []appissues.FeedbackItem{{SiteID: 7, At: day1.Add(time.Hour), EventID: taggedEvent, Message: "broken"}}); err != nil {
		t.Fatal(err)
	}
	f.exec(t, `update app_events set user_hash=sha256('1'::bytea) where issue_id=$1`, f.b)
	digester := appissues.NewDigester(f.pool, nil, "", func() time.Time { return testNow })
	q := appquery.New(f.pool, func() time.Time { return testNow })
	check := func(owner, other, events, rest int64, daily [3]int64) {
		t.Helper()
		if got := f.snap(t, owner); got.count != events || got.daily["2026-11-10"] != daily {
			t.Fatalf("owner = %+v", got)
		}
		if got := eventsOf(t, f.fixture, other); got != rest {
			t.Fatalf("other events = %d, want %d", got, rest)
		}
		var n int
		err := f.pool.QueryRow(ctx, `select count(*) from app_issue_tags where issue_id=$1 and events=4000 and last_seen=$2
 and (key,value) in (('browser','Browser'),('process','main'),('release','large'))`, owner, day1.Add(2000*time.Second)).Scan(&n)
		if err != nil || n != 3 {
			t.Fatalf("tags = %d, %v", n, err)
		}
		list, err := q.Issues(ctx, appquery.Scope{SiteID: 7}, appquery.IssueQuery{Filter: appquery.Filter{From: day1, To: testNow, Release: "large"}})
		if err != nil || len(list.Issues) != 1 || list.Issues[0].ID != owner || list.Issues[0].Events != 4000 || list.Issues[0].Users != 2000 {
			t.Fatalf("release = %+v, %v", list, err)
		}
		counts, err := alerts.NewAppStore(f.pool).IssueWindowCounts(ctx, 7, day1, testNow, alerts.Filters{}, "users", 1, 5)
		if err != nil || len(counts) == 0 || counts[0].ID != owner || counts[0].Count != 100 {
			t.Fatalf("users = %+v, %v", counts, err)
		}
		reports, err := f.svc.Feedback(ctx, 7, appissues.FeedbackQuery{IssueID: owner})
		if err != nil || len(reports) != 1 || reports[0].IssueID == nil || *reports[0].IssueID != owner || deref(reports[0].Release) != "large" {
			t.Fatalf("feedback = %+v, %v", reports, err)
		}
		d, err := digester.BuildDigest(ctx, 7, time.Date(2026, 11, 9, 0, 0, 0, 0, time.UTC))
		if err != nil || len(d.Top) == 0 || d.Top[0].ID != owner || d.Top[0].Events != events {
			t.Fatalf("digest = %+v, %v", d.Top, err)
		}
	}
	if err := f.svc.Merge(ctx, 7, f.b, []int64{f.a}, f.actor); err != nil {
		t.Fatal(err)
	}
	check(f.b, f.a, 4010, 0, [3]int64{4006, 2001, 4006})
	if err := f.svc.Merge(ctx, 7, f.b, []int64{f.c}, f.actor); err != nil {
		t.Fatal(err)
	}
	check(f.b, f.c, 4015, 0, [3]int64{4011, 2002, 4011})
	if _, err := f.svc.Unmerge(ctx, 7, f.b, [][]byte{hashOf("fp-a")}, f.actor); err != nil {
		t.Fatal(err)
	}
	check(f.a, f.b, 4005, 10, [3]int64{4002, 2001, 4002})
}

func TestUnmergeMovesMultipleSourcesOnce(t *testing.T) {
	f := newMergeFixture(t)
	ctx := t.Context()
	if err := f.svc.Merge(ctx, 7, f.b, []int64{f.a, f.c}, f.actor); err != nil {
		t.Fatal(err)
	}
	trace := &mergeTrace{t: t}
	cfg := f.pool.Config()
	cfg.MaxConns = 1
	cfg.ConnConfig.Tracer = trace
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer pool.Close()
	svc := appissues.New(pool, func() time.Time { return testNow })
	if _, err := svc.Unmerge(ctx, 7, f.b, [][]byte{hashOf("fp-a"), hashOf("fp-c")}, f.actor); err != nil {
		t.Fatal(err)
	}
	// Feedback, counts, two boundary lookups, daily, hourly and tags.
	if trace.moves != 1 || trace.reads > 7 {
		t.Fatalf("issue event reads = %d, moves = %d", trace.reads, trace.moves)
	}
}
