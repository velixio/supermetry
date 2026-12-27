package session

import (
	cryptorand "crypto/rand"
	"encoding/binary"
	"math"
	mathrand "math/rand/v2"
	"slices"
	"sort"
	"sync"
	"sync/atomic"
	"time"
	"unsafe"

	"supermetry/internal/db"
)

const (
	statusRetentionMask uint16 = 0x3fff
	statusActive        uint16 = 1 << 14
	statusQueued        uint16 = 1 << 15
	maxCompactCount            = 1<<16 - 1
)

// memorySession is kept at 112 bytes because one instance lives for every
// active visitor. Counts spill into the owning shard only for the exceptional
// case of a session exceeding 65,535 pageviews or custom events.
type memorySession struct {
	visitorID int64
	sessionID int64
	startNS   int64
	lastNS    int64

	siteID       int32
	entry        int32
	exit         int32
	engagementMS int32
	source       int32
	medium       int32
	campaign     int32
	region       int32
	city         int32
	browser      int32
	os           int32
	browserVer   int32
	osVer        int32
	language     int32
	hostname     int32
	counts       uint32

	day     uint16
	country uint16
	device  int16
	screen  int16
	status  uint16
	_       uint32 // keep the hot record 112 bytes on both 32- and 64-bit targets
}

const memorySessionSize = unsafe.Sizeof(memorySession{})

var (
	_ [112 - memorySessionSize]byte
	_ [memorySessionSize - 112]byte
)

type sessionKey struct {
	visitorID int64
	siteID    int32
}

type overflowCounts struct {
	pageviews int32
	events    int32
}

type memoryShard struct {
	mu         sync.Mutex
	sessions   map[sessionKey]*memorySession
	dirty      []*memorySession
	overflow   map[*memorySession]*overflowCounts
	utmSource  map[*memorySession]int32
	utmMedium  map[*memorySession]int32
	utmContent map[*memorySession]int32
	utmTerm    map[*memorySession]int32
	ended      map[sessionKey]endedVisit
	_          [16]byte // reduce false sharing between frequently locked shards
}

// Memory is a sharded in-memory Store. A session is owned by exactly one
// shard at a time, including its dirty-queue and overflow-count state.
type Memory struct {
	sourcesKept func(int32) bool

	shards   []memoryShard
	clock    Clock
	activity activityIndex
	profiles profileLinks

	rngMu sync.Mutex
	rng   *mathrand.ChaCha8

	dirtyCursor atomic.Uint64
}

var _ Store = (*Memory)(nil)
var _ Joiner = (*Memory)(nil)
var _ SnapshotJoiner = (*Memory)(nil)
var _ RealtimeStore = (*Memory)(nil)
var _ RichRealtimeStore = (*Memory)(nil)
var _ ActivityRecorder = (*Memory)(nil)

// NewMemory returns an empty store. Non-positive shard counts are normalized
// to one so configuration mistakes do not cause divide-by-zero panics.
func NewMemory(shards int, clk Clock) *Memory {
	if shards < 1 {
		shards = 1
	}
	var seed [32]byte
	if _, err := cryptorand.Read(seed[:]); err != nil {
		panic("session: secure random source unavailable")
	}
	m := &Memory{
		shards: make([]memoryShard, shards),
		clock:  clk,
		rng:    mathrand.NewChaCha8(seed),
	}
	m.activity.init()
	m.profiles.init()
	for i := range m.shards {
		m.shards[i].sessions = make(map[sessionKey]*memorySession)
	}
	return m
}

// Touch starts or extends a session. A previous-day visitor ID may move a
// still-active session to the current visitor's shard while preserving the
// original visitor ID, session ID, local day, and first-hit dimensions.
func (m *Memory) Touch(h Hit) Result {
	// Web Vitals need the visit ID for the raw row, without extending the visit.
	if h.Kind == 1 && h.JoinOnly {
		return m.Join(h)
	}
	if h.TS.IsZero() && m.clock != nil {
		h.TS = m.clock.Now()
	}
	currentIndex := m.shardIndex(h.VisitorID)
	previousIndex := currentIndex
	if h.PrevVisitorID != 0 {
		previousIndex = m.shardIndex(h.PrevVisitorID)
	}

	first, second := currentIndex, previousIndex
	if first > second {
		first, second = second, first
	}
	m.shards[first].mu.Lock()
	if second != first {
		m.shards[second].mu.Lock()
	}
	defer func() {
		if second != first {
			m.shards[second].mu.Unlock()
		}
		m.shards[first].mu.Unlock()
	}()

	currentShard := &m.shards[currentIndex]
	currentKey := sessionKey{siteID: h.SiteID, visitorID: h.VisitorID}
	if s := currentShard.sessions[currentKey]; m.canContinue(s, h.TS) {
		m.apply(currentShard, s, h)
		m.markDirty(currentShard, s)
		return Result{SessionID: s.sessionID, VisitorID: s.visitorID}
	}

	if h.PrevVisitorID != 0 {
		previousShard := &m.shards[previousIndex]
		previousKey := sessionKey{siteID: h.SiteID, visitorID: h.PrevVisitorID}
		if s := previousShard.sessions[previousKey]; m.canContinue(s, h.TS) {
			if replaced := currentShard.sessions[currentKey]; replaced != nil && replaced != s {
				m.deactivate(currentShard, currentKey, replaced)
			}
			delete(previousShard.sessions, previousKey)
			if previousShard != currentShard {
				m.moveOwnership(previousShard, currentShard, s)
			}
			currentShard.sessions[currentKey] = s
			m.apply(currentShard, s, h)
			m.markDirty(currentShard, s)
			return Result{SessionID: s.sessionID, VisitorID: s.visitorID}
		}
	}

	if h.JoinOnly {
		return Result{}
	}
	replaced := currentShard.sessions[currentKey]
	s := m.newSession(h)
	m.setUTMSource(currentShard, s, h.UTMSource)
	m.setUTMMedium(currentShard, s, h.UTMMedium)
	m.setUTMContent(currentShard, s, h.UTMContent)
	m.setUTMTerm(currentShard, s, h.UTMTerm)
	m.apply(currentShard, s, h)
	if replaced != nil && h.TS.UnixNano() < replaced.lastNS {
		s.status &^= statusActive
		m.markDirty(currentShard, s)
		return Result{SessionID: s.sessionID, VisitorID: s.visitorID, New: true}
	}
	if replaced != nil {
		m.deactivate(currentShard, currentKey, replaced)
	}
	currentShard.sessions[currentKey] = s
	m.continueEnded(currentShard, currentKey, s)
	if h.PrevVisitorID != 0 {
		m.continueEnded(&m.shards[previousIndex], sessionKey{siteID: h.SiteID, visitorID: h.PrevVisitorID}, s)
	}
	m.markDirty(currentShard, s)
	return Result{SessionID: s.sessionID, VisitorID: s.visitorID, New: true}
}

// Join returns the continuable session for a privacy-safe visitor hash
// without extending or dirtying it. It checks the previous-day visitor hash
// during the same midnight window used by Touch.
func (m *Memory) Join(h Hit) Result {
	var result Result
	m.join(h, func(_ *memoryShard, live *memorySession) {
		result = Result{SessionID: live.sessionID, VisitorID: live.visitorID}
	})
	return result
}

// JoinSnapshot is Join that also returns the session's current dimensions,
// such as its acquisition source and campaign. It never changes the session.
func (m *Memory) JoinSnapshot(h Hit) (Snapshot, bool) {
	var snapshot Snapshot
	found := false
	m.join(h, func(sh *memoryShard, live *memorySession) {
		snapshot, found = m.snapshot(sh, live), true
	})
	return snapshot, found
}

func (m *Memory) join(h Hit, found func(*memoryShard, *memorySession)) {
	if h.TS.IsZero() && m.clock != nil {
		h.TS = m.clock.Now()
	}
	currentIndex := m.shardIndex(h.VisitorID)
	previousIndex := currentIndex
	if h.PrevVisitorID != 0 {
		previousIndex = m.shardIndex(h.PrevVisitorID)
	}
	first, second := currentIndex, previousIndex
	if first > second {
		first, second = second, first
	}
	m.shards[first].mu.Lock()
	if second != first {
		m.shards[second].mu.Lock()
	}
	defer func() {
		if second != first {
			m.shards[second].mu.Unlock()
		}
		m.shards[first].mu.Unlock()
	}()
	currentKey := sessionKey{siteID: h.SiteID, visitorID: h.VisitorID}
	if live := m.shards[currentIndex].sessions[currentKey]; m.canContinue(live, h.TS) {
		found(&m.shards[currentIndex], live)
		return
	}
	if h.PrevVisitorID != 0 {
		previousKey := sessionKey{siteID: h.SiteID, visitorID: h.PrevVisitorID}
		if live := m.shards[previousIndex].sessions[previousKey]; m.canContinue(live, h.TS) {
			found(&m.shards[previousIndex], live)
		}
	}
}

// Dirty returns at most max changed sessions and removes those entries from
// the dirty queues. A later Touch queues the session again.
func (m *Memory) Dirty(max int) []Snapshot {
	if max <= 0 {
		return nil
	}
	// Size the result to what is waiting. This runs every few seconds, and a
	// fixed max of 20,000 snapshots is 4 MiB of garbage per call on an idle server.
	waiting := 0
	for i := range m.shards {
		m.shards[i].mu.Lock()
		waiting += len(m.shards[i].dirty)
		m.shards[i].mu.Unlock()
	}
	if waiting == 0 {
		return nil
	}
	out := make([]Snapshot, 0, min(max, waiting))
	start := int(m.dirtyCursor.Add(1)-1) % len(m.shards)
	for offset := 0; offset < len(m.shards) && len(out) < max; offset++ {
		sh := &m.shards[(start+offset)%len(m.shards)]
		sh.mu.Lock()
		n := min(max-len(out), len(sh.dirty))
		for _, s := range sh.dirty[:n] {
			out = append(out, m.snapshot(sh, s))
			s.status &^= statusQueued
			if s.status&statusActive == 0 {
				sh.forget(s)
			}
		}
		copy(sh.dirty, sh.dirty[n:])
		clear(sh.dirty[len(sh.dirty)-n:])
		sh.dirty = sh.dirty[:len(sh.dirty)-n]
		sh.mu.Unlock()
	}
	return out
}

// ActiveSince reports active visitors and unique exit paths ordered by active
// visitor count descending, then path ID ascending for deterministic ties.
func (m *Memory) ActiveSince(siteID int32, since time.Time) (int, []int32) {
	visitors, ranked, _ := m.ActiveBreakdownsSince(siteID, since)
	paths := make([]int32, len(ranked))
	for i := range ranked {
		paths[i] = ranked[i].ID
	}
	return visitors, paths
}

// ActiveBreakdownsSince reports active visitors plus ranked exit paths and
// first-touch sources. Ties are ordered by ID for deterministic responses.
func (m *Memory) ActiveBreakdownsSince(siteID int32, since time.Time) (int, []ActiveValue, []ActiveValue) {
	sinceNS := since.UnixNano()
	visitors := 0
	pathCounts := make(map[int32]int)
	sourceCounts := make(map[int32]int)
	for i := range m.shards {
		sh := &m.shards[i]
		sh.mu.Lock()
		for _, s := range sh.sessions {
			if s.siteID != siteID || s.lastNS < sinceNS {
				continue
			}
			visitors++
			if s.exit != 0 {
				pathCounts[s.exit]++
			}
			sourceCounts[s.source]++
		}
		sh.mu.Unlock()
	}

	return visitors, rankActiveValues(pathCounts), m.rankSources(siteID, sourceCounts, len(sourceCounts))
}

func rankActiveValues(counts map[int32]int) []ActiveValue {
	ranked := make([]ActiveValue, 0, len(counts))
	for id, count := range counts {
		ranked = append(ranked, ActiveValue{ID: id, Visitors: count})
	}
	sort.Slice(ranked, func(i, j int) bool {
		if ranked[i].Visitors != ranked[j].Visitors {
			return ranked[i].Visitors > ranked[j].Visitors
		}
		return ranked[i].ID < ranked[j].ID
	})
	return ranked
}

// Restore keeps the newest visit active and queues all recovered changes.
func (m *Memory) Restore(snapshots []Snapshot) {
	for _, snapshot := range snapshots {
		index := m.shardIndex(snapshot.VisitorID)
		sh := &m.shards[index]
		key := sessionKey{siteID: snapshot.SiteID, visitorID: snapshot.VisitorID}
		sh.mu.Lock()
		current := sh.sessions[key]
		s := restoredSession(snapshot)
		if current != nil && current.lastNS >= s.lastNS {
			if !snapshot.NeedsFlush || current.sessionID == s.sessionID {
				sh.mu.Unlock()
				continue
			}
			s.status &^= statusActive
		} else {
			if current != nil {
				m.deactivate(sh, key, current)
			}
			sh.sessions[key] = s
		}
		m.setUTMSource(sh, s, snapshot.UTMSource)
		m.setUTMMedium(sh, s, snapshot.UTMMedium)
		m.setUTMContent(sh, s, snapshot.UTMContent)
		m.setUTMTerm(sh, s, snapshot.UTMTerm)
		m.setCounts(sh, s, snapshot.Pageviews, snapshot.Events)
		if snapshot.NeedsFlush {
			m.markDirty(sh, s)
		}
		sh.mu.Unlock()
	}
}

// FinishVisit ends one synthetic visit, leaving its dirty row for the writer.
func (m *Memory) FinishVisit(siteID int32, visitorID, sessionID int64) {
	sh := &m.shards[m.shardIndex(visitorID)]
	sh.mu.Lock()
	defer sh.mu.Unlock()
	key := sessionKey{siteID: siteID, visitorID: visitorID}
	if s := sh.sessions[key]; s != nil && s.sessionID == sessionID {
		m.deactivate(sh, key, s)
	}
}

// Expire drops sessions idle for longer than IdleTimeout. Dirty state remains
// available to the flusher until it is collected.
func (m *Memory) Expire(now time.Time) int {
	if now.IsZero() && m.clock != nil {
		now = m.clock.Now()
	}
	nowNS := now.UnixNano()
	expired := 0
	for i := range m.shards {
		sh := &m.shards[i]
		sh.mu.Lock()
		for key, s := range sh.sessions {
			if time.Duration(nowNS-s.lastNS) > IdleTimeout {
				m.deactivate(sh, key, s)
				expired++
			}
		}
		for key, old := range sh.ended {
			if time.Duration(nowNS-old.lastNS) > IdleTimeout {
				delete(sh.ended, key)
				m.dropProfileSession(key.siteID, old.sessionID)
			}
		}
		sh.mu.Unlock()
	}
	m.activity.prune(now.Add(-IdleTimeout).UnixNano())
	return expired
}

// DropEnded leaves about keep ended sessions in the dirty queues and forgets the
// oldest others. It returns how many it forgot. It is for the time when nothing
// can be stored, so that they do not fill the memory.
func (m *Memory) DropEnded(keep int) int {
	ended := func(sh *memoryShard) (count int) {
		for _, s := range sh.dirty {
			if s.status&statusActive == 0 {
				count++
			}
		}
		return count
	}
	total := 0
	for i := range m.shards {
		m.shards[i].mu.Lock()
		total += ended(&m.shards[i])
		m.shards[i].mu.Unlock()
	}
	if total <= keep {
		return 0
	}
	dropped := 0
	for i := range m.shards {
		sh := &m.shards[i]
		sh.mu.Lock()
		over := ended(sh) - keep/len(m.shards)
		sh.dirty = slices.DeleteFunc(sh.dirty, func(s *memorySession) bool {
			if over <= 0 || s.status&statusActive != 0 {
				return false
			}
			over--
			dropped++
			s.status &^= statusQueued
			delete(sh.overflow, s)
			delete(sh.utmSource, s)
			delete(sh.utmMedium, s)
			delete(sh.utmContent, s)
			delete(sh.utmTerm, s)
			return true
		})
		sh.mu.Unlock()
	}
	return dropped
}

func (m *Memory) shardIndex(visitorID int64) int {
	return int(uint64(visitorID) % uint64(len(m.shards)))
}

func (m *Memory) canContinue(s *memorySession, at time.Time) bool {
	if s == nil {
		return false
	}
	return inReach(s.startNS, s.lastNS, at.UnixNano())
}

// inReach reports whether a hit at atNS belongs to a visit from startNS to lastNS.
func inReach(startNS, lastNS, atNS int64) bool {
	return atNS >= startNS-int64(IdleTimeout) && atNS <= lastNS+int64(IdleTimeout)
}

func (m *Memory) newSession(h Hit) *memorySession {
	return &memorySession{
		visitorID:  h.VisitorID,
		sessionID:  m.nextSessionID(),
		startNS:    h.TS.UnixNano(),
		lastNS:     h.TS.UnixNano(),
		siteID:     h.SiteID,
		source:     h.Source,
		medium:     h.Medium,
		campaign:   h.Campaign,
		region:     h.Region,
		city:       h.City,
		browser:    h.Browser,
		os:         h.OS,
		browserVer: h.BrowserVer,
		osVer:      h.OSVer,
		language:   h.Language,
		hostname:   h.Hostname,
		day:        encodeDay(h.LocalDay),
		country:    encodeCountry(h.Country),
		device:     h.Device,
		screen:     h.ScreenBucket,
		status:     uint16(h.Retention)&statusRetentionMask | statusActive,
	}
}

func restoredSession(snapshot Snapshot) *memorySession {
	return &memorySession{
		visitorID:    snapshot.VisitorID,
		sessionID:    snapshot.SessionID,
		startNS:      snapshot.Start.UnixNano(),
		lastNS:       snapshot.Last.UnixNano(),
		siteID:       snapshot.SiteID,
		entry:        snapshot.Entry,
		exit:         snapshot.Exit,
		engagementMS: snapshot.EngagementMS,
		source:       snapshot.Source,
		medium:       snapshot.Medium,
		campaign:     snapshot.Campaign,
		region:       snapshot.Region,
		city:         snapshot.City,
		browser:      snapshot.Browser,
		os:           snapshot.OS,
		browserVer:   snapshot.BrowserVer,
		osVer:        snapshot.OSVer,
		language:     snapshot.Language,
		hostname:     snapshot.Hostname,
		day:          encodeDay(snapshot.LocalDay),
		country:      encodeCountry(snapshot.Country),
		device:       snapshot.Device,
		screen:       snapshot.ScreenBucket,
		status:       uint16(snapshot.Retention)&statusRetentionMask | statusActive,
	}
}

func (m *Memory) apply(sh *memoryShard, s *memorySession, h Hit) {
	timestamp := h.TS.UnixNano()
	inOrder := timestamp >= s.lastNS
	if timestamp > s.lastNS {
		s.lastNS = timestamp
	}
	// startNS is the session's stable creation identity and is part of the
	// partitioned sessions primary key. Earlier arrivals keep their own event
	// timestamp but must not move the session row to a different key.
	switch h.Kind {
	case 0:
		m.incrementPageviews(sh, s)
		if s.entry == 0 {
			s.entry = h.PathID
		}
		if inOrder || s.exit == 0 {
			s.exit = h.PathID
		}
	case 2:
		s.engagementMS = int32(min(int64(s.engagementMS)+int64(h.EngagementMS), math.MaxInt32))
	default:
		m.incrementEvents(sh, s)
	}
}

func (m *Memory) markDirty(sh *memoryShard, s *memorySession) {
	if s.status&statusQueued != 0 {
		return
	}
	s.status |= statusQueued
	sh.dirty = append(sh.dirty, s)
}

func (m *Memory) deactivate(sh *memoryShard, key sessionKey, s *memorySession) {
	delete(sh.sessions, key)
	m.dropProfileSession(s.siteID, s.sessionID)
	s.status &^= statusActive
	if s.status&statusQueued == 0 {
		sh.forget(s)
	}
}

func (m *Memory) moveOwnership(from, to *memoryShard, s *memorySession) {
	if s.status&statusQueued != 0 {
		for i, queued := range from.dirty {
			if queued != s {
				continue
			}
			copy(from.dirty[i:], from.dirty[i+1:])
			from.dirty[len(from.dirty)-1] = nil
			from.dirty = from.dirty[:len(from.dirty)-1]
			s.status &^= statusQueued
			break
		}
	}
	if overflow := from.overflow[s]; overflow != nil {
		if to.overflow == nil {
			to.overflow = make(map[*memorySession]*overflowCounts)
		}
		to.overflow[s] = overflow
		delete(from.overflow, s)
	}
	if utmSource := from.utmSource[s]; utmSource != 0 {
		m.setUTMSource(to, s, utmSource)
		delete(from.utmSource, s)
	}
	if utmMedium := from.utmMedium[s]; utmMedium != 0 {
		m.setUTMMedium(to, s, utmMedium)
		delete(from.utmMedium, s)
	}
	if v := from.utmContent[s]; v != 0 {
		m.setUTMContent(to, s, v)
		delete(from.utmContent, s)
	}
	if v := from.utmTerm[s]; v != 0 {
		m.setUTMTerm(to, s, v)
		delete(from.utmTerm, s)
	}
}

func (m *Memory) snapshot(sh *memoryShard, s *memorySession) Snapshot {
	pageviews, events := m.counts(sh, s)
	return Snapshot{
		SiteID:       s.siteID,
		Retention:    db.RetentionClass(s.status & statusRetentionMask),
		SessionID:    s.sessionID,
		VisitorID:    s.visitorID,
		Start:        time.Unix(0, s.startNS).UTC(),
		Last:         time.Unix(0, s.lastNS).UTC(),
		LocalDay:     decodeDay(s.day),
		Entry:        s.entry,
		Exit:         s.exit,
		Pageviews:    pageviews,
		Events:       events,
		EngagementMS: s.engagementMS,
		Bounce:       pageviews == 1 && events == 0,
		Source:       s.source,
		UTMSource:    sh.utmSource[s],
		UTMMedium:    sh.utmMedium[s],
		UTMContent:   sh.utmContent[s],
		UTMTerm:      sh.utmTerm[s],
		Medium:       s.medium,
		Campaign:     s.campaign,
		Country:      decodeCountry(s.country),
		Region:       s.region,
		City:         s.city,
		Browser:      s.browser,
		OS:           s.os,
		BrowserVer:   s.browserVer,
		OSVer:        s.osVer,
		Language:     s.language,
		Hostname:     s.hostname,
		ScreenBucket: s.screen,
		Device:       s.device,
	}
}

func (m *Memory) setUTMSource(sh *memoryShard, s *memorySession, source int32) {
	if source == 0 {
		return
	}
	if sh.utmSource == nil {
		sh.utmSource = make(map[*memorySession]int32)
	}
	sh.utmSource[s] = source
}

func (m *Memory) setUTMMedium(sh *memoryShard, s *memorySession, medium int32) {
	if medium == 0 {
		return
	}
	if sh.utmMedium == nil {
		sh.utmMedium = make(map[*memorySession]int32)
	}
	sh.utmMedium[s] = medium
}

func (m *Memory) setUTMContent(sh *memoryShard, s *memorySession, v int32) {
	if v == 0 {
		return
	}
	if sh.utmContent == nil {
		sh.utmContent = make(map[*memorySession]int32)
	}
	sh.utmContent[s] = v
}

func (m *Memory) setUTMTerm(sh *memoryShard, s *memorySession, v int32) {
	if v == 0 {
		return
	}
	if sh.utmTerm == nil {
		sh.utmTerm = make(map[*memorySession]int32)
	}
	sh.utmTerm[s] = v
}

func (m *Memory) counts(sh *memoryShard, s *memorySession) (int32, int32) {
	if overflow := sh.overflow[s]; overflow != nil {
		return overflow.pageviews, overflow.events
	}
	return int32(s.counts & maxCompactCount), int32(s.counts >> 16)
}

func (m *Memory) setCounts(sh *memoryShard, s *memorySession, pageviews, events int32) {
	if pageviews >= 0 && pageviews <= maxCompactCount && events >= 0 && events <= maxCompactCount {
		s.counts = uint32(pageviews) | uint32(events)<<16
		return
	}
	if sh.overflow == nil {
		sh.overflow = make(map[*memorySession]*overflowCounts)
	}
	sh.overflow[s] = &overflowCounts{pageviews: pageviews, events: events}
}

func (m *Memory) incrementPageviews(sh *memoryShard, s *memorySession) {
	if overflow := sh.overflow[s]; overflow != nil {
		overflow.pageviews++
		return
	}
	pageviews := s.counts & maxCompactCount
	if pageviews < maxCompactCount {
		s.counts++
		return
	}
	m.setCounts(sh, s, int32(pageviews)+1, int32(s.counts>>16))
}

func (m *Memory) incrementEvents(sh *memoryShard, s *memorySession) {
	if overflow := sh.overflow[s]; overflow != nil {
		overflow.events++
		return
	}
	events := s.counts >> 16
	if events < maxCompactCount {
		s.counts += 1 << 16
		return
	}
	m.setCounts(sh, s, int32(s.counts&maxCompactCount), int32(events)+1)
}

func (m *Memory) nextSessionID() int64 {
	m.rngMu.Lock()
	defer m.rngMu.Unlock()
	for {
		if id := int64(m.rng.Uint64() >> 1); id != 0 {
			return id
		}
	}
}

func encodeDay(day time.Time) uint16 {
	return uint16(day.UTC().Unix() / int64((24 * time.Hour).Seconds()))
}

func decodeDay(day uint16) time.Time {
	return time.Unix(int64(day)*int64((24*time.Hour).Seconds()), 0).UTC()
}

func encodeCountry(country string) uint16 {
	var code [2]byte
	copy(code[:], country)
	return binary.BigEndian.Uint16(code[:])
}

func decodeCountry(country uint16) string {
	if country == 0 {
		return ""
	}
	code := [2]byte{byte(country >> 8), byte(country)}
	if code[1] == 0 {
		return string(code[:1])
	}
	return string(code[:])
}
