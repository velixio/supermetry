package session

import "time"

// LiveQuery asks for one site's live view. After is the Sequence of the
// previous view, or zero for the first one.
type LiveQuery struct {
	SiteID int32
	After  uint64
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
	// Recent and New are ordered newest first.
	Recent []RecentActivity
	New    []RecentActivity
	// Missed counts entries recorded since After that had already left the feed.
	Missed int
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
	}
	result := make([]LiveSnapshot, len(queries))
	rankings := make([]counts, len(queries))
	index := make(map[int32]int, len(queries))
	seen := make(map[int64]bool)
	for i, query := range queries {
		result[i] = m.liveActivity(query, liveWindow, now, seen)
		rankings[i] = counts{pages: make(map[int32]int), countries: make(map[uint16]int)}
		index[query.SiteID] = i
	}
	sinceNS, nowNS := now.Add(-IdleTimeout).UnixNano(), now.UnixNano()
	for i := range m.shards {
		sh := &m.shards[i]
		sh.mu.Lock()
		for _, s := range sh.sessions {
			at, wanted := index[s.siteID]
			if !wanted || s.lastNS < sinceNS || s.lastNS > nowNS {
				continue
			}
			incrementID(rankings[at].pages, s.exit)
			if s.country != 0 {
				rankings[at].countries[s.country]++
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
	}
	return result
}

// liveActivity reads one site's minute ring and feed. It locks the site once
// per minute bucket rather than for the whole read, so intake for a busy site
// never waits for the full 30-minute count. seen is scratch space.
func (m *Memory) liveActivity(query LiveQuery, liveWindow time.Duration, now time.Time, seen map[int64]bool) LiveSnapshot {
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
	added := site.length
	if query.After>>32 == result.Sequence>>32 {
		since := int(result.Sequence - query.After)
		added = min(since, site.length)
		result.Missed = since - added
	}
	result.Recent = site.recentLocked(site.length, windowStart, now)
	result.New = site.recentLocked(added, windowStart, now)
	site.mu.Unlock()
	result.Recent = newestActivity(result.Recent)
	kept := len(result.New)
	result.New = newestActivity(result.New)
	result.Missed += kept - len(result.New)

	windowNS, liveNS, nowNS := windowStart.UnixNano(), now.Add(-liveWindow).UnixNano(), now.UnixNano()
	oldest := windowStart.UTC().Truncate(time.Minute).Unix()
	clear(seen)
	for i := range site.minutes {
		site.mu.Lock()
		bucket := &site.minutes[i]
		if bucket.minute < oldest || bucket.minute > current.Unix() {
			site.mu.Unlock()
			continue
		}
		if at := int((bucket.minute - first.Unix()) / 60); bucket.minute >= first.Unix() {
			result.VisitorsPerMinute[at].Visitors = len(bucket.visitors)
			result.Pageviews += bucket.pageviews
		}
		for visitorID, span := range bucket.visitors {
			if span.firstNS > nowNS || span.lastNS < windowNS {
				continue
			}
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
