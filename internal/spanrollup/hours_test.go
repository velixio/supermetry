package spanrollup

import (
	"testing"
	"time"
)

func zone(t *testing.T, name string) *time.Location {
	t.Helper()
	loc, err := time.LoadLocation(name)
	if err != nil {
		t.Fatal(err)
	}
	return loc
}

func TestLocalHourBounds(t *testing.T) {
	h := func(s string) time.Time {
		v, err := time.Parse("2006-01-02T15:04", s)
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
	tests := []struct {
		name string
		zone string
		hour string
		want []string // start instants, each one hour long
	}{
		{"kathmandu midnight", "Asia/Kathmandu", "2026-11-18T00:00", []string{"2026-11-17T18:15"}},
		{"kolkata", "Asia/Kolkata", "2026-11-18T12:00", []string{"2026-11-18T06:30"}},
		{"new york fall-back", "America/New_York", "2026-11-01T01:00", []string{"2026-11-01T05:00", "2026-11-01T06:00"}},
		{"new york spring gap", "America/New_York", "2026-03-08T02:00", nil},
		{"new york spring after gap", "America/New_York", "2026-03-08T03:00", []string{"2026-03-08T07:00"}},
		{"utc", "UTC", "2026-11-18T13:00", []string{"2026-11-18T13:00"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := LocalHourBounds(h(tc.hour), zone(t, tc.zone))
			if len(got) != len(tc.want) {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
			for i, w := range tc.want {
				if !got[i][0].Equal(h(w)) || !got[i][1].Equal(h(w).Add(time.Hour)) {
					t.Fatalf("interval %d = %v, want start %s", i, got[i], w)
				}
			}
		})
	}
}

func TestTransitionDayCoverage(t *testing.T) {
	for _, tc := range []struct {
		zone, date string
		minutes    int
	}{
		{"Australia/Lord_Howe", "2026-10-04", 1410},
		{"Australia/Lord_Howe", "2026-04-05", 1470},
		{"America/New_York", "2026-03-08", 1380},
		{"America/New_York", "2026-11-01", 1500},
	} {
		loc := zone(t, tc.zone)
		day, err := time.Parse(time.DateOnly, tc.date)
		if err != nil {
			t.Fatal(err)
		}
		next := time.Date(day.Year(), day.Month(), day.Day(), 0, 0, 0, 0, loc)
		start := next
		for i := range 24 {
			h := day.Add(time.Duration(i) * time.Hour)
			for _, b := range LocalHourBounds(h, loc) {
				if !b[0].Equal(next) || !b[1].After(b[0]) || Wall(b[0].In(loc)) != h || Wall(b[1].Add(-time.Nanosecond).In(loc)) != h {
					t.Fatalf("%s %v after %v: %v", tc.zone, h, next, b)
				}
				next = b[1]
			}
		}
		if next.Sub(start) != time.Duration(tc.minutes)*time.Minute {
			t.Errorf("%s %s covered %v", tc.zone, tc.date, next.Sub(start))
		}
	}
}
