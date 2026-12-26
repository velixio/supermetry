package approllup_test

import (
	"slices"
	"testing"
	"time"

	"supermetry/internal/appfixture"
	"supermetry/internal/approllup"
)

// An issue without events today gets one after the run has cleared the tags of today's issues.
func TestIssueTagsWithAnEventStoredDuringTheRun(t *testing.T) {
	f := appfixture.New(t)
	ctx := t.Context()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := f.Pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	store := func(ts, release string) {
		t.Helper()
		exec(`insert into app_events (site_id, ts, received_at, event_id, issue_id, kind, level, release, environment,
			platform, os_version, arch, device_class, runtime, error_type, frames, occurrences, tags)
			select 7, $1::timestamptz, now(), $2::text || id, id, 'error', 'error', $2::text, 'production',
			'ios', '17', 'arm64', 'phone', 'rt', 'E', 'a', 1, '{}' from app_issues where fingerprint = 'older'`, ts, release)
	}
	exec(`insert into app_issues (site_id, fingerprint, kind, error_type, title, status, first_release, last_release, first_seen, last_seen, event_count)
		values (7, 'older', 'error', 'E', 'E', 'open', '1.0', '1.0', '2026-11-14', '2026-11-14', 1)`)
	store("2026-11-14 09:00+00", "1.0")
	if err := approllup.RecomputeDay(ctx, f.Pool, 7, day("2026-11-14")); err != nil {
		t.Fatal(err)
	}

	// The run stops after the delete until the test lets go of the lock.
	exec(`create function hold() returns trigger language plpgsql as $$
		begin perform pg_advisory_xact_lock(448, 1); return null; end $$`)
	exec(`create trigger hold after delete on app_issue_tags for each statement execute function hold()`)
	gate, err := f.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer gate.Rollback(ctx)
	if _, err := gate.Exec(ctx, `select pg_advisory_xact_lock(448, 1)`); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- approllup.RecomputeDay(ctx, f.Pool, 7, day("2026-11-15")) }()
	for waiting := false; !waiting; time.Sleep(5 * time.Millisecond) {
		select {
		case err := <-done:
			t.Fatal("the run did not stop after the delete: ", err)
		default:
		}
		if err := f.Pool.QueryRow(ctx, `select exists (select from pg_locks where locktype = 'advisory' and not granted
			and classid = 448 and objid = 1 and database = (select oid from pg_database where datname = current_database()))`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
	}
	store("2026-11-15 09:30+00", "2.0")
	if err := gate.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}

	const tags = `select issue_id::text, key, value, events, to_char(last_seen at time zone 'UTC', 'MM-DD HH24:MI') from app_issue_tags order by 1, 2, 3`
	got := dump(t, f, tags)
	exec(`drop trigger hold on app_issue_tags`)
	if err := approllup.RecomputeDay(ctx, f.Pool, 7, day("2026-11-15")); err != nil {
		t.Fatal(err)
	}
	if want := dump(t, f, tags); len(want) == 0 || !slices.Equal(got, want) {
		t.Fatalf("got %v\nwant %v", got, want)
	}
}
