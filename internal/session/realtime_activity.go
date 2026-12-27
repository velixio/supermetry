package session

import (
	"sort"
	"sync"
	"sync/atomic"
	"time"

	"supermetry/internal/privacy"
	"supermetry/internal/sites"
)

const (
	activityShardCount = 16
	activitySiteLimit  = 1024
	activityFeedLimit  = 100
	realtimeTopLimit   = 10
	realtimeMinutes    = 30
	// Both partial minutes and the five minutes of clock skew allowed by intake.
	activityMinutes = realtimeMinutes + 1 + 5
	// recentActivityLimit is how many feed entries one snapshot returns.
	recentActivityLimit = 50
)

type activityIndex struct {
	shards [activityShardCount]activityShard
	total  atomic.Int32
	// generation numbers every siteActivity ever created, see siteActivity.seq.
	generation atomic.Uint64
}

type activityShard struct {
	mu    sync.RWMutex
	sites map[int32]*siteActivity
}

type siteActivity struct {
	mu sync.Mutex
	// seq changes with every recorded activity. It is written under mu and read
	// without it. The high 32 bits are the entry's generation, so an entry that
	// was pruned and created again never repeats an earlier value; the low bits
	// count the activities, which is also the position in feed.
	seq     atomic.Uint64
	minutes [activityMinutes]minuteActivity
	feed    [activityFeedLimit]RecentActivity
	next    int
	length  int
	lastNS  int64
	removed bool
}

type minuteActivity struct {
	minute    int64
	visitors  map[int64]visitorActivity
	pageviews int
	events    map[int32]int
}

type visitorActivity struct {
	firstNS int64
	lastNS  int64
}

type locationKey struct {
	id      int32
	country string
}

func (a *activityIndex) init() {
	for i := range a.shards {
		a.shards[i].sites = make(map[int32]*siteActivity)
	}
}

func (a *activityIndex) site(siteID int32, create bool) *siteActivity {
	sh := &a.shards[uint32(siteID)%activityShardCount]
	sh.mu.RLock()
	site := sh.sites[siteID]
	sh.mu.RUnlock()
	if site != nil || !create {
		return site
	}
	sh.mu.Lock()
	defer sh.mu.Unlock()
	if site = sh.sites[siteID]; site != nil {
		return site
	}
	if a.total.Add(1) > activitySiteLimit {
		a.total.Add(-1)
		return nil
	}
	site = &siteActivity{}
	site.seq.Store(a.generation.Add(1) << 32)
	sh.sites[siteID] = site
	return site
}

// prune drops sites with no activity newer than cutoffNS so idle or deleted
// sites release their memory and their slot under activitySiteLimit.
func (a *activityIndex) prune(cutoffNS int64) {
	for i := range a.shards {
		sh := &a.shards[i]
		sh.mu.Lock()
		for id, site := range sh.sites {
			site.mu.Lock()
			if site.lastNS < cutoffNS {
				site.removed = true
				delete(sh.sites, id)
				a.total.Add(-1)
			}
			site.mu.Unlock()
		}
		sh.mu.Unlock()
	}
}

// RecordActivity records only pageviews and custom events. VisitorID stays in
// the bounded minute ring for exact-window de-duplication and is never copied
// to the feed.
func (m *Memory) RecordActivity(activity Activity) {
	if activity.Kind != 0 && activity.Kind != 1 {
		return
	}
	minute := activity.Timestamp.UTC().Truncate(time.Minute).Unix()
	index := int((minute / 60) % activityMinutes)
	if index < 0 {
		index += activityMinutes
	}
	var site *siteActivity
	for {
		site = m.activity.site(activity.SiteID, true)
		if site == nil {
			return
		}
		site.mu.Lock()
		if !site.removed {
			break
		}
		// Pruned between lookup and lock; retry against the live entry.
		site.mu.Unlock()
	}
	if ns := activity.Timestamp.UnixNano(); ns > site.lastNS {
		site.lastNS = ns
	}
	bucket := &site.minutes[index]
	if bucket.minute < minute {
		*bucket = minuteActivity{minute: minute, visitors: make(map[int64]visitorActivity)}
	}
	// A hit older than the slot's minute (clock skew, delayed delivery) must
	// not wipe newer data; it still reaches the feed below.
	if bucket.minute == minute {
		timestamp := activity.Timestamp.UnixNano()
		span, exists := bucket.visitors[activity.VisitorID]
		if !exists || timestamp < span.firstNS {
			span.firstNS = timestamp
		}
		if !exists || timestamp > span.lastNS {
			span.lastNS = timestamp
		}
		bucket.visitors[activity.VisitorID] = span
		if activity.Kind == 0 {
			bucket.pageviews++
		} else {
			if bucket.events == nil {
				bucket.events = make(map[int32]int)
			}
			bucket.events[activity.NameID]++
		}
	}
	placedAt := activity.Timestamp
	if received := activity.ReceivedAt; !received.IsZero() && received.Before(placedAt) {
		placedAt = received
	}
	site.feed[site.next] = RecentActivity{
		Kind: activity.Kind, PathID: activity.PathID, NameID: activity.NameID,
		CountryCode: activity.Country, CityID: activity.CityID, Device: activity.Device,
		BrowserID: activity.BrowserID, SourceID: activity.SourceID, Timestamp: activity.Timestamp,
		placedAt: placedAt,
	}
	site.next = (site.next + 1) % activityFeedLimit
	if site.length < activityFeedLimit {
		site.length++
	}
	site.seq.Add(1)
	site.mu.Unlock()
}

// ActiveVisitorsSince returns distinct visitors with an accepted pageview or
// custom event in the exact inclusive interval [since, until].
func (m *Memory) ActiveVisitorsSince(siteID int32, since, until time.Time) int {
	if until.Before(since) {
		return 0
	}
	site := m.activity.site(siteID, false)
	if site == nil {
		return 0
	}
	sinceNS, untilNS := since.UnixNano(), until.UnixNano()
	fromMinute := since.UTC().Truncate(time.Minute).Unix()
	toMinute := until.UTC().Truncate(time.Minute).Unix()
	visitors := make(map[int64]struct{})
	site.mu.Lock()
	for index := range site.minutes {
		bucket := &site.minutes[index]
		if bucket.minute < fromMinute || bucket.minute > toMinute {
			continue
		}
		for visitorID, span := range bucket.visitors {
			// The five-minute live window has distinct boundary buckets. Keep
			// both ends of each visitor's minute span so a future-skewed hit
			// cannot hide an earlier valid hit in the same minute.
			if bucket.minute == fromMinute && span.lastNS < sinceNS {
				continue
			}
			if bucket.minute == toMinute && span.firstNS > untilNS {
				continue
			}
			visitors[visitorID] = struct{}{}
		}
	}
	site.mu.Unlock()
	return len(visitors)
}

// RealtimeSnapshot returns a bounded, process-local view of the last thirty
// minutes. Session rankings and rolling event aggregates are computed once.
func (m *Memory) RealtimeSnapshot(siteID int32, now time.Time) RealtimeSnapshot {
	sinceNS := now.Add(-IdleTimeout).UnixNano()
	result := RealtimeSnapshot{}
	pageCounts := make(map[int32]int)
	countryCounts := make(map[string]int)
	details := newDetailCounts()
	for i := range m.shards {
		sh := &m.shards[i]
		sh.mu.Lock()
		for _, s := range sh.sessions {
			if s.siteID != siteID || s.lastNS < sinceNS || s.lastNS > now.UnixNano() {
				continue
			}
			result.ActiveVisitors++
			incrementID(pageCounts, s.exit)
			if country := decodeCountry(s.country); country != "" {
				countryCounts[country]++
			}
			details.add(s)
		}
		sh.mu.Unlock()
	}
	result.Pages = rankActiveValuesLimit(pageCounts, realtimeTopLimit)
	result.Countries = rankCountries(countryCounts)
	ranked := m.rankDetails(siteID, details)
	result.EntryPages, result.Sources = ranked.EntryPages, ranked.Sources
	result.Regions, result.Cities = ranked.Regions, ranked.Cities
	result.Devices, result.Browsers, result.OperatingSystems = ranked.Devices, ranked.Browsers, ranked.OperatingSystems
	m.snapshotActivity(siteID, now, &result)
	return result
}

// detailCounts are the breakdowns of LiveDetails that count sessions.
type detailCounts struct {
	entries, sources, devices, browsers, systems map[int32]int
	regions, cities                              map[locationKey]int
}

func newDetailCounts() *detailCounts {
	return &detailCounts{
		entries: make(map[int32]int), sources: make(map[int32]int), devices: make(map[int32]int), browsers: make(map[int32]int), systems: make(map[int32]int),
		regions: make(map[locationKey]int), cities: make(map[locationKey]int),
	}
}

func (c *detailCounts) add(s *memorySession) {
	incrementID(c.entries, s.entry)
	c.sources[s.source]++ // Source zero is direct traffic.
	if s.region != 0 {
		c.regions[locationKey{s.region, decodeCountry(s.country)}]++
	}
	if s.city != 0 {
		c.cities[locationKey{s.city, decodeCountry(s.country)}]++
	}
	c.devices[int32(s.device)]++
	incrementID(c.browsers, s.browser)
	incrementID(c.systems, s.os)
}

// SetSourcePolicy configures realtime rankings before the store starts serving requests.
func (m *Memory) SetSourcePolicy(mode privacy.Mode, lookup func(int32) (sites.Site, bool)) {
	m.sourcesKept = func(id int32) bool {
		site, ok := lookup(id)
		return ok && site.Kind != sites.KindApp && (site.Demo || mode == privacy.Identified && site.ProfilesEnabled)
	}
}

func (m *Memory) rankSources(siteID int32, counts map[int32]int, limit int) []ActiveValue {
	if m.sourcesKept != nil && !m.sourcesKept(siteID) {
		return nil
	}
	return rankActiveValuesLimit(counts, limit)
}

func (m *Memory) rankDetails(siteID int32, c *detailCounts) *LiveDetails {
	return &LiveDetails{
		EntryPages: rankActiveValuesLimit(c.entries, realtimeTopLimit), Sources: m.rankSources(siteID, c.sources, realtimeTopLimit),
		Regions: rankLocations(c.regions), Cities: rankLocations(c.cities),
		Devices: rankActiveValuesLimit(c.devices, realtimeTopLimit), Browsers: rankActiveValuesLimit(c.browsers, realtimeTopLimit),
		OperatingSystems: rankActiveValuesLimit(c.systems, realtimeTopLimit),
	}
}

func incrementID(counts map[int32]int, id int32) {
	if id != 0 {
		counts[id]++
	}
}

func rankActiveValuesLimit(counts map[int32]int, limit int) []ActiveValue {
	values := rankActiveValues(counts)
	if len(values) > limit {
		values = values[:limit]
	}
	return values
}

func rankCountries(counts map[string]int) []ActiveCountry {
	values := make([]ActiveCountry, 0, len(counts))
	for country, visitors := range counts {
		values = append(values, ActiveCountry{country, visitors})
	}
	sort.Slice(values, func(i, j int) bool {
		if values[i].Visitors != values[j].Visitors {
			return values[i].Visitors > values[j].Visitors
		}
		return values[i].CountryCode < values[j].CountryCode
	})
	if len(values) > realtimeTopLimit {
		values = values[:realtimeTopLimit]
	}
	return values
}

func rankLocations(counts map[locationKey]int) []ActiveLocation {
	values := make([]ActiveLocation, 0, len(counts))
	for key, visitors := range counts {
		values = append(values, ActiveLocation{key.id, key.country, visitors})
	}
	sort.Slice(values, func(i, j int) bool {
		if values[i].Visitors != values[j].Visitors {
			return values[i].Visitors > values[j].Visitors
		}
		if values[i].CountryCode != values[j].CountryCode {
			return values[i].CountryCode < values[j].CountryCode
		}
		return values[i].ID < values[j].ID
	})
	if len(values) > realtimeTopLimit {
		values = values[:realtimeTopLimit]
	}
	return values
}

// recentLocked copies the count most recently recorded feed entries whose
// timestamps lie in [cutoff, now]. Callers hold site.mu.
func (s *siteActivity) recentLocked(count int, cutoff, now time.Time) []RecentActivity {
	var recent []RecentActivity
	for offset := 0; offset < count; offset++ {
		index := s.next - 1 - offset
		if index < 0 {
			index += activityFeedLimit
		}
		entry := s.feed[index]
		if entry.Timestamp.Before(cutoff) || entry.Timestamp.After(now) {
			continue
		}
		recent = append(recent, entry)
	}
	return recent
}

// newestActivity orders entries newest first and keeps the API's feed size.
func newestActivity(entries []RecentActivity) []RecentActivity {
	sort.SliceStable(entries, func(i, j int) bool { return entries[i].Timestamp.After(entries[j].Timestamp) })
	if len(entries) > recentActivityLimit {
		entries = entries[:recentActivityLimit]
	}
	return entries
}

func (m *Memory) snapshotActivity(siteID int32, now time.Time, result *RealtimeSnapshot) {
	currentMinute := now.UTC().Truncate(time.Minute)
	result.VisitorsPerMinute = make([]MinuteVisitors, realtimeMinutes)
	site := m.activity.site(siteID, false)
	if site == nil {
		for i := range realtimeMinutes {
			result.VisitorsPerMinute[i].Minute = currentMinute.Add(time.Duration(i-realtimeMinutes+1) * time.Minute)
		}
		return
	}
	eventCounts := make(map[int32]int)
	site.mu.Lock()
	for i := range realtimeMinutes {
		minute := currentMinute.Add(time.Duration(i-realtimeMinutes+1) * time.Minute)
		result.VisitorsPerMinute[i].Minute = minute
		index := int((minute.Unix() / 60) % activityMinutes)
		if index < 0 {
			index += activityMinutes
		}
		bucket := &site.minutes[index]
		if bucket.minute != minute.Unix() {
			continue
		}
		result.VisitorsPerMinute[i].Visitors = len(bucket.visitors)
		result.Pageviews += bucket.pageviews
		for name, count := range bucket.events {
			eventCounts[name] += count
		}
	}
	cutoff := now.Add(-IdleTimeout)
	result.RecentActivity = site.recentLocked(site.length, cutoff, now)
	site.mu.Unlock()
	result.RecentActivity = newestActivity(result.RecentActivity)
	result.Events = rankEvents(eventCounts)
}

func rankEvents(counts map[int32]int) []ActiveEvent {
	events := make([]ActiveEvent, 0, len(counts))
	for name, count := range counts {
		events = append(events, ActiveEvent{name, count})
	}
	sort.Slice(events, func(i, j int) bool {
		if events[i].Count != events[j].Count {
			return events[i].Count > events[j].Count
		}
		return events[i].NameID < events[j].NameID
	})
	return events[:min(len(events), realtimeTopLimit)]
}
