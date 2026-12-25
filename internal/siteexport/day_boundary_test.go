package siteexport_test

import (
	"archive/zip"
	"bytes"
	"testing"
)

// In the Azores 25 October 2026 has two midnights, at 00:00 and at 01:00 UTC. It begins at the
// first one. CET has summer time, but for PostgreSQL it is one hour ahead of UTC all year.
func TestAppExportHasTheDaysOfTheReports(t *testing.T) {
	e, ctx, pool := newAppExportPool(t)
	for _, tc := range []struct{ zone, before, first, dayBefore, day string }{
		{"Atlantic/Azores", "2026-10-24 23:30+00", "2026-10-25 00:30+00", "2026-10-24", "2026-10-25"},
		{"CET", "2026-10-06 21:30+00", "2026-10-06 22:30+00", "2026-10-06", "2026-10-07"},
	} {
		if _, err := pool.Exec(ctx, `delete from app_events`); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `update sites set timezone=$1 where id=7`, tc.zone); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `insert into app_events(site_id,ts,received_at,event_id,kind)
			values(7,$1::text::timestamptz,$1::text::timestamptz,'before','error'),(7,$2::text::timestamptz,$2::text::timestamptz,'first','error')`, tc.before, tc.first); err != nil {
			t.Fatal(err)
		}
		for date, want := range map[string]string{tc.dayBefore: "before", tc.day: "first"} {
			var out bytes.Buffer
			if err := e.Write(ctx, &out, 7, day(date), day(date)); err != nil {
				t.Fatal(err)
			}
			archive, err := zip.NewReader(bytes.NewReader(out.Bytes()), int64(out.Len()))
			if err != nil {
				t.Fatal(err)
			}
			var got string
			for _, file := range archive.File {
				if file.Name == "app_events.csv" {
					for _, row := range readCSV(t, file)[1:] {
						got += row[0] + " "
					}
				}
			}
			if got != want+" " {
				t.Errorf("%s, %s: %q, want %q", tc.zone, date, got, want)
			}
		}
	}
}
