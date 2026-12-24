package sentryingest

import (
	"fmt"
	"net/http"
	"strings"
	"testing"

	"supermetry/internal/appingest"
	"supermetry/internal/sites"
)

// An event that waits for symbolication was answered already, so it must find
// room in the event queue afterwards.
func TestAnEventInSymbolicationKeepsItsPlaceInTheQueue(t *testing.T) {
	v := loadVite(t)
	store, blobs := newFakeArtifacts(), newMemBlobs()
	release := make(chan struct{})
	gate := &gatedStore{ArtifactStore: store, gate: release}
	e := newEnv(t)
	e.intake = appingest.NewIntake(appingest.Config{QueueSize: 1})
	e.h.intake = e.intake
	s := NewSymbolicator(gate, blobs, SymbolicatorConfig{Workers: 1, QueueSize: 4, Stats: &Stats{}})
	t.Cleanup(s.Close)
	e.h.WithSymbolicator(s)
	first := fmt.Sprintf("%032d", 1)
	if w := e.do(post(fdPath, fdQuery, jsEnvelope(v, first, "1.0.0"), nil)); w.Code != http.StatusOK {
		t.Fatalf("first = %d", w.Code)
	}
	gate.waitEntered(t)
	w := e.do(post(fdPath, fdQuery, eventEnvelope(fmt.Sprintf("%032d", 2)), nil))
	if w.Code != http.StatusServiceUnavailable || w.Header().Get("Retry-After") == "" {
		t.Fatalf("second = %d %v, want 503: the only place is promised", w.Code, w.Header())
	}
	close(release)
	if q := recvQueued(t, e.intake); q.Event.ID != first {
		t.Fatalf("queued %q", q.Event.ID)
	}
}

// A request with several parts is refused before any of them is stored, so the
// sender can send all of it again.
func TestAFullEventQueueRefusesTheWholeEnvelope(t *testing.T) {
	reg := newRegistry(appSite(fdSite, sites.DSNKey{PublicKey: fdKey}))
	e := newStubEnv(t)
	e.intake = appingest.NewIntake(appingest.Config{QueueSize: 2})
	e.h.intake = e.intake
	sessions := &sessionSink{}
	e.h.WithSessions(sessions)
	site, _ := reg.Site(fdSite)
	fill := e.intake.Accept(site, "other", fdNow, appingest.Event{ID: "fill", Kind: "error", TS: fdNow, Occurrences: 1})
	if fill.Reason != "" {
		t.Fatal(fill)
	}
	id := fmt.Sprintf("%032d", 1)
	session := `{"type":"session"}` + "\n" + `{"sid":"6e2b9c7a8f1d4a0b9c3d5e7f12345678","init":true,"started":"2026-11-17T13:50:00Z","status":"ok"}` + "\n"
	w := e.do(post(fdPath, fdQuery, eventEnvelope(id)+session, nil))
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("status %d, want 503", w.Code)
	}
	if n := len(e.intake.Queue()); n != 1 || len(e.bodies.items) != 0 || sessions.n() != 0 {
		t.Fatalf("queued %d, bodies %d, sessions %d: parts of a refused request were kept", n, len(e.bodies.items), sessions.n())
	}
	// Session totals become several events and are refused together too.
	w = e.do(post(fdPath, fdQuery, `{}`+"\n"+`{"type":"sessions"}`+"\n"+`{"aggregates":[{"started":"2026-11-17T13:50:00Z","exited":2,"crashed":1}]}`+"\n", nil))
	if w.Code != http.StatusServiceUnavailable || len(e.intake.Queue()) != 1 {
		t.Fatalf("session totals = %d, queued %d", w.Code, len(e.intake.Queue()))
	}
	// The refused requests gave their room back.
	if w := e.do(post(fdPath, fdQuery, eventEnvelope(id), nil)); w.Code != http.StatusOK || len(e.intake.Queue()) != 2 {
		t.Fatalf("retry = %d, queued %d", w.Code, len(e.intake.Queue()))
	}
}

// An envelope with session totals and an event needs room for all of them.
func TestSessionTotalsAndAnEventAreTakenTogetherOrNotAtAll(t *testing.T) {
	id := fmt.Sprintf("%032d", 1)
	totals := `{"type":"sessions"}` + "\n" + `{"aggregates":[{"started":"2026-11-17T13:50:00Z","exited":2,"crashed":1}]}` + "\n"
	header, event, _ := strings.Cut(eventEnvelope(id), "\n")
	for name, body := range map[string]string{
		"totals first": header + "\n" + totals + event,
		"event first":  header + "\n" + event + totals,
	} {
		for size, want := range map[int]struct{ code, queued int }{2: {http.StatusServiceUnavailable, 0}, 3: {http.StatusOK, 3}} {
			t.Run(fmt.Sprintf("%s, room for %d", name, size), func(t *testing.T) {
				e := newStubEnv(t)
				// The queue holds one event more, which is there already: a request
				// is never refused for needing more than the whole queue.
				e.intake = appingest.NewIntake(appingest.Config{QueueSize: size + 1})
				e.h.intake = e.intake
				site, _ := newRegistry(appSite(fdSite, sites.DSNKey{PublicKey: fdKey})).Site(fdSite)
				e.intake.Accept(site, "other", fdNow, appingest.Event{ID: "fill", Kind: "error", TS: fdNow, Occurrences: 1})
				w := e.do(post(fdPath, fdQuery, body, nil))
				if got := len(e.intake.Queue()) - 1; w.Code != want.code || got != want.queued {
					t.Fatalf("status %d with %d queued, want %d with %d", w.Code, got, want.code, want.queued)
				}
			})
		}
	}
}

func TestSessionEventCountMatchesWhatIsParsed(t *testing.T) {
	for _, raw := range []string{
		`{"sid":"6e2b9c7a8f1d4a0b9c3d5e7f12345678","init":true,"started":"2026-11-17T13:50:00Z","status":"ok"}`,
		`{"sid":"6e2b9c7a8f1d4a0b9c3d5e7f12345678","started":"2026-11-17T13:50:00Z","status":"exited"}`,
		`{"init":true}`, `{`, `[]`, `{"aggregates":[]}`, `{"aggregates":{}}`, `{"aggregates":[7,{"exited":0},{"exited":2,"errored":1,"abnormal":3,"crashed":1}]}`,
	} {
		events, _, _, _ := parseSession([]byte(raw), EventContext{Stats: &Stats{}}, appSite(fdSite), fdNow)
		if got := sessionEventCount([]byte(raw)); got != len(events) {
			t.Errorf("%s: %d, parsed %d", raw, got, len(events))
		}
	}
}
