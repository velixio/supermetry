package appingest

import (
	"context"
	"crypto/sha256"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/appissues"
)

func aliased(id, fingerprint string, at time.Time, alias string) Queued {
	q := queued(id, fingerprint, "2.0.0", at, 1)
	q.Event.GroupingVersion, q.Event.GroupingAlias = GroupingVersionV3, alias
	return q
}

func version2(id, fingerprint string, at time.Time) Queued {
	q := queued(id, fingerprint, "1.0.0", at, 1)
	q.Event.GroupingVersion = GroupingVersion
	return q
}

func countIssues(t *testing.T, pool *pgxpool.Pool) (n int) {
	t.Helper()
	if err := pool.QueryRow(context.Background(), `select count(*) from app_issues`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func mustFlush(t *testing.T, w *Writer, batch ...Queued) {
	t.Helper()
	if err := w.flush(context.Background(), batch); err != nil {
		t.Fatal(err)
	}
}

// An issue from before the upgrade keeps receiving its events in every state,
// and no second issue appears beside it.
func TestWriterUpgradeKeepsExistingIssues(t *testing.T) {
	for _, status := range []string{"open", "ignored", "resolved", "regressed"} {
		t.Run(status, func(t *testing.T) {
			pool, _, w := writerFixture(t)
			ctx := context.Background()
			old := testNow.Add(-time.Hour)
			mustFlush(t, w, version2("1", "v2key", old))
			if _, err := pool.Exec(ctx, `update app_issues set status = $1`, status); err != nil {
				t.Fatal(err)
			}
			// Two errors that version 3 tells apart, in one batch and later alone.
			mustFlush(t, w, aliased("2", "v3a", testNow.Add(-3*time.Minute), "v2key"), aliased("3", "v3b", testNow.Add(-2*time.Minute), "v2key"))
			mustFlush(t, w, aliased("4", "v3a", testNow.Add(-time.Minute), "v2key"))
			if n := countIssues(t, pool); n != 1 {
				t.Fatalf("%d issues, want 1", n)
			}
			got := readIssue(t, pool, "v2key")
			want := status
			if status == "resolved" {
				want = "regressed"
			}
			if got.EventCount != 4 || got.Status != want {
				t.Fatalf("%+v", got)
			}
			var events, hashes int
			if err := pool.QueryRow(ctx, `select (select count(*) from app_events where issue_id = $1 and fingerprint = 'v2key' and grouping_version = 2),
(select count(*) from app_issue_hashes)`, got.ID).Scan(&events, &hashes); err != nil || events != 4 || hashes != 1 {
				t.Fatalf("events %d hashes %d %v", events, hashes, err)
			}
			var activity int
			if err := pool.QueryRow(ctx, `select count(*) from app_issue_activity where kind in ('first_seen', 'regressed')`).Scan(&activity); err != nil {
				t.Fatal(err)
			}
			if wantRows := map[bool]int{true: 2, false: 1}[status == "resolved"]; activity != wantRows {
				t.Fatalf("%d timeline rows, want %d", activity, wantRows)
			}
		})
	}
}

func TestWriterUpgradeFollowsAMergeAndItsUndo(t *testing.T) {
	pool, _, w := writerFixture(t)
	ctx := context.Background()
	old := testNow.Add(-time.Hour)
	mustFlush(t, w, version2("1", "v2src", old), version2("2", "v2dst", old))
	src, dst := readIssue(t, pool, "v2src"), readIssue(t, pool, "v2dst")
	svc := appissues.New(pool, func() time.Time { return testNow })
	if err := svc.Merge(ctx, 7, dst.ID, []int64{src.ID}, appissues.Actor{System: true}); err != nil {
		t.Fatal(err)
	}
	mustFlush(t, w, aliased("3", "v3src", testNow.Add(-time.Minute), "v2src"))
	if n, got := countIssues(t, pool), readIssue(t, pool, "v2dst"); n != 2 || got.EventCount != 3 {
		t.Fatalf("%d issues, target %+v", n, got)
	}
	// Undoing the merge takes the new event back too, and later ones follow.
	merged, err := svc.Merged(ctx, 7, dst.ID)
	if err != nil || len(merged) != 1 || merged[0].Events != 2 {
		t.Fatalf("%+v %v", merged, err)
	}
	if _, err := svc.Unmerge(ctx, 7, dst.ID, [][]byte{sha256Of("v2src")}, appissues.Actor{System: true}); err != nil {
		t.Fatal(err)
	}
	mustFlush(t, w, aliased("4", "v3src", testNow, "v2src"))
	if a, b := readIssue(t, pool, "v2src"), readIssue(t, pool, "v2dst"); a.EventCount != 3 || b.EventCount != 1 {
		t.Fatalf("source %+v target %+v", a, b)
	}
}

// An unmerge commits while an event of the merged issue is being stored. The event counts
// for one of the two issues, the one that it is stored with.
func TestAnEventDuringAnUnmergeCountsOnce(t *testing.T) {
	pool, _, w := writerFixture(t)
	ctx := context.Background()
	old := testNow.Add(-time.Hour)
	mustFlush(t, w, queued("1", "src", "1.0.0", old, 1), queued("2", "dst", "1.0.0", old, 1))
	src, dst := readIssue(t, pool, "src"), readIssue(t, pool, "dst")
	svc := appissues.New(pool, func() time.Time { return testNow })
	if err := svc.Merge(ctx, 7, dst.ID, []int64{src.ID}, appissues.Actor{System: true}); err != nil {
		t.Fatal(err)
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := svc.UnmergeTx(ctx, tx, 7, dst.ID, [][]byte{sha256Of("src")}, appissues.Actor{System: true}); err != nil {
		t.Fatal(err)
	}
	stored := make(chan error, 1)
	go func() { stored <- w.flush(ctx, []Queued{queued("3", "src", "1.0.0", testNow.Add(-time.Minute), 1)}) }()
	waitFor(t, func() bool {
		var waits bool
		if err := pool.QueryRow(ctx, `select exists(select from pg_stat_activity where datname=current_database() and wait_event_type='Lock')`).Scan(&waits); err != nil {
			t.Fatal(err)
		}
		return waits
	})
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-stored; err != nil {
		t.Fatal(err)
	}
	var counted, wrong int
	if err := pool.QueryRow(ctx, `select sum(event_count), count(*) filter (where event_count <> (select coalesce(sum(occurrences), 0) from app_events e where e.issue_id = i.id)) from app_issues i`).Scan(&counted, &wrong); err != nil {
		t.Fatal(err)
	}
	if counted != 3 || wrong != 0 {
		t.Errorf("3 events count as %d, and %d issues have another number than events", counted, wrong)
	}
	mustFlush(t, w, queued("4", "src", "1.0.0", testNow, 1)) // the next one is an ordinary one
	if a, b := readIssue(t, pool, "src"), readIssue(t, pool, "dst"); a.EventCount+b.EventCount != 4 || a.EventCount < 2 {
		t.Errorf("source %+v target %+v", a, b)
	}
}

// Two projects with the same error have the same keys. Neither an issue nor a
// merge of the other project may take the event.
func TestWriterAliasStaysInItsProject(t *testing.T) {
	pool, _, w := writerFixture(t)
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `insert into sites(id,org_id,public_id,name,timezone,retention_class,kind) overriding system value
values(8,1,'appsite00008','Other','UTC',30,'app')`); err != nil {
		t.Fatal(err)
	}
	other := func(q Queued) Queued {
		q.SiteID = 8
		return q
	}
	old := testNow.Add(-time.Hour)
	mustFlush(t, w, other(version2("1", "v2key", old)), other(version2("2", "v2dst", old)), other(version2("3", "v2open", old)))
	id := func(site int32, fingerprint string) (id, events int64) {
		t.Helper()
		if err := pool.QueryRow(ctx, `select id, event_count from app_issues where site_id = $1 and fingerprint = $2`, site, fingerprint).Scan(&id, &events); err != nil {
			t.Fatalf("site %d %s: %v", site, fingerprint, err)
		}
		return id, events
	}
	src, _ := id(8, "v2key")
	dst, _ := id(8, "v2dst")
	svc := appissues.New(pool, func() time.Time { return testNow })
	if err := svc.Merge(ctx, 8, dst, []int64{src}, appissues.Actor{System: true}); err != nil {
		t.Fatal(err)
	}
	mustFlush(t, w, aliased("4", "v3a", testNow, "v2key"), aliased("5", "v3b", testNow, "v2open"), version2("6", "v2dst", testNow))
	for _, fingerprint := range []string{"v3a", "v3b", "v2dst"} {
		if _, n := id(7, fingerprint); n != 1 {
			t.Errorf("%s: %d events in its own project, want 1", fingerprint, n)
		}
	}
	if _, n := id(8, "v2dst"); n != 2 {
		t.Errorf("the other project's merged issue has %d events, want 2", n)
	}
	if n := countIssues(t, pool); n != 6 {
		t.Errorf("%d issues, want 6", n)
	}
}

func TestWriterNewErrorsGetTheirOwnIssues(t *testing.T) {
	pool, _, w := writerFixture(t)
	at := testNow.Add(-time.Hour)
	mustFlush(t, w, aliased("1", "v3a", at, "v2key"), aliased("2", "v3b", at, "v2key"))
	if n := countIssues(t, pool); n != 2 {
		t.Fatalf("%d issues, want 2", n)
	}
	var version int
	if err := pool.QueryRow(context.Background(), `select min(grouping_version) from app_issues`).Scan(&version); err != nil || version != 3 {
		t.Fatalf("version %d %v", version, err)
	}
	// A later issue under the alias (the same message without a stack) does not
	// take the events of the older one.
	mustFlush(t, w, version2("3", "v2key", at.Add(time.Minute)), aliased("4", "v3a", at.Add(2*time.Minute), "v2key"))
	if got := readIssue(t, pool, "v3a"); got.EventCount != 2 {
		t.Fatalf("%+v", got)
	}
}

// One version 3 key can stand for two version 2 keys (browsers name anonymous
// functions differently), and each may have an issue.
func TestWriterSameKeyDifferentAliasesInOneBatch(t *testing.T) {
	pool, _, w := writerFixture(t)
	at := testNow.Add(-time.Hour)
	mustFlush(t, w, version2("1", "firefox", at))
	mustFlush(t, w, aliased("2", "v3", at, "chrome"), aliased("3", "v3", at, "firefox"), aliased("4", "v3", at, "safari"))
	if n := countIssues(t, pool); n != 2 {
		t.Fatalf("%d issues, want 2", n)
	}
	if a, b := readIssue(t, pool, "firefox"), readIssue(t, pool, "v3"); a.EventCount != 2 || b.EventCount != 2 {
		t.Fatalf("%+v %+v", a, b)
	}
	var first int
	if err := pool.QueryRow(context.Background(), `select count(*) from app_issue_activity where kind = 'first_seen'`).Scan(&first); err != nil || first != 2 {
		t.Fatalf("%d first_seen rows %v", first, err)
	}
}

func sha256Of(s string) []byte {
	sum := sha256.Sum256([]byte(s))
	return sum[:]
}
