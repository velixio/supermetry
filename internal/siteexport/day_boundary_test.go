package siteexport_test

import (
	"archive/zip"
	"bytes"
	"testing"
)

// In the Azores 25 October 2026 has two midnights, at 00:00 and at 01:00 UTC. It begins at the
// first one.
func TestAppExportOfADayWithTwoMidnights(t *testing.T) {
	e, ctx, pool := newAppExportPool(t)
	if _, err := pool.Exec(ctx, `
		delete from app_events;
		update sites set timezone='Atlantic/Azores' where id=7;
		insert into app_events(site_id,ts,received_at,event_id,kind)
		values(7,'2026-10-24 23:30+00','2026-10-24 23:30+00','before','error'),(7,'2026-10-25 00:30+00','2026-10-25 00:30+00','first','error')`); err != nil {
		t.Fatal(err)
	}
	for date, want := range map[string]string{"2026-10-24": "before", "2026-10-25": "first"} {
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
			t.Errorf("%s: %q, want %q", date, got, want)
		}
	}
}
