package session

import (
	"slices"
	"time"
)

// LiveQuery asks for one site's live view. After is the Sequence of the
// previous view, or zero for the first one.
type LiveQuery struct {
	SiteID int32
	After  uint64
	// Details asks for LiveSnapshot.Details.
	Details bool
}

// LiveDetails are the breakdowns that a stream sends less often than the rest.
type LiveDetails struct {
	EntryPages       []ActiveValue
	Sources          []ActiveValue
	Regions          []ActiveLocation
	Cities           []ActiveLocation
	Devices          []ActiveValue
	Browsers         []ActiveValue
	OperatingSystems []ActiveValue
	Events           []ActiveEvent
}

// LiveSnapshot is the part of RealtimeSnapshot that the realtime stream
// publishes, plus the feed entries recorded since LiveQuery.After. Its numbers
// follow the same definitions as the realtime API.
type LiveSnapshot struct {
	SiteID            int32
	Sequence          uint64
	ActiveVisitors    int
	VisitorsLast30m   int
	Pageviews         int
	Pages             []ActiveValue
	Countries         []ActiveCountry
	VisitorsPerMinute []MinuteVisitors
	Details           *LiveDetails // nil unless LiveQuery asked for them
	// Recent is the feed of the last 30 minutes, New the part of it recorded
	// since After; both newest first. A visitor's clock can be fast, so an entry
	// can be stamped later than now. The realtime API hides it until then. Here
	// it is listed at once, placed by the time the server received it, while the
	// numbers above count it only from its own time on.
	Recent []RecentActivity
	New    []RecentActivity
	// Missed counts the activity recorded since After that New lacks: too old,
	// beyond the size limit, or already gone from the feed.
	Missed int
	// DueAt is when activity starts or stops counting, so the caller
	// must ask again then even if Sequence stays the same. Zero means never.
	DueAt time.Time
}

// dueAt keeps the earliest time.
func (s *LiveSnapshot) dueAt(at time.Time) {
	if s.DueAt.IsZero() || at.Before(s.DueAt) {
		s.DueAt = at
	}
}

// LiveSource feeds the realtime stream from process memory.
type LiveSource interface {
	// ActivitySequence returns a value that differs whenever the site recorded
	// activity in between, or zero when it has none. It takes no site lock.
	ActivitySequence(siteID int32) uint64
	// LiveSnapshots answers all queries with a single pass over the sessions.
	LiveSnapshots(queries []LiveQuery, liveWindow time.Duration, now time.Time) []LiveSnapshot
}

var _ LiveSource = (*Memory)(nil)

// anyTime is later than every activity; intake allows a few minutes ahead.
var anyTime = time.Unix(1<<40, 0)

// ActivitySequence implements LiveSource.
func (m *Memory) ActivitySequence(siteID int32) uint64 {
	site := m.activity.site(siteID, false)
	if site == nil {
		return 0
	}
	return site.seq.Load()
}

// LiveSnapshots implements LiveSource. Activity is read before the sessions:
// intake updates the session first, so everything that Sequence covers is also
// in the rankings, and anything later changes the sequence again.
func (m *Memory) LiveSnapshots(queries []LiveQuery, liveWindow time.Duration, now time.Time) []LiveSnapshot {
	if len(queries) == 0 {
		return nil
	}
	type counts struct {
		pages     map[int32]int
		countries map[uint16]int
		details   *detailCounts
		events    map[int32]int
	}
	result := make([]LiveSnapshot, len(queries))
	rankings := make([]counts, len(queries))
	index := make(map[int32]int, len(queries))
	seen := make(map[int64]bool)
	for i, query := range queries {
		rankings[i] = counts{pages: make(map[int32]int), countries: make(map[uint16]int)}
		if query.Details {
			rankings[i].details, rankings[i].events = newDetailCounts(), make(map[int32]int)
		}
		result[i] = m.liveActivity(query, liveWindow, now, seen, rankings[i].events)
		index[query.SiteID] = i
	}
	sinceNS, nowNS := now.Add(-IdleTimeout).UnixNano(), now.UnixNano()
	for i := range m.shards {
		sh := &m.shards[i]
		sh.mu.Lock()
		for _, s := range sh.sessions {
			at, wanted := index[s.siteID]
			if !wanted || s.lastNS < sinceNS {
				continue
			}
			if s.lastNS > nowNS {
				result[at].dueAt(time.Unix(0, s.lastNS))
				continue
			}
			incrementID(rankings[at].pages, s.exit)
			if s.country != 0 {
				rankings[at].countries[s.country]++
			}
			if details := rankings[at].details; details != nil {
				details.add(s)
			}
		}
		sh.mu.Unlock()
	}
	for i := range result {
		result[i].Pages = rankActiveValuesLimit(rankings[i].pages, realtimeTopLimit)
		countries := make(map[string]int, len(rankings[i].countries))
		for code, visitors := range rankings[i].countries {
			countries[decodeCountry(code)] += visitors
		}
		result[i].Countries = rankCountries(countries)
		if rankings[i].details != nil {
			result[i].Details = m.rankDetails(result[i].SiteID, rankings[i].details)
			result[i].Details.Events = rankEvents(rankings[i].events)
		}
	}
	return result
}

// liveActivity reads one site's minute ring and feed. It locks the site once
// per minute bucket rather than for the whole read, so intake for a busy site
// never waits for the full 30-minute count. seen is scratch space, and events
// gets the custom events by name unless it is nil.
func (m *Memory) liveActivity(query LiveQuery, liveWindow time.Duration, now time.Time, seen map[int64]bool, events map[int32]int) LiveSnapshot {
	current := now.UTC().Truncate(time.Minute)
	first := current.Add(-(realtimeMinutes - 1) * time.Minute)
	result := LiveSnapshot{SiteID: query.SiteID, VisitorsPerMinute: make([]MinuteVisitors, realtimeMinutes)}
	for i := range result.VisitorsPerMinute {
		result.VisitorsPerMinute[i].Minute = first.Add(time.Duration(i) * time.Minute)
	}
	site := m.activity.site(query.SiteID, false)
	if site == nil {
		return result
	}
	windowStart := now.Add(-IdleTimeout)

	site.mu.Lock()
	result.Sequence = site.seq.Load()
	// The low half of a sequence counts the activity since the site was created,
	// so a site created after After has everything it counted to report.
	since := int(uint32(result.Sequence))
	if query.After>>32 == result.Sequence>>32 {
		since = int(result.Sequence - query.After)
	}
	added := min(since, site.length)
	result.Missed = since - added
	result.Recent = site.recentLocked(site.length, windowStart, anyTime)
	result.New = site.recentLocked(added, windowStart, anyTime)
	site.mu.Unlock()
	result.Recent = newestLiveActivity(result.Recent)
	result.New = newestLiveActivity(result.New)
	result.Missed += added - len(result.New)

	windowNS, liveNS, nowNS := windowStart.UnixNano(), now.Add(-liveWindow).UnixNano(), now.UnixNano()
	oldest := windowStart.UTC().Truncate(time.Minute).Unix()
	clear(seen)
	for i := range site.minutes {
		site.mu.Lock()
		bucket := &site.minutes[i]
		if bucket.minute < oldest || bucket.minute > current.Unix() {
			if bucket.minute > current.Unix() {
				result.dueAt(time.Unix(bucket.minute, 0))
			}
			site.mu.Unlock()
			continue
		}
		if at := int((bucket.minute - first.Unix()) / 60); bucket.minute >= first.Unix() {
			result.VisitorsPerMinute[at].Visitors = len(bucket.visitors)
			result.Pageviews += bucket.pageviews
			if events != nil {
				for name, count := range bucket.events {
					events[name] += count
				}
			}
		}
		for visitorID, span := range bucket.visitors {
			if span.firstNS > nowNS {
				result.dueAt(time.Unix(0, span.firstNS))
				continue
			}
			if span.lastNS < windowNS {
				continue
			}
			result.dueAt(time.Unix(0, span.lastNS+int64(IdleTimeout)+1))
			live := span.lastNS >= liveNS
			if live && !seen[visitorID] {
				result.ActiveVisitors++
				seen[visitorID] = true
			} else if _, known := seen[visitorID]; !known {
				seen[visitorID] = false
			}
		}
		site.mu.Unlock()
	}
	result.VisitorsLast30m = len(seen)
	return result
}

// newestLiveActivity orders entries like newestActivity, but by the earlier of
// receipt and timestamp, so a fast clock cannot hold the top of the feed.
func newestLiveActivity(entries []RecentActivity) []RecentActivity {
	slices.SortStableFunc(entries, func(a, b RecentActivity) int { return b.placedAt.Compare(a.placedAt) })
	return entries[:min(len(entries), recentActivityLimit)]
}
