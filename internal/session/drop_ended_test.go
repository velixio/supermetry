package session

import (
	"testing"
	"time"
)

func TestDropEndedKeepsOpenSessions(t *testing.T) {
	m := NewMemory(4, nil)
	start := time.Date(2026, 10, 31, 12, 0, 0, 0, time.UTC)
	for visitor := range int64(400) {
		m.Touch(Hit{SiteID: 1, VisitorID: visitor, TS: start.Add(time.Duration(visitor) * time.Second), UTMSource: 3})
	}
	later := start.Add(2 * time.Hour)
	m.Expire(later)
	for visitor := range int64(40) {
		m.Touch(Hit{SiteID: 1, VisitorID: 1000 + visitor, TS: later})
	}
	if dropped := m.DropEnded(400); dropped != 0 {
		t.Errorf("%d dropped below the limit", dropped)
	}
	if dropped := m.DropEnded(100); dropped != 300 {
		t.Errorf("%d dropped, want 300", dropped)
	}
	open, ended := 0, 0
	for _, snapshot := range m.Dirty(1000) {
		switch {
		case snapshot.VisitorID >= 1000:
			open++
		case snapshot.VisitorID >= 300:
			ended++
		default:
			t.Errorf("the old session of visitor %d is still there", snapshot.VisitorID)
		}
	}
	if open != 40 || ended != 100 {
		t.Errorf("%d open and %d ended sessions left, want 40 and 100", open, ended)
	}
	for i := range m.shards {
		if left := len(m.shards[i].utmSource); left != 0 {
			t.Errorf("shard %d still holds details of %d sessions", i, left)
		}
	}
}
