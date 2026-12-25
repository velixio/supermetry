package session

// endedVisit is what is left of a visit that EndVisits took out: enough to
// pass the links and blocks of its person on to the visitor's next visit.
type endedVisit struct {
	sessionID       int64
	startNS, lastNS int64
}

// EndVisits takes visits whose rows are being deleted out of memory, without
// writing them again. The next hit of the visitor starts a new visit. It
// returns the visits that it found.
func (m *Memory) EndVisits(siteID int32, sessionIDs []int64) []int64 {
	if len(sessionIDs) == 0 {
		return nil
	}
	doomed := make(map[int64]struct{}, len(sessionIDs))
	for _, id := range sessionIDs {
		doomed[id] = struct{}{}
	}
	var ended []int64
	for i := range m.shards {
		sh := &m.shards[i]
		sh.mu.Lock()
		// The queue also holds visits that a newer one has replaced.
		kept := sh.dirty[:0]
		for _, s := range sh.dirty {
			if _, ok := doomed[s.sessionID]; !ok || s.siteID != siteID {
				kept = append(kept, s)
				continue
			}
			s.status &^= statusQueued
			if s.status&statusActive == 0 {
				sh.forget(s)
				ended = append(ended, s.sessionID)
			}
		}
		clear(sh.dirty[len(kept):])
		sh.dirty = kept
		for key, s := range sh.sessions {
			if _, ok := doomed[s.sessionID]; !ok || s.siteID != siteID {
				continue
			}
			delete(sh.sessions, key)
			s.status &^= statusActive
			sh.forget(s)
			if sh.ended == nil {
				sh.ended = make(map[sessionKey]endedVisit)
			}
			// One entry stays, with the links of both. It is that of the later visit: an
			// old hit from an offline queue can start one that lies before the other.
			keep := endedVisit{sessionID: s.sessionID, startNS: s.startNS, lastNS: s.lastNS}
			if other, ok := sh.ended[key]; ok {
				if other.lastNS > keep.lastNS {
					keep, other = other, keep
				}
				m.copyProfileSession(siteID, other.sessionID, keep.sessionID)
				m.dropProfileSession(siteID, other.sessionID)
			}
			sh.ended[key] = keep
			ended = append(ended, s.sessionID)
		}
		sh.mu.Unlock()
	}
	return ended
}

// continueEnded gives the new visit the links and blocks of the one that
// EndVisits took out, if its first hit could have continued that one. An older hit
// can come first, so the next visit gets them too, until Expire. The caller holds
// the shard's lock.
func (m *Memory) continueEnded(sh *memoryShard, key sessionKey, s *memorySession) {
	if old, ok := sh.ended[key]; ok && inReach(old.startNS, old.lastNS, s.startNS) {
		m.copyProfileSession(s.siteID, old.sessionID, s.sessionID)
	}
}

// forget drops what the shard keeps beside the visit itself.
func (sh *memoryShard) forget(s *memorySession) {
	delete(sh.overflow, s)
	delete(sh.utmSource, s)
	delete(sh.utmMedium, s)
	delete(sh.utmContent, s)
	delete(sh.utmTerm, s)
}
