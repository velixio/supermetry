package appquery

import (
	"testing"
	"time"
)

func TestWindowWithADayWithoutAMidnight(t *testing.T) {
	location, err := time.LoadLocation("America/Santiago")
	if err != nil {
		t.Fatal(err)
	}
	q := New(nil, func() time.Time { return time.Date(2026, 9, 20, 12, 0, 0, 0, time.UTC) })
	day := func(d int) time.Time { return time.Date(2026, 9, d, 0, 0, 0, 0, time.UTC) }
	w, err := q.window(Scope{SiteID: 1, TZ: location}, Filter{From: day(5), To: day(7)})
	if err != nil {
		t.Fatal(err)
	}
	for i, want := range []string{"2026-09-05T00:00:00-04:00", "2026-09-06T01:00:00-03:00", "2026-09-07T00:00:00-03:00"} {
		if got := w.dayStarts[i].Format(time.RFC3339); got != want {
			t.Errorf("day %d begins at %s, want %s", i, got, want)
		}
	}
	if w, err = q.window(Scope{SiteID: 1, TZ: location}, Filter{From: day(5), To: day(5)}); err != nil || !w.end.Equal(time.Date(2026, 9, 6, 4, 0, 0, 0, time.UTC)) {
		t.Errorf("5 September ends at %s, %v", w.end, err)
	}
}
