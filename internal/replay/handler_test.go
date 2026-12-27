package replay

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"supermetry/internal/config"
	"supermetry/internal/health"
	"supermetry/internal/ingest"
	"supermetry/internal/salts"
	"supermetry/internal/session"
	"supermetry/internal/sites"
)

type replayTestClock struct{ now time.Time }

func (c replayTestClock) Now() time.Time { return c.now }

type replayTestSalts map[time.Time][]byte

func (s replayTestSalts) For(day time.Time) ([]byte, bool) {
	value, ok := s[day]
	return value, ok
}

type replayTestRegistry struct{ site sites.Site }

func (r replayTestRegistry) ByPublicID(id string) (sites.Site, bool) {
	return r.site, id == r.site.PublicID
}
func (r replayTestRegistry) Site(id int32) (sites.Site, bool) { return r.site, id == r.site.ID }
func (r replayTestRegistry) All() []sites.Site                { return []sites.Site{r.site} }

type replayTestBlob struct {
	mu      sync.Mutex
	keys    []string
	bodies  [][]byte
	entered chan struct{}
	release chan struct{}
}

func (b *replayTestBlob) Append(_ context.Context, key string, body io.Reader) (int64, error) {
	if b.entered != nil {
		b.entered <- struct{}{}
		<-b.release
	}
	data, err := io.ReadAll(body)
	if err != nil {
		return 0, err
	}
	b.mu.Lock()
	b.keys = append(b.keys, key)
	b.bodies = append(b.bodies, append([]byte(nil), data...))
	b.mu.Unlock()
	return int64(len(data)), nil
}
func (*replayTestBlob) Open(context.Context, string) (io.ReadCloser, error) { return nil, nil }
func (*replayTestBlob) PutIfAbsent(context.Context, string, io.Reader) (bool, error) {
	return false, nil
}
func (*replayTestBlob) DeletePrefix(context.Context, string) (int64, error) { return 0, nil }
func (*replayTestBlob) Delete(context.Context, string) (int64, error)       { return 0, nil }
func (*replayTestBlob) List(context.Context, string) ([]BlobInfo, error)    { return nil, nil }

type replayTestIndex struct {
	full     bool
	mu       sync.Mutex
	updates  []IndexUpdate
	recorded func(IndexUpdate) (bool, error) // instead of a look at updates
	looks    int
}

func (i *replayTestIndex) Recorded(_ context.Context, siteID int32, sessionID int64, day time.Time) (bool, error) {
	i.mu.Lock()
	defer i.mu.Unlock()
	i.looks++
	if i.recorded != nil {
		return i.recorded(IndexUpdate{SiteID: siteID, SessionID: sessionID, Day: day})
	}
	return slices.ContainsFunc(i.updates, func(update IndexUpdate) bool {
		return update.SiteID == siteID && update.SessionID == sessionID && update.Day.Equal(day)
	}), nil
}

func (i *replayTestIndex) Reserve() bool { return !i.full }
func (i *replayTestIndex) Release()      {}
func (i *replayTestIndex) Add(update IndexUpdate) {
	i.mu.Lock()
	i.updates = append(i.updates, update)
	i.mu.Unlock()
}

func TestStartHonorsStoredSiteSwitch(t *testing.T) {
	input := replayInput(100)
	input.Enabled = false
	h, _, _, _, _ := newReplayTestHandler(t, input)
	response := requestStart(t, h, "https://supermetry.com/page", "192.0.2.1:1234", "test-agent")
	if response.Code != http.StatusOK || decodeStart(t, response).Mode != "off" {
		t.Fatalf("status/body = %d/%s, want 200 with off", response.Code, response.Body.String())
	}
	assertCORS(t, response)
}

// Also a visitor who gave consent is not recorded, by any version of the recorder.
func TestNobodyIsRecordedWhenConsentIsNever(t *testing.T) {
	input := replayInput(100)
	h, sessions, blob, _, visitorID := newReplayTestHandler(t, input)
	touchReplaySession(t, sessions, visitorID)
	recording := policyVersion(ResolveSite(h.deps.Replay, input))
	input.Consent = ptr("never")
	registry := h.deps.Sites.(replayTestRegistry)
	registry.site.Replay = input
	h.deps.Sites = registry

	request := func(method, target, body string, handler http.Handler) *httptest.ResponseRecorder {
		r := httptest.NewRequest(method, target, strings.NewReader(body))
		r.RemoteAddr = "192.0.2.1:1234"
		r.Header.Set("User-Agent", "test-agent")
		r.Header.Set("Origin", "https://supermetry.com")
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, r)
		return response
	}
	for _, recorder := range []string{"", "?r=1", "?r=" + recorderVersion} {
		for _, consent := range []string{"false", "true"} {
			response := request(http.MethodPost, "/api/replay/start"+recorder, `{"s":"site-public","u":"https://supermetry.com/page","c":`+consent+`}`, http.HandlerFunc(h.Start))
			if response.Code != http.StatusOK || decodeStart(t, response).Mode != "off" {
				t.Errorf("start%s, consent %s: %d %s, want off", recorder, consent, response.Code, response.Body.String())
			}
		}
	}
	css := CollectionGuard(registry, h.deps.Replay, http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Error("a style sheet is stored") }))
	for name, version := range map[string]string{"from before": recording, "of now": policyVersion(ResolveSite(h.deps.Replay, input)), "none": ""} {
		for _, page := range []string{"0", "1"} {
			query := "?s=site-public&q=1&p=" + page + "&c=1&v=" + version
			if response := request(http.MethodPost, "/api/replay/chunk"+query, string(gzipBody(t, []byte("{}\n"))), http.HandlerFunc(h.Chunk)); response.Code < 400 {
				t.Errorf("a part with the version %s, page %s: status = %d", name, page, response.Code)
			}
			request(http.MethodPut, "/api/replay/css/hash"+query, "", css)
		}
	}
	if len(blob.bodies) != 0 {
		t.Fatalf("%d parts stored, want 0", len(blob.bodies))
	}
}

// A part that is on its way when consent becomes never is refused because its version of the
// settings is not the current one, as after every other change of them. What never itself does
// is in TestNobodyIsRecordedWhenConsentIsNever.
func TestAPartFromBeforeConsentBecameNever(t *testing.T) {
	h, sessions, blob, _, visitorID := newReplayTestHandler(t, replayInput(100))
	touchReplaySession(t, sessions, visitorID)
	version := policyVersion(ResolveSite(h.deps.Replay, replayInput(100)))
	body := gzipBody(t, []byte("{}\n"))
	request := httptest.NewRequest(http.MethodPost, "/api/replay/chunk?s=site-public&q=0&p=1&v="+version, &replayReadHook{Reader: bytes.NewReader(body), before: func() {
		registry := h.deps.Sites.(replayTestRegistry)
		registry.site.Replay.Consent = ptr("never")
		h.deps.Sites = registry
	}})
	request.ContentLength = int64(len(body))
	request.RemoteAddr = "192.0.2.1:1234"
	request.Header.Set("User-Agent", "test-agent")
	response := httptest.NewRecorder()
	h.Chunk(response, request)
	if response.Code != http.StatusForbidden || len(blob.bodies) != 0 {
		t.Fatalf("status = %d, %d parts stored; want 403, 0", response.Code, len(blob.bodies))
	}
}

func TestStartOffWhenDiskGuardTripped(t *testing.T) {
	h, _, _, _, _ := newReplayTestHandler(t, replayInput(100), WithDiskGuard(func() bool { return true }))
	response := requestStart(t, h, "https://supermetry.com/page", "192.0.2.1:1234", "test-agent")
	if response.Code != http.StatusOK || decodeStart(t, response).Mode != "off" {
		t.Fatalf("status/body = %d/%s, want 200 with off", response.Code, response.Body.String())
	}
}

func TestStartRejectsOriginOutsideSite(t *testing.T) {
	h, _, _, _, _ := newReplayTestHandler(t, replayInput(100))
	response := requestStartWithOrigin(t, h, "https://supermetry.com/page", "https://attacker.example", "192.0.2.1:1234", "test-agent")
	if response.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", response.Code)
	}
}

func TestSamplingStableAcrossMidnightWindow(t *testing.T) {
	now := time.Date(2026, 10, 9, 0, 5, 0, 0, time.UTC)
	currentSalt := bytes.Repeat([]byte{1}, 32)
	previousSalt := bytes.Repeat([]byte{2}, 32)
	var ip string
	for candidate := 1; candidate < 255; candidate++ {
		ip = "192.0.2." + itoa(candidate)
		current := salts.VisitorID(currentSalt, 7, ip, "midnight-agent")
		previous := salts.VisitorID(previousSalt, 7, ip, "midnight-agent")
		if !Sampled(current, 15) && Sampled(previous, 15) {
			break
		}
		ip = ""
	}
	if ip == "" {
		t.Fatal("failed to find deterministic previous-day sample fixture")
	}
	h, _, _, _, _ := newReplayTestHandlerAt(t, replayInput(15), now, currentSalt, previousSalt)
	response := requestStart(t, h, "https://supermetry.com/page", ip+":1234", "midnight-agent")
	if got := decodeStart(t, response).Mode; got != "full" {
		t.Fatalf("mode = %q, want full when previous visitor ID is sampled", got)
	}
}

func TestChunkRejectsNonGzip(t *testing.T) {
	h, _, _, _, _ := newReplayTestHandler(t, replayInput(100))
	before := health.ReplayRejected.Load()
	response := requestChunk(h, 0, true, "", []byte("not gzip"), "192.0.2.1:1234", "test-agent")
	if response.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", response.Code)
	}
	if got := health.ReplayRejected.Load() - before; got != 1 {
		t.Fatalf("ReplayRejected delta = %d, want 1", got)
	}
	assertCORS(t, response)
}

func TestChunkRejectsOversize(t *testing.T) {
	h, _, blob, _, _ := newReplayTestHandler(t, replayInput(100))
	body := make([]byte, maxChunkBytes+1)
	body[0], body[1] = 0x1f, 0x8b
	response := requestChunk(h, 0, true, "", body, "192.0.2.1:1234", "test-agent")
	if response.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("status = %d, want 413", response.Code)
	}
	if len(blob.keys) != 0 {
		t.Fatalf("oversize body wrote %d blobs", len(blob.keys))
	}
}

func TestSiteByteBudgetIsolatedAndRefillsWithInjectedClock(t *testing.T) {
	now := time.Date(2026, 10, 10, 0, 0, 0, 0, time.UTC)
	budget := newSiteByteBudget(10, time.Minute)
	if !budget.Allow(7, 6, now) || budget.Allow(7, 5, now) {
		t.Fatal("site 7 budget did not trip at ten bytes")
	}
	if !budget.Allow(8, 10, now) {
		t.Fatal("site 7 usage reduced site 8 allowance")
	}
	now = now.Add(30 * time.Second)
	if !budget.Allow(7, 5, now) {
		t.Fatal("rolling budget did not refill with elapsed time")
	}
}

func TestChunkSiteByteBudgetDropIsCounted(t *testing.T) {
	h, sessions, blob, _, visitorID := newReplayTestHandler(t, replayInput(100), WithSiteByteBudget(1, time.Minute))
	touchReplaySession(t, sessions, visitorID)
	before := health.ReplayDropped.Load()
	response := requestChunk(h, 0, true, "", gzipBody(t, []byte("chunk")), "192.0.2.1:1234", "test-agent")
	if response.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503", response.Code)
	}
	if got := health.ReplayDropped.Load() - before; got != 1 {
		t.Fatalf("ReplayDropped delta = %d, want 1", got)
	}
	if len(blob.keys) != 0 {
		t.Fatalf("budgeted chunk wrote %d blobs", len(blob.keys))
	}
}

func TestChunkRejectsOriginOutsideSite(t *testing.T) {
	h, sessions, blob, _, visitorID := newReplayTestHandler(t, replayInput(100))
	touchReplaySession(t, sessions, visitorID)
	response := requestChunkWithOrigin(h, 0, true, "", gzipBody(t, []byte("chunk")), "https://attacker.example", "192.0.2.1:1234", "test-agent")
	if response.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, want 400", response.Code)
	}
	if len(blob.keys) != 0 {
		t.Fatalf("cross-origin upload wrote %d blobs", len(blob.keys))
	}
}

func TestChunkStrictOriginDropsMissingOrigin(t *testing.T) {
	h, sessions, blob, _, visitorID := newReplayTestHandler(t, replayInput(100))
	registry := h.deps.Sites.(replayTestRegistry)
	registry.site.StrictOrigin = true
	h.deps.Sites = registry
	touchReplaySession(t, sessions, visitorID)
	before := health.IngestOriginRejected.Load()

	response := requestChunk(h, 0, true, "", gzipBody(t, []byte("chunk")), "192.0.2.1:1234", "test-agent")

	if response.Code != http.StatusAccepted {
		t.Fatalf("status = %d, want 202", response.Code)
	}
	if len(blob.keys) != 0 {
		t.Fatalf("strict-origin drop wrote %d blobs", len(blob.keys))
	}
	if got := health.IngestOriginRejected.Load() - before; got != 1 {
		t.Fatalf("IngestOriginRejected delta = %d, want 1", got)
	}
}

func TestChunkStrictOriginAcceptsAllowedReferer(t *testing.T) {
	h, sessions, blob, _, visitorID := newReplayTestHandler(t, replayInput(100))
	registry := h.deps.Sites.(replayTestRegistry)
	registry.site.StrictOrigin = true
	h.deps.Sites = registry
	touchReplaySession(t, sessions, visitorID)
	request := newChunkRequest(t, h, gzipBody(t, []byte("chunk")))
	request.Header.Set("Referer", "https://supermetry.com/page")
	response := httptest.NewRecorder()

	h.Chunk(response, request)

	if response.Code != http.StatusAccepted || len(blob.keys) != 1 {
		t.Fatalf("status/writes = %d/%d, want 202/1", response.Code, len(blob.keys))
	}
}

func TestChunkStrictOriginPrefersOriginOverReferer(t *testing.T) {
	h, sessions, blob, _, visitorID := newReplayTestHandler(t, replayInput(100))
	registry := h.deps.Sites.(replayTestRegistry)
	registry.site.StrictOrigin = true
	h.deps.Sites = registry
	touchReplaySession(t, sessions, visitorID)
	request := newChunkRequest(t, h, gzipBody(t, []byte("chunk")))
	request.Header.Set("Origin", "https://attacker.example")
	request.Header.Set("Referer", "https://supermetry.com/page")
	response := httptest.NewRecorder()

	h.Chunk(response, request)

	if response.Code != http.StatusAccepted || len(blob.keys) != 0 {
		t.Fatalf("status/writes = %d/%d, want 202/0", response.Code, len(blob.keys))
	}
}

func TestCSSStrictOriginUsesOriginThenReferer(t *testing.T) {
	input := replayInput(100)
	site := sites.Site{ID: 7, PublicID: "site-public", AllowedHosts: []string{"supermetry.com"}, StrictOrigin: true, Replay: input}
	registry := replayTestRegistry{site: site}
	var calls int
	next := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { calls++; w.WriteHeader(http.StatusNoContent) })
	env := config.ReplayEnv{Enabled: true}
	handler := CollectionGuard(registry, env, next)
	target := "/api/replay/css/hash?s=site-public&v=" + policyVersion(ResolveSite(env, input))
	before := health.IngestOriginRejected.Load()

	missing := httptest.NewRecorder()
	handler.ServeHTTP(missing, httptest.NewRequest(http.MethodPut, target, nil))
	if missing.Code != http.StatusForbidden || calls != 0 {
		t.Fatalf("missing origin status/calls = %d/%d, want 403/0", missing.Code, calls)
	}
	if got := health.IngestOriginRejected.Load() - before; got != 1 {
		t.Fatalf("IngestOriginRejected delta = %d, want 1", got)
	}

	allowedRequest := httptest.NewRequest(http.MethodPut, target, nil)
	allowedRequest.Header.Set("Referer", "https://supermetry.com/page")
	allowed := httptest.NewRecorder()
	handler.ServeHTTP(allowed, allowedRequest)
	if allowed.Code != http.StatusNoContent || calls != 1 {
		t.Fatalf("allowed referer status/calls = %d/%d, want 204/1", allowed.Code, calls)
	}
}

func TestChunkRejectsUnsampledWithoutTrigger(t *testing.T) {
	_, _, _, _, visitorID := newReplayTestHandler(t, replayInput(100))
	h, sessions, blob, _, _ := newReplayTestHandler(t, replayInput(lowestRate(t, visitorID)-1))
	touchReplaySession(t, sessions, visitorID)
	response := requestChunk(h, 0, true, "", gzipBody(t, []byte("chunk")), "192.0.2.1:1234", "test-agent")
	if response.Code != http.StatusForbidden {
		t.Fatalf("status = %d, want 403", response.Code)
	}
	if len(blob.keys) != 0 {
		t.Fatalf("unsampled upload wrote %d blobs", len(blob.keys))
	}
}

func TestChunkAllowsSampledContinuation(t *testing.T) {
	h, sessions, blob, _, visitorID := newReplayTestHandler(t, replayInput(100))
	touchReplaySession(t, sessions, visitorID)
	body := gzipBody(t, []byte("chunk"))
	if response := requestChunk(h, 0, true, "error", body, "192.0.2.1:1234", "test-agent"); response.Code != http.StatusAccepted {
		t.Fatalf("trigger status = %d, want 202", response.Code)
	}
	if response := requestChunk(h, 1, false, "", body, "192.0.2.1:1234", "test-agent"); response.Code != http.StatusAccepted {
		t.Fatalf("continuation status = %d, want 202", response.Code)
	}
	if len(blob.keys) != 2 {
		t.Fatalf("triggered appends = %d, want 2", len(blob.keys))
	}
}

func TestChunkDropsWhenSemaphoreFull(t *testing.T) {
	h, sessions, blob, _, visitorID := newReplayTestHandler(t, replayInput(100), WithUploadConcurrency(1))
	touchReplaySession(t, sessions, visitorID)
	body := gzipBody(t, []byte("first"))
	blob.entered = make(chan struct{}, 1)
	blob.release = make(chan struct{})
	firstDone := make(chan *httptest.ResponseRecorder, 1)
	go func() { firstDone <- requestChunk(h, 0, true, "", body, "192.0.2.1:1234", "test-agent") }()
	<-blob.entered
	before := health.ReplayDropped.Load()
	second := requestChunk(h, 1, false, "", body, "192.0.2.1:1234", "test-agent")
	if second.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503", second.Code)
	}
	if got := health.ReplayDropped.Load() - before; got != 1 {
		t.Fatalf("ReplayDropped delta = %d, want 1", got)
	}
	close(blob.release)
	if response := <-firstDone; response.Code != http.StatusAccepted {
		t.Fatalf("first upload status = %d, want 202", response.Code)
	}
}

func TestChunkWithoutAPlaceInTheIndexIsNotStored(t *testing.T) {
	h, sessions, blob, index, visitorID := newReplayTestHandler(t, replayInput(100))
	touchReplaySession(t, sessions, visitorID)
	body := gzipBody(t, []byte("chunk"))
	index.full = true
	before := health.ReplayDropped.Load()
	if response := requestChunk(h, 0, true, "", body, "192.0.2.1:1234", "test-agent"); response.Code != http.StatusServiceUnavailable {
		t.Fatalf("status = %d, want 503", response.Code)
	}
	if got := health.ReplayDropped.Load() - before; got != 1 || len(blob.keys) != 0 || len(index.updates) != 0 {
		t.Fatalf("%d dropped, %d files and %d entries, want 1, 0 and 0", got, len(blob.keys), len(index.updates))
	}
	index.full = false
	if response := requestChunk(h, 0, true, "", body, "192.0.2.1:1234", "test-agent"); response.Code != http.StatusAccepted {
		t.Fatalf("status = %d, want 202", response.Code)
	}
}

func TestChunkNoLiveSessionDropped(t *testing.T) {
	h, _, blob, index, _ := newReplayTestHandler(t, replayInput(100))
	before := health.ReplayNoSession.Load()
	response := requestChunk(h, 0, true, "", gzipBody(t, []byte("chunk")), "192.0.2.1:1234", "test-agent")
	if response.Code != http.StatusAccepted {
		t.Fatalf("status = %d, want 202", response.Code)
	}
	if got := health.ReplayNoSession.Load() - before; got != 1 {
		t.Fatalf("ReplayNoSession delta = %d, want 1", got)
	}
	if len(blob.keys) != 0 || len(index.updates) != 0 {
		t.Fatalf("no-session upload wrote blobs=%d index=%d", len(blob.keys), len(index.updates))
	}
}

func TestChunkDropsTombstonedProfileSession(t *testing.T) {
	h, sessions, blob, index, visitorID := newReplayTestHandler(t, replayInput(100))
	result := touchReplaySession(t, sessions, visitorID)
	if !sessions.LinkProfile(7, result.SessionID, "customer-1") {
		t.Fatal("link profile")
	}
	sessions.TombstoneProfile(7, sha256.Sum256([]byte("customer-1")))
	response := requestChunk(h, 0, true, "", gzipBody(t, []byte("chunk")), "192.0.2.1:1234", "test-agent")
	if response.Code != http.StatusAccepted {
		t.Fatalf("status = %d, want privacy-preserving 202", response.Code)
	}
	if len(blob.keys) != 0 || len(index.updates) != 0 {
		t.Fatalf("tombstoned session wrote blobs=%d index=%d", len(blob.keys), len(index.updates))
	}
}

func TestChunkRecordingDuration(t *testing.T) {
	for _, test := range []struct {
		name    string
		offsets []time.Duration
		want    time.Duration
	}{
		{"one upload", []time.Duration{-8 * time.Second, 0}, 8 * time.Second},
		{"delayed upload", []time.Duration{-9 * time.Second, -time.Second}, 8 * time.Second},
		{"outside window", []time.Duration{-time.Hour, -8 * time.Second, 0, time.Hour}, 8 * time.Second},
		{"missing timestamps", nil, 0},
	} {
		t.Run(test.name, func(t *testing.T) {
			h, sessions, _, index, visitor := newReplayTestHandler(t, replayInput(100))
			now := h.clock.Now()
			sessions.Touch(session.Hit{SiteID: 7, Retention: 30, TS: now.Add(-session.IdleTimeout), LocalDay: salts.LocalDay(now, time.UTC), VisitorID: visitor})
			var events bytes.Buffer
			events.WriteString("{}\n")
			fmt.Fprintf(&events, `{"type":2,"data":"%s","timestamp":%d}`+"\n", strings.Repeat("x", 70<<10), now.UnixMilli())
			for _, offset := range test.offsets {
				fmt.Fprintf(&events, `{"type":3,"data":{},"timestamp":%d}`+"\n", now.Add(offset).UnixMilli())
			}
			response := requestChunk(h, 0, true, "", gzipBody(t, events.Bytes()), "192.0.2.1:1234", "test-agent")
			if response.Code != http.StatusAccepted || len(index.updates) != 1 {
				t.Fatalf("status %d, %d updates", response.Code, len(index.updates))
			}
			pending := make(map[indexKey]indexRow)
			started := make(map[indexKey]sessionStart)
			update := index.updates[0]
			key := indexKey{siteID: update.SiteID, sessionID: update.SessionID}
			coalesceIndexUpdate(pending, started, update)
			row := pending[key]
			if !row.lastSeenAt.Equal(now) || row.lastSeenAt.Sub(row.startedAt) != test.want {
				t.Errorf("bounds %v to %v, want %v ending at %v", row.startedAt, row.lastSeenAt, test.want, now)
			}
			coalesceIndexUpdate(pending, started, IndexUpdate{SiteID: update.SiteID, SessionID: update.SessionID, At: now.Add(time.Minute)})
			if got := pending[key].lastSeenAt.Sub(pending[key].startedAt); got != time.Minute+test.want {
				t.Errorf("after second upload got %v, want %v", got, time.Minute+test.want)
			}
		})
	}
}

func TestSingleChunkDurationFilter(t *testing.T) {
	pool, day := restartFixture(t)
	update := IndexUpdate{SiteID: 1, SessionID: 7, Day: day, At: day.Add(time.Minute), Captured: 8 * time.Second, Bytes: 10, Page: true}
	runWriter(t, pool, update)
	minimum := int64(5)
	check := func(seconds int64) {
		t.Helper()
		result, err := List(t.Context(), pool, ListFilter{SiteID: 1, From: day, To: day, MinDuration: &minimum, Limit: 10, TotalCap: 10})
		if err != nil {
			t.Fatal(err)
		}
		if result.Total != 1 || len(result.Items) != 1 || result.Items[0].DurationS != seconds {
			t.Fatalf("got %+v, want one recording of %d seconds", result, seconds)
		}
	}
	check(8)
	// After a restart a buffered page can overlap the existing recording.
	update.At = update.At.Add(time.Second)
	update.Captured = 12 * time.Second
	runWriter(t, pool, update)
	check(9)
}

func TestChunkJoinsLiveSessionAcrossPages(t *testing.T) {
	h, sessions, blob, index, visitorID := newReplayTestHandler(t, replayInput(100))
	result := touchReplaySession(t, sessions, visitorID)
	body := gzipBody(t, []byte("chunk"))
	beforeBytes := health.ReplayBytes.Load()
	for page := 0; page < 3; page++ {
		response := requestChunk(h, 0, true, "", body, "192.0.2.1:1234", "test-agent")
		if response.Code != http.StatusAccepted {
			t.Fatalf("page %d status = %d, want 202", page, response.Code)
		}
	}
	if len(blob.keys) != 3 {
		t.Fatalf("blob appends = %d, want 3", len(blob.keys))
	}
	for _, key := range blob.keys {
		if key != blob.keys[0] {
			t.Fatalf("blob keys = %v, want one session key", blob.keys)
		}
	}
	if want := SessionKey(7, time.Date(2026, 10, 8, 0, 0, 0, 0, time.UTC), result.SessionID); blob.keys[0] != want {
		t.Fatalf("blob key = %q, want %q", blob.keys[0], want)
	}
	var pages int
	for _, update := range index.updates {
		if update.SessionID != result.SessionID {
			t.Fatalf("index session = %d, want %d", update.SessionID, result.SessionID)
		}
		if update.Page {
			pages++
		}
	}
	if pages != 3 {
		t.Fatalf("indexed pages = %d, want 3", pages)
	}
	if got := health.ReplayBytes.Load() - beforeBytes; got != uint64(3*len(body)) {
		t.Fatalf("ReplayBytes delta = %d, want %d", got, 3*len(body))
	}
}

func TestChunkDoesNotMutateAnalyticsSession(t *testing.T) {
	h, sessions, _, _, visitorID := newReplayTestHandler(t, replayInput(100))
	result := touchReplaySession(t, sessions, visitorID)
	initial := sessions.Dirty(1)
	if len(initial) != 1 || initial[0].SessionID != result.SessionID || initial[0].Pageviews != 1 {
		t.Fatalf("initial session = %+v", initial)
	}
	response := requestChunk(h, 0, true, "", gzipBody(t, []byte("chunk")), "192.0.2.1:1234", "test-agent")
	if response.Code != http.StatusAccepted {
		t.Fatalf("status = %d, want 202", response.Code)
	}
	if dirty := sessions.Dirty(1); len(dirty) != 0 {
		t.Fatalf("replay chunk dirtied analytics session: %+v", dirty)
	}
}

func TestChunkRejectsOutOfOrderSequence(t *testing.T) {
	h, sessions, blob, _, visitorID := newReplayTestHandler(t, replayInput(100))
	touchReplaySession(t, sessions, visitorID)
	body := gzipBody(t, []byte("chunk"))
	if response := requestChunk(h, 0, true, "", body, "192.0.2.1:1234", "test-agent"); response.Code != http.StatusAccepted {
		t.Fatalf("first status = %d, want 202", response.Code)
	}
	if response := requestChunk(h, 1, false, "", body, "192.0.2.1:1234", "test-agent"); response.Code != http.StatusAccepted {
		t.Fatalf("next status = %d, want 202", response.Code)
	}
	if response := requestChunk(h, 1, false, "", body, "192.0.2.1:1234", "test-agent"); response.Code != http.StatusBadRequest {
		t.Fatalf("duplicate status = %d, want 400", response.Code)
	}
	if response := requestChunk(h, 0, false, "", body, "192.0.2.1:1234", "test-agent"); response.Code != http.StatusBadRequest {
		t.Fatalf("backwards status = %d, want 400", response.Code)
	}
	if len(blob.keys) != 2 {
		t.Fatalf("blob appends = %d, want 2", len(blob.keys))
	}
}

func TestChunkJoinsLiveSessionAcrossMidnight(t *testing.T) {
	now := time.Date(2026, 10, 9, 0, 5, 0, 0, time.UTC)
	currentSalt := bytes.Repeat([]byte{1}, 32)
	previousSalt := bytes.Repeat([]byte{2}, 32)
	h, sessions, blob, _, _ := newReplayTestHandlerAt(t, replayInput(100), now, currentSalt, previousSalt)
	previousVisitorID := salts.VisitorID(previousSalt, 7, "192.0.2.1", "test-agent")
	started := now.Add(-6 * time.Minute)
	result := sessions.Touch(session.Hit{
		SiteID: 7, Retention: 30, TS: started, LocalDay: salts.LocalDay(started, time.UTC), VisitorID: previousVisitorID,
	})
	response := requestChunk(h, 0, true, "", gzipBody(t, []byte("chunk")), "192.0.2.1:1234", "test-agent")
	if response.Code != http.StatusAccepted {
		t.Fatalf("status = %d, want 202", response.Code)
	}
	want := SessionKey(7, salts.LocalDay(started, time.UTC), result.SessionID)
	if len(blob.keys) != 1 || blob.keys[0] != want {
		t.Fatalf("blob keys = %v, want [%q]", blob.keys, want)
	}
}

type movingReplayClock struct{ now time.Time }

func (c *movingReplayClock) Now() time.Time { return c.now }

// A visit from 23:50 to 01:10 has one file, that of the day on which it began.
func TestChunksAfterMidnightStayInTheFileOfTheVisit(t *testing.T) {
	kathmandu := time.FixedZone("UTC+5:45", 5*60*60+45*60)
	newYork := time.FixedZone("UTC-5", -5*60*60)
	first, second := time.Date(2026, 10, 8, 0, 0, 0, 0, time.UTC), time.Date(2026, 10, 9, 0, 0, 0, 0, time.UTC)
	for name, test := range map[string]struct {
		zone    *time.Location
		restart int // minutes after midnight, 0 for none
	}{
		"UTC":                       {time.UTC, 0},
		"east of UTC":               {kathmandu, 0},
		"west of UTC":               {newYork, 0},
		"restart at 00:20":          {time.UTC, 20},
		"restart at 00:20, in west": {newYork, 20},
	} {
		t.Run(name, func(t *testing.T) {
			midnight := time.Date(2026, 10, 9, 0, 0, 0, 0, test.zone)
			clock := &movingReplayClock{}
			memory := session.NewMemory(4, clock)
			blob, index := &replayTestBlob{}, &replayTestIndex{}
			site := sites.Site{ID: 7, PublicID: "site-public", TZ: test.zone, Retention: 30, AllowedHosts: []string{"supermetry.com"}, Replay: replayInput(100)}
			saltStore := replayTestSalts{first: bytes.Repeat([]byte{2}, 32), second: bytes.Repeat([]byte{1}, 32)}
			start := func() *Handler {
				return NewHandler(HandlerDeps{
					Sites: replayTestRegistry{site: site}, Salts: saltStore, Sessions: memory,
					Blobs: blob, Index: index, Replay: config.ReplayEnv{Enabled: true},
				}, WithClock(clock))
			}
			h := start()
			var visit int64
			chunks := 0
			for minute := -10; minute <= 70; minute += 10 {
				clock.now = midnight.Add(time.Duration(minute) * time.Minute)
				if test.restart != 0 && minute == test.restart {
					stored := memory.Dirty(10)
					memory = session.NewMemory(4, clock)
					memory.Restore(stored)
					h = start()
				}
				hit := session.Hit{SiteID: site.ID, Retention: site.Retention, TS: clock.now, LocalDay: salts.LocalDay(clock.now, site.TZ)}
				var ok bool
				if hit.VisitorID, hit.PrevVisitorID, ok = h.visitorIDs(site, netip.MustParseAddr("192.0.2.1"), "test-agent", clock.now); !ok {
					t.Fatal("no salt")
				}
				result := memory.Touch(hit)
				if visit == 0 {
					visit = result.SessionID
				} else if result.SessionID != visit {
					t.Fatalf("minute %d: another visit began", minute)
				}
				response := requestChunk(h, chunks, chunks == 0 || minute == test.restart, "", gzipBody(t, []byte("chunk")), "192.0.2.1:1234", "test-agent")
				if response.Code != http.StatusAccepted {
					t.Fatalf("minute %d: status = %d, want 202", minute, response.Code)
				}
				chunks++
			}
			if len(blob.keys) != chunks || len(index.updates) != chunks {
				t.Fatalf("%d parts and %d index entries, want %d", len(blob.keys), len(index.updates), chunks)
			}
			want := SessionKey(site.ID, first, visit)
			for i, key := range blob.keys {
				update := index.updates[i]
				if key != want || SessionKey(site.ID, update.Day, update.SessionID) != want {
					t.Errorf("part %d is in %q with the index day %s, want %q", i, key, update.Day.Format(time.DateOnly), want)
				}
			}
		})
	}
}

// After 00:30 nobody knows the visitor number of the day before any more. A server
// that restarts then starts a new visit, which has its own file.
func TestChunksAfterARestartAt0040BelongToTheNewVisit(t *testing.T) {
	first, second := time.Date(2026, 10, 8, 0, 0, 0, 0, time.UTC), time.Date(2026, 10, 9, 0, 0, 0, 0, time.UTC)
	currentSalt, previousSalt := bytes.Repeat([]byte{1}, 32), bytes.Repeat([]byte{2}, 32)
	h, sessions, blob, _, visitor := newReplayTestHandlerAt(t, replayInput(100), second.Add(40*time.Minute), currentSalt, previousSalt)
	sessions.Restore([]session.Snapshot{{
		SiteID: 7, Retention: 30, SessionID: 99, VisitorID: salts.VisitorID(previousSalt, 7, "192.0.2.1", "test-agent"),
		Start: second.Add(-10 * time.Minute), Last: second.Add(35 * time.Minute), LocalDay: first, Pageviews: 1,
	}})
	send := func() {
		t.Helper()
		if response := requestChunk(h, 0, true, "", gzipBody(t, []byte("chunk")), "192.0.2.1:1234", "test-agent"); response.Code != http.StatusAccepted {
			t.Fatalf("status = %d, want 202", response.Code)
		}
	}
	send()
	if len(blob.keys) != 0 {
		t.Fatalf("blob keys = %v before the visit goes on, want none", blob.keys)
	}
	visit := sessions.Touch(session.Hit{SiteID: 7, Retention: 30, TS: second.Add(40 * time.Minute), LocalDay: second, VisitorID: visitor})
	send()
	if want := SessionKey(7, second, visit.SessionID); len(blob.keys) != 1 || blob.keys[0] != want || visit.SessionID == 99 {
		t.Fatalf("blob keys = %v, want [%q]", blob.keys, want)
	}
}

// The sample rate chooses a visit by the visitor number that it began with, so its
// recording goes on after 00:30. The number of the new day alone counts as before.
func TestAChosenVisitIsRecordedAfterMidnightToo(t *testing.T) {
	const rate = 15
	midnight := time.Date(2026, 10, 9, 0, 0, 0, 0, time.UTC)
	currentSalt, previousSalt := bytes.Repeat([]byte{1}, 32), bytes.Repeat([]byte{2}, 32)
	for name, test := range map[string]struct {
		before, after bool // whether the numbers of the two days are chosen
		began         bool // whether the visit began before midnight
		mode          string
		status        int
	}{
		"chosen before midnight":              {true, false, true, "full", http.StatusAccepted},
		"not chosen":                          {false, false, true, "off", http.StatusForbidden},
		"chosen by the number of the new day": {false, true, true, "full", http.StatusAccepted},
		"a visit of the new day":              {true, false, false, "off", http.StatusForbidden},
	} {
		t.Run(name, func(t *testing.T) {
			var ip string
			var current, previous int64
			for candidate := 1; candidate < 255 && ip == ""; candidate++ {
				address := "192.0.2." + itoa(candidate)
				current = salts.VisitorID(currentSalt, 7, address, "test-agent")
				previous = salts.VisitorID(previousSalt, 7, address, "test-agent")
				if Sampled(previous, rate) == test.before && Sampled(current, rate) == test.after {
					ip = address
				}
			}
			if ip == "" {
				t.Fatal("no address fits the case")
			}
			now := midnight.Add(45 * time.Minute)
			h, sessions, blob, _, _ := newReplayTestHandlerAt(t, replayInput(rate), now, currentSalt, previousSalt)
			day := midnight
			if test.began {
				day = midnight.AddDate(0, 0, -1)
				sessions.Touch(session.Hit{SiteID: 7, Retention: 30, TS: midnight.Add(-10 * time.Minute), LocalDay: day, VisitorID: previous})
				sessions.Touch(session.Hit{SiteID: 7, Retention: 30, TS: midnight.Add(18 * time.Minute), LocalDay: midnight, VisitorID: current, PrevVisitorID: previous})
			}
			visit := sessions.Touch(session.Hit{SiteID: 7, Retention: 30, TS: now, LocalDay: midnight, VisitorID: current})
			if got := decodeStart(t, requestStart(t, h, "https://supermetry.com/page", ip+":1234", "test-agent")).Mode; got != test.mode {
				t.Errorf("mode = %q, want %q", got, test.mode)
			}
			if got := requestChunk(h, 0, true, "", gzipBody(t, []byte("chunk")), ip+":1234", "test-agent").Code; got != test.status {
				t.Errorf("status = %d, want %d", got, test.status)
			}
			if test.status == http.StatusAccepted && (len(blob.keys) != 1 || blob.keys[0] != SessionKey(7, day, visit.SessionID)) {
				t.Errorf("blob keys = %v, want the file of the visit on %s", blob.keys, day.Format(time.DateOnly))
			}
		})
	}
}

func BenchmarkChunk64KB(b *testing.B) {
	now := time.Date(2026, 10, 8, 12, 0, 0, 0, time.UTC)
	clock := replayTestClock{now: now}
	salt := bytes.Repeat([]byte{1}, 32)
	site := sites.Site{
		ID: 7, PublicID: "site-public", TZ: time.UTC, Retention: 30,
		AllowedHosts: []string{"supermetry.com"}, Replay: replayInput(100),
	}
	sessions := session.NewMemory(1, clock)
	h := NewHandler(HandlerDeps{
		Sites: replayTestRegistry{site: site}, Salts: replayTestSalts{salts.LocalDay(now, time.UTC): salt}, Sessions: sessions,
		Blobs: benchmarkBlob{}, Index: benchmarkIndex{}, Replay: config.ReplayEnv{Enabled: true},
	}, WithClock(clock), WithSiteByteBudget(1<<50, time.Minute))
	visitorID := salts.VisitorID(salt, site.ID, "192.0.2.1", "test-agent")
	touchReplaySession(b, sessions, visitorID)
	body := make([]byte, 64<<10)
	body[0], body[1] = 0x1f, 0x8b
	target, err := url.Parse("/api/replay/chunk?s=site-public&q=0&p=1&v=" + policyVersion(ResolveSite(h.deps.Replay, site.Replay)))
	if err != nil {
		b.Fatal(err)
	}
	reader := &benchmarkBody{body: body}
	request := &http.Request{
		Method: http.MethodPost, URL: target, Body: reader, ContentLength: int64(len(body)),
		RemoteAddr: "192.0.2.1:1234", Header: http.Header{"User-Agent": []string{"test-agent"}},
	}
	response := &benchmarkResponse{header: make(http.Header)}
	b.ReportAllocs()
	b.SetBytes(int64(len(body)))
	b.ResetTimer()
	for range b.N {
		reader.offset = 0
		response.status = 0
		h.Chunk(response, request)
		if response.status != http.StatusAccepted {
			b.Fatalf("status = %d", response.status)
		}
	}
}

type benchmarkBlob struct{}

func (benchmarkBlob) Append(_ context.Context, _ string, body io.Reader) (int64, error) {
	return io.Copy(io.Discard, body)
}
func (benchmarkBlob) Open(context.Context, string) (io.ReadCloser, error) { return nil, nil }
func (benchmarkBlob) PutIfAbsent(context.Context, string, io.Reader) (bool, error) {
	return false, nil
}
func (benchmarkBlob) List(context.Context, string) ([]BlobInfo, error)    { return nil, nil }
func (benchmarkBlob) DeletePrefix(context.Context, string) (int64, error) { return 0, nil }
func (benchmarkBlob) Delete(context.Context, string) (int64, error)       { return 0, nil }

type benchmarkIndex struct{}

func (benchmarkIndex) Reserve() bool { return true }
func (benchmarkIndex) Recorded(context.Context, int32, int64, time.Time) (bool, error) {
	return true, nil
}
func (benchmarkIndex) Release()        {}
func (benchmarkIndex) Add(IndexUpdate) {}

type benchmarkBody struct {
	body   []byte
	offset int
}

func (r *benchmarkBody) Read(destination []byte) (int, error) {
	if r.offset == len(r.body) {
		return 0, io.EOF
	}
	n := copy(destination, r.body[r.offset:])
	r.offset += n
	return n, nil
}
func (*benchmarkBody) Close() error { return nil }

type benchmarkResponse struct {
	header http.Header
	status int
}

func (w *benchmarkResponse) Header() http.Header          { return w.header }
func (*benchmarkResponse) Write(body []byte) (int, error) { return len(body), nil }
func (w *benchmarkResponse) WriteHeader(status int)       { w.status = status }

type startWire struct {
	Version string `json:"v"`
	Mode    string `json:"m"`
}

func decodeStart(t testing.TB, response *httptest.ResponseRecorder) startWire {
	t.Helper()
	var wire startWire
	if err := json.Unmarshal(response.Body.Bytes(), &wire); err != nil {
		t.Fatal(err)
	}
	return wire
}

func newReplayTestHandler(t testing.TB, input sites.ReplaySiteInput, options ...HandlerOption) (*Handler, *session.Memory, *replayTestBlob, *replayTestIndex, int64) {
	t.Helper()
	now := time.Date(2026, 10, 8, 12, 0, 0, 0, time.UTC)
	salt := bytes.Repeat([]byte{1}, 32)
	return newReplayTestHandlerAt(t, input, now, salt, bytes.Repeat([]byte{2}, 32), options...)
}

func newReplayTestHandlerAt(t testing.TB, input sites.ReplaySiteInput, now time.Time, currentSalt, previousSalt []byte, options ...HandlerOption) (*Handler, *session.Memory, *replayTestBlob, *replayTestIndex, int64) {
	t.Helper()
	clock := replayTestClock{now: now}
	sessions := session.NewMemory(1, clock)
	blob := &replayTestBlob{}
	index := &replayTestIndex{}
	site := sites.Site{
		ID: 7, PublicID: "site-public", TZ: time.UTC, Retention: 30,
		AllowedHosts: []string{"supermetry.com"}, Replay: input,
	}
	day := salts.LocalDay(now, site.TZ)
	saltStore := replayTestSalts{day: currentSalt, day.AddDate(0, 0, -1): previousSalt}
	h := NewHandler(HandlerDeps{
		Sites: replayTestRegistry{site: site}, Salts: saltStore, Sessions: sessions,
		Blobs: blob, Index: index, Replay: config.ReplayEnv{Enabled: true},
	}, append([]HandlerOption{WithClock(clock)}, options...)...)
	visitorID := salts.VisitorID(currentSalt, site.ID, "192.0.2.1", "test-agent")
	return h, sessions, blob, index, visitorID
}

func replayInput(rate int) sites.ReplaySiteInput {
	return sites.ReplaySiteInput{Enabled: true, SampleRate: &rate}
}

func touchReplaySession(t testing.TB, sessions *session.Memory, visitorID int64) session.Result {
	t.Helper()
	now := time.Date(2026, 10, 8, 12, 0, 0, 0, time.UTC)
	result := sessions.Touch(session.Hit{
		SiteID: 7, Retention: 30, TS: now, LocalDay: salts.LocalDay(now, time.UTC), VisitorID: visitorID,
	})
	if result.SessionID == 0 {
		t.Fatal("failed to create live session")
	}
	return result
}

func requestStart(t testing.TB, h *Handler, pageURL, remoteAddr, userAgent string) *httptest.ResponseRecorder {
	return requestStartWithOrigin(t, h, pageURL, "", remoteAddr, userAgent)
}

func requestStartWithOrigin(t testing.TB, h *Handler, pageURL, origin, remoteAddr, userAgent string) *httptest.ResponseRecorder {
	t.Helper()
	body, err := json.Marshal(map[string]string{"s": "site-public", "u": pageURL})
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPost, "/api/replay/start", bytes.NewReader(body))
	request.RemoteAddr = remoteAddr
	request.Header.Set("User-Agent", userAgent)
	if origin != "" {
		request.Header.Set("Origin", origin)
	}
	response := httptest.NewRecorder()
	h.Start(response, request)
	return response
}

func requestChunk(h *Handler, sequence int, page bool, trigger string, body []byte, remoteAddr, userAgent string) *httptest.ResponseRecorder {
	return requestChunkWithOrigin(h, sequence, page, trigger, body, "", remoteAddr, userAgent)
}

func requestChunkWithOrigin(h *Handler, sequence int, page bool, trigger string, body []byte, origin, remoteAddr, userAgent string) *httptest.ResponseRecorder {
	pageValue := "0"
	if page {
		pageValue = "1"
	}
	site, _ := h.deps.Sites.ByPublicID("site-public")
	target := "/api/replay/chunk?s=site-public&q=" + itoa(sequence) + "&p=" + pageValue + "&v=" + policyVersion(ResolveSite(h.deps.Replay, site.Replay))
	if trigger != "" {
		target += "&t=" + trigger
	}
	request := httptest.NewRequest(http.MethodPost, target, bytes.NewReader(body))
	request.RemoteAddr = remoteAddr
	request.Header.Set("User-Agent", userAgent)
	if origin != "" {
		request.Header.Set("Origin", origin)
	}
	response := httptest.NewRecorder()
	h.Chunk(response, request)
	return response
}

func newChunkRequest(t testing.TB, h *Handler, body []byte) *http.Request {
	t.Helper()
	site, _ := h.deps.Sites.ByPublicID("site-public")
	target := "/api/replay/chunk?s=site-public&q=0&p=1&v=" + policyVersion(ResolveSite(h.deps.Replay, site.Replay))
	request := httptest.NewRequest(http.MethodPost, target, bytes.NewReader(body))
	request.RemoteAddr = "192.0.2.1:1234"
	request.Header.Set("User-Agent", "test-agent")
	return request
}

func gzipBody(t testing.TB, plain []byte) []byte {
	t.Helper()
	var body bytes.Buffer
	writer := gzip.NewWriter(&body)
	if _, err := writer.Write(plain); err != nil {
		t.Fatal(err)
	}
	if err := writer.Close(); err != nil {
		t.Fatal(err)
	}
	return body.Bytes()
}

func assertCORS(t testing.TB, response *httptest.ResponseRecorder) {
	t.Helper()
	if got := response.Header().Get("Access-Control-Allow-Origin"); got != "*" {
		t.Fatalf("Access-Control-Allow-Origin = %q, want *", got)
	}
}

func itoa(value int) string {
	if value == 0 {
		return "0"
	}
	var digits [20]byte
	position := len(digits)
	for value > 0 {
		position--
		digits[position] = byte('0' + value%10)
		value /= 10
	}
	return string(digits[position:])
}

// The browser keeps one sequence counter per tab, so a client-side navigation
// starts a new page with the next number rather than 0, and a dropped chunk
// leaves a gap. Both must be accepted; duplicates and reordering must not.
func TestChunkSequenceAcrossSPANavigation(t *testing.T) {
	h, sessions, blob, _, visitorID := newReplayTestHandler(t, replayInput(100))
	touchReplaySession(t, sessions, visitorID)
	body := gzipBody(t, []byte("chunk"))
	steps := []struct {
		sequence int
		page     bool
		want     int
	}{
		{0, true, http.StatusAccepted},
		{1, false, http.StatusAccepted},
		{2, true, http.StatusAccepted},    // SPA navigation keeps counting
		{3, false, http.StatusAccepted},   // continues on the new page
		{3, false, http.StatusBadRequest}, // duplicate
		{5, false, http.StatusAccepted},   // gap after a dropped chunk
		{4, false, http.StatusBadRequest}, // out of order
		{6, true, http.StatusAccepted},
	}
	for i, step := range steps {
		response := requestChunk(h, step.sequence, step.page, "", body, "192.0.2.1:1234", "test-agent")
		if response.Code != step.want {
			t.Fatalf("step %d (q=%d p=%t): status = %d, want %d", i, step.sequence, step.page, response.Code, step.want)
		}
	}
	if len(blob.keys) != 6 {
		t.Fatalf("blob appends = %d, want 6", len(blob.keys))
	}
}

func TestReplayPrivacySignalsAndConsent(t *testing.T) {
	for _, tc := range []struct {
		name, header, value string
		consent             bool
	}{
		{name: "GPC", header: "Sec-GPC", value: "1"},
		{name: "DNT", header: "DNT", value: "1"},
		{name: "required consent", consent: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input := replayInput(100)
			if tc.consent {
				input.Consent = ptr("always")
			}
			h, sessions, blob, _, visitor := newReplayTestHandler(t, input)
			touchReplaySession(t, sessions, visitor)
			start := httptest.NewRequest(http.MethodPost, "/api/replay/start", strings.NewReader(`{"s":"site-public","u":"https://supermetry.com/page"}`))
			start.RemoteAddr = "192.0.2.1:1234"
			start.Header.Set("User-Agent", "test-agent")
			if tc.header != "" {
				start.Header.Set(tc.header, tc.value)
			}
			response := httptest.NewRecorder()
			h.Start(response, start)
			if response.Code != http.StatusOK || decodeStart(t, response).Mode != "off" {
				t.Fatalf("start=%d %s", response.Code, response.Body.String())
			}
			// Keep every unrelated admission requirement valid so the asserted
			// rejection isolates the signal or absent required consent.
			target := "/api/replay/chunk?s=site-public&q=0&p=1&v=" + policyVersion(ResolveSite(h.deps.Replay, input))
			if !tc.consent {
				target += "&c=1"
			}
			chunk := httptest.NewRequest(http.MethodPost, target, bytes.NewReader(gzipBody(t, []byte("{}\n"))))
			chunk.RemoteAddr = "192.0.2.1:1234"
			chunk.Header.Set("User-Agent", "test-agent")
			if tc.header != "" {
				chunk.Header.Set(tc.header, tc.value)
			}
			response = httptest.NewRecorder()
			h.Chunk(response, chunk)
			if response.Code != http.StatusForbidden || len(blob.bodies) != 0 {
				t.Fatalf("chunk status=%d writes=%d", response.Code, len(blob.bodies))
			}
			// The same current policy and session accept collection after only
			// removing the privacy signal or supplying the missing assertion.
			allowedStart := httptest.NewRequest(http.MethodPost, "/api/replay/start", strings.NewReader(`{"s":"site-public","u":"https://supermetry.com/page","c":true}`))
			allowedStart.RemoteAddr = "192.0.2.1:1234"
			allowedStart.Header.Set("User-Agent", "test-agent")
			response = httptest.NewRecorder()
			h.Start(response, allowedStart)
			if response.Code != http.StatusOK || decodeStart(t, response).Mode != "full" {
				t.Fatalf("positive start=%d %s", response.Code, response.Body.String())
			}
			if tc.consent {
				target += "&c=1"
			}
			allowedChunk := httptest.NewRequest(http.MethodPost, target, bytes.NewReader(gzipBody(t, []byte("{}\n"))))
			allowedChunk.RemoteAddr = "192.0.2.1:1234"
			allowedChunk.Header.Set("User-Agent", "test-agent")
			response = httptest.NewRecorder()
			h.Chunk(response, allowedChunk)
			if response.Code != http.StatusAccepted || len(blob.bodies) != 1 {
				t.Fatalf("positive chunk=%d writes=%d", response.Code, len(blob.bodies))
			}

		})
	}
}

func TestChunkRechecksProjectPermission(t *testing.T) {
	h, sessions, blob, _, visitor := newReplayTestHandler(t, replayInput(100))
	touchReplaySession(t, sessions, visitor)
	start := requestStart(t, h, "https://supermetry.com/page", "192.0.2.1:1234", "test-agent")
	if decodeStart(t, start).Mode != "full" {
		t.Fatal("start not admitted")
	}
	reg := h.deps.Sites.(replayTestRegistry)
	reg.site.Replay.Enabled = false
	h.deps.Sites = reg
	response := requestChunk(h, 0, true, "", gzipBody(t, []byte("{}\n")), "192.0.2.1:1234", "test-agent")
	if response.Code != http.StatusBadRequest || len(blob.bodies) != 0 {
		t.Fatalf("status=%d writes=%d", response.Code, len(blob.bodies))
	}
}

func TestTriggerCannotBypassZeroSampleCap(t *testing.T) {
	h, sessions, blob, _, visitor := newReplayTestHandler(t, replayInput(0))
	touchReplaySession(t, sessions, visitor)
	if got := decodeStart(t, requestStart(t, h, "https://supermetry.com/page", "192.0.2.1:1234", "test-agent")).Mode; got != "off" {
		t.Fatalf("mode=%s", got)
	}
	response := requestChunk(h, 0, true, "error", gzipBody(t, []byte("{}\n")), "192.0.2.1:1234", "test-agent")
	if response.Code != http.StatusBadRequest || len(blob.bodies) != 0 {
		t.Fatalf("status=%d writes=%d", response.Code, len(blob.bodies))
	}
}

func TestChunkRejectsStalePrivacyConfiguration(t *testing.T) {
	h, sessions, blob, _, visitor := newReplayTestHandler(t, replayInput(100))
	touchReplaySession(t, sessions, visitor)
	old := decodeStart(t, requestStart(t, h, "https://supermetry.com/page", "192.0.2.1:1234", "test-agent"))
	reg := h.deps.Sites.(replayTestRegistry)
	reg.site.Replay.Mask = ptr(true)
	h.deps.Sites = reg
	request := httptest.NewRequest(http.MethodPost, "/api/replay/chunk?s=site-public&q=0&p=1&v="+old.Version, bytes.NewReader(gzipBody(t, []byte("{}\n"))))
	request.RemoteAddr = "192.0.2.1:1234"
	request.Header.Set("User-Agent", "test-agent")
	response := httptest.NewRecorder()
	h.Chunk(response, request)
	if response.Code != http.StatusForbidden || len(blob.bodies) != 0 {
		t.Fatalf("status=%d writes=%d", response.Code, len(blob.bodies))
	}
}

func TestReplayRequiredConsentAllowsExplicitAssertion(t *testing.T) {
	input := replayInput(100)
	input.Consent = ptr("always")
	h, sessions, blob, _, visitor := newReplayTestHandler(t, input)
	touchReplaySession(t, sessions, visitor)
	start := httptest.NewRequest(http.MethodPost, "/api/replay/start", strings.NewReader(`{"s":"site-public","u":"https://supermetry.com/page","c":true}`))
	start.RemoteAddr = "192.0.2.1:1234"
	start.Header.Set("User-Agent", "test-agent")
	response := httptest.NewRecorder()
	h.Start(response, start)
	admission := decodeStart(t, response)
	if admission.Mode != "full" {
		t.Fatalf("consented start: %s", response.Body.String())
	}
	request := httptest.NewRequest(http.MethodPost, "/api/replay/chunk?s=site-public&q=0&p=1&c=1&v="+admission.Version, bytes.NewReader(gzipBody(t, []byte("{}\n"))))
	request.RemoteAddr = "192.0.2.1:1234"
	request.Header.Set("User-Agent", "test-agent")
	response = httptest.NewRecorder()
	h.Chunk(response, request)
	if response.Code != http.StatusAccepted || len(blob.bodies) != 1 {
		t.Fatalf("status=%d writes=%d", response.Code, len(blob.bodies))
	}
}

func TestCollectionGuardChecksAuxiliaryUploadPolicy(t *testing.T) {
	for _, tc := range []struct {
		name                           string
		enabled, consent, version, gpc bool
		demo                           bool
		want                           int
	}{
		{name: "project disabled", consent: true, version: true, want: 403},
		{name: "missing consent", enabled: true, version: true, want: 403},
		{name: "stale recorder", enabled: true, consent: true, want: 403},
		{name: "privacy signal", enabled: true, consent: true, version: true, gpc: true, want: 403},
		{name: "demo site is unknown", enabled: true, consent: true, version: true, demo: true, want: 403},
		{name: "permitted", enabled: true, consent: true, version: true, want: 204},
	} {
		t.Run(tc.name, func(t *testing.T) {
			input := replayInput(100)
			input.Enabled = tc.enabled
			input.Consent = ptr("always")
			site := sites.Site{PublicID: "site-public", Replay: input, AllowedHosts: []string{"supermetry.com"}, Demo: tc.demo}
			env := config.ReplayEnv{Enabled: true}
			target := "/api/replay/css/unused?s=site-public"
			if tc.consent {
				target += "&c=1"
			}
			if tc.version {
				target += "&v=" + policyVersion(ResolveSite(env, input))
			}
			request := httptest.NewRequest(http.MethodPut, target, nil)
			if tc.gpc {
				request.Header.Set("Sec-GPC", "1")
			}
			called := false
			next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				called = true
				w.WriteHeader(http.StatusNoContent)
			})
			response := httptest.NewRecorder()
			CollectionGuard(replayTestRegistry{site: site}, env, next).ServeHTTP(response, request)
			if response.Code != tc.want {
				t.Fatalf("status=%d want=%d", response.Code, tc.want)
			}
			if tc.demo && called {
				t.Fatal("demo CSS upload reached blob handler")
			}
		})
	}
}

type replayReadHook struct {
	io.Reader
	before func()
}

func (r *replayReadHook) Read(p []byte) (int, error) {
	if r.before != nil {
		r.before()
		r.before = nil
	}
	return r.Reader.Read(p)
}

func TestChunkRechecksPolicyAfterBodyWait(t *testing.T) {
	h, sessions, blob, _, visitor := newReplayTestHandler(t, replayInput(100))
	touchReplaySession(t, sessions, visitor)
	old := decodeStart(t, requestStart(t, h, "https://supermetry.com/page", "192.0.2.1:1234", "test-agent"))
	body := gzipBody(t, []byte("{}\n"))
	request := httptest.NewRequest(http.MethodPost, "/api/replay/chunk?s=site-public&q=0&p=1&v="+old.Version, &replayReadHook{Reader: bytes.NewReader(body), before: func() {
		reg := h.deps.Sites.(replayTestRegistry)
		reg.site.Replay.Enabled = false
		h.deps.Sites = reg
	}})
	request.ContentLength = int64(len(body))
	request.RemoteAddr = "192.0.2.1:1234"
	request.Header.Set("User-Agent", "test-agent")
	response := httptest.NewRecorder()
	h.Chunk(response, request)
	if response.Code != http.StatusForbidden || len(blob.bodies) != 0 {
		t.Fatalf("status=%d writes=%d", response.Code, len(blob.bodies))
	}
}

func TestStartRejectsSiteOtherThanNeutralPath(t *testing.T) {
	h, _, _, _, _ := newReplayTestHandler(t, replayInput(100))
	for _, tt := range []struct {
		pathSite string
		want     int
	}{
		{"site-public", http.StatusOK},
		{"other-site", http.StatusBadRequest},
	} {
		body, err := json.Marshal(map[string]string{"s": "site-public", "u": "https://supermetry.com/page"})
		if err != nil {
			t.Fatal(err)
		}
		request := httptest.NewRequest(http.MethodPost, "/api/replay/start", bytes.NewReader(body))
		request = request.WithContext(ingest.WithPathSite(request.Context(), tt.pathSite))
		request.RemoteAddr = "192.0.2.1:1234"
		request.Header.Set("User-Agent", "test-agent")
		response := httptest.NewRecorder()
		h.Start(response, request)
		if response.Code != tt.want {
			t.Fatalf("path site %s: status %d, want %d", tt.pathSite, response.Code, tt.want)
		}
	}
}

func TestChunkRefusesATriggerThatCannotBeStored(t *testing.T) {
	h, sessions, blob, _, visitorID := newReplayTestHandler(t, replayInput(100))
	touchReplaySession(t, sessions, visitorID)
	body := gzipBody(t, []byte("chunk"))
	for _, trigger := range []string{"%00", "a%ff"} {
		request := newChunkRequest(t, h, body)
		request.URL.RawQuery += "&t=" + trigger
		response := httptest.NewRecorder()
		h.Chunk(response, request)
		if response.Code != http.StatusBadRequest || len(blob.keys) != 0 {
			t.Fatalf("t=%s: status %d, %d recordings written", trigger, response.Code, len(blob.keys))
		}
	}
	if response := requestChunk(h, 0, true, "käufer", body, "192.0.2.1:1234", "test-agent"); response.Code != http.StatusAccepted {
		t.Fatalf("status %d", response.Code)
	}
}

func TestMaskingRefusesAnOutdatedRecorder(t *testing.T) {
	input := replayInput(100)
	h, sessions, blob, _, visitor := newReplayTestHandler(t, input)
	touchReplaySession(t, sessions, visitor)
	setMask := func(on bool) sites.ReplaySiteInput {
		reg := h.deps.Sites.(replayTestRegistry)
		reg.site.Replay.Mask = &on
		h.deps.Sites = reg
		return reg.site.Replay
	}
	start := func(query string) startWire {
		request := httptest.NewRequest(http.MethodPost, "/api/replay/start"+query, strings.NewReader(`{"s":"site-public","u":"https://supermetry.com/page"}`))
		request.RemoteAddr = "192.0.2.1:1234"
		request.Header.Set("User-Agent", "test-agent")
		response := httptest.NewRecorder()
		h.Start(response, request)
		return decodeStart(t, response)
	}
	setMask(false)
	if got := start("").Mode; got != "full" {
		t.Errorf("masking off, older recorder: mode = %q, want full", got)
	}
	masked := setMask(true)
	if got := start("").Mode; got != "off" {
		t.Errorf("masking on, older recorder: mode = %q, want off", got)
	}
	if got := start("?r=" + recorderVersion); got.Mode != "full" {
		t.Errorf("masking on, this recorder: %+v, want full", got)
	}

	// One that started before the update sends the policy as it was then.
	encoded, _ := json.Marshal(ResolveSite(h.deps.Replay, masked))
	digest := sha256.Sum256(encoded)
	request := httptest.NewRequest(http.MethodPost, "/api/replay/chunk?s=site-public&q=0&p=1&v="+hex.EncodeToString(digest[:16]), bytes.NewReader(gzipBody(t, []byte("{}\n"))))
	request.RemoteAddr = "192.0.2.1:1234"
	request.Header.Set("User-Agent", "test-agent")
	response := httptest.NewRecorder()
	h.Chunk(response, request)
	if response.Code != http.StatusForbidden || len(blob.bodies) != 0 {
		t.Errorf("upload of a recorder that began before the update: status=%d writes=%d", response.Code, len(blob.bodies))
	}
}
