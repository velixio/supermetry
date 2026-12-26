package localday

import (
	"archive/zip"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"
)

// zones are all time zones that come with Go.
func zones(t testing.TB) []*time.Location {
	t.Helper()
	list, err := zip.OpenReader(filepath.Join(runtime.GOROOT(), "lib", "time", "zoneinfo.zip"))
	if err != nil {
		t.Fatal(err)
	}
	defer list.Close()
	var all []*time.Location
	for _, file := range list.File {
		if strings.HasSuffix(file.Name, "/") {
			continue
		}
		loc, err := time.LoadLocation(file.Name)
		if err != nil {
			t.Fatal(err)
		}
		all = append(all, loc)
	}
	if len(all) < 400 {
		t.Fatalf("only %d time zones", len(all))
	}
	return all
}

// firstMinute looks at every minute for the first one that has the date or a later one.
func firstMinute(day time.Time, loc *time.Location) time.Time {
	for at := day.Add(-15 * time.Hour); ; at = at.Add(time.Minute) {
		_, offset := at.In(loc).Zone()
		if at.Unix()+int64(offset) >= day.Unix() {
			return at
		}
	}
}

// Every day of 2010 to 2037 in every zone. The days around a change of the clock are compared
// with the minutes themselves, the others must begin at a midnight that comes once.
func TestStartIsTheFirstMomentOfTheDay(t *testing.T) {
	first, last := time.Date(2010, 1, 1, 0, 0, 0, 0, time.UTC), time.Date(2037, 12, 31, 0, 0, 0, 0, time.UTC)
	var wait sync.WaitGroup
	var mu sync.Mutex
	odd := map[string]bool{}
	limit := make(chan struct{}, runtime.GOMAXPROCS(0))
	for _, loc := range zones(t) {
		wait.Go(func() {
			limit <- struct{}{}
			defer func() { <-limit }()
			for day := first; !day.After(last); day = day.AddDate(0, 0, 1) {
				got := Start(day, loc)
				_, before := day.Add(-36 * time.Hour).In(loc).Zone()
				_, after := day.Add(36 * time.Hour).In(loc).Zone()
				if before == after {
					if want := day.Unix() - int64(before); got.Unix() != want {
						t.Errorf("%s: %s begins at %s", loc, day.Format(time.DateOnly), got)
					}
				} else if want := firstMinute(day, loc); !got.Equal(want) {
					t.Errorf("%s: %s begins at %s, want %s", loc, day.Format(time.DateOnly), got, want.In(loc))
				}
				if !got.Equal(time.Date(day.Year(), day.Month(), day.Day(), 0, 0, 0, 0, loc)) || got.Hour() != 0 {
					mu.Lock()
					odd[loc.String()] = true
					mu.Unlock()
				}
				if from, to := Range(day, day, loc); !from.Equal(got) || !to.Equal(Start(day.AddDate(0, 0, 1), loc)) {
					t.Errorf("%s: %s is from %s to %s", loc, day.Format(time.DateOnly), from, to)
				}
				if got.Location() != loc {
					t.Fatalf("%s: the result is in %s", loc, got.Location())
				}
			}
		})
	}
	wait.Wait()
	for _, zone := range []string{"America/Santiago", "America/Havana", "Atlantic/Azores", "Africa/Cairo", "Asia/Beirut", "Pacific/Apia"} {
		if !odd[zone] {
			t.Errorf("no day without a midnight in %s: the test does not test it", zone)
		}
	}
}

func TestDaysThatDoNotBeginAtMidnight(t *testing.T) {
	for _, tt := range []struct{ zone, day, from, to string }{
		{"America/Santiago", "2026-09-05", "2026-09-05T00:00:00-04:00", "2026-09-06T01:00:00-03:00"},
		{"America/Santiago", "2026-09-06", "2026-09-06T01:00:00-03:00", "2026-09-07T00:00:00-03:00"},
		{"Africa/Cairo", "2026-04-24", "2026-04-24T01:00:00+03:00", "2026-04-25T00:00:00+03:00"},
		{"Atlantic/Azores", "2026-10-25", "2026-10-25T00:00:00Z", "2026-10-26T00:00:00-01:00"}, // 25 hours, midnight twice
		{"America/Havana", "2025-11-02", "2025-11-02T00:00:00-04:00", "2025-11-03T00:00:00-05:00"},
		{"Europe/Berlin", "2026-10-25", "2026-10-25T00:00:00+02:00", "2026-10-26T00:00:00+01:00"},
		{"Pacific/Apia", "2011-12-30", "2011-12-31T00:00:00+14:00", "2011-12-31T00:00:00+14:00"}, // left out
	} {
		loc, err := time.LoadLocation(tt.zone)
		if err != nil {
			t.Fatal(err)
		}
		day, _ := time.Parse(time.DateOnly, tt.day)
		from, to := Range(day, day, loc)
		if from.Format(time.RFC3339) != tt.from || to.Format(time.RFC3339) != tt.to {
			t.Errorf("%s %s: %s to %s, want %s to %s", tt.zone, tt.day, from.Format(time.RFC3339), to.Format(time.RFC3339), tt.from, tt.to)
		}
	}
}

// The hours around every change of the clock from 2024 to 2027, in every zone.
func TestHourIsTheFirstTimeThatTheClockShowsIt(t *testing.T) {
	end := time.Date(2028, 1, 1, 0, 0, 0, 0, time.UTC)
	changes := 0
	for _, loc := range zones(t) {
		_, change := time.Date(2024, 1, 1, 0, 0, 0, 0, time.UTC).In(loc).ZoneBounds()
		for ; !change.IsZero() && change.Before(end); _, change = change.ZoneBounds() {
			changes++
			year, month, day := change.Date()
			for hour := change.Hour() - 3; hour <= change.Hour()+3; hour++ {
				shown := time.Date(year, month, day, hour, 0, 0, 0, time.UTC)
				if got, want := Hour(shown, loc), firstMinute(shown, loc); !got.Equal(want) {
					t.Errorf("%s: %s begins at %s, want %s", loc, shown.Format("2006-01-02 15h"), got, want.In(loc))
				}
			}
		}
	}
	if changes < 500 {
		t.Errorf("only %d changes", changes)
	}
}

func BenchmarkStart(b *testing.B) {
	loc, err := time.LoadLocation("America/Santiago")
	if err != nil {
		b.Fatal(err)
	}
	now := time.Date(2026, 10, 20, 15, 0, 0, 0, loc)
	b.ReportAllocs()
	for b.Loop() {
		Start(now, loc)
	}
}
