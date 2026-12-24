package appingest

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"errors"
	"fmt"
	"maps"
	"math/rand/v2"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/appissues"
	"supermetry/internal/appquery"
	"supermetry/internal/apprelease"
	"supermetry/internal/db"
	"supermetry/internal/health"
	"supermetry/internal/testpg"
)

func writerFixture(t *testing.T) (*pgxpool.Pool, *Intake, *Writer) {
	t.Helper()
	pool, _ := testpg.New(t)
	ctx := context.Background()
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `insert into orgs(name,slug) values('Org','org');
insert into sites(id,org_id,public_id,name,timezone,retention_class,kind) overriding system value
values(7,1,'appsite00001','App','UTC',30,'app')`); err != nil {
		t.Fatal(err)
	}
	in := NewIntake(Config{QueueSize: 2000})
	return pool, in, NewWriter(pool, in, WriterConfig{})
}

func queued(id, fingerprint, release string, ts time.Time, occurrences int) Queued {
	e := ev(id)
	e.Fingerprint = fingerprint
	e.Release = release
	e.TS = ts
	e.Occurrences = occurrences
	e.ErrorType = "RuntimeError"
	e.Frames = "a.py:1 f"
	return Queued{SiteID: 7, ReceivedAt: testNow, Event: e}
}

type issueRow struct {
	ID                               int64
	Status                           string
	EventCount                       int64
	FirstSeen, LastSeen              time.Time
	FirstRelease, LastRelease, Title string
	ResolvedIn                       *string
}

func readIssue(t *testing.T, pool *pgxpool.Pool, fingerprint string) issueRow {
	t.Helper()
	var r issueRow
	err := pool.QueryRow(context.Background(), `select id,status,event_count,first_seen,last_seen,first_release,last_release,title,resolved_in_release
from app_issues where site_id=7 and fingerprint=$1`, fingerprint).
		Scan(&r.ID, &r.Status, &r.EventCount, &r.FirstSeen, &r.LastSeen, &r.FirstRelease, &r.LastRelease, &r.Title, &r.ResolvedIn)
	if err != nil {
		t.Fatalf("read issue %s: %v", fingerprint, err)
	}
	return r
}

func TestWriterCreatesAndIncrementsIssue(t *testing.T) {
	pool, _, w := writerFixture(t)
	ctx := context.Background()
	t1 := testNow.Add(-2 * time.Hour)
	if err := w.flush(ctx, []Queued{queued("a", "fp1", "1.0.0", t1, 2), queued("b", "fp1", "1.0.0", t1.Add(time.Minute), 3)}); err != nil {
		t.Fatal(err)
	}
	issue := readIssue(t, pool, "fp1")
	if issue.EventCount != 5 || issue.Status != "open" || issue.Title != "RuntimeError in a.py f" {
		t.Fatalf("issue = %+v", issue)
	}
	if err := w.flush(ctx, []Queued{queued("c", "fp1", "1.0.1", t1.Add(time.Hour), 1)}); err != nil {
		t.Fatal(err)
	}
	issue = readIssue(t, pool, "fp1")
	if issue.EventCount != 6 || issue.LastRelease != "1.0.1" || issue.FirstRelease != "1.0.0" {
		t.Fatalf("after second flush: %+v", issue)
	}
	var events, withIssue int
	if err := pool.QueryRow(ctx, `select count(*), count(*) filter (where issue_id=$1) from app_events`, issue.ID).Scan(&events, &withIssue); err != nil {
		t.Fatal(err)
	}
	if events != 3 || withIssue != 3 {
		t.Fatalf("events=%d withIssue=%d", events, withIssue)
	}
}

func TestWriterOutOfOrderKeepsFirstAndLastSeen(t *testing.T) {
	pool, _, w := writerFixture(t)
	ctx := context.Background()
	late := testNow.Add(-1 * time.Hour)
	early := testNow.Add(-5 * time.Hour)
	if err := w.flush(ctx, []Queued{queued("a", "fp", "2.0.0", late, 1)}); err != nil {
		t.Fatal(err)
	}
	if err := w.flush(ctx, []Queued{queued("b", "fp", "1.0.0", early, 1)}); err != nil {
		t.Fatal(err)
	}
	issue := readIssue(t, pool, "fp")
	if !issue.FirstSeen.Equal(early) || !issue.LastSeen.Equal(late) {
		t.Fatalf("first=%v last=%v", issue.FirstSeen, issue.LastSeen)
	}
	if issue.FirstRelease != "1.0.0" || issue.LastRelease != "2.0.0" || issue.EventCount != 2 {
		t.Fatalf("issue = %+v", issue)
	}
	// Within one batch the order of arrival does not matter either.
	if err := w.flush(ctx, []Queued{queued("d", "fp2", "9.0.0", late, 1), queued("c", "fp2", "8.0.0", early, 1)}); err != nil {
		t.Fatal(err)
	}
	issue = readIssue(t, pool, "fp2")
	if !issue.FirstSeen.Equal(early) || !issue.LastSeen.Equal(late) || issue.FirstRelease != "8.0.0" || issue.LastRelease != "9.0.0" {
		t.Fatalf("one batch: %+v", issue)
	}
}

func TestWriterRegression(t *testing.T) {
	pool, _, w := writerFixture(t)
	ctx := context.Background()
	fps := []string{"same", "newer", "older", "unset", "ignored", "nextsame", "nextolder", "nextnewer", "semver"}
	for _, fp := range fps {
		if err := w.flush(ctx, []Queued{queued("seed-"+fp, fp, "1.0.0", testNow.Add(-time.Hour), 1)}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := pool.Exec(ctx, `update app_issues set status='resolved', resolved_in_release='1.2.0' where fingerprint in ('same','newer','older','semver');
update app_issues set status='resolved', resolved_in_release=null where fingerprint='unset';
update app_issues set status='ignored' where fingerprint='ignored';
update app_issues set status='resolved', resolved_in_release='1.2.0', resolved_next=true where fingerprint in ('nextsame','nextolder','nextnewer')`); err != nil {
		t.Fatal(err)
	}
	in := testNow.Add(-time.Minute)
	batch := []Queued{
		queued("1", "same", "1.2.0", in, 1), // the release that fixed it still crashes: regression
		queued("2", "newer", "1.3.0", in, 1),
		queued("3", "older", "1.1.0", in, 1), // an older release is not a regression
		queued("4", "unset", "1.0.0", in, 1),
		queued("5", "ignored", "1.3.0", in, 1),
		queued("6", "nextsame", "1.2.0", in, 1), // resolve-in-next: this release or an older build is expected
		queued("7", "nextolder", "1.1.0", in, 1),
		queued("8", "nextnewer", "1.3.0", in, 1), // only a strictly later release regresses
		queued("9", "semver", "1.10.0", in, 1),   // 1.10.0 sorts after 1.2.0 (not as a string)
	}
	if err := w.flush(ctx, batch); err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		"same": "regressed", "newer": "regressed", "older": "resolved", "unset": "regressed", "ignored": "ignored",
		"nextsame": "resolved", "nextolder": "resolved", "nextnewer": "regressed", "semver": "regressed",
	}
	for fp, status := range want {
		if got := readIssue(t, pool, fp).Status; got != status {
			t.Errorf("%s: status %q, want %q", fp, got, status)
		}
		var regressedAt *time.Time
		if err := pool.QueryRow(ctx, `select regressed_at from app_issues where site_id=7 and fingerprint=$1`, fp).Scan(&regressedAt); err != nil {
			t.Fatal(err)
		}
		if status == "regressed" && (regressedAt == nil || time.Since(*regressedAt) > time.Minute) {
			t.Errorf("%s: regressed_at = %v, want about now", fp, regressedAt)
		}
		if status != "regressed" && regressedAt != nil {
			t.Errorf("%s: regressed_at = %v, want null", fp, regressedAt)
		}
	}
}

// failCopyTx fails the event copy after the issue upserts have run, so the
// transaction rolls back with the issue counters already incremented inside it.
type failCopyTx struct{ pgx.Tx }

func (failCopyTx) CopyFrom(context.Context, pgx.Identifier, []string, pgx.CopyFromSource) (int64, error) {
	return 0, errors.New("injected: connection lost during copy")
}

func failFirstRollback(w *Writer, calls *int) {
	w.runTx = func(ctx context.Context, fn func(pgx.Tx) error) error {
		*calls++
		if *calls == 1 {
			return pgx.BeginFunc(ctx, w.pool, func(tx pgx.Tx) error { return fn(failCopyTx{tx}) })
		}
		return pgx.BeginFunc(ctx, w.pool, fn)
	}
}

func TestWriterRetriesOnceAfterARolledBackBatchWithoutDoubleCounting(t *testing.T) {
	pool, _, w := writerFixture(t)
	w.retryDelay = time.Millisecond
	calls := 0
	failFirstRollback(w, &calls)
	before := health.AppIngestWriteFailed.Load()
	if err := w.flushRetry(context.Background(), []Queued{queued("a", "fp", "1.0.0", testNow.Add(-time.Hour), 2), queued("b", "fp", "1.0.0", testNow.Add(-time.Minute), 3)}); err != nil {
		t.Fatal(err)
	}
	if calls != 2 {
		t.Fatalf("transaction attempts = %d, want 2", calls)
	}
	if issue := readIssue(t, pool, "fp"); issue.EventCount != 5 {
		t.Fatalf("event_count = %d, want 5 (the rolled back attempt must not count)", issue.EventCount)
	}
	var events int
	if err := pool.QueryRow(context.Background(), `select count(*) from app_events`).Scan(&events); err != nil || events != 2 {
		t.Fatalf("events = %d %v", events, err)
	}
	if health.AppIngestWriteFailed.Load() != before {
		t.Fatal("a recovered batch must not be counted as dropped")
	}
}

func TestWriterDropsAndCountsAfterTheRetryFails(t *testing.T) {
	pool, _, w := writerFixture(t)
	w.retryDelay = time.Millisecond
	calls := 0
	w.runTx = func(ctx context.Context, fn func(pgx.Tx) error) error {
		calls++
		return errors.New("injected: database down")
	}
	before := health.AppIngestWriteFailed.Load()
	batch := []Queued{queued("a", "fp", "1.0.0", testNow.Add(-time.Hour), 1), queued("b", "fp", "1.0.0", testNow.Add(-time.Minute), 1)}
	if err := w.flushRetry(context.Background(), batch); err == nil {
		t.Fatal("expected the failure to surface")
	}
	if calls != 2 {
		t.Fatalf("attempts = %d, want exactly one retry", calls)
	}
	if got := health.AppIngestWriteFailed.Load() - before; got != 2 {
		t.Fatalf("dropped counter moved by %d, want 2", got)
	}
	var n int
	if err := pool.QueryRow(context.Background(), `select count(*) from app_events`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("events = %d %v", n, err)
	}
}

func TestWriterDoesNotRetryWhenTheCommitOutcomeIsUnknown(t *testing.T) {
	pool, _, w := writerFixture(t)
	w.retryDelay = time.Millisecond
	calls := 0
	w.runTx = func(ctx context.Context, fn func(pgx.Tx) error) error {
		calls++
		if err := pgx.BeginFunc(ctx, w.pool, fn); err != nil {
			return err
		}
		return errors.New("injected: reply lost after commit")
	}
	if err := w.flushRetry(context.Background(), []Queued{queued("a", "fp", "1.0.0", testNow.Add(-time.Hour), 4)}); err == nil {
		t.Fatal("expected an error")
	}
	if calls != 1 {
		t.Fatalf("attempts = %d: a possibly committed batch must not be replayed", calls)
	}
	if issue := readIssue(t, pool, "fp"); issue.EventCount != 4 {
		t.Fatalf("event_count = %d", issue.EventCount)
	}
}

func TestWriterHashesIdsAndNeverStoresRawOnes(t *testing.T) {
	pool, _, w := writerFixture(t)
	ctx := context.Background()
	a := queued("a", "fp", "1", testNow.Add(-time.Hour), 1)
	a.Event.InstallID, a.Event.SessionID = "install-raw-123", "session-raw-456"
	b := queued("b", "fp", "1", testNow.Add(-time.Minute), 1)
	b.Event.InstallID = "install-raw-123"
	s := queued("s", "", "1", testNow.Add(-time.Minute), 1)
	s.Event.Kind = "session"
	s.Event.InstallID = "install-raw-123"
	if err := w.flush(ctx, []Queued{a, b}); err != nil {
		t.Fatal(err)
	}
	if err := w.flush(ctx, []Queued{s}); err != nil {
		t.Fatal(err)
	}
	var secret []byte
	if err := pool.QueryRow(ctx, `select secret from app_hash_secrets where site_id=7`).Scan(&secret); err != nil || len(secret) != 32 {
		t.Fatalf("secret: %v len=%d", err, len(secret))
	}
	mac := func(v string) []byte {
		h := hmac.New(sha256.New, secret)
		h.Write([]byte(v))
		return h.Sum(nil)
	}
	var matches, total int
	if err := pool.QueryRow(ctx, `select count(*) filter (where install_hash=$1), count(*) from app_events`, mac("install-raw-123")).Scan(&matches, &total); err != nil {
		t.Fatal(err)
	}
	if matches != 3 || total != 3 {
		t.Fatalf("stable install hash: matches=%d total=%d", matches, total)
	}
	var sessionMatches int
	if err := pool.QueryRow(ctx, `select count(*) from app_events where session_hash=$1`, mac("session-raw-456")).Scan(&sessionMatches); err != nil || sessionMatches != 1 {
		t.Fatalf("session hash: %v %d", err, sessionMatches)
	}
	var leaked int
	if err := pool.QueryRow(ctx, `select count(*) from app_events e where e::text like '%raw-123%' or e::text like '%raw-456%'`).Scan(&leaked); err != nil || leaked != 0 {
		t.Fatalf("raw id leaked into app_events: %v %d", err, leaked)
	}
	var sessionIssues int
	if err := pool.QueryRow(ctx, `select count(*) from app_events where kind='session' and issue_id is not null`).Scan(&sessionIssues); err != nil || sessionIssues != 0 {
		t.Fatalf("session pings must not create issues: %v %d", err, sessionIssues)
	}
	var issues int
	if err := pool.QueryRow(ctx, `select count(*) from app_issues`).Scan(&issues); err != nil || issues != 1 {
		t.Fatalf("issues: %v %d", err, issues)
	}
}

func TestWriterCreatesPartitionsForLateEvents(t *testing.T) {
	pool, _, w := writerFixture(t)
	ctx := context.Background()
	old := time.Date(2026, 3, 5, 10, 0, 0, 0, time.UTC)
	if err := w.flush(ctx, []Queued{queued("a", "fp", "1", old, 1)}); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := pool.QueryRow(ctx, `select count(*) from app_events_202603`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("march partition: %v n=%d", err, n)
	}
}

func TestWriterSkipsEventsOfDeletedSites(t *testing.T) {
	pool, _, w := writerFixture(t)
	ctx := context.Background()
	gone := queued("g", "fp", "1", testNow.Add(-time.Minute), 1)
	gone.SiteID = 99
	if err := w.flush(ctx, []Queued{gone, queued("ok", "fp", "1", testNow.Add(-time.Minute), 1)}); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := pool.QueryRow(ctx, `select count(*) from app_events`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("rows: %v %d", err, n)
	}
}

func TestWriterRunFlushesOnSizeAndOnShutdown(t *testing.T) {
	pool, in, _ := writerFixture(t)
	w := NewWriter(pool, in, WriterConfig{BatchSize: 3, FlushEvery: time.Hour})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- w.Run(ctx) }()
	site := appSite(nil)
	for i := range 3 {
		in.Accept(site, "k", testNow, ev(fmt.Sprint("size", i)))
	}
	waitFor(t, func() bool { return countEvents(t, pool) == 3 })
	in.Accept(site, "k", testNow, ev("tail1"))
	in.Accept(site, "k", testNow, ev("tail2"))
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if got := countEvents(t, pool); got != 5 {
		t.Fatalf("rows after shutdown = %d, want 5", got)
	}
}

func TestWriterRunFlushesOnInterval(t *testing.T) {
	pool, in, _ := writerFixture(t)
	w := NewWriter(pool, in, WriterConfig{BatchSize: 500, FlushEvery: 50 * time.Millisecond})
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- w.Run(ctx) }()
	in.Accept(appSite(nil), "k", testNow, ev("one"))
	waitFor(t, func() bool { return countEvents(t, pool) == 1 })
	cancel()
	<-done
}

func countEvents(t *testing.T, pool *pgxpool.Pool) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(context.Background(), `select count(*) from app_events`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("condition not met in time")
}

// Resolve "next" stores the newest release seen; an event from that release or
// an older one is expected and keeps it resolved, a strictly later release regresses.
func TestResolveNextThenEventsFromOlderAndNewerReleases(t *testing.T) {
	for _, tc := range []struct {
		release, want string
	}{
		{"1.0.0", "resolved"},
		{"1.9.0", "resolved"},
		{"1.10.0", "regressed"},
	} {
		t.Run(tc.release, func(t *testing.T) {
			pool, _, w := writerFixture(t)
			ctx := context.Background()
			if err := w.flush(ctx, []Queued{
				queued("a", "fp", "1.0.0", testNow.Add(-3*time.Hour), 1),
				queued("b", "fp", "1.9.0", testNow.Add(-2*time.Hour), 1),
			}); err != nil {
				t.Fatal(err)
			}
			id := readIssue(t, pool, "fp").ID
			next := "next"
			q := appquery.New(pool, func() time.Time { return testNow })
			err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
				_, err := q.SetStatus(ctx, tx, appquery.Scope{SiteID: 7, RetentionDays: 30}, id, appquery.StatusInput{Status: "resolved", ResolvedInRelease: &next})
				return err
			})
			if err != nil {
				t.Fatal(err)
			}
			if issue := readIssue(t, pool, "fp"); issue.Status != "resolved" || issue.ResolvedIn == nil || *issue.ResolvedIn != "1.9.0" {
				t.Fatalf("after resolve next: %+v", issue)
			}
			if err := w.flush(ctx, []Queued{queued("c", "fp", tc.release, testNow.Add(-time.Minute), 1)}); err != nil {
				t.Fatal(err)
			}
			if got := readIssue(t, pool, "fp").Status; got != tc.want {
				t.Fatalf("event from %s: status %q, want %q", tc.release, got, tc.want)
			}
		})
	}
}

func TestWriterStoresSentryColumnsAndMaintainsIssueLevelAndCulprit(t *testing.T) {
	pool, _, w := writerFixture(t)
	ctx := context.Background()
	t1 := testNow.Add(-2 * time.Hour)
	first := queued("a", "fp-s", "1.0.0", t1, 1)
	first.Event.Level, first.Event.Culprit = "error", "old.fn"
	first.Event.SDKName, first.Event.SDKVersion, first.Event.Dist = "sentry.javascript.browser", "11.13.0", "7"
	first.Event.Transaction, first.Event.MessageHash, first.Event.UserHash = "/home", []byte{1, 2}, []byte{3, 4}
	second := queued("b", "fp-s", "1.0.1", t1.Add(time.Hour), 1)
	second.Event.Level, second.Event.Culprit = "fatal", "new.fn"
	if err := w.flush(ctx, []Queued{first, second}); err != nil {
		t.Fatal(err)
	}
	// An older late event must not overwrite the newest level and culprit.
	late := queued("c", "fp-s", "0.9.0", t1.Add(-time.Hour), 1)
	late.Event.Level, late.Event.Culprit = "warning", "ancient.fn"
	if err := w.flush(ctx, []Queued{late}); err != nil {
		t.Fatal(err)
	}
	var level, culprit, firstRelease, lastRelease string
	var gv int16
	if err := pool.QueryRow(ctx, `select level, culprit, first_release, last_release, grouping_version from app_issues where fingerprint='fp-s'`).
		Scan(&level, &culprit, &firstRelease, &lastRelease, &gv); err != nil {
		t.Fatal(err)
	}
	if level != "fatal" || culprit != "new.fn" || firstRelease != "0.9.0" || lastRelease != "1.0.1" || gv != 1 {
		t.Fatalf("issue = %q %q %q %q %d", level, culprit, firstRelease, lastRelease, gv)
	}
	var sdk, dist, tx string
	var mh, uh []byte
	var egv int16
	if err := pool.QueryRow(ctx, `select sdk_name, dist, transaction, message_hash, user_hash, grouping_version from app_events where event_id='a'`).
		Scan(&sdk, &dist, &tx, &mh, &uh, &egv); err != nil {
		t.Fatal(err)
	}
	if sdk != "sentry.javascript.browser" || dist != "7" || tx != "/home" || len(mh) != 2 || len(uh) != 2 || egv != 1 {
		t.Fatalf("event = %q %q %q %v %v %d", sdk, dist, tx, mh, uh, egv)
	}
}

func TestWriterUsesTheNormalisersIssueTitle(t *testing.T) {
	pool, _, w := writerFixture(t)
	q := queued("t", "fp-title", "1.0.0", testNow.Add(-time.Hour), 1)
	q.Event.Title = "TypeError: x is undefined"
	if err := w.flush(context.Background(), []Queued{q}); err != nil {
		t.Fatal(err)
	}
	if got := readIssue(t, pool, "fp-title").Title; got != "TypeError: x is undefined" {
		t.Fatalf("title = %q", got)
	}
}

func TestWriterRecordsIssueHashesPerFingerprintAndVersion(t *testing.T) {
	pool, _, w := writerFixture(t)
	ctx := context.Background()
	v1 := queued("h1", "fp-hash-v1", "1.0.0", testNow.Add(-time.Hour), 1)
	v2 := queued("h2", "fp-hash-v2", "1.0.0", testNow.Add(-time.Hour), 1)
	v2.Event.GroupingVersion = 2
	for range 2 { // a second flush must not duplicate or fail
		if err := w.flush(ctx, []Queued{v1, v2}); err != nil {
			t.Fatal(err)
		}
	}
	for fp, version := range map[string]int16{"fp-hash-v1": 1, "fp-hash-v2": 2} {
		sum := sha256.Sum256([]byte(fp))
		var issueID int64
		if err := pool.QueryRow(ctx, `select issue_id from app_issue_hashes where site_id = 7 and grouping_version = $1 and hash = $2`, version, sum[:]).Scan(&issueID); err != nil {
			t.Fatalf("%s: %v", fp, err)
		}
		if want := readIssue(t, pool, fp).ID; issueID != want {
			t.Errorf("%s maps to issue %d, want %d", fp, issueID, want)
		}
	}
	var n int
	if err := pool.QueryRow(ctx, `select count(*) from app_issue_hashes`).Scan(&n); err != nil || n != 2 {
		t.Fatalf("rows = %d, err %v", n, err)
	}
}

func TestWriterRecordsFirstSeenAndRegressionOnTheTimeline(t *testing.T) {
	pool, _, w := writerFixture(t)
	ctx := context.Background()
	if err := w.flush(ctx, []Queued{queued("1", "tl", "1.0.0", testNow.Add(-time.Hour), 1)}); err != nil {
		t.Fatal(err)
	}
	kinds := func() string {
		var s string
		if err := pool.QueryRow(ctx, `select coalesce(string_agg(a.kind, ',' order by a.id), '') from app_issue_activity a join app_issues i on i.id = a.issue_id where i.fingerprint = 'tl'`).Scan(&s); err != nil {
			t.Fatal(err)
		}
		return s
	}
	if got := kinds(); got != "first_seen" {
		t.Fatalf("after the first event: %q", got)
	}
	// More events for a known issue add no first_seen row.
	if err := w.flush(ctx, []Queued{queued("2", "tl", "1.0.0", testNow.Add(-50*time.Minute), 1)}); err != nil {
		t.Fatal(err)
	}
	if got := kinds(); got != "first_seen" {
		t.Fatalf("after a repeat event: %q", got)
	}
	if _, err := pool.Exec(ctx, `update app_issues set status='resolved', resolved_in_release='1.0.0' where fingerprint='tl'`); err != nil {
		t.Fatal(err)
	}
	if err := w.flush(ctx, []Queued{queued("3", "tl", "1.1.0", testNow.Add(-time.Minute), 1)}); err != nil {
		t.Fatal(err)
	}
	if got := kinds(); got != "first_seen,regressed" {
		t.Fatalf("after the regression: %q", got)
	}
	var actor *int64
	var data string
	if err := pool.QueryRow(ctx, `select actor_user_id, data->>'release' from app_issue_activity where kind='regressed'`).Scan(&actor, &data); err != nil || actor != nil || data != "1.1.0" {
		t.Fatalf("regressed row = %v %q %v", actor, data, err)
	}
	// An event that does not regress leaves the timeline alone.
	if err := w.flush(ctx, []Queued{queued("4", "tl", "1.1.0", testNow, 1)}); err != nil {
		t.Fatal(err)
	}
	if got := kinds(); got != "first_seen,regressed" {
		t.Fatalf("after a post-regression event: %q", got)
	}
}

func TestWriterRedirectsAMergedFingerprintToTheMergeTarget(t *testing.T) {
	pool, _, w := writerFixture(t)
	ctx := context.Background()
	if err := w.flush(ctx, []Queued{
		queued("m1", "fp-src", "1.0.0", testNow.Add(-2*time.Hour), 2),
		queued("m2", "fp-dst", "1.0.0", testNow.Add(-2*time.Hour), 3),
	}); err != nil {
		t.Fatal(err)
	}
	src, dst := readIssue(t, pool, "fp-src"), readIssue(t, pool, "fp-dst")
	svc := appissues.New(pool, func() time.Time { return testNow })
	if err := svc.Merge(ctx, 7, dst.ID, []int64{src.ID}, appissues.Actor{System: true}); err != nil {
		t.Fatal(err)
	}
	// New events with the merged fingerprint, alone and with the target's.
	for _, batch := range [][]Queued{
		{queued("m3", "fp-src", "1.0.0", testNow.Add(-time.Hour), 4)},
		{queued("m4", "fp-src", "1.0.0", testNow.Add(-30*time.Minute), 1), queued("m5", "fp-dst", "1.0.0", testNow.Add(-30*time.Minute), 1)},
	} {
		if err := w.flush(ctx, batch); err != nil {
			t.Fatal(err)
		}
	}
	var issues, onSource int
	if err := pool.QueryRow(ctx, `select count(*) from app_issues`).Scan(&issues); err != nil || issues != 2 {
		t.Fatalf("issues = %d %v, want 2 (no resurrected issue)", issues, err)
	}
	if err := pool.QueryRow(ctx, `select count(*) from app_events where issue_id = $1`, src.ID).Scan(&onSource); err != nil || onSource != 0 {
		t.Fatalf("%d events still on the merged source (%v)", onSource, err)
	}
	if got := readIssue(t, pool, "fp-dst"); got.EventCount != 2+3+4+1+1 {
		t.Fatalf("target count = %d", got.EventCount)
	}
	if got := readIssue(t, pool, "fp-src"); got.EventCount != 2 {
		t.Fatalf("source count changed to %d", got.EventCount)
	}
	var n int64
	if err := pool.QueryRow(ctx, `select coalesce(sum(occurrences),0) from app_events where issue_id = $1`, dst.ID).Scan(&n); err != nil || n != 11 {
		t.Fatalf("target events = %d %v", n, err)
	}
	// Unmerging splits by the fingerprint hash; later events follow the issue.
	sum := sha256.Sum256([]byte("fp-src"))
	if _, err := svc.Unmerge(ctx, 7, dst.ID, [][]byte{sum[:]}, appissues.Actor{System: true}); err != nil {
		t.Fatal(err)
	}
	if err := w.flush(ctx, []Queued{queued("m6", "fp-src", "1.0.0", testNow, 1)}); err != nil {
		t.Fatal(err)
	}
	if got := readIssue(t, pool, "fp-src"); got.EventCount != 2+4+1+1 {
		t.Fatalf("reinstated source count = %d", got.EventCount)
	}
	if got := readIssue(t, pool, "fp-dst"); got.EventCount != 3+1 {
		t.Fatalf("target count after unmerge = %d", got.EventCount)
	}
}

func TestWriterAppliesOwnershipOnFirstCreationOnly(t *testing.T) {
	pool, _, w := writerFixture(t)
	ctx := context.Background()
	var owner, other int64
	if err := pool.QueryRow(ctx, `insert into users(email,name,password_hash) values ('own@example.test','Own','h') returning id`).Scan(&owner); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `insert into users(email,name,password_hash) values ('out@example.test','Out','h') returning id`).Scan(&other); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `insert into memberships(org_id,user_id,role) values (1,$1,'editor')`, owner); err != nil {
		t.Fatal(err)
	}
	t1 := testNow.Add(-time.Hour)
	first := queued("a", "fp-own", "1.0.0", t1, 1)
	first.Event.OwnerUserID = owner
	if err := w.flush(ctx, []Queued{first}); err != nil {
		t.Fatal(err)
	}
	assignee := func(fp string) *int64 {
		var a *int64
		if err := pool.QueryRow(ctx, `select assignee_user_id from app_issues where site_id=7 and fingerprint=$1`, fp).Scan(&a); err != nil {
			t.Fatal(err)
		}
		return a
	}
	if a := assignee("fp-own"); a == nil || *a != owner {
		t.Fatalf("assignee = %v, want %d", a, owner)
	}
	var system int
	if err := pool.QueryRow(ctx, `select count(*) from app_issue_activity a join app_issues i on i.id=a.issue_id
where i.fingerprint='fp-own' and a.kind='assigned' and a.actor_user_id is null`).Scan(&system); err != nil || system != 1 {
		t.Fatalf("system assigned activity = %d err=%v", system, err)
	}
	// Someone unassigns; a later event that matches the rule again must not re-assign.
	if _, err := pool.Exec(ctx, `update app_issues set assignee_user_id=null where fingerprint='fp-own'`); err != nil {
		t.Fatal(err)
	}
	again := queued("b", "fp-own", "1.0.0", t1.Add(time.Minute), 1)
	again.Event.OwnerUserID = owner
	if err := w.flush(ctx, []Queued{again}); err != nil {
		t.Fatal(err)
	}
	if a := assignee("fp-own"); a != nil {
		t.Fatalf("existing issue was re-assigned to %d", *a)
	}
	// An owner who is not a member of the organisation is skipped, not an error.
	stranger := queued("c", "fp-stranger", "1.0.0", t1, 1)
	stranger.Event.OwnerUserID = other
	if err := w.flush(ctx, []Queued{stranger}); err != nil {
		t.Fatal(err)
	}
	if a := assignee("fp-stranger"); a != nil {
		t.Fatalf("non-member was assigned: %d", *a)
	}
}

// The writer reads when releases were first seen only for orders that need it.
// On random data its decision is the same as with the time of every release, which
// a second server may have stored.
func TestRegressionIsTheSameAsWithEveryReleaseTime(t *testing.T) {
	pool, _, w := writerFixture(t)
	other := NewWriter(pool, NewIntake(Config{QueueSize: 10}), WriterConfig{}) // a second server
	ctx := context.Background()
	names := []string{"1.0.0", "1.2.0", "1.10.0", "2.0.0-rc.1", "app@1.0.0", "app@1.9.0", "app@1.10.0", "app@1.10.0+7", "web@1.0.0", "3f2a9c1", "b81e004", "nightly", "1.2.0-3f2a9c1", "app@1.10.0-5-g3f2a9c1"}
	random := func() string { return names[rand.IntN(len(names))] }
	const issues = 60
	changed, kept, mixed := 0, 0, 0
	for round := range 8 {
		var seed []Queued
		for i := range 40 {
			q := queued(fmt.Sprintf("s%d-%d", round, i), fmt.Sprintf("fp%d", i%issues), random(), testNow.Add(-time.Duration(1+rand.IntN(20*24))*time.Hour), 1)
			q.Event.Environment = []string{"production", "staging"}[rand.IntN(2)]
			seed = append(seed, q)
		}
		for i := range issues {
			seed = append(seed, queued(fmt.Sprintf("i%d-%d", round, i), fmt.Sprintf("fp%d", i), random(), testNow.Add(-time.Hour), 1))
		}
		if err := other.flush(ctx, seed); err != nil {
			t.Fatal(err)
		}
		type fix struct {
			release string
			next    bool
		}
		w.oldBuilds = newOldBuilds() // each round moves the first events, which can turn an answer
		fixes := map[string]fix{}
		var batch []Queued
		sent := map[string][]string{}
		for i := range issues {
			fp := fmt.Sprintf("fp%d", i)
			f := fix{random(), rand.IntN(2) == 0}
			fixes[fp] = f
			if _, err := pool.Exec(ctx, `update app_issues set status='resolved', regressed_at=null, resolved_in_release=$2, resolved_next=$3 where fingerprint=$1`, fp, f.release, f.next); err != nil {
				t.Fatal(err)
			}
			for n := range 1 + rand.IntN(2) {
				release := random()
				sent[fp] = append(sent[fp], release)
				batch = append(batch, queued(fmt.Sprintf("b%d-%d-%d", round, i, n), fp, release, testNow.Add(-time.Duration(rand.IntN(25*24*60))*time.Minute), 1))
			}
		}
		if err := w.flush(ctx, batch); err != nil {
			t.Fatal(err)
		}
		seen := map[string]time.Time{}
		rows, err := pool.Query(ctx, `select release, min(ts) from app_events where site_id=7 group by release`)
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			var name string
			var at time.Time
			if err := rows.Scan(&name, &at); err != nil {
				t.Fatal(err)
			}
			seen[name] = at
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		times := releaseTimes{seen: seen, oneOrder: apprelease.OneOrder(slices.Collect(maps.Keys(seen)))}
		for fp, f := range fixes {
			want := "resolved"
			if shouldRegress(sent[fp], &f.release, f.next, times) {
				want = "regressed"
				changed++
			} else {
				kept++
			}
			if shouldRegress(sent[fp], &f.release, f.next, releaseTimes{}) != (want == "regressed") {
				mixed++
			}
			if got := readIssue(t, pool, fp).Status; got != want {
				t.Fatalf("round %d, %s: resolved in %+v, events from %v: %s, want %s", round, fp, f, sent[fp], got, want)
			}
		}
	}
	if changed == 0 || kept == 0 || mixed == 0 {
		t.Fatalf("%d regressed, %d stayed resolved, %d depend on the times", changed, kept, mixed)
	}
}

func TestReleasesByTime(t *testing.T) {
	group := func(site int32, in string, releases ...string) *issueGroup {
		g := &issueGroup{releases: map[string]struct{}{}}
		g.siteID = site
		if in != "" {
			g.resolvedIn = &in
		}
		for _, r := range releases {
			g.releases[r] = struct{}{}
		}
		return g
	}
	next := func(g *issueGroup) *issueGroup {
		g.resolvedNext = true
		return g
	}
	got := releasesByTime([]*issueGroup{
		group(1, "1.2.0", "1.1.0", "1.3.0"), // versions
		group(1, "", "nightly"),             // no release to compare with
		group(2, "nightly", "nightly"),      // the same release
		group(3, "1.2.0", "1.1.0", "nightly"),
		group(4, "app@1.2.0", "app@1.1.0", "app@1.3.0"),
		next(group(5, "app@1.2.0", "app@1.1.0", "app@1.3.0")), // a higher version needs all releases
		next(group(6, "1.2.0", "1.1.0", "1.3.0")),
		next(group(7, "1.2.0", "1.1.0")),
		next(group(8, "b81e004", "3f2a9c1")),
		next(group(9, "app@1.2.0-3f2a9c1", "app@1.2.0-b81e004", "app@1.2.0-rc.1", "app@1.1.0")), // the same numbers
		next(group(10, "1.2.0", "1.2.0-rc.1", "v1.2.0")),
	}, nil)
	names := func(names ...string) map[string]struct{} {
		out := map[string]struct{}{}
		for _, n := range names {
			out[n] = struct{}{}
		}
		return out
	}
	want := map[int32]*releaseLookup{
		3: {names("1.2.0", "nightly"), false},
		5: {names("app@1.2.0", "app@1.3.0"), true},
		6: {names("1.2.0", "1.3.0"), true},
		8: {names("b81e004", "3f2a9c1"), false},
		9: {names("app@1.2.0-3f2a9c1", "app@1.2.0-b81e004", "app@1.2.0-rc.1"), false},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}
}

// Up to version 0.1.38 a release name was cut to 64 bytes. After the update the
// full names of builds that are still in use arrive for the first time.
func TestLongReleaseNamesAfterTheUpdate(t *testing.T) {
	name := func(n int) string {
		return fmt.Sprintf("com.example.a-rather-long-application-name-for-the-shop@build-%d-of-the-main-branch-7f3a", n)
	}
	shared := func(n int) string {
		return "com.example.a-rather-long-application-name-for-the-shop@main-branch-build-" + fmt.Sprint(n)
	}
	for _, tc := range []struct {
		name          string
		build         func(int) string
		next, fullFix bool // resolved in the next release; the fix has its full name
		fixReopens    bool // an event from the release with the fix
		newerReopens  bool
	}{
		{"next release", name, true, false, false, true},
		{"named release", name, false, false, true, true},
		{"named release, full name", name, false, true, true, true},
		{"next release, same start", shared, true, false, false, false},
		{"named release, same start", shared, false, false, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool, _, w := writerFixture(t)
			ctx := context.Background()
			ids := 0
			send := func(fp, release string, at time.Time) string {
				t.Helper()
				ids++
				if err := w.flush(ctx, []Queued{queued(fmt.Sprint("e", ids), fp, release, at, 1)}); err != nil {
					t.Fatal(err)
				}
				return readIssue(t, pool, fp).Status
			}
			// Builds 1 to 5 had the bug. Build 6 has the fix, and only other issues.
			for n := 1; n <= 5; n++ {
				send("fp", tc.build(n)[:64], testNow.Add(-time.Duration(100-n)*time.Hour))
			}
			fix := tc.build(6)[:64]
			if tc.build(1)[:64] != fix {
				send("other", fix, testNow.Add(-90*time.Hour))
			}
			if tc.fullFix {
				fix = tc.build(6)
			}
			q := appquery.New(pool, func() time.Time { return testNow })
			resolve := func() {
				t.Helper()
				in := fix
				if tc.next {
					in = appquery.NextRelease
				}
				if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
					_, err := q.SetStatus(ctx, tx, appquery.Scope{SiteID: 7, RetentionDays: 30}, readIssue(t, pool, "fp").ID, appquery.StatusInput{Status: "resolved", ResolvedInRelease: &in})
					return err
				}); err != nil {
					t.Fatal(err)
				}
			}
			resolve()
			for round := range 2 {
				for n := 5; n >= 1; n-- {
					if got := send("fp", tc.build(n), testNow.Add(-time.Duration(50-round*10-n)*time.Hour)); got != "resolved" {
						t.Fatalf("round %d: build %d reopened the issue", round, n)
					}
				}
				resolve() // also when resolved again after the update
			}
			status := map[bool]string{true: "regressed", false: "resolved"}
			if got := send("fp", tc.build(6), testNow.Add(-2*time.Hour)); got != status[tc.fixReopens] {
				t.Fatalf("release with the fix: %s", got)
			}
			resolve()
			if got := send("fp", tc.build(7), testNow.Add(-time.Hour)); got != status[tc.newerReopens] {
				t.Fatalf("newer build: %s", got)
			}
		})
	}
}

func TestWriterKeepsOtherEventsWhenOneIsRefused(t *testing.T) {
	pool, _, w := writerFixture(t)
	w.retryDelay = time.Millisecond
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `insert into sites(id,org_id,public_id,name,timezone,retention_class,kind) overriding system value values(8,1,'appsite00099','Other','UTC',30,'app')`); err != nil {
		t.Fatal(err)
	}
	batch := []Queued{
		queued("a", "fp", "1.0.0", testNow.Add(-3*time.Minute), 2),
		queued("b", "fp", "1.0.0", testNow.Add(-2*time.Minute), 1),
		queued("c", "fp", "1.0.0", testNow.Add(-time.Minute), 1),
		queued("d", "other", "1.0.0", testNow, 1),
	}
	batch[1].Event.Culprit = "a\x00b"
	batch[3].SiteID = 8
	before := health.AppIngestWriteFailed.Load()
	if err := w.flushRetry(ctx, batch); err == nil {
		t.Fatal("the refused event must be reported")
	}
	if got := health.AppIngestWriteFailed.Load() - before; got != 1 {
		t.Fatalf("dropped counter moved by %d, want 1", got)
	}
	var ids string
	if err := pool.QueryRow(ctx, `select string_agg(event_id, ',' order by ts) from app_events`).Scan(&ids); err != nil || ids != "a,c,d" {
		t.Fatalf("stored %q %v", ids, err)
	}
	if issue := readIssue(t, pool, "fp"); issue.EventCount != 3 {
		t.Fatalf("event_count = %d, want 3", issue.EventCount)
	}
}
