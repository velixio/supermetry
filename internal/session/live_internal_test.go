package session

import (
	"math/rand/v2"
	"reflect"
	"slices"
	"strconv"
	"testing"
	"time"
)

const testLiveWindow = 5 * time.Minute

func TestLiveSnapshotsMatchRealtimeSnapshot(t *testing.T) {
	now := time.Date(2026, 12, 22, 12, 34, 56, 0, time.UTC)
	memory := NewMemory(4, nil)
	random := rand.New(rand.NewPCG(1, 2))
	other := rand.New(rand.NewPCG(3, 4)) // leaves the sequence of the rest as it is
	countries := []string{"US", "DE", "FR", ""}
	for range 4000 {
		// Up to 40 minutes old and a little into the future, on both window edges.
		at := now.Add(time.Minute - time.Duration(random.IntN(41*60))*time.Second)
		hit := Hit{SiteID: int32(1 + random.IntN(3)), TS: at, VisitorID: int64(1 + random.IntN(400)), Kind: int16(random.IntN(2)), PathID: int32(1 + random.IntN(15)), Country: countries[random.IntN(4)],
			Region: int32(other.IntN(14)), City: int32(other.IntN(14)), Device: int16(other.IntN(4)), Browser: int32(other.IntN(12)), OS: int32(other.IntN(5)), Source: int32(other.IntN(13))}
		result := memory.Touch(hit)
		memory.RecordActivity(Activity{SiteID: hit.SiteID, Timestamp: at, VisitorID: result.VisitorID, Kind: hit.Kind, PathID: hit.PathID, NameID: int32(1 + other.IntN(12)), Country: hit.Country,
			CityID: hit.City, Device: hit.Device, BrowserID: hit.Browser, SourceID: hit.Source})
	}
	if live := memory.LiveSnapshots([]LiveQuery{{SiteID: 1}}, testLiveWindow, now); live[0].Details != nil {
		t.Error("details that nobody asked for")
	}
	live := memory.LiveSnapshots([]LiveQuery{{SiteID: 1, Details: true}, {SiteID: 2, Details: true}, {SiteID: 3, Details: true}, {SiteID: 4, Details: true}}, testLiveWindow, now)
	for i, got := range live {
		siteID := int32(i + 1)
		want := memory.RealtimeSnapshot(siteID, now)
		if got.SiteID != siteID || got.Pageviews != want.Pageviews {
			t.Errorf("site %d: pageviews=%d, want %d", siteID, got.Pageviews, want.Pageviews)
		}
		if active := memory.ActiveVisitorsSince(siteID, now.Add(-testLiveWindow), now); got.ActiveVisitors != active {
			t.Errorf("site %d: active=%d, want %d", siteID, got.ActiveVisitors, active)
		}
		if window := memory.ActiveVisitorsSince(siteID, now.Add(-IdleTimeout), now); got.VisitorsLast30m != window {
			t.Errorf("site %d: last 30m=%d, want %d", siteID, got.VisitorsLast30m, window)
		}
		// The stream lists activity ahead of now as soon as it arrives; the API
		// waits for its time. Everything else must be the same.
		var ahead, past []RecentActivity
		for _, entry := range got.Recent {
			if !entry.Timestamp.After(now) {
				past = append(past, entry)
				continue
			}
			ahead = append(ahead, entry)
			if got.DueAt.Before(now) || got.DueAt.After(entry.Timestamp) {
				t.Errorf("site %d: due at %v, but an entry is stamped %v", siteID, got.DueAt, entry.Timestamp)
			}
		}
		got.Recent = past
		if siteID < 4 && len(ahead) == 0 {
			t.Errorf("site %d: no entry ahead of now", siteID)
		}
		want.RecentActivity = want.RecentActivity[:min(len(want.RecentActivity), recentActivityLimit-len(ahead))]
		if want.Events == nil { // a site without any activity
			want.Events = []ActiveEvent{}
		}
		for name, pair := range map[string][2]any{
			"pages": {got.Pages, want.Pages}, "countries": {got.Countries, want.Countries},
			"minutes": {got.VisitorsPerMinute, want.VisitorsPerMinute}, "recent": {got.Recent, want.RecentActivity},
			"details": {*got.Details, LiveDetails{want.EntryPages, want.Sources, want.Regions, want.Cities, want.Devices, want.Browsers, want.OperatingSystems, want.Events}},
		} {
			if !reflect.DeepEqual(pair[0], pair[1]) {
				t.Errorf("site %d: %s=%v, want %v", siteID, name, pair[0], pair[1])
			}
		}
	}
	if live[0].ActiveVisitors == 0 || live[0].VisitorsLast30m <= live[0].ActiveVisitors || len(live[0].Pages) != realtimeTopLimit {
		t.Fatalf("fixture does not exercise the windows: %+v", live[0])
	}
}

func TestLiveSnapshotReturnsOnlyNewActivity(t *testing.T) {
	now := time.Date(2026, 12, 22, 12, 0, 30, 0, time.UTC)
	memory := NewMemory(2, nil)
	record := func(count int, path int32) {
		for range count {
			memory.RecordActivity(Activity{SiteID: 1, Timestamp: now, VisitorID: 1, PathID: path})
		}
	}
	take := func(after uint64) LiveSnapshot {
		return memory.LiveSnapshots([]LiveQuery{{SiteID: 1, After: after}}, testLiveWindow, now)[0]
	}
	if memory.ActivitySequence(1) != 0 {
		t.Fatal("an unknown site has a sequence")
	}
	record(2, 1)
	first := take(0)
	if first.Sequence == 0 || first.Sequence != memory.ActivitySequence(1) || len(first.New) != 2 {
		t.Fatalf("first=%+v", first)
	}
	if again := take(first.Sequence); again.Sequence != first.Sequence || len(again.New) != 0 || again.Missed != 0 {
		t.Fatalf("unchanged site reported new=%d missed=%d", len(again.New), again.Missed)
	}
	record(3, 2)
	second := take(first.Sequence)
	if len(second.New) != 3 || second.New[0].PathID != 2 || second.Missed != 0 {
		t.Fatalf("second=%+v", second)
	}
	record(activityFeedLimit+20, 3)
	third := take(second.Sequence)
	if len(third.New) != recentActivityLimit || third.Missed != activityFeedLimit+20-recentActivityLimit {
		t.Fatalf("new=%d missed=%d", len(third.New), third.Missed)
	}
}

func TestActivitySequenceNeverRepeatsAfterPrune(t *testing.T) {
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	memory := NewMemory(2, nil)
	memory.RecordActivity(Activity{SiteID: 1, Timestamp: now, VisitorID: 1, PathID: 1})
	before := memory.ActivitySequence(1)
	later := now.Add(time.Hour)
	memory.Expire(later)
	memory.RecordActivity(Activity{SiteID: 1, Timestamp: later, VisitorID: 1, PathID: 2})
	if after := memory.ActivitySequence(1); after == before || after == 0 {
		t.Fatalf("sequence=%d after pruning, was %d", after, before)
	}
	snapshot := memory.LiveSnapshots([]LiveQuery{{SiteID: 1, After: before}}, testLiveWindow, later)[0]
	if len(snapshot.New) != 1 || snapshot.New[0].PathID != 2 || snapshot.Missed != 0 {
		t.Fatalf("snapshot=%+v", snapshot)
	}
}

func TestLiveSnapshotCountsEverythingWhenAnIdleSiteWakes(t *testing.T) {
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	for _, idle := range []string{"never active", "pruned"} {
		memory := NewMemory(2, nil)
		at := now
		if idle == "pruned" {
			memory.RecordActivity(Activity{SiteID: 1, Timestamp: at, VisitorID: 1, PathID: 1})
			at = now.Add(time.Hour)
		}
		before := memory.ActivitySequence(1)
		memory.Expire(at)
		for range 250 {
			memory.RecordActivity(Activity{SiteID: 1, Timestamp: at, VisitorID: 1, PathID: 1})
		}
		live := memory.LiveSnapshots([]LiveQuery{{SiteID: 1, After: before}}, testLiveWindow, at)[0]
		if len(live.New) != recentActivityLimit || len(live.New)+live.Missed != 250 {
			t.Errorf("%s: new=%d missed=%d, want 250 in total", idle, len(live.New), live.Missed)
		}
	}
}

func TestLiveSnapshotFastClocksDoNotHoldTheFeed(t *testing.T) {
	start := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	memory := NewMemory(2, nil)
	record := func(received time.Time, ahead time.Duration, path int32) {
		memory.RecordActivity(Activity{SiteID: 1, Timestamp: received.Add(ahead), ReceivedAt: received, VisitorID: 1, PathID: path})
	}
	paths := func(now time.Time) (got []int32) {
		for _, entry := range memory.LiveSnapshots([]LiveQuery{{SiteID: 1}}, testLiveWindow, now)[0].Recent {
			got = append(got, entry.PathID)
		}
		return got
	}
	// 50 visitors 5 min ahead, one 2 min ahead, then 40 with a correct clock.
	for range recentActivityLimit {
		record(start, 5*time.Minute, 9)
	}
	record(start.Add(time.Second), 2*time.Minute, 8)
	want := []int32{8, 9, 9, 9, 9, 9, 9, 9, 9, 9}
	for i := range 40 {
		record(start.Add(time.Duration(2+i)*time.Second), 0, 1)
		want = append([]int32{1}, want...)
	}
	// Before, between and after the times the fast clocks claimed.
	for _, after := range []time.Duration{42, 100, 125, 200, 301} {
		if got := paths(start.Add(after * time.Second)); !slices.Equal(got, want) {
			t.Errorf("+%d s: feed=%v, want the 40 later visitors first", after, got)
		}
	}
	// A fast clock right now is on top, also when a late report follows it.
	now := start.Add(time.Minute)
	record(now, time.Minute, 4)
	record(now, -10*time.Minute, 5)
	if got := paths(now); got[0] != 4 || got[1] != 1 {
		t.Errorf("feed starts with %v, want the latest arrival 4", got[:3])
	}
}

// BenchmarkLiveSnapshots measures one stream tick over 50 busy sites.
func BenchmarkLiveSnapshots(b *testing.B) {
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	for _, sessions := range []int{10_000, 100_000} {
		b.Run(strconv.Itoa(sessions)+"_sessions", func(b *testing.B) {
			memory := NewMemory(16, nil)
			for i := range sessions {
				at := now.Add(-time.Duration(i%1700) * time.Second)
				hit := Hit{SiteID: int32(i%50 + 1), TS: at, VisitorID: int64(i + 1), PathID: int32(i%200 + 1), Country: "US"}
				memory.Touch(hit)
				memory.RecordActivity(Activity{SiteID: hit.SiteID, Timestamp: at, VisitorID: hit.VisitorID, PathID: hit.PathID, Country: "US"})
			}
			queries := make([]LiveQuery, 50)
			for i := range queries {
				queries[i].SiteID = int32(i + 1)
			}
			b.ReportAllocs()
			for b.Loop() {
				memory.LiveSnapshots(queries, testLiveWindow, now)
			}
		})
	}
}

func TestDetailsNameTheRightLists(t *testing.T) {
	now := time.Date(2026, 12, 22, 12, 34, 56, 0, time.UTC)
	memory := NewMemory(1, nil)
	memory.Touch(Hit{SiteID: 1, TS: now, VisitorID: 1, PathID: 2, Country: "DE", Source: 3, Region: 4, City: 5, Device: 1, Browser: 6, OS: 7})
	memory.RecordActivity(Activity{SiteID: 1, Timestamp: now, VisitorID: 1, Kind: 1, PathID: 2, NameID: 8})
	one := func(id int32) []ActiveValue { return []ActiveValue{{id, 1}} }
	place := func(id int32) []ActiveLocation { return []ActiveLocation{{id, "DE", 1}} }
	want := LiveDetails{
		EntryPages: one(2), Sources: one(3), Regions: place(4), Cities: place(5),
		Devices: one(1), Browsers: one(6), OperatingSystems: one(7), Events: []ActiveEvent{{8, 1}},
	}
	if got := memory.LiveSnapshots([]LiveQuery{{SiteID: 1, Details: true}}, testLiveWindow, now)[0].Details; !reflect.DeepEqual(*got, want) {
		t.Errorf("details=%+v, want %+v", *got, want)
	}
}
