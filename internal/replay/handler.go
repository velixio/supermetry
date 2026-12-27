package replay

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"net/netip"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"supermetry/internal/clientip"
	"supermetry/internal/config"
	"supermetry/internal/health"
	"supermetry/internal/ingest"
	"supermetry/internal/intakeshare"
	"supermetry/internal/localday"
	"supermetry/internal/salts"
	"supermetry/internal/session"
	"supermetry/internal/sites"
)

const (
	maxChunkBytes      = 256 << 10
	maxStartBodyBytes  = 4 << 10
	previousSaltWindow = 30 * time.Minute
	// defaultUploads is how many chunks are received and stored at once. One
	// client can hold half of them, which is enough for an office behind one
	// address. Each buffers up to 384 KiB.
	defaultUploads = 128
	// uploadGrace is how long an upload may take before its rate counts. It is
	// longer than elsewhere, because the recorder does not send a chunk again.
	uploadGrace = 20 * time.Second
	// DefaultSiteByteBudget bounds one site's replay writes independently of
	// the global disk guard while allowing normal uploads to refill over time.
	DefaultSiteByteBudget int64 = 64 << 20
	DefaultSiteByteWindow       = time.Minute
	// maxLooks is how many uploads look for an earlier recording at once, lookWait how
	// long one waits for that.
	maxLooks = 8
	lookWait = 2 * time.Second
	// maxUnrecorded is how many visits without a recording are remembered, so that their
	// next parts need no look, and unrecordedKept for how long.
	maxUnrecorded  = 10_000
	unrecordedKept = 5 * time.Minute
)

type saltSource interface {
	For(time.Time) ([]byte, bool)
}

// indexAdder takes the index entries of stored chunks. Reserve comes before a chunk
// is stored: without a place for its entry, nobody would find the file. Release
// gives the place back once Add has been called, or is not going to be.
type indexAdder interface {
	Reserve() bool
	Release()
	Add(IndexUpdate)
	// Recorded says whether the visit has an entry for its recording of that day.
	Recorded(ctx context.Context, siteID int32, sessionID int64, day time.Time) (bool, error)
}

type handlerClock interface {
	Now() time.Time
}

type wallClock struct{}

func (wallClock) Now() time.Time { return time.Now() }

type HandlerDeps struct {
	Sites          sites.Registry
	Salts          saltSource
	Sessions       session.SnapshotJoiner
	Blobs          BlobStore
	Index          indexAdder
	Replay         config.ReplayEnv
	Limiter        ingest.RateLimiter
	TrustedProxies []netip.Prefix
}

type Handler struct {
	deps       HandlerDeps
	clock      handlerClock
	diskGuard  func() bool
	uploads    *intakeshare.Shares
	grace      time.Duration
	statesMu   sync.Mutex
	states     map[uploadKey]*uploadState
	stateUses  uint64
	unrecorded map[uploadKey]time.Time // until when, guarded by statesMu
	looks      chan struct{}
	byteBudget *siteByteBudget
}

type uploadKey struct {
	siteID    int32
	sessionID int64
}

type uploadState struct {
	busy         chan struct{}
	nextSequence uint64
	hasPage      bool
	expires      time.Time
}

type HandlerOption func(*Handler)

func WithClock(clock handlerClock) HandlerOption {
	return func(handler *Handler) {
		if clock != nil {
			handler.clock = clock
		}
	}
}

func WithDiskGuard(tripped func() bool) HandlerOption {
	return func(handler *Handler) {
		if tripped != nil {
			handler.diskGuard = tripped
		}
	}
}

func WithUploadConcurrency(limit int) HandlerOption {
	return func(handler *Handler) {
		if limit > 0 {
			handler.uploads = intakeshare.New(int64(limit))
		}
	}
}

// WithSiteByteBudget configures the rolling per-site replay upload budget.
func WithSiteByteBudget(bytes int64, window time.Duration) HandlerOption {
	return func(handler *Handler) {
		if bytes > 0 && window > 0 {
			handler.byteBudget = newSiteByteBudget(bytes, window)
		}
	}
}

func NewHandler(deps HandlerDeps, options ...HandlerOption) *Handler {
	handler := &Handler{
		deps: deps, clock: wallClock{}, diskGuard: func() bool { return false },
		uploads:    intakeshare.New(defaultUploads),
		grace:      uploadGrace,
		states:     make(map[uploadKey]*uploadState),
		unrecorded: make(map[uploadKey]time.Time),
		looks:      make(chan struct{}, maxLooks),
		byteBudget: newSiteByteBudget(DefaultSiteByteBudget, DefaultSiteByteWindow),
	}
	for _, option := range options {
		option(handler)
	}
	return handler
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/api/replay/start":
		h.Start(w, r)
	case "/api/replay/chunk":
		h.Chunk(w, r)
	default:
		http.NotFound(w, r)
	}
}

type startRequest struct {
	Site    string `json:"s"`
	URL     string `json:"u"`
	Consent bool   `json:"c"`
}

type startResponse struct {
	Mode     string           `json:"m"`
	Mask     bool             `json:"mask"`
	Version  string           `json:"v"`
	Triggers responseTriggers `json:"t"`
}

type responseTriggers struct {
	Error       bool     `json:"e"`
	RageClick   bool     `json:"r"`
	URLPatterns []string `json:"u"`
	Manual      bool     `json:"x"`
}

func (h *Handler) Start(w http.ResponseWriter, r *http.Request) {
	setReplayCORS(w, r)
	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	var request startRequest
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxStartBodyBytes))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&request); err != nil || request.Site == "" || request.URL == "" {
		h.reject(w, http.StatusBadRequest)
		return
	}
	if pathSite, ok := ingest.PathSite(r.Context()); ok && pathSite != request.Site {
		h.reject(w, http.StatusBadRequest)
		return
	}
	if err := ensureJSONEnd(decoder); err != nil {
		h.reject(w, http.StatusBadRequest)
		return
	}
	site, ok := h.site(request.Site)
	if !ok || !siteAllowsURL(site, request.URL) || !originAllowed(site, r.Header.Get("Origin")) {
		h.reject(w, http.StatusBadRequest)
		return
	}
	settings := ResolveSite(h.deps.Replay, site.Replay)
	response := startResponse{Mode: "off", Mask: settings.Mask.V, Version: policyVersion(settings), Triggers: wireTriggers(settings.Triggers)}
	// A browser can still have an older recorder in its cache, which masks less. Without
	// this it would record the page although the project asks for masking.
	outdated := settings.Mask.V && r.URL.Query().Get("r") != recorderVersion
	if !settings.Enabled || outdated || !collectionAllowed(r, settings, request.Consent) || h.diskGuard() {
		writeStart(w, response)
		return
	}
	ip, ok := clientip.Resolve(r, h.deps.TrustedProxies)
	if !ok {
		h.reject(w, http.StatusBadRequest)
		return
	}
	if h.rateLimited(site.ID, ip) {
		h.reject(w, http.StatusTooManyRequests)
		return
	}
	current, previous, ok := h.visitorIDs(site, ip, r.UserAgent(), h.clock.Now())
	if !ok {
		health.ReplayDropped.Add(1)
		w.WriteHeader(http.StatusServiceUnavailable)
		return
	}
	visit, _ := h.visit(site, current, previous, h.clock.Now())
	if chosen(settings, current, previous, visit.VisitorID) {
		response.Mode = "full"
	}
	writeStart(w, response)
}

func (h *Handler) Chunk(w http.ResponseWriter, r *http.Request) {
	setReplayCORS(w, r)
	if r.Method == http.MethodOptions {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if r.Method != http.MethodPost {
		w.Header().Set("Allow", http.MethodPost)
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	query := r.URL.Query()
	sequence, sequenceErr := strconv.ParseUint(query.Get("q"), 10, 64)
	page := query.Get("p")
	trigger := query.Get("t")
	if query.Get("s") == "" || sequenceErr != nil || (page != "0" && page != "1") ||
		len(trigger) > 64 || !utf8.ValidString(trigger) || strings.ContainsRune(trigger, 0) {
		h.reject(w, http.StatusBadRequest)
		return
	}
	site, ok := h.site(query.Get("s"))
	settings := ResolveSite(h.deps.Replay, site.Replay)
	if !ok || !settings.Enabled {
		h.reject(w, http.StatusBadRequest)
		return
	}
	if site.StrictOrigin && !site.Allows(requestOriginHost(r)) {
		health.IngestOriginRejected.Add(1)
		w.WriteHeader(http.StatusAccepted)
		return
	}
	if !originAllowed(site, r.Header.Get("Origin")) {
		h.reject(w, http.StatusBadRequest)
		return
	}
	if !uploadAllowed(r, settings) {
		h.reject(w, http.StatusForbidden)
		return
	}
	if h.diskGuard() {
		h.drop(w)
		return
	}
	ip, ok := clientip.Resolve(r, h.deps.TrustedProxies)
	if !ok {
		h.reject(w, http.StatusBadRequest)
		return
	}
	if h.rateLimited(site.ID, ip) {
		h.reject(w, http.StatusTooManyRequests)
		return
	}
	current, previous, ok := h.visitorIDs(site, ip, r.UserAgent(), h.clock.Now())
	if !ok {
		h.drop(w)
		return
	}
	client := intakeshare.ClientOf(r, h.deps.TrustedProxies, site.PublicID)
	if !h.uploads.Take(client, 1) {
		intakeshare.Refuse(w, r)
		h.drop(w)
		return
	}
	defer h.uploads.Give(client, 1)
	body, status := prepareChunk(w, r, h.grace)
	if status == http.StatusServiceUnavailable { // it arrived too slowly
		h.drop(w)
		return
	}
	if status != 0 {
		h.reject(w, status)
		return
	}
	now := h.clock.Now()
	if !h.byteBudget.Allow(site.ID, int64(len(body)), now) {
		h.drop(w)
		return
	}
	budgetReserved := true
	defer func() {
		if budgetReserved {
			h.byteBudget.Refund(site.ID, int64(len(body)))
		}
	}()
	visit, found := h.visit(site, current, previous, now)
	if !found {
		health.ReplayNoSession.Add(1)
		w.WriteHeader(http.StatusAccepted)
		return
	}
	if profiles, ok := h.deps.Sessions.(session.ProfileBlockChecker); ok && profiles.ProfileBlocked(site.ID, visit.SessionID) {
		w.WriteHeader(http.StatusAccepted)
		return
	}
	// Only here, because it can take milliseconds: most parts that are not stored end above.
	if status := checkPart(body); status != 0 {
		h.reject(w, status)
		return
	}
	// All parts of a recording go into the file of the day on which the visit began,
	// however long it goes on after midnight. That day is stored with the visit, so
	// it stays the same after a restart.
	day := visit.LocalDay
	key := uploadKey{siteID: site.ID, sessionID: visit.SessionID}
	state, acquired := h.acquireUploadState(key, now)
	if acquired {
		defer func() { <-state.busy }()
	} else {
		h.drop(w)
		return
	}
	if !chosen(settings, current, previous, visit.VisitorID) {
		h.reject(w, http.StatusForbidden) // as for other settings, so that the recorder ends
		return
	}
	// A new page starts at any number: a full load restarts the browser's
	// counter at 0, while a client-side navigation keeps counting. Within a
	// page the number must grow; gaps (dropped chunks) are fine, repeats and
	// reordering are not. Two people with the same browser behind one address are
	// one visit here, so the parts of one of them can be refused until their
	// recorder begins a new page or ends.
	newPage := page == "1"
	if !newPage && !state.hasPage {
		// The page can have begun before this server started. If its recording exists, it
		// goes on. If not, the recorder begins a new page.
		recorded, err := h.recorded(r.Context(), key, day, now)
		if err != nil {
			h.drop(w)
			return
		}
		if !recorded {
			h.reject(w, http.StatusBadRequest)
			return
		}
		state.hasPage, state.nextSequence = true, sequence
	}
	if !newPage && sequence < state.nextSequence {
		h.reject(w, http.StatusBadRequest)
		return
	}
	// Body reads and session admission may have waited. Recheck the cached
	// policy immediately before committing the upload.
	currentSite, currentOK := h.site(query.Get("s"))
	currentSettings := ResolveSite(h.deps.Replay, currentSite.Replay)
	if !currentOK || !currentSettings.Enabled || !uploadAllowed(r, currentSettings) || !chosen(currentSettings, current, previous, visit.VisitorID) {
		h.reject(w, http.StatusForbidden)
		return
	}
	if currentSite.StrictOrigin && !currentSite.Allows(requestOriginHost(r)) {
		health.IngestOriginRejected.Add(1)
		w.WriteHeader(http.StatusAccepted)
		return
	}
	if !h.deps.Index.Reserve() {
		h.drop(w)
		return
	}
	defer h.deps.Index.Release()
	written, err := h.deps.Blobs.Append(r.Context(), SessionKey(site.ID, day, visit.SessionID), bytes.NewReader(body))
	if err != nil {
		h.drop(w)
		return
	}
	budgetReserved = false
	var captured time.Duration
	if !state.hasPage {
		captured = capturedDuration(body, now)
	}
	state.hasPage = true
	state.nextSequence = sequence + 1
	health.ReplayBytes.Add(uint64(written))
	h.deps.Index.Add(IndexUpdate{
		SiteID: site.ID, SessionID: visit.SessionID, Day: day, At: now, Captured: captured,
		Bytes: written, Page: newPage, Trigger: trigger,
	})
	w.WriteHeader(http.StatusAccepted)
}

// Use the span of the first batch, anchored at receipt so that upload delays
// and the client's clock cannot move the end of a recording.
func capturedDuration(body []byte, now time.Time) time.Duration {
	reader := partReaders.Get().(*gzip.Reader)
	defer partReaders.Put(reader)
	if err := reader.Reset(bytes.NewReader(body)); err != nil {
		return 0
	}
	// Skip large snapshot lines without buffering a whole unpacked page.
	lines := bufio.NewReaderSize(io.LimitReader(reader, maxPartBytes), 64<<10)
	earliest, latest := now.Add(-session.IdleTimeout).UnixMilli(), now.UnixMilli()
	first, last := latest, earliest
	skipping := false
	for {
		line, more, err := lines.ReadLine()
		if err == io.EOF {
			return time.Duration(max(0, last-first)) * time.Millisecond
		}
		if err != nil {
			return 0
		}
		if more || skipping {
			skipping = more
			continue
		}
		if !bytes.Contains(line, []byte(`"timestamp"`)) {
			continue
		}
		var event struct {
			Timestamp int64 `json:"timestamp"`
		}
		if json.Unmarshal(line, &event) == nil && event.Timestamp >= earliest && event.Timestamp <= latest {
			first = min(first, event.Timestamp)
			last = max(last, event.Timestamp)
		}
	}
}

func (h *Handler) site(publicID string) (sites.Site, bool) {
	if h == nil || h.deps.Sites == nil || h.deps.Salts == nil || h.deps.Sessions == nil || h.deps.Blobs == nil || h.deps.Index == nil {
		return sites.Site{}, false
	}
	site, ok := h.deps.Sites.ByPublicID(publicID)
	return site, ok && site.TZ != nil && !site.Demo
}

// visit returns the visit that is going on. It keeps the visitor number that it
// began with, also after midnight.
func (h *Handler) visit(site sites.Site, current, previous int64, now time.Time) (session.Snapshot, bool) {
	return h.deps.Sessions.JoinSnapshot(session.Hit{
		SiteID: site.ID, Retention: site.Retention, TS: now, LocalDay: salts.LocalDay(now, site.TZ),
		VisitorID: current, PrevVisitorID: previous, JoinOnly: true,
	})
}

// chosen says whether the sample rate selects one of the visitor numbers. With the
// first number of the visit, a recording that was chosen goes on after midnight.
func chosen(settings SiteSettings, numbers ...int64) bool {
	return slices.ContainsFunc(numbers, func(number int64) bool {
		return number != 0 && Sampled(number, settings.SampleRate.V)
	})
}

func (h *Handler) visitorIDs(site sites.Site, ip netip.Addr, userAgent string, now time.Time) (int64, int64, bool) {
	day := salts.LocalDay(now, site.TZ)
	salt, ok := h.deps.Salts.For(day)
	if !ok {
		return 0, 0, false
	}
	current := salts.VisitorID(salt, site.ID, ip.String(), userAgent)
	localNow := now.In(site.TZ)
	dayStart := localday.Start(localNow, site.TZ)
	if localNow.Sub(dayStart) > previousSaltWindow {
		return current, 0, true
	}
	previousSalt, ok := h.deps.Salts.For(day.AddDate(0, 0, -1))
	if !ok {
		return current, 0, true
	}
	return current, salts.VisitorID(previousSalt, site.ID, ip.String(), userAgent), true
}

func (h *Handler) rateLimited(siteID int32, ip netip.Addr) bool {
	if h.deps.Limiter == nil {
		return false
	}
	return !h.deps.Limiter.Allow(replayRateLimitKey(siteID, ip))
}

func replayRateLimitKey(siteID int32, ip netip.Addr) string {
	sum := sha256.Sum256([]byte(ip.String()))
	return "replay:" + strconv.FormatInt(int64(siteID), 10) + ":" + hex.EncodeToString(sum[:16])
}

func prepareChunk(w http.ResponseWriter, r *http.Request, grace time.Duration) ([]byte, int) {
	if r.ContentLength > maxChunkBytes {
		return nil, http.StatusRequestEntityTooLarge
	}
	body, err := readUpload(w, r, http.MaxBytesReader(w, r.Body, maxChunkBytes), maxChunkBytes, grace)
	if err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			return nil, http.StatusRequestEntityTooLarge
		}
		if intakeshare.Slow(err) {
			return nil, http.StatusServiceUnavailable
		}
		return nil, http.StatusBadRequest
	}
	if len(body) < 2 || body[0] != 0x1f || body[1] != 0x8b {
		return nil, http.StatusBadRequest
	}
	return body, 0
}

// readUpload reads body, the body of r, up to max bytes and no slower than the
// minimum rate. max is small, so the buffer has the declared size from the start.
func readUpload(w http.ResponseWriter, r *http.Request, body io.Reader, max int64, grace time.Duration) ([]byte, error) {
	if r.ContentLength > max {
		intakeshare.Refuse(w, r)
		return nil, intakeshare.ErrTooLarge
	}
	var buf []byte
	if r.ContentLength >= 0 {
		buf = make([]byte, 0, r.ContentLength+1)
	}
	paced := intakeshare.Pace(w, r, body, grace)
	data, err := intakeshare.ReadGrowing(paced, buf, 64<<10, 2, max, func(int64) error { return nil }, func(int64) {})
	paced.Done(err)
	return data, err
}

type siteByteBucket struct {
	tokens float64
	last   time.Time
}

type siteByteBudget struct {
	mu      sync.Mutex
	limit   float64
	window  time.Duration
	buckets map[int32]siteByteBucket
}

func newSiteByteBudget(limit int64, window time.Duration) *siteByteBudget {
	return &siteByteBudget{limit: float64(limit), window: window, buckets: make(map[int32]siteByteBucket)}
}

func (b *siteByteBudget) Allow(siteID int32, bytes int64, now time.Time) bool {
	if bytes < 0 || float64(bytes) > b.limit {
		return false
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	bucket, ok := b.buckets[siteID]
	if !ok {
		bucket = siteByteBucket{tokens: b.limit, last: now}
	} else if now.After(bucket.last) {
		bucket.tokens = min(b.limit, bucket.tokens+now.Sub(bucket.last).Seconds()*b.limit/b.window.Seconds())
		bucket.last = now
	}
	if bucket.tokens < float64(bytes) {
		b.buckets[siteID] = bucket
		return false
	}
	bucket.tokens -= float64(bytes)
	b.buckets[siteID] = bucket
	return true
}

func (b *siteByteBudget) Refund(siteID int32, bytes int64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if bucket, ok := b.buckets[siteID]; ok {
		bucket.tokens = min(b.limit, bucket.tokens+float64(bytes))
		b.buckets[siteID] = bucket
	}
}

func siteAllowsURL(site sites.Site, raw string) bool {
	page, err := url.ParseRequestURI(raw)
	return err == nil && (page.Scheme == "http" || page.Scheme == "https") && page.User == nil && site.Allows(strings.ToLower(page.Hostname()))
}

func originAllowed(site sites.Site, origin string) bool {
	if origin == "" {
		return true
	}
	parsed, err := url.Parse(origin)
	return err == nil && (parsed.Scheme == "http" || parsed.Scheme == "https") && parsed.User == nil && parsed.Path == "" &&
		parsed.RawQuery == "" && parsed.Fragment == "" && site.Allows(strings.ToLower(parsed.Hostname()))
}

func requestOriginHost(r *http.Request) string {
	source := strings.TrimSpace(r.Header.Get("Origin"))
	if source == "" {
		source = strings.TrimSpace(r.Header.Get("Referer"))
	}
	if source == "" {
		return ""
	}
	parsed, err := url.Parse(source)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" || parsed.User != nil {
		return ""
	}
	if parsed.Scheme != "http" && parsed.Scheme != "https" {
		return ""
	}
	return strings.ToLower(parsed.Hostname())
}

func wireTriggers(triggers Triggers) responseTriggers {
	patterns := []string{}
	if triggers.URL {
		patterns = append(patterns, triggers.URLPatterns...)
	}
	return responseTriggers{Error: triggers.Error, RageClick: triggers.RageClick, URLPatterns: patterns, Manual: triggers.Manual}
}

// recorded looks once whether a visit has a recording. Visits without one are remembered
// for a while, but only a limited number of them, and few looks run at once.
func (h *Handler) recorded(ctx context.Context, key uploadKey, day, now time.Time) (bool, error) {
	h.statesMu.Lock()
	until, known := h.unrecorded[key]
	h.statesMu.Unlock()
	if known && now.Before(until) {
		return false, nil
	}
	ctx, cancel := context.WithTimeout(ctx, lookWait)
	defer cancel()
	select {
	case h.looks <- struct{}{}:
		defer func() { <-h.looks }()
	case <-ctx.Done():
		return false, ctx.Err()
	}
	found, err := h.deps.Index.Recorded(ctx, key.siteID, key.sessionID, day)
	if err != nil || found {
		return found, err
	}
	h.statesMu.Lock()
	defer h.statesMu.Unlock()
	if len(h.unrecorded) >= maxUnrecorded {
		maps.DeleteFunc(h.unrecorded, func(_ uploadKey, until time.Time) bool { return !now.Before(until) })
	}
	for other := range h.unrecorded { // any, if all are fresh
		if len(h.unrecorded) < maxUnrecorded {
			break
		}
		delete(h.unrecorded, other)
	}
	h.unrecorded[key] = now.Add(unrecordedKept)
	return false, nil
}

func (h *Handler) acquireUploadState(key uploadKey, now time.Time) (*uploadState, bool) {
	h.statesMu.Lock()
	defer h.statesMu.Unlock()
	h.stateUses++
	if h.stateUses%1024 == 0 {
		for candidate, state := range h.states {
			if !state.expires.After(now) && len(state.busy) == 0 {
				delete(h.states, candidate)
			}
		}
	}
	state := h.states[key]
	if state == nil {
		state = &uploadState{busy: make(chan struct{}, 1), expires: now.Add(session.IdleTimeout)}
		h.states[key] = state
	}
	state.expires = now.Add(session.IdleTimeout)
	select {
	case state.busy <- struct{}{}:
		return state, true
	default:
		return state, false
	}
}

func ensureJSONEnd(decoder *json.Decoder) error {
	var extra any
	if err := decoder.Decode(&extra); !errors.Is(err, io.EOF) {
		return errors.New("unexpected data after replay start request")
	}
	return nil
}

func writeStart(w http.ResponseWriter, response startResponse) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	_ = json.NewEncoder(w).Encode(response)
}

func setReplayCORS(w http.ResponseWriter, r *http.Request) {
	origin := r.Header.Get("Origin")
	if origin == "" {
		origin = "*"
	} else {
		w.Header().Add("Vary", "Origin")
	}
	w.Header().Set("Access-Control-Allow-Origin", origin)
	w.Header().Set("Access-Control-Allow-Methods", "POST, OPTIONS")
	w.Header().Set("Access-Control-Allow-Headers", "Content-Type")
}

func (h *Handler) reject(w http.ResponseWriter, status int) {
	health.ReplayRejected.Add(1)
	if status == http.StatusTooManyRequests {
		w.Header().Set("Retry-After", "1")
	}
	w.WriteHeader(status)
}

func (h *Handler) drop(w http.ResponseWriter) {
	health.ReplayDropped.Add(1)
	w.Header().Set("Retry-After", "1")
	w.WriteHeader(http.StatusServiceUnavailable)
}

// Consent is an explicit client assertion, not authenticated proof. GPC and DNT
// always veto collection, including a forged/stale client requesting consent.
func collectionAllowed(r *http.Request, settings SiteSettings, consent bool) bool {
	return r.Header.Get("Sec-GPC") != "1" && r.Header.Get("DNT") != "1" && (settings.Consent != "always" || consent)
}

// uploadAllowed says whether the settings of now, and the visitor, still allow what the
// recorder uploads. The recorder ends when they do not.
func uploadAllowed(r *http.Request, settings SiteSettings) bool {
	query := r.URL.Query()
	return settings.SampleRate.V > 0 && collectionAllowed(r, settings, query.Get("c") == "1") && query.Get("v") == policyVersion(settings)
}

// CollectionGuard applies the same current cached project policy to auxiliary
// uploads (CSS). Resolve must not perform database work on the request path.
// The CSS handler asks again through cssStillAllowed before it stores something.
func CollectionGuard(registry sites.Registry, env config.ReplayEnv, next http.Handler) http.Handler {
	allowed := func(r *http.Request) (ok, strict bool) {
		site, known := registry.ByPublicID(r.URL.Query().Get("s"))
		if known && site.StrictOrigin && !site.Allows(requestOriginHost(r)) {
			return false, true
		}
		settings := ResolveSite(env, site.Replay)
		return known && !site.Demo && settings.Enabled && originAllowed(site, r.Header.Get("Origin")) && uploadAllowed(r, settings), false
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodOptions {
			next.ServeHTTP(w, r)
			return
		}
		if ok, strict := allowed(r); !ok {
			if strict {
				health.IngestOriginRejected.Add(1)
			}
			setCSSCORS(w, r)
			w.WriteHeader(http.StatusForbidden)
			return
		}
		again := func() bool { ok, _ := allowed(r); return ok }
		next.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), cssAllowedKey{}, again)))
	})
}

type cssAllowedKey struct{}

// cssStillAllowed asks CollectionGuard again: the settings can change while a style sheet is on its way.
func cssStillAllowed(ctx context.Context) bool {
	again, guarded := ctx.Value(cssAllowedKey{}).(func() bool)
	return !guarded || again()
}

// recorderVersion is what static/src/replay.ts sends when it starts. Raise both only when the
// server must refuse older recorders: recordings that run during the update then end.
//
// The number in the address of the recorder, in internal/tracker/tracker.replay.js, is another
// one, and the server never looks at it. Raise it whenever the bytes of the recorder change, so
// that browsers load the new one: see TestAChangedRecorderHasANewNumber.
const recorderVersion = "2"

// This public fingerprint detects stale recorder settings; it is not a proof
// of consent or masking. Recompute from cached settings, without database I/O.
//
// A running recording ends when it changes. So everything that limits what is recorded, or
// who, belongs in it, unless the server checks that itself for every upload:
//
//	Mask.V             in   only the recorder can mask
//	Consent            in   the recorder began under the old rule; the consent itself is checked too
//	Triggers           in   they limit who is recorded, and only the recorder knows them
//	Enabled            in   and checked for every upload
//	ConfiguredEnabled  out  Enabled is made of these two
//	InstanceEnabled    out
//	Restrictions       out  only says why another value is lower
//	SampleRate         out  checked for every upload: chosen, and 0 in uploadAllowed
//	RetentionDays      out  the retention job deletes by the settings of the day
//	QuotaBytes         out  the same job
//
// Of a Value only V counts; the rest says where it comes from. A new field is in it, until
// somebody leaves it out here and in the test.
func policyVersion(settings SiteSettings) string {
	settings.ConfiguredEnabled, settings.InstanceEnabled, settings.Restrictions = false, false, nil
	settings.SampleRate, settings.RetentionDays, settings.QuotaBytes = Value[int]{}, Value[int]{}, Value[int64]{}
	settings.Mask = Value[bool]{V: settings.Mask.V}
	encoded, _ := json.Marshal(settings)
	if settings.Mask.V {
		encoded = append(encoded, "recorder "+recorderVersion...) // ends the uploads of older ones
	}
	digest := sha256.Sum256(encoded)
	return hex.EncodeToString(digest[:16])
}
