package ghstars

import (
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
