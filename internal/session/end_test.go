package session_test

import (
	"crypto/sha256"
	"testing"
	"time"

	"supermetry/internal/session"
)

func TestEndVisits(t *testing.T) {
	start := time.Date(2026, 10, 9, 23, 50, 0, 0, time.UTC)
	hit := func(site int32, visitor int64, at time.Duration) session.Hit {
		return session.Hit{SiteID: site, VisitorID: visitor, TS: start.Add(at), LocalDay: start.Truncate(24 * time.Hour), PathID: 1, UTMSource: 5}
	}
	m := session.NewMemory(4, nil)
	doomed := m.Touch(hit(1, 1, 0)).SessionID
	other := m.Touch(hit(1, 2, 0)).SessionID
	foreign := m.Touch(hit(2, 1, 0)).SessionID
	if !m.LinkProfile(1, doomed, "customer-1") {
		t.Fatal("not linked")
	}
	if got := m.EndVisits(2, []int64{doomed}); len(got) != 0 {
		t.Errorf("ended visits %v of another site", got)
	}
	if got := m.EndVisits(1, []int64{doomed, 12345}); len(got) != 1 || got[0] != doomed {
		t.Errorf("ended visits %v, want %d", got, doomed)
	}
	for _, snapshot := range m.Dirty(10) {
		if snapshot.SessionID != other && snapshot.SessionID != foreign {
			t.Errorf("visit %d is still to be written", snapshot.SessionID)
		}
	}
	if got := m.Join(hit(1, 1, time.Minute)); got.SessionID != 0 {
		t.Error("the ended visit can be joined")
	}
	if n, _ := m.ActiveSince(1, start); n != 1 {
		t.Errorf("%d active visitors, want 1", n)
	}

	// The person's name is deleted now; the block has to reach the next visit,
	// here after midnight with a new visitor ID.
	m.TombstoneProfile(1, sha256.Sum256([]byte("customer-1")))
	next := hit(1, 9, 11*time.Minute)
	next.PrevVisitorID = 1
	result := m.Touch(next)
	if !result.New || result.SessionID == doomed {
		t.Fatalf("next visit = %+v, want a new one", result)
	}
	if !m.ProfileBlocked(1, result.SessionID) {
		t.Error("the next visit is not blocked")
	}
	if snapshots := m.Dirty(10); len(snapshots) != 1 || snapshots[0].Pageviews != 1 || !snapshots[0].Start.Equal(next.TS) {
		t.Errorf("snapshots = %+v, want the next visit from its first hit", snapshots)
	}
}

// Without another hit nothing of an ended visit stays in memory.
func TestExpireForgetsEndedVisits(t *testing.T) {
	start := time.Date(2026, 10, 9, 10, 0, 0, 0, time.UTC)
	m := session.NewMemory(1, nil)
	id := m.Touch(session.Hit{SiteID: 1, VisitorID: 1, TS: start, LocalDay: start.Truncate(24 * time.Hour)}).SessionID
	m.LinkProfile(1, id, "customer-1")
	m.TombstoneProfile(1, sha256.Sum256([]byte("customer-1")))
	m.EndVisits(1, []int64{id})
	if !m.ProfileBlocked(1, id) {
		t.Fatal("the block is gone too early")
	}
	m.Expire(start.Add(session.IdleTimeout + time.Minute))
	if m.ProfileBlocked(1, id) {
		t.Error("the block stays")
	}
}

// Hits from an offline queue can come with an older time.
func TestOnlyVisitsInReachTakeTheBlockOfAnEndedOne(t *testing.T) {
	start := time.Date(2026, 10, 9, 10, 0, 0, 0, time.UTC)
	touch := func(m *session.Memory, at time.Duration) int64 {
		return m.Touch(session.Hit{SiteID: 1, VisitorID: 1, TS: start.Add(at), LocalDay: start.Truncate(24 * time.Hour)}).SessionID
	}
	m := session.NewMemory(1, nil)
	id := touch(m, 0)
	m.LinkProfile(1, id, "customer-1")
	m.TombstoneProfile(1, sha256.Sum256([]byte("customer-1")))
	m.EndVisits(1, []int64{id})
	for _, hit := range []struct {
		at      time.Duration
		blocked bool
	}{{-6 * time.Hour, false}, {-20 * time.Minute, true}, {15 * time.Minute, true}, {6 * time.Hour, false}} {
		visit := touch(m, hit.at)
		if visit == id {
			t.Fatalf("the ended visit goes on at %v", hit.at)
		}
		if m.ProfileBlocked(1, visit) != hit.blocked {
			t.Errorf("a visit at %v: blocked = %v, want %v", hit.at, !hit.blocked, hit.blocked)
		}
	}
}

// An old hit from an offline queue starts a visit that lies before an ended one.
// When it is ended too, the block still belongs to the later visit.
func TestAnOlderEndedVisitDoesNotReplaceTheLaterOne(t *testing.T) {
	start := time.Date(2026, 10, 9, 10, 0, 0, 0, time.UTC)
	touch := func(m *session.Memory, at time.Duration) int64 {
		return m.Touch(session.Hit{SiteID: 1, VisitorID: 1, TS: start.Add(at), LocalDay: start.Truncate(24 * time.Hour)}).SessionID
	}
	m := session.NewMemory(1, nil)
	id := touch(m, 0)
	m.LinkProfile(1, id, "customer-1")
	m.TombstoneProfile(1, sha256.Sum256([]byte("customer-1")))
	m.EndVisits(1, []int64{id})
	older := touch(m, -3*time.Hour)
	if got := m.EndVisits(1, []int64{older}); len(got) != 1 {
		t.Fatalf("ended visits %v, want %d", got, older)
	}
	m.Expire(start.Add(10 * time.Minute))
	if next := touch(m, 15*time.Minute); !m.ProfileBlocked(1, next) {
		t.Error("the next visit is not blocked")
	}
}
