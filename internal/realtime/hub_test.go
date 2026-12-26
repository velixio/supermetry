package realtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"supermetry/internal/dict"
	"supermetry/internal/health"
	"supermetry/internal/session"
)

// countingSource records which sites each build asked for.
type countingSource struct {
	*session.Memory
	builds atomic.Int64
	last   atomic.Pointer[[]int32]
}

func (s *countingSource) LiveSnapshots(queries []session.LiveQuery, window time.Duration, now time.Time) []session.LiveSnapshot {
	if len(queries) > 0 {
		s.builds.Add(1)
		var ids []int32
		for _, query := range queries {
			ids = append(ids, query.SiteID)
		}
		slices.Sort(ids)
		s.last.Store(&ids)
	}
	return s.Memory.LiveSnapshots(queries, window, now)
}

// view records an accepted pageview the way intake does.
func (s *countingSource) view(site int32, visitor int64, path int32) {
	now := time.Now()
	result := s.Touch(session.Hit{SiteID: site, TS: now, VisitorID: visitor, PathID: path, Country: "DE"})
	s.RecordActivity(session.Activity{SiteID: site, Timestamp: now, VisitorID: result.VisitorID, PathID: path, Country: "DE", NameID: 77, CityID: 88, BrowserID: 99, SourceID: 66})
}

type pathLabels struct{}

func (pathLabels) Value(kind dict.Kind, id int32) (string, bool) {
	return fmt.Sprintf("/page-%d", id), kind == dict.Path
}

type parsedFrame struct {
	id, event string
	data      map[string]any
}

func parse(t *testing.T, frames [][]byte) []parsedFrame {
	t.Helper()
	parsed := make([]parsedFrame, len(frames))
	for i, frame := range frames {
		lines := strings.Split(string(frame), "\n")
		if len(lines) != 5 || lines[3] != "" || lines[4] != "" {
			t.Fatalf("malformed frame %q", frame)
		}
		parsed[i].id = strings.TrimPrefix(lines[0], "id: ")
		parsed[i].event = strings.TrimPrefix(lines[1], "event: ")
		if err := json.Unmarshal([]byte(strings.TrimPrefix(lines[2], "data: ")), &parsed[i].data); err != nil {
			t.Fatal(err)
		}
		if parsed[i].id == "" || parsed[i].data["v"] != float64(StreamVersion) {
			t.Fatalf("frame lacks an id or version: %q", frame)
		}
	}
	return parsed
}

func events(frames []parsedFrame) string {
	names := make([]string, len(frames))
	for i, frame := range frames {
		names[i] = frame.event
	}
	return strings.Join(names, " ")
}

type fixture struct {
	t      *testing.T
	source *countingSource
	hub    *Hub
}

// inBubble runs test on fake time. synctest fails the test when a hub goroutine
// is still running at the end.
func inBubble(t *testing.T, opts HubOptions, test func(*fixture)) {
	synctest.Test(t, func(t *testing.T) {
		source := &countingSource{Memory: session.NewMemory(4, nil)}
		opts.Source, opts.Labels = source, pathLabels{}
		hub := NewHub(opts)
		defer hub.Close()
		// Act between ticks, so a sleep of n seconds spans exactly n ticks.
		time.Sleep(TickInterval / 2)
		test(&fixture{t: t, source: source, hub: hub})
	})
}

func (f *fixture) subscribe(owner string, sites ...int32) *Subscriber {
	f.t.Helper()
	sub, err := f.hub.Subscribe(owner, 0, sites)
	if err != nil {
		f.t.Fatal(err)
	}
	return sub
}

func (f *fixture) ticks(n int) {
	time.Sleep(time.Duration(n) * TickInterval)
	synctest.Wait()
}

// take returns what is queued now, passing any access re-check.
func (f *fixture) take(sub *Subscriber) []parsedFrame {
	f.t.Helper()
	frames, recheck, err := sub.take()
	if err == nil && recheck {
		frames, _, err = sub.take()
	}
	if err != nil {
		f.t.Fatal(err)
	}
	return parse(f.t, frames)
}

// data drops heartbeats, which arrive on their own schedule.
func data(frames []parsedFrame) []parsedFrame {
	return slices.DeleteFunc(frames, func(frame parsedFrame) bool { return frame.event == frameHeartbeat })
}

func TestHubCoalescesActivityIntoOneUpdatePerTick(t *testing.T) {
	inBubble(t, HubOptions{}, func(f *fixture) {
		first, second := f.subscribe("a", 1), f.subscribe("b", 1)
		f.ticks(1)
		for _, sub := range []*Subscriber{first, second} {
			got := data(f.take(sub))
			if events(got) != "snapshot" || got[0].data["active_visitors"] != 0.0 || len(got[0].data["visitors_per_minute"].([]any)) != 30 {
				t.Fatalf("first frames=%v", got)
			}
		}
		builds := f.source.builds.Load()
		for i := range 30 {
			f.source.view(1, int64(i%5+1), 3)
		}
		f.ticks(1)
		if got := f.source.builds.Load() - builds; got != 1 {
			t.Fatalf("30 events and 2 subscribers caused %d builds, want 1", got)
		}
		for _, sub := range []*Subscriber{first, second} {
			got := data(f.take(sub))
			if events(got) != "event delta" {
				t.Fatalf("frames=%q, want one event and one delta", events(got))
			}
			feed := got[0].data
			if len(feed["items"].([]any)) != eventItems || feed["skipped"] != 10.0 {
				t.Fatalf("event frame=%v", feed)
			}
			delta := got[1].data
			if delta["active_visitors"] != 5.0 || delta["visitors_last_30m"] != 5.0 || delta["pageviews_last_30m"] != 30.0 {
				t.Fatalf("delta=%v", delta)
			}
			if minutes := delta["visitors_per_minute"].([]any); len(minutes) != 1 {
				t.Fatalf("delta carries %d minutes, want only the changed one", len(minutes))
			}
			if page := delta["top_pages"].([]any)[0].(map[string]any); page["page"] != "/page-3" || page["visitors"] != 5.0 {
				t.Fatalf("page=%v", page)
			}
		}
	})
}

func TestHubBuildsOnlyWatchedSitesThatChanged(t *testing.T) {
	inBubble(t, HubOptions{}, func(f *fixture) {
		f.source.view(1, 1, 1)
		f.ticks(3)
		if f.source.builds.Load() != 0 {
			t.Fatal("built a snapshot without subscribers")
		}
		sub := f.subscribe("a", 1, 2)
		f.ticks(1)
		if got := events(data(f.take(sub))); got != "snapshot snapshot" {
			t.Fatalf("frames=%q", got)
		}
		builds := f.source.builds.Load()
		f.ticks(5)
		if f.source.builds.Load() != builds || len(data(f.take(sub))) != 0 {
			t.Fatal("rebuilt or resent unchanged sites")
		}
		f.source.view(2, 1, 1)
		f.source.view(3, 1, 1)
		f.ticks(1)
		if last := *f.source.last.Load(); f.source.builds.Load() != builds+1 || !slices.Equal(last, []int32{2}) {
			t.Fatalf("built sites %v, want only the changed and watched site 2", last)
		}
		got := data(f.take(sub))
		if events(got) != "event delta" || got[0].data["site_id"] != 2.0 {
			t.Fatalf("frames=%v", got)
		}
	})
}

func TestHubSendsFullSnapshotAsLiveCountsDecay(t *testing.T) {
	inBubble(t, HubOptions{}, func(f *fixture) {
		f.source.view(1, 1, 1)
		sub := f.subscribe("a", 1)
		f.ticks(1)
		if got := f.take(sub); got[0].data["active_visitors"] != 1.0 {
			t.Fatalf("snapshot=%v", got[0].data)
		}
		var snapshots []parsedFrame
		for range 6 * 60 {
			f.ticks(1)
			for _, frame := range data(f.take(sub)) {
				if frame.event != frameSnapshot {
					t.Fatalf("idle site sent %s", frame.event)
				}
				snapshots = append(snapshots, frame)
			}
		}
		if len(snapshots) != 12 {
			t.Fatalf("%d snapshots in six minutes, want one every 30 s", len(snapshots))
		}
		last := snapshots[len(snapshots)-1].data
		if last["active_visitors"] != 0.0 || last["visitors_last_30m"] != 1.0 {
			t.Fatalf("last snapshot=%v, want the visitor out of the live window only", last)
		}
	})
}

func TestSlowSubscriberDropsToLatestSnapshot(t *testing.T) {
	inBubble(t, HubOptions{}, func(f *fixture) {
		slow, fast := f.subscribe("slow", 1), f.subscribe("fast", 1)
		f.ticks(1)
		f.take(slow)
		f.take(fast)
		dropped := health.RealtimeFramesDropped.Load()
		sent := 0
		for i := range 12 {
			f.source.view(1, int64(i+1), 1)
			f.ticks(1)
			f.hub.mu.Lock()
			queued := len(slow.queue)
			f.hub.mu.Unlock()
			if queued > slow.limit {
				t.Fatalf("queue grew to %d, limit %d", queued, slow.limit)
			}
			sent += len(data(f.take(fast)))
		}
		if sent != 24 {
			t.Fatalf("fast subscriber got %d frames, want 24: the slow one held it up", sent)
		}
		got := f.take(slow)
		if events(got) != "snapshot" || got[0].data["active_visitors"] != 12.0 {
			t.Fatalf("slow subscriber got %q, want only the latest snapshot", events(got))
		}
		// 24 updates plus the heartbeat were queued or skipped; none was delivered.
		if got := health.RealtimeFramesDropped.Load() - dropped; got < 24 {
			t.Fatalf("%d drops counted, want at least 24", got)
		}
		f.source.view(1, 13, 1)
		f.ticks(1)
		if got := events(data(f.take(slow))); got != "event delta" {
			t.Fatalf("after catching up got %q", got)
		}
	})
}

func TestHubHeartbeats(t *testing.T) {
	inBubble(t, HubOptions{}, func(f *fixture) {
		sub := f.subscribe("a", 1)
		beats := 0
		for range 60 {
			f.ticks(1)
			for _, frame := range f.take(sub) {
				if frame.event == frameHeartbeat {
					beats++
				}
			}
		}
		if beats != 4 {
			t.Fatalf("%d heartbeats in a minute, want 4", beats)
		}
	})
}

func TestNextWithholdsFramesUntilRecheck(t *testing.T) {
	inBubble(t, HubOptions{}, func(f *fixture) {
		sub := f.subscribe("a", 1)
		opened := time.Now()
		for {
			f.source.view(1, 1, 1)
			_, recheck, err := sub.Next(f.t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if !recheck {
				continue
			}
			if waited := time.Since(opened); waited > RecheckInterval+TickInterval || waited < RecheckInterval/2 {
				t.Fatalf("re-check after %s", waited)
			}
			break
		}
		// The next one is due an interval later, not at once.
		if frames, recheck, _ := sub.take(); recheck {
			t.Fatalf("second re-check at once; frames=%d", len(frames))
		}
		f.source.view(1, 2, 1)
		f.ticks(int(RecheckInterval/TickInterval) + 1)
		if frames, recheck, _ := sub.take(); !recheck || len(frames) != 0 {
			t.Fatalf("recheck=%t with %d frames, want a re-check and no frames", recheck, len(frames))
		}
	})
}

func TestSubscriberLimitsAndCleanup(t *testing.T) {
	inBubble(t, HubOptions{MaxStreams: 3, MaxStreamsPerOwner: 2}, func(f *fixture) {
		first := f.subscribe("a", 1, 2)
		f.subscribe("a", 1)
		if _, err := f.hub.Subscribe("a", 0, []int32{1}); !errors.Is(err, ErrOwnerLimit) {
			t.Fatalf("third stream of one user: %v", err)
		}
		f.subscribe("b", 1)
		if _, err := f.hub.Subscribe("c", 0, []int32{1}); !errors.Is(err, ErrInstanceLimit) {
			t.Fatalf("fourth stream: %v", err)
		}
		if health.RealtimeStreamsOpen.Load() != 3 {
			t.Fatalf("open streams=%v", health.RealtimeStreamsOpen.Load())
		}
		first.Close()
		first.Close()
		if health.RealtimeStreamsOpen.Load() != 2 {
			t.Fatalf("open streams=%v after close", health.RealtimeStreamsOpen.Load())
		}
		if _, _, err := first.Next(f.t.Context()); !errors.Is(err, ErrClosed) {
			t.Fatalf("closed subscriber: %v", err)
		}
		f.ticks(1)
		if last := *f.source.last.Load(); !slices.Equal(last, []int32{1}) {
			t.Fatalf("still building %v after the only watcher of site 2 left", last)
		}
		f.subscribe("a", 1).Close()
	})
}

func TestOneOrganizationGetsAtMostHalfTheStreams(t *testing.T) {
	for _, test := range []struct{ limit, share int }{{1, 1}, {5, 3}, {6, 3}} {
		inBubble(t, HubOptions{MaxStreams: test.limit}, func(f *fixture) {
			var open []*Subscriber
			for i := range test.share {
				sub, err := f.hub.Subscribe(fmt.Sprint(i), 1, []int32{1})
				if err != nil {
					f.t.Fatalf("limit %d, stream %d: %v", test.limit, i+1, err)
				}
				open = append(open, sub)
			}
			if test.limit == test.share {
				return
			}
			if _, err := f.hub.Subscribe("new", 1, []int32{1}); !errors.Is(err, ErrOrgLimit) {
				f.t.Fatalf("limit %d, stream %d of one organization: %v", test.limit, test.share+1, err)
			}
			other, err := f.hub.Subscribe("other", 2, []int32{2})
			if err != nil {
				f.t.Fatalf("other organization: %v", err)
			}
			other.Close()
			open[0].Close()
			if _, err := f.hub.Subscribe("new", 1, []int32{1}); err != nil {
				f.t.Fatalf("after closing one: %v", err)
			}
		})
	}
}

func TestNextReturnsWhenClientDisconnects(t *testing.T) {
	inBubble(t, HubOptions{}, func(f *fixture) {
		sub := f.subscribe("a", 1)
		f.ticks(1)
		f.take(sub)
		ctx, cancel := context.WithCancel(f.t.Context())
		time.AfterFunc(100*time.Millisecond, cancel)
		if _, _, err := sub.Next(ctx); !errors.Is(err, context.Canceled) {
			t.Fatalf("err=%v", err)
		}
	})
}

func TestCloseEndsStreamsAndGoroutines(t *testing.T) {
	inBubble(t, HubOptions{Minutes: blockingMinutes{}}, func(f *fixture) {
		done := make(chan error, 3)
		for i := range 3 {
			sub := f.subscribe(fmt.Sprint(i), 1)
			go func() {
				defer sub.Close()
				for {
					if _, _, err := sub.Next(context.Background()); err != nil {
						done <- err
						return
					}
				}
			}()
		}
		f.ticks(2) // The background minutes query is now blocked.
		f.hub.Close()
		for range 3 {
			if err := <-done; !errors.Is(err, ErrClosed) {
				t.Fatalf("err=%v", err)
			}
		}
		if _, err := f.hub.Subscribe("a", 0, []int32{1}); !errors.Is(err, ErrClosed) {
			t.Fatalf("subscribe after close: %v", err)
		}
	})
}

type blockingMinutes struct{}

func (blockingMinutes) Minutes(ctx context.Context, _ int32, _, _ time.Time) ([]session.MinuteVisitors, error) {
	<-ctx.Done()
	return nil, ctx.Err()
}

type fixedMinutes struct{ calls atomic.Int64 }

func (m *fixedMinutes) Minutes(_ context.Context, _ int32, from, _ time.Time) ([]session.MinuteVisitors, error) {
	m.calls.Add(1)
	return []session.MinuteVisitors{{Minute: from.Add(5 * time.Minute), Visitors: 42}}, nil
}

func TestHubMergesDurableMinutesInTheBackground(t *testing.T) {
	stored := &fixedMinutes{}
	inBubble(t, HubOptions{Minutes: stored}, func(f *fixture) {
		sub := f.subscribe("a", 1)
		f.ticks(2)
		got := data(f.take(sub))
		// Whether the first snapshot already has the stored minute depends on timing.
		last := got[len(got)-1].data["visitors_per_minute"].([]any)
		found := slices.ContainsFunc(last, func(minute any) bool { return minute.(map[string]any)["visitors"] == 42.0 })
		if !found {
			t.Fatalf("stored minute missing from %v", last)
		}
		for i := range 20 {
			f.source.view(1, int64(i+1), 1)
			f.ticks(1)
			f.take(sub)
		}
		if calls := stored.calls.Load(); calls != 1 {
			t.Fatalf("%d minute queries in 22 s, want 1", calls)
		}
	})
}

func TestFramesCarryOnlyWhatTheRealtimeAPIHas(t *testing.T) {
	allowed := []string{"v", "site_id", "at", "active_visitors", "visitors_last_30m", "pageviews_last_30m", "top_pages", "countries",
		"visitors_per_minute", "recent_activity", "items", "skipped", "page", "visitors", "country_code", "minute", "kind", "seconds_ago",
		"top_entry_pages", "top_sources", "regions", "cities", "devices", "browsers", "operating_systems", "events", "source", "label", "name", "count",
		"event_name", "city", "device", "browser", "timestamp"}
	var walk func(value any)
	walk = func(value any) {
		switch value := value.(type) {
		case map[string]any:
			for key, child := range value {
				if !slices.Contains(allowed, key) {
					t.Errorf("frame has unexpected field %q", key)
				}
				walk(child)
			}
		case []any:
			for _, child := range value {
				walk(child)
			}
		}
	}
	inBubble(t, HubOptions{}, func(f *fixture) {
		f.source.view(1, 987654321, 1)
		sub := f.subscribe("a", 1)
		f.ticks(1)
		frames := f.take(sub)
		f.source.view(1, 987654322, 2)
		f.ticks(1)
		frames = append(frames, f.take(sub)...)
		for _, frame := range frames {
			walk(frame.data)
			if text := fmt.Sprint(frame.data); strings.Contains(text, "98765432") {
				t.Errorf("frame contains a visitor ID: %s", text)
			}
		}
	})
}

// The lists that change with nearly every event come at most every five seconds, and the last
// change is not lost when nothing follows it.
func TestHubSendsDetailsLessOften(t *testing.T) {
	inBubble(t, HubOptions{}, func(f *fixture) {
		f.source.view(1, 1, 1)
		sub := f.subscribe("a", 1)
		f.ticks(1)
		has := func(frame parsedFrame) bool { return frame.data["top_entry_pages"] != nil }
		if got := data(f.take(sub)); len(got) != 1 || !has(got[0]) || len(got[0].data["events"].([]any)) != 0 {
			t.Fatalf("frames=%v, want a snapshot with every list", got)
		}
		var sent []int
		for second := 1; second <= 12; second++ {
			f.source.view(1, int64(second+1), int32(second+1))
			f.ticks(1)
			for _, frame := range data(f.take(sub)) {
				if has(frame) {
					sent = append(sent, second)
				}
			}
		}
		if !slices.Equal(sent, []int{5, 10}) {
			t.Fatalf("lists came after seconds %v, want 5 and 10", sent)
		}
		f.ticks(2)
		if got := data(f.take(sub)); len(got) != 0 {
			t.Fatalf("frames=%v before the lists are due", got)
		}
		f.ticks(1)
		got := data(f.take(sub))
		// Ten pages are already in the other lists, so only the devices differ.
		if len(got) != 1 || got[0].event != frameDelta || got[0].data["devices"] == nil || has(got[0]) || got[0].data["top_pages"] != nil {
			t.Fatalf("frames=%v, want the changed list alone", got)
		}
		builds := f.source.builds.Load()
		f.ticks(8)
		if f.source.builds.Load() != builds {
			t.Error("a site was built again although nothing changed")
		}
		// After a pause the first event has them at once.
		f.source.view(1, 100, 100)
		f.ticks(1)
		if got := data(f.take(sub)); len(got) != 2 || got[1].data["devices"] == nil {
			t.Fatalf("frames=%v, want an event and a delta with the lists", got)
		}
	})
}

// A visitor's clock that is ahead must not hold the top of a feed that is sorted by time.
func TestFeedTimesAreNotAhead(t *testing.T) {
	inBubble(t, HubOptions{}, func(f *fixture) {
		sub := f.subscribe("a", 1)
		f.ticks(1)
		f.take(sub)
		now := time.Now()
		f.source.RecordActivity(session.Activity{SiteID: 1, Timestamp: now.Add(3 * time.Minute), ReceivedAt: now, VisitorID: 1, PathID: 1})
		f.ticks(1)
		item := data(f.take(sub))[0].data["items"].([]any)[0].(map[string]any)
		if got := item["timestamp"]; got != now.UTC().Format(time.RFC3339Nano) {
			t.Errorf("timestamp=%v, want %v", got, now.UTC())
		}
	})
}

func TestCountsOnlyStreamHidesPathsAndCountries(t *testing.T) {
	inBubble(t, HubOptions{CountsOnly: true, Minutes: blockingMinutes{}}, func(f *fixture) {
		f.source.view(1, 1, 1)
		sub := f.subscribe("a", 1)
		f.ticks(1)
		frames := data(f.take(sub))
		f.source.view(1, 2, 2)
		f.ticks(1)
		frames = append(frames, data(f.take(sub))...)
		if events(frames) != "snapshot delta" {
			t.Fatalf("frames=%q", events(frames))
		}
		for _, frame := range frames {
			if len(frame.data) != 5 || frame.data["active_visitors"] == nil || frame.data["visitors_last_30m"] == nil {
				t.Errorf("%s=%v, want only the two counts", frame.event, frame.data)
			}
		}
	})
}

func TestStreamNumbersMatchTheRealtimeAPI(t *testing.T) {
	inBubble(t, HubOptions{}, func(f *fixture) {
		for i := range 200 {
			f.source.view(1, int64(i%37+1), int32(i%13+1))
			time.Sleep(7 * time.Second)
		}
		sub := f.subscribe("a", 1)
		time.Sleep(TickInterval)
		synctest.Wait()
		frames, _, _ := sub.take()
		got := parse(t, frames)[0].data
		at, err := time.Parse(time.RFC3339Nano, got["at"].(string))
		if err != nil {
			t.Fatal(err)
		}
		want := RichSnapshot(f.source.Memory, 1, at)
		if got["active_visitors"] != float64(want.ActiveVisitors) || got["visitors_last_30m"] != float64(want.VisitorsLast30m) || got["pageviews_last_30m"] != float64(want.Pageviews) {
			t.Fatalf("counts=%v, want %+v", got, want)
		}
		if pages := got["top_pages"].([]any); len(pages) != len(want.Pages) || pages[0].(map[string]any)["page"] != fmt.Sprintf("/page-%d", want.Pages[0].ID) {
			t.Fatalf("pages=%v, want %v", pages, want.Pages)
		}
	})
}
