package ghstars

import (
	"strings"
	"testing"
	"time"
)

func TestSeriesOfADayWithoutAMidnight(t *testing.T) {
	s, pool := newTestStore(t)
	location, err := time.LoadLocation("America/Santiago")
	if err != nil {
		t.Fatal(err)
	}
	s.loc = location
	if err := s.InsertEvents(t.Context(), []Event{{UserID: 1, Login: "a", Action: ActionStarred, OccurredAt: at("2026-09-06T12:00:00Z"), Source: SourceWebhook}}); err != nil {
		t.Fatal(err)
	}
	points, err := s.Series(t.Context(), "day", at("2026-09-05T04:00:00Z"), at("2026-09-08T03:00:00Z"))
	if err != nil {
		t.Fatal(err)
	}
	var got string
	for _, p := range points {
		got += p.Bucket.Format("2006-01-02 15h") + ":" + string(rune('0'+p.Gained)) + " "
	}
	if got != "2026-09-05 00h:0 2026-09-06 01h:1 2026-09-07 00h:0 " {
		t.Error(got)
	}
	// The first of two midnights.
	if s.loc, err = time.LoadLocation("Atlantic/Azores"); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(t.Context(), `delete from github_star_events`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(t.Context(), `insert into github_star_snapshots(repo_id,day,stars) values($1,'2026-10-25',5)`, s.repoID); err != nil {
		t.Fatal(err)
	}
	if first, ok, err := s.FirstActivity(t.Context()); err != nil || !ok || !first.Equal(at("2026-10-25T00:00:00Z")) {
		t.Errorf("first activity: %s, %v, %v", first, ok, err)
	}
}

// A marker belongs to the last bucket that starts before it, so this has to be the one that
// counts a star of the same moment. time.Date takes the first pass of a repeated hour in New
// York and the second one in Berlin and Auckland.
func TestSeriesOfHoursWhenTheClockChanges(t *testing.T) {
	s, pool := newTestStore(t)
	for _, tt := range []struct {
		zone, from string
		hours      int
		want       string
	}{
		{"America/New_York", "2026-11-01T04:00:00Z", 5, "00-04 01-04 02-05 03-05"},
		{"Europe/Berlin", "2026-10-24T23:00:00Z", 5, "01+02 02+02 03+01 04+01"},
		{"Pacific/Auckland", "2026-04-04T12:00:00Z", 5, "01+13 02+13 03+12 04+12"},
		{"Australia/Lord_Howe", "2026-04-04T13:00:00Z", 4, "00+11 01+11 02+10 03+10"}, // half an hour
		{"America/New_York", "2026-03-08T05:00:00Z", 4, "00-05 01-05 03-04 04-04"},
		{"Europe/Berlin", "2026-03-29T00:00:00Z", 3, "01+01 03+02 04+02"},
		{"Pacific/Auckland", "2026-09-26T12:00:00Z", 4, "00+12 01+12 03+13 04+13"},
	} {
		t.Run(tt.zone+" "+tt.from[:10], func(t *testing.T) {
			var err error
			if s.loc, err = time.LoadLocation(tt.zone); err != nil {
				t.Fatal(err)
			}
			from := at(tt.from)
			to := from.Add(time.Duration(tt.hours) * time.Hour)
			for star := from.Add(10 * time.Minute); star.Before(to); star = star.Add(20 * time.Minute) {
				if _, err := pool.Exec(t.Context(), `delete from github_star_events`); err != nil {
					t.Fatal(err)
				}
				if err := s.InsertEvents(t.Context(), []Event{{UserID: 1, Login: "a", Action: ActionStarred, OccurredAt: star, Source: SourceWebhook}}); err != nil {
					t.Fatal(err)
				}
				points, err := s.Series(t.Context(), "hour", from, to)
				if err != nil {
					t.Fatal(err)
				}
				var starts []string
				marker, counted := -1, -1
				for i, p := range points {
					starts = append(starts, p.Bucket.Format("15Z07"))
					if !p.Bucket.After(star) {
						marker = i
					}
					if p.Gained == 1 {
						counted = i
					}
				}
				if got := strings.Join(starts, " "); got != tt.want {
					t.Fatalf("buckets: %s, want %s", got, tt.want)
				}
				if marker != counted || counted < 0 {
					t.Errorf("a star at %s counts in bucket %d, its marker is at %d", star.In(s.loc), counted, marker)
				}
			}
		})
	}
}
