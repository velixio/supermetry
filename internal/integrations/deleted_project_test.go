package integrations

import (
	"context"
	"testing"
	"time"
)

func (f *fixture) exec(t *testing.T, sql string, args ...any) {
	t.Helper()
	if _, err := f.pool.Exec(context.Background(), sql, args...); err != nil {
		t.Fatal(err)
	}
}

// From the day of its delete, a project is not synchronized. After a restore it goes on.
func TestSyncLeavesDeletedProjectsAlone(t *testing.T) {
	for name, set := range map[string][2]string{
		"project":      {`update sites set deleted_at=now()`, `update sites set deleted_at=null`},
		"organization": {`update orgs set deleted_at=now()`, `update orgs set deleted_at=null`},
	} {
		t.Run(name, func(t *testing.T) {
			f := newFixture(t)
			ctx := context.Background()
			f.fake.rows["2026-10-10"] = []Row{{Query: "q", Page: "/p", Country: "USA", Device: "DESKTOP", Clicks: 1, Impressions: 2, Position: 1}}
			f.connect(t, "sc-domain:example.test", 3)
			f.svc.now = func() time.Time { return testNow.Add(2 * time.Hour) } // the access token is too old
			state := func() (s string) {
				if err := f.pool.QueryRow(ctx, `select c::text from integration_connections c`).Scan(&s); err != nil {
					t.Fatal(err)
				}
				return s
			}
			before := state()
			f.exec(t, set[0])
			if err := f.svc.Sync(ctx); err != nil {
				t.Fatal(err)
			}
			if f.fake.refreshes != 0 || len(f.fake.fetched) != 0 || f.rowCount(t) != 0 || state() != before {
				t.Fatalf("deleted: %d refreshes, fetched %v, %d rows", f.fake.refreshes, f.fake.fetched, f.rowCount(t))
			}
			f.exec(t, set[1])
			if err := f.svc.Sync(ctx); err != nil {
				t.Fatal(err)
			}
			if f.fake.refreshes != 1 || len(f.fake.fetched) == 0 || f.rowCount(t) == 0 {
				t.Fatalf("restored: %d refreshes, fetched %v, %d rows", f.fake.refreshes, f.fake.fetched, f.rowCount(t))
			}
			f.exec(t, `delete from search_console_rows; update integration_connections set next_attempt_at='2026-01-01'; update sites set deleted_at=now(), erased_at=now()`)
			f.fake.fetched = nil
			if err := f.svc.Sync(ctx); err != nil {
				t.Fatal(err)
			}
			if len(f.fake.fetched) != 0 || f.rowCount(t) != 0 {
				t.Fatalf("erased: fetched %v, %d rows", f.fake.fetched, f.rowCount(t))
			}
		})
	}
}

// A project that is deleted while it is synchronized gets nothing more.
func TestSyncStopsWhenTheProjectIsDeleted(t *testing.T) {
	f := newFixture(t)
	ctx := context.Background()
	f.connect(t, "sc-domain:example.test", 10)
	f.fake.onFetch = func() { f.exec(t, `update sites set deleted_at=now()`) }
	for day := range 31 {
		f.fake.rows[time.Date(2026, 10, day+1, 0, 0, 0, 0, time.UTC).Format(time.DateOnly)] = []Row{{Query: "q", Page: "/p", Clicks: 1, Impressions: 2, Position: 1}}
	}
	if err := f.svc.Sync(ctx); err != nil {
		t.Fatal(err)
	}
	if len(f.fake.fetched) != 1 || f.rowCount(t) != 0 {
		t.Fatalf("fetched %v and stored %d rows after the delete", f.fake.fetched, f.rowCount(t))
	}
	var failures int
	var lastError string
	if err := f.pool.QueryRow(ctx, `select failure_count, last_error from integration_connections`).Scan(&failures, &lastError); err != nil || failures != 0 || lastError != "" {
		t.Fatalf("recorded as a failure: %d %q %v", failures, lastError, err)
	}
}
