package imports

import (
	"context"
	"testing"
)

// Imported numbers never stand in for the final totals of a day. The import says so in its
// result, and neither it nor its undo touches the day.
func TestImportSaysWhichDaysAreFinal(t *testing.T) {
	store, siteID, userID := newImportStore(t)
	ctx := context.Background()
	mark := func(days string) {
		t.Helper()
		if _, err := store.pool.Exec(ctx, `insert into day_close(site_id,day,status,version,detail_removed_at)
			select $1,day,'done',1,now() from unnest($2::text::date[]) day`, siteID, days); err != nil {
			t.Fatal(err)
		}
	}
	unchanged := func(when string) {
		t.Helper()
		if n := count(t, store, `select count(*) from day_close where version<>1 or detail_removed_at is null`); n != 0 {
			t.Errorf("%s: %d final days changed", when, n)
		}
	}
	mark("{2024-03-02}")
	file := completeGA4Fixture(t, store, siteID, userID, "ga4_pages_sources.csv")
	if want := "2 invalid rows skipped (first: row 6: invalid date \"2024-0303\"); 1 day not used: the project has its own final totals for it"; file.Status != StatusCompleted || file.Error == nil || *file.Error != want {
		t.Errorf("file: %s, %v; want %q", file.Status, file.Error, want)
	}
	unchanged("import")
	if deleted, err := store.Delete(ctx, file.ID); err != nil || !deleted {
		t.Fatalf("undo: %t, %v", deleted, err)
	}
	unchanged("undo")

	mark("{2026-01-01,2026-01-02}")
	fake := newPlausibleFake(t, "key-1")
	svc := newTestPullService(t, store, PullOptions{HTTP: PullHTTPOptions{AllowPrivate: true}})
	pull, err := svc.Create(ctx, siteID, orgOfSite(t, store, siteID), userID, plausibleRequest(fake.URL, "2026-01-01", "2026-01-02"))
	if err != nil {
		t.Fatal(err)
	}
	done := runViaManager(t, store, svc, pull)
	if want := "2 days not used: the project has its own final totals for them"; done.Status != StatusCompleted || done.Error == nil || *done.Error != want {
		t.Errorf("pull: %s, %v; want %q", done.Status, done.Error, want)
	}
	unchanged("pull")
}

// A final day without visits of its own shows imported numbers. Its version stays, so another
// one has to change, or a stored answer would go on without them, or with those of an undone import.
func TestImportOfAFinalDayWithoutVisits(t *testing.T) {
	store, siteID, userID := newImportStore(t)
	ctx := context.Background()
	if _, err := store.pool.Exec(ctx, `insert into day_close(site_id,day,status,version,detail_removed_at)
		values ($1,'2024-03-02','done',1,now()),($1,'2026-01-01','done',1,null),($1,'2026-01-02','done',1,null)`, siteID); err != nil {
		t.Fatal(err)
	}
	if _, err := store.pool.Exec(ctx, `insert into detail_removal_day(site_id,day,marked_at,marked_by,due_at,version,program,checksum,marked_with,own_day)
		values ($1,'2024-03-02',now(),'job',now()+interval '168 hours',1,'','','{}',false)`, siteID); err != nil {
		t.Fatal(err)
	}
	versions := func(when, want string) {
		t.Helper()
		var got string
		if err := store.pool.QueryRow(ctx, `select string_agg(version::text, ' ' order by day) from day_close`).Scan(&got); err != nil || got != want {
			t.Errorf("versions %s: %s, %v; want %s", when, got, err, want)
		}
	}
	file := completeGA4Fixture(t, store, siteID, userID, "ga4_pages_sources.csv")
	if want := "2 invalid rows skipped (first: row 6: invalid date \"2024-0303\")"; file.Status != StatusCompleted || file.Error == nil || *file.Error != want {
		t.Errorf("file: %s, %v; want %q", file.Status, *file.Error, want)
	}
	versions("after the import", "1 1 2")
	if deleted, err := store.Delete(ctx, file.ID); err != nil || !deleted {
		t.Fatalf("undo: %t, %v", deleted, err)
	}
	versions("after the undo", "1 1 3")
}
