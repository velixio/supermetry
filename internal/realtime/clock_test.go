package realtime

import (
	"maps"
	"testing"
	"testing/synctest"
	"time"

	"supermetry/internal/session"
)

// midTickSource records a hit after the tick read its clock and before the
// views are built, as intake on another goroutine can.
type midTickSource struct {
	*session.Memory
	builds int
	hook   func(now time.Time)
}

func (s *midTickSource) LiveSnapshots(queries []session.LiveQuery, window time.Duration, now time.Time) []session.LiveSnapshot {
	s.builds += len(queries)
	if hook := s.hook; hook != nil && len(queries) > 0 {
		s.hook = nil
		hook(now)
	}
	return s.Memory.LiveSnapshots(queries, window, now)
}

// follower keeps the state a client builds from the frames.
type follower struct {
	sub      *Subscriber
	numbers  map[string]float64
	page     bool // the tested page is ranked
	items    int  // event items of the tested page
	skipped  int
	feedHits int // entries of the tested page in the latest snapshot
}

const testedPage = "/page-3"

func (f *follower) read(t *testing.T) {
	t.Helper()
	frames, recheck, err := f.sub.take()
	if recheck {
		frames, _, err = f.sub.take()
	}
	if err != nil {
		t.Fatal(err)
	}
	pages := func(value any) (found int) {
		entries, _ := value.([]any)
		for _, entry := range entries {
			item := entry.(map[string]any)
			if age, ok := item["seconds_ago"].(float64); ok && age < 0 {
				t.Errorf("negative age in %v", item)
			}
			if item["page"] == testedPage {
				found++
			}
		}
		return found
	}
	for _, frame := range parse(t, frames) {
		for _, name := range []string{"active_visitors", "visitors_last_30m", "pageviews_last_30m"} {
			if value, ok := frame.data[name].(float64); ok {
				f.numbers[name] = value
			}
		}
		if top, ok := frame.data["top_pages"]; ok {
			f.page = pages(top) > 0
		}
		switch frame.event {
		case frameEvent:
			f.items += pages(frame.data["items"])
			f.skipped += int(frame.data["skipped"].(float64))
		case frameSnapshot:
			f.feedHits = pages(frame.data["recent_activity"])
		}
	}
}

func TestActivityAheadOfTheTickIsNeverLost(t *testing.T) {
	for _, test := range []struct {
		name   string
		ahead  time.Duration
		inTick bool
	}{
		{"clock 100 ms ahead", 100 * time.Millisecond, false},
		{"clock 3 s ahead", 3 * time.Second, false},
		{"clock 5 min ahead", 5 * time.Minute, false},
		{"hit during a tick", 200 * time.Microsecond, true},
		{"hit during a tick, clock 3 s ahead", 3 * time.Second, true},
		{"hit during a tick, late by 10 min", -10 * time.Minute, true},
	} {
		t.Run(test.name, func(t *testing.T) {
			// Starts in the middle of a minute; five minutes ahead crosses several.
			start := time.Date(2026, 12, 22, 9, 0, 27, 0, time.UTC)
			now := start
			source := &midTickSource{Memory: session.NewMemory(4, nil)}
			hub := newHub(HubOptions{Source: source, Labels: pathLabels{}, Now: func() time.Time { return now }})
			record := func(visitor int64, path int32, at time.Time) {
				source.Touch(session.Hit{SiteID: 1, TS: at, VisitorID: visitor, PathID: path, Country: "DE"})
				source.RecordActivity(session.Activity{SiteID: 1, Timestamp: at, VisitorID: visitor, PathID: path, Country: "DE"})
			}
			sub, err := hub.Subscribe("a", 0, []int32{1})
			if err != nil {
				t.Fatal(err)
			}
			client := &follower{sub: sub, numbers: make(map[string]float64)}
			hub.tick(now)
			client.read(t)
			now = now.Add(TickInterval)
			if test.inTick {
				record(8, 4, now) // makes the site due in this tick
				source.hook = func(at time.Time) { record(7, 3, at.Add(test.ahead)) }
			} else {
				record(7, 3, now.Add(test.ahead))
			}

			// state is what polling at the given time returns.
			state := func(at time.Time) (map[string]float64, bool) {
				live := RichSnapshot(source.Memory, 1, at)
				ranked := false
				for _, page := range live.Pages {
					ranked = ranked || page.ID == 3
				}
				return map[string]float64{"active_visitors": float64(live.ActiveVisitors), "visitors_last_30m": float64(live.VisitorsLast30m), "pageviews_last_30m": float64(live.Pageviews)}, ranked
			}
			var polled map[string]float64
			var polledPage bool
			for i := range 340 {
				hub.tick(now)
				client.read(t)
				// Whatever polling shows, the stream must show one tick later. It may
				// show more, because falling counts wait for the next full snapshot.
				for name, want := range polled {
					if client.numbers[name] < want {
						t.Fatalf("tick %d: stream shows %s=%v, polling one tick earlier showed %v", i, name, client.numbers[name], want)
					}
				}
				if polledPage && !client.page {
					t.Fatalf("tick %d: the page is ranked by polling only", i)
				}
				polled, polledPage = state(now)
				now = now.Add(TickInterval)
			}
			final, _ := state(now.Add(-TickInterval))
			if final["visitors_last_30m"] == 0 || !maps.Equal(client.numbers, final) {
				t.Fatalf("stream ended with %v, polling with %v", client.numbers, final)
			}
			if client.items != 1 || client.skipped != 0 {
				t.Fatalf("the hit was in %d event items with %d skipped, want exactly one event", client.items, client.skipped)
			}
			if client.feedHits != 1 {
				t.Fatalf("%d entries in the last full feed, want 1", client.feedHits)
			}
			// 12 half-minute snapshots, the update itself and at most the start of
			// the hit's minute and the hit's own time. Each of those four can be too
			// early for the detail lists, which then follow once.
			if source.builds > 12+2*4 {
				t.Fatalf("%d builds in 340 ticks: the site was rebuilt without need", source.builds)
			}
		})
	}
}

// A visitor who is ahead must not disappear from a snapshot that greets a new
// client, because that client will get no event frame for the hit.
func TestFirstSnapshotListsActivityAheadOfTheTick(t *testing.T) {
	inBubble(t, HubOptions{}, func(f *fixture) {
		at := time.Now().Add(3 * time.Second)
		f.source.Touch(session.Hit{SiteID: 1, TS: at, VisitorID: 7, PathID: 3})
		f.source.RecordActivity(session.Activity{SiteID: 1, Timestamp: at, VisitorID: 7, PathID: 3})
		sub := f.subscribe("a", 1)
		f.ticks(1)
		got := f.take(sub)[0].data
		if feed := got["recent_activity"].([]any); len(feed) != 1 || feed[0].(map[string]any)["seconds_ago"] != 0.0 || got["active_visitors"] != 0.0 {
			f.t.Fatalf("snapshot=%v", got)
		}
		f.ticks(3)
		if got := data(f.take(sub)); events(got) != "delta" || got[0].data["active_visitors"] != 1.0 {
			f.t.Fatalf("frames=%v", got)
		}
	})
}

// Offline clients deliver activity up to 24 hours late. Inside the 30-minute
// window it is listed; older entries are only counted, as the feed never shows them.
func TestLateActivityIsListedOrCounted(t *testing.T) {
	inBubble(t, HubOptions{}, func(f *fixture) {
		sub := f.subscribe("a", 1)
		f.ticks(1)
		f.take(sub)
		record := func(age time.Duration) {
			at := time.Now().Add(-age)
			f.source.Touch(session.Hit{SiteID: 1, TS: at, VisitorID: 7, PathID: 3})
			f.source.RecordActivity(session.Activity{SiteID: 1, Timestamp: at, VisitorID: 7, PathID: 3})
		}
		record(20 * time.Hour)
		f.ticks(1)
		got := data(f.take(sub))
		if events(got) != "event" || len(got[0].data["items"].([]any)) != 0 || got[0].data["skipped"] != 1.0 {
			f.t.Fatalf("20 h late: %v", got)
		}
		record(23 * time.Hour)
		record(10 * time.Minute)
		record(31 * time.Minute)
		f.ticks(1)
		got = data(f.take(sub))
		if events(got) != "event delta" || len(got[0].data["items"].([]any)) != 1 || got[0].data["skipped"] != 2.0 {
			f.t.Fatalf("mixed: %v", got)
		}
		if delta := got[1].data; delta["active_visitors"] != nil || delta["visitors_last_30m"] != 1.0 || delta["pageviews_last_30m"] != 1.0 {
			f.t.Fatalf("delta=%v", delta)
		}
		// The detail lists follow once, at most five seconds later.
		f.ticks(5)
		synctest.Wait()
		builds := f.source.builds.Load()
		f.ticks(12)
		synctest.Wait()
		if f.source.builds.Load() != builds {
			f.t.Fatal("late activity kept the site due")
		}
	})
}
