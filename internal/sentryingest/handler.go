package sentryingest

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/netip"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"supermetry/internal/appattach"
	"supermetry/internal/appingest"
	"supermetry/internal/appproduct"
	"supermetry/internal/appsessions"
	"supermetry/internal/clientip"
	"supermetry/internal/dropstats"
	"supermetry/internal/obslogs"
	"supermetry/internal/obsquota"
	"supermetry/internal/salts"
	"supermetry/internal/sites"
	"supermetry/internal/spans"
)

// NormaliseFunc turns the JSON of one Sentry event item into the narrow
// appingest.Event and the scrubbed body. Normalise is the production one.
type NormaliseFunc func(raw []byte, ctx EventContext, site sites.Site, now time.Time) (appingest.Event, appingest.Body, error)

// BodyQueue takes the scrubbed event bodies for storage. Enqueue reports false
// when the queue is full (the event is already accepted, so the handler only
// counts the loss). Phase 1a has no consumer yet: a nil queue discards bodies.
type BodyQueue interface {
	Enqueue(appingest.Body) bool
}

// ProductSink takes the start of a Sentry SDK session as a product session.
// *appproduct.Adapter is the production one.
type ProductSink interface {
	AcceptSession(ctx context.Context, site sites.Site, s appproduct.SessionStart) appproduct.Outcome
}

// SessionQueue takes session updates for the state table. Enqueue must not
// block; it counts its own drops. A nil queue discards updates.
type SessionQueue interface {
	Enqueue(appsessions.Update) bool
}

// ClientReportSink takes the discarded-event counts of client reports; Add
// must not block (the aggregator buffers in memory).
type ClientReportSink interface {
	Add(siteID int32, day time.Time, reason, category string, quantity int64)
}

// GeoLookup resolves a country code for an address; the address is not kept.
type GeoLookup interface {
	Country(netip.Addr) string
}

// Handler serves Sentry intake and the browser crash dialog.
type Handler struct {
	sites     sites.DSNRegistry
	intake    *appingest.Intake
	bodies    BodyQueue
	reports   ClientReportSink
	sessions  SessionQueue
	checkins  CheckInQueue
	product   ProductSink
	feedback  FeedbackSink
	geo       GeoLookup
	trusted   []netip.Prefix
	now       func() time.Time
	normalise NormaliseFunc
	symb      *Symbolicator
	spike     *spikeGuard
	stats     *Stats
	ips       *ipLimiter
	inflight  chan struct{}
	keyless   chan struct{} // slots for envelopes that carry their key inside
	bodyMem   *bodyBudget
	peek      sync.Mutex // one envelope header is decoded ahead of authentication at a time
	localhost bool       // drop events raised on localhost (off by default)
	spans     SpanSink
	budget    *spans.Budget
	names     *spans.NameCaps
	recent    *spans.Recent // recently stored span v2 keys, for retried containers
	logs      LogSink
	logQuota  *obsquota.Tracker
}

// LogSink takes parsed log records; *obslogs.Writer implements it. Enqueue
// returns how many records it accepted (a prefix), the rest were refused
// because its queue is full.
type LogSink interface {
	Enqueue([]obslogs.Record) int
}

// MaxLogItemBytes caps one log item's payload (up to 1,000 records).
const MaxLogItemBytes = 4 << 20

// WithLogs turns Sentry log items on: they go to sink, limited by the site's
// daily quota in quota (nil = unlimited). Without it log items are counted and
// dropped and the SDK is told they are not supported.
func (h *Handler) WithLogs(sink LogSink, quota *obsquota.Tracker) *Handler {
	h.logs, h.logQuota = sink, quota
	return h
}

// RecentSpanKeys bounds the set of span keys remembered to drop a retried span
// v2 container, and RecentSpanTTL is how long a key counts as a duplicate
// (a key lives between one and two TTLs). 400000 keys cost about 24 MB.
const (
	RecentSpanKeys = 400_000
	RecentSpanTTL  = 10 * time.Minute
)

// SpanSink takes parsed spans for storage; Enqueue is all or nothing and
// reports false when the queue cannot take the whole batch. *spans.Writer is
// the production one.
type SpanSink interface {
	Enqueue([]spans.Span) bool
}

// MaxTransactionNames is the per-site per-local-day cap on distinct
// transaction names; further names are stored as "<other>".
const MaxTransactionNames = 1000

// NewHandler builds the front door. bodies, geo and now may be nil.
func NewHandler(reg sites.DSNRegistry, intake *appingest.Intake, bodies BodyQueue, geo GeoLookup, trusted []netip.Prefix, now func() time.Time) *Handler {
	if now == nil {
		now = time.Now
	}
	return &Handler{sites: reg, intake: intake, bodies: bodies, geo: geo, trusted: trusted, now: now,
		spike: newSpikeGuard(DefaultSpikePerMinute), stats: &Stats{}, normalise: Normalise,
		ips: newIPLimiter(DefaultIPPerMinute), inflight: make(chan struct{}, DefaultMaxInflight),
		keyless: make(chan struct{}, DefaultMaxInflight), bodyMem: newBodyBudget(DefaultBodyBudget)}
}

// WithSpans turns performance ingest on: transaction items and span v2
// containers go to sink, limited by budget (nil budget = unlimited). Without
// it, or for a project with performance off, they are counted and dropped and
// the SDK is told they are not supported.
func (h *Handler) WithSpans(sink SpanSink, budget *spans.Budget) *Handler {
	h.spans, h.budget = sink, budget
	if h.recent == nil {
		h.recent = spans.NewRecent(RecentSpanKeys, RecentSpanTTL)
	}
	if h.names == nil {
		h.names = spans.NewNameCaps(MaxTransactionNames)
	}
	return h
}

// perfOn reports whether this handler stores spans for the site; the site's
// performance_enabled setting defaults to on.
func (h *Handler) perfOn(site sites.Site) bool {
	if h.spans == nil {
		return false
	}
	return site.App == nil || site.App.PerformanceEnabled == nil || *site.App.PerformanceEnabled
}

// WithClientReports sets where client-report counts go; nil discards them.
func (h *Handler) WithClientReports(r ClientReportSink) *Handler { h.reports = r; return h }

// WithSessions sets where session updates go; nil discards them.
func (h *Handler) WithSessions(q SessionQueue) *Handler { h.sessions = q; return h }

// WithCheckIns sets where cron check-ins go; nil counts and discards them.
func (h *Handler) WithCheckIns(q CheckInQueue) *Handler { h.checkins = q; return h }

// WithProductSessions turns on app product sessions: each session init that
// carries a device id also counts as an app open for product analytics. nil
// turns it off.
func (h *Handler) WithProductSessions(p ProductSink) *Handler { h.product = p; return h }

// productSession hands a session start to the product sink. A start with no
// device id (browser SDKs) has no install to count and is only tallied. A
// retried envelope is a duplicate on the init row and must not count twice,
// so only an accepted init row passes.
func (h *Handler) productSession(site sites.Site, start *appproduct.SessionStart, res appingest.Outcome, hasRow bool) {
	if h.product == nil || start == nil || !hasRow {
		return
	}
	if start.InstallID == "" {
		h.stats.Add("session_no_install", 1)
		return
	}
	if res.Reason != "" {
		return
	}
	// The product adapter counts its own drops and full queues.
	h.product.AcceptSession(context.Background(), site, *start)
}

// WithFeedback sets where scrubbed user reports go; nil counts and discards
// them.
func (h *Handler) WithFeedback(f FeedbackSink) *Handler { h.feedback = f; return h }

// WithNormaliser replaces the event normaliser (Normalise by default); a nil
// function makes event items counted and dropped.
func (h *Handler) WithNormaliser(n NormaliseFunc) *Handler { h.normalise = n; return h }

// WithSymbolicator routes events with minified script frames through the
// symbolication stage before intake; nil (the default) skips the stage. The
// handler never waits for it: a full queue sends the event on unresolved.
func (h *Handler) WithSymbolicator(s *Symbolicator) *Handler { h.symb = s; return h }

// WithSpikeLimit sets the per-site events-per-minute cap.
func (h *Handler) WithSpikeLimit(perMinute int) *Handler {
	h.spike = newSpikeGuard(perMinute)
	return h
}

// WithIPLimit sets the per-client-IP requests per minute (burst 120); a
// negative value disables the limit.
func (h *Handler) WithIPLimit(perMinute int) *Handler { h.ips = newIPLimiter(perMinute); return h }

// maxKeylessInflight caps the envelopes in flight that carry no key in a header
// or the query, whatever WithMaxInflight says. They have slots of their own, so
// they take none from senders that are known from the start.
//
// Until the key is found each holds one firstBuffer, and one of them at a time
// holds a decoder of up to 20 MiB: 28 MiB with the default 32 slots and 36 MiB
// with 64, which leaves 60 MiB of DefaultBodyBudget to known senders. Once the
// key is found the sender is known too: its body, up to
// MaxUnauthenticatedBytes compressed and MaxEnvelopeBytes decoded, is limited
// by the shared budget like any other.
const maxKeylessInflight = 64

// WithMaxInflight caps the requests whose bodies are being read and parsed at
// once; at least 1. As many envelopes that carry their key inside are allowed
// on top, up to maxKeylessInflight.
func (h *Handler) WithMaxInflight(n int) *Handler {
	h.inflight = make(chan struct{}, max(n, 1))
	h.keyless = make(chan struct{}, min(max(n, 1), maxKeylessInflight))
	return h
}

// WithLocalhostFilter turns the localhost inbound filter on or off (off by
// default, so a local trial of Supermetry shows its events).
func (h *Handler) WithLocalhostFilter(on bool) *Handler { h.localhost = on; return h }

// filtersFor resolves a project's filters from the site snapshot the DSN
// lookup already returned; it never touches the database.
func (h *Handler) filtersFor(site sites.Site) filterSet {
	e, c, l := site.App.Filters(h.localhost)
	return filterSet{extensions: e, crawlers: c, localhost: l}
}

// Stats returns the in-memory drop and ignore counters.
func (h *Handler) Stats() *Stats { return h.stats }

type route struct {
	siteID int32
	kind   string // "envelope", "store", "security", "minidump" or "dialog"
}

// parseRoute matches /api/{numeric id}/{envelope|store|security}[/].
func parseRoute(path string) (route, bool) {
	rest, ok := strings.CutPrefix(path, "/api/")
	if !ok {
		return route{}, false
	}
	idPart, kind, ok := strings.Cut(rest, "/")
	if !ok {
		return route{}, false
	}
	kind = strings.TrimSuffix(kind, "/")
	if kind != "envelope" && kind != "store" && kind != "security" && kind != "minidump" {
		return route{}, false
	}
	id, err := strconv.ParseInt(idPart, 10, 32)
	if err != nil || id <= 0 || idPart != strconv.FormatInt(id, 10) {
		return route{}, false
	}
	return route{siteID: int32(id), kind: kind}, true
}

// Matches picks out numeric routes before the mux, because /api/{id}/... cannot
// be registered next to /api/private/. The fixed dialog path uses the mux.
func (h *Handler) Matches(r *http.Request) bool {
	_, ok := parseRoute(r.URL.Path)
	return ok
}

const corsAllowHeaders = "x-sentry-auth, content-type, content-encoding, authorization, x-requested-with, origin, referer, accept, authentication, transfer-encoding"

func (h *Handler) fail(w http.ResponseWriter, status int, detail string) {
	w.Header().Set("X-Sentry-Error", detail)
	writeJSON(w, status, `{"detail":`+strconv.Quote(detail)+`}`)
}

func writeJSON(w http.ResponseWriter, status int, body string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, body)
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	rt, ok := parseRoute(r.URL.Path)
	dialog := r.URL.Path == DialogPath
	if !ok && !dialog {
		http.NotFound(w, r)
		return
	}
	if rt.kind == "minidump" {
		h.serveMinidump(w, r, rt)
		return
	}
	hdr := w.Header()
	hdr.Set("Access-Control-Allow-Origin", "*")
	hdr.Set("Access-Control-Expose-Headers", "x-sentry-error, x-sentry-rate-limits, retry-after")
	now := h.now()

	if dialog {
		hdr.Set("Cache-Control", "no-store")
		hdr.Set("X-Content-Type-Options", "nosniff")
		if r.Method != http.MethodGet && r.Method != http.MethodPost && r.Method != http.MethodOptions {
			hdr.Set("Allow", "GET, POST, OPTIONS")
			h.fail(w, http.StatusMethodNotAllowed, "method not allowed")
			return
		}
	} else if r.Method == http.MethodOptions {
		// A preflight carries no credentials; only a key in the query can
		// narrow the allowed origin.
		if _, key, err := authenticate(authParamsFromQuery(r), rt.siteID, h.sites, now); err == nil {
			_ = h.applyOrigin(w, r, key)
		}
		hdr.Set("Access-Control-Allow-Methods", "POST, OPTIONS")
		hdr.Set("Access-Control-Allow-Headers", corsAllowHeaders)
		hdr.Set("Access-Control-Max-Age", "3600")
		w.WriteHeader(http.StatusNoContent)
		return
	} else if r.Method != http.MethodPost {
		hdr.Set("Allow", "POST, OPTIONS")
		h.fail(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}

	// The per-client limit, the key and the caps on concurrent body reads come
	// first, so a flood costs neither memory nor a decompression.
	if !h.ips.allow(h.clientKey(r), now) {
		h.stats.Add("ip_rate_limited", 1)
		h.intake.DropRequest(h.sites, rt.siteID, now, dropstats.AppRateLimitedIP)
		hdr.Set("Retry-After", "60")
		hdr.Set("X-Sentry-Rate-Limits", ipLimits)
		h.fail(w, http.StatusTooManyRequests, "rate limited")
		return
	}
	// Authenticate early when a header or query parameter carries a key (or a
	// bad version), so unauthenticated senders cost no body read. Only an
	// envelope can carry its key in the body instead.
	var env Envelope
	if dialog {
		rt.kind = "dialog"
		rt.siteID, env.Header = dialogTarget(r)
		if rt.siteID == 0 {
			h.authFailure(w, 0, now, ErrAuthMismatch)
			return
		}
	}
	p := collectAuth(r, env.Header)
	mayFollow := len(p.keys) == 0 && rt.kind == "envelope"
	// site stays empty, and is not counted, until a key has proven the project.
	site, key, err := authenticate(p, rt.siteID, h.sites, now)
	if err != nil && !(mayFollow && errors.Is(err, ErrAuthMissing)) {
		h.authFailure(w, rt.siteID, now, err)
		return
	}

	if dialog {
		if env.Header.EventID == "" {
			h.fail(w, http.StatusBadRequest, "invalid event id")
			return
		}
		if r.Method != http.MethodPost {
			h.serveDialogScript(w, r, site, key, now)
			return
		}
	}

	slots := h.inflight
	if mayFollow {
		slots = h.keyless
	}
	select {
	case slots <- struct{}{}:
	default:
		h.stats.Add("inflight_full", 1)
		h.intake.Drop(site, now, dropstats.AppRequestBusy)
		hdr.Set("Retry-After", "5")
		h.fail(w, http.StatusServiceUnavailable, "too many requests in flight")
		return
	}
	released := false
	release := func() {
		if !released {
			released = true
			<-slots
		}
	}
	defer release()

	// The items alias the decoded body, so its share of the budget is held
	// until the request is done.
	lease := h.bodyMem.lease()
	defer lease.close()
	var body []byte
	if dialog {
		body, err = decodeBodyCaps(r, MaxFeedbackBytes, MaxFeedbackBytes, lease)
	} else if len(p.keys) > 0 {
		body, err = decodeBodyCaps(r, MaxEnvelopeBytes, MaxEnvelopeBytes, lease)
	} else {
		var header EnvelopeHeader
		var prefix []byte
		var whole bool
		if header, prefix, whole, err = h.readHeader(r, lease); err != nil {
			h.bodyFailure(w, site, now, err)
			return
		}
		if site, _, err = Authenticate(r, header, rt.siteID, h.sites, now); err != nil {
			h.authFailure(w, rt.siteID, now, err)
			return
		}
		body, err = readRest(r, prefix, whole, lease)
	}
	if err != nil {
		h.bodyFailure(w, site, now, err)
		return
	}

	switch rt.kind {
	case "dialog":
		payload, err := dialogReport(body, env.Header.EventID)
		if err != nil {
			h.bodyFailure(w, site, now, err)
			return
		}
		if err := lease.reserve(int64(cap(payload))); err != nil {
			h.bodyFailure(w, site, now, err)
			return
		}
		env.Items = []Item{{Type: "user_report", Payload: payload}}
	case "envelope":
		if env, err = parseEnvelopeBytes(body, Limits{MaxItems: MaxItems}); err != nil {
			h.bodyFailure(w, site, now, err)
			return
		}
	case "store":
		var probe struct {
			EventID string `json:"event_id"`
		}
		_ = json.Unmarshal(body, &probe)
		env = Envelope{Header: EnvelopeHeader{EventID: probe.EventID}, Items: []Item{{Type: "event", ContentType: "application/json", Payload: body}}}
	case "security":
		env = Envelope{Items: []Item{{Type: "csp", Payload: body}}}
	}

	release() // the body is read and parsed; the lease still covers its memory
	// Re-check with the envelope header's dsn: a second, different key is an error.
	site, key, err = Authenticate(r, env.Header, rt.siteID, h.sites, now)
	if err != nil {
		h.authFailure(w, rt.siteID, now, err)
		return
	}
	if err := h.applyOrigin(w, r, key); err != nil {
		h.intake.Drop(site, now, dropstats.AppOriginRefused)
		h.fail(w, http.StatusForbidden, "origin not allowed")
		return
	}
	if err := h.detachParts(env.Items, lease); err != nil {
		h.bodyFailure(w, site, now, err)
		return
	}

	req := RequestMeta{UserAgent: r.UserAgent(), Origin: r.Header.Get("Origin"), SDKClient: collectAuth(r, EnvelopeHeader{}).client}
	if ip, ok := clientip.Resolve(r, h.trusted); ok {
		req.ClientIP = ip
		if h.geo != nil {
			req.Country = h.geo.Country(ip)
		}
	}

	events := 0
	for _, it := range env.Items {
		if it.Type == "event" || isFeedbackItem(it.Type) {
			events++ // reports count toward spike protection like events
		}
	}
	var cspEvents []appingest.Event
	if rt.kind == "security" {
		cspEvents = cspReportEvents(body, now)
		events = len(cspEvents)
		if events == 0 {
			h.fail(w, http.StatusBadRequest, "invalid CSP report")
			return
		}
	}
	// Before anything of the request is stored, so a sender that is told to try
	// later can send all of it again.
	places, ok := h.reserve(site, env, cspEvents, now)
	if !ok {
		hdr.Set("Retry-After", "5")
		h.fail(w, http.StatusServiceUnavailable, "ingest queue full")
		return
	}
	defer places.Release()
	if !h.spike.take(site.ID, events, now) {
		for range events {
			h.intake.Drop(site, now, dropstats.AppRateLimited)
		}
		h.stats.Add("spike_protection", uint64(events))
		hdr.Set("Retry-After", "60")
		hdr.Set("X-Sentry-Rate-Limits", spikeLimits)
		h.fail(w, http.StatusTooManyRequests, "spike protection")
		return
	}

	out := h.process(site, key, env, cspEvents, req, places, now)
	// A report can have files, which are not stored.
	if out.reports == 0 && out.reportsFull > 0 && !slices.ContainsFunc(env.Items, func(it Item) bool { return !isFeedbackItem(it.Type) && it.Type != "attachment" }) {
		out.queueFull++ // nothing else is in the envelope, so none of it is accepted
	}
	refused := out.accepted == 0 && out.queueFull > 0
	if !refused { // the sender will not send these again
		for range out.unstored {
			h.intake.Drop(site, now, dropstats.AppNotStored)
		}
	}
	switch {
	case refused:
		h.countBusy(site, now, out)
		hdr.Set("Retry-After", "5")
		if limits := out.fullLimits(); limits != "" {
			hdr.Set("X-Sentry-Rate-Limits", limits)
		}
		h.fail(w, http.StatusServiceUnavailable, "ingest queue full")
	case dialog && out.reports == 0:
		h.fail(w, http.StatusBadRequest, "invalid feedback")
	case out.accepted == 0 && out.rateLimited > 0:
		hdr.Set("Retry-After", "60")
		if out.rateLimited == out.spanLimited {
			hdr.Set("X-Sentry-Rate-Limits", spanLimits)
		} else {
			hdr.Set("X-Sentry-Rate-Limits", budgetLimits)
		}
		h.fail(w, http.StatusTooManyRequests, "rate limited")
	default:
		out.recordOmissions(h.reports, site, now)
		limits := unsupportedLimits(h.perfOn(site), h.logs != nil)
		if out.logLimited > 0 {
			limits += "," + logLimits
		}
		if out.spanLimited > 0 {
			limits += "," + spanLimits
		}
		hdr.Set("X-Sentry-Rate-Limits", limits)
		if out.eventID != "" {
			writeJSON(w, http.StatusOK, `{"id":`+strconv.Quote(out.eventID)+`}`)
		} else {
			writeJSON(w, http.StatusOK, `{}`)
		}
	}
}

// readHeader reads the first part of a body and decodes the envelope header
// from it, before the sender is known. whole reports that prefix is already
// the complete (still encoded) body.
func (h *Handler) readHeader(r *http.Request, lease *bodyLease) (header EnvelopeHeader, prefix []byte, whole bool, err error) {
	if err := lease.reserve(firstBuffer); err != nil {
		return EnvelopeHeader{}, nil, false, err
	}
	prefix = make([]byte, firstBuffer)
	n, err := io.ReadFull(r.Body, prefix)
	prefix = prefix[:n]
	switch err {
	case nil:
	case io.EOF, io.ErrUnexpectedEOF:
		whole = true
	default:
		return EnvelopeHeader{}, nil, false, err
	}
	// Decoding works on bytes in memory, so the lock is held briefly and never
	// while waiting for a client.
	h.peek.Lock()
	defer h.peek.Unlock()
	header, err = decodeHeader(prefix, whole, contentEncoding(r), lease)
	return header, prefix, whole, err
}

// readRest reads what follows prefix and decodes the whole body.
func readRest(r *http.Request, prefix []byte, whole bool, lease *bodyLease) ([]byte, error) {
	if !whole {
		var err error
		if prefix, err = readBody(r.Body, prefix, MaxUnauthenticatedBytes, lease); err != nil {
			return nil, err
		}
	}
	return decodeBytes(prefix, contentEncoding(r), MaxEnvelopeBytes, lease)
}

// detachParts covers the parts of an event's envelope that can wait in a queue
// after the request ends and so must not keep the whole body alive. It copies
// the minidump that process hands to symbolication, and reserves room for the
// copies prepareAttachments makes.
func (h *Handler) detachParts(items []Item, lease *bodyLease) error {
	if !slices.ContainsFunc(items, func(it Item) bool { return it.Type == "event" }) {
		return nil
	}
	files, dump := 0, h.symb == nil
	for i := range items {
		it := &items[i]
		switch {
		case it.Type != "attachment":
		case it.AttachmentType != "event.minidump":
			if len(it.Payload) <= appattach.MaxFile {
				files += len(it.Payload)
			}
		case !dump && len(it.Payload) <= MaxMinidump:
			dump = true
			if err := lease.reserve(int64(len(it.Payload))); err != nil {
				return err
			}
			it.Payload = append(make([]byte, 0, len(it.Payload)), it.Payload...)
		}
	}
	return lease.reserve(int64(min(files, appattach.MaxEvent)))
}

// A slash cannot occur in an SDK category after ParseClientReport.
const serverCategory = "sentry/server"

func (o outcome) recordOmissions(reports ClientReportSink, site sites.Site, now time.Time) {
	if reports == nil {
		return
	}
	add := func(reason string, n int) {
		if n > 0 {
			reports.Add(site.ID, salts.LocalDay(now, site.TZ), reason, serverCategory, int64(n))
		}
	}
	add("unsupported_item", o.unsupported)
	add("attachment_limit", o.attachmentLimit)
	add("attachment_content", o.attachmentContent)
	add("attachment_no_event", o.attachmentNoEvent)
	add("attachment_symbolication", o.attachmentSymbolication)
}

type outcome struct {
	unsupported, attachmentLimit, attachmentContent int
	attachmentNoEvent, attachmentSymbolication      int

	accepted, rateLimited, queueFull int
	dropped                          int // items refused by a full queue that count as drops already
	spanLimited                      int // items over the span budget (also counted in rateLimited when nothing fit)
	logLimited                       int // log items over the daily quota
	reports, reportsFull             int // feedback that was queued, and that found its queue full
	eventsFull, logsFull, spansFull  int // items that found their queue full (also counted in queueFull)
	unstored                         int // log records, spans, feedback and sessions that found their queue full
	eventID                          string
}

// reserve holds room in the event queue for all events of a request, those that
// session totals become included.
func (h *Handler) reserve(site sites.Site, env Envelope, csp []appingest.Event, now time.Time) (*appingest.Places, bool) {
	n := len(csp)
	for _, it := range env.Items {
		switch it.Type {
		case "event":
			n++
		case "session", "sessions":
			n += sessionEventCount(it.Payload)
		}
	}
	return h.intake.Reserve(site, now, n)
}

func (h *Handler) process(site sites.Site, key sites.DSNKey, env Envelope, csp []appingest.Event, req RequestMeta, places *appingest.Places, now time.Time) outcome {
	var out outcome
	budgetKey := "dsn:" + key.PublicKey
	count := func(res appingest.Outcome) bool {
		switch {
		case res.QueueFull:
			out.queueFull++
			out.eventsFull++
			out.dropped++
		case res.Reason == appingest.ReasonRateLimited:
			out.rateLimited++
		case res.Reason == "":
			out.accepted++
			return true
		}
		return false
	}
	for _, ev := range csp {
		count(places.Accept(site, budgetKey, now, ev))
		if out.eventID == "" {
			out.eventID = ev.ID
		}
	}
	ctx := EventContext{
		EventID: env.Header.EventID, SentAt: env.Header.SentAt, SDKName: env.Header.SDK.Name, SDKVersion: env.Header.SDK.Version,
		ClientIP: req.ClientIP, UserAgent: req.UserAgent, Country: req.Country, Stats: h.stats,
	}
	// The first minidump that fits travels with the event to symbolication; it
	// is processed in memory and never stored.
	var dump []byte
	largeDump := false
	for _, it := range env.Items {
		if it.Type == "attachment" && it.AttachmentType == "event.minidump" {
			ctx.HasMinidump = true
			switch {
			case len(it.Payload) > MaxMinidump:
				h.stats.Add("minidump_too_large", 1)
				largeDump = true
			case dump == nil && h.symb != nil:
				dump = it.Payload
			case h.symb == nil:
				h.stats.Add("minidump_unprocessed", 1)
			}
		}
	}
	if ctx.HasMinidump && !slices.ContainsFunc(env.Items, func(it Item) bool { return it.Type == "event" }) {
		h.stats.Add("minidump_without_event", 1)
		h.intake.Drop(site, now, dropstats.AppInvalid)
	}
	prep := h.prepareAttachments(env.Items)
	out.attachmentLimit = prep.TooLarge + prep.overCount
	out.attachmentContent = prep.refused
	out.attachmentNoEvent = prep.withoutEvent
	perf := h.perfOn(site)
	for _, it := range env.Items {
		switch it.Type {
		case "transaction":
			if !perf {
				out.unsupported++
				h.stats.Add("item:transaction", 1)
				continue
			}
			if out.eventID == "" {
				out.eventID = env.Header.EventID
			}
			h.ingestSpans(&out, site, it, ctx, now, env.Header.EventID, false, parseTransaction)
		case "span":
			if !perf || !strings.HasPrefix(it.ContentType, "application/vnd.sentry.items.span.v2") {
				out.unsupported++
				h.stats.Add("item:span", 1)
				continue
			}
			h.ingestSpans(&out, site, it, ctx, now, "", true, parseSpanV2)
		case "log":
			h.ingestLogs(&out, site, it, now)
		case "event":
			if out.eventID == "" {
				out.eventID = env.Header.EventID
			}
			if len(it.Payload) > MaxEventBytes {
				h.stats.Add("too_large", 1)
				h.intake.Drop(site, now, dropstats.AppInvalid)
				continue
			}
			if h.normalise == nil {
				out.unsupported++
				h.stats.Add("event_unsupported", 1)
				continue
			}
			if reason := filterEvent(it.Payload, req.UserAgent, h.filtersFor(site)); reason != "" {
				h.stats.Add("filtered", 1)
				h.intake.Drop(site, now, dropstats.AppFiltered)
				continue
			}
			ev, body, err := h.normalise(it.Payload, ctx, site, now)
			if err != nil {
				if errors.Is(err, ErrTooOld) {
					h.intake.Drop(site, now, dropstats.TooOld)
					h.stats.Add("event_too_old", 1)
				} else {
					h.intake.Drop(site, now, dropstats.AppInvalid)
					h.stats.Add("event_invalid", 1)
				}
				continue
			}
			if out.eventID == "" {
				out.eventID = ev.ID
			}
			applyRow(&ev, body.Row)
			body.ReceivedAt, body.InstallID = now, ev.InstallID
			unreadable := largeDump && dump == nil // no other dump of the request took its place
			largeDump = false
			if dump != nil {
				body.Minidump, dump = dump, nil
			}
			if h.symb != nil && (h.symb.wants(body) || len(body.Minidump) > 0) {
				// The queued event is accepted later, so answer an exhausted
				// budget now: the sender must see 429, not a silent 200.
				if res := h.intake.Admit(site, budgetKey, now); res.Reason != "" {
					count(res)
					continue
				}
				body.Attachments, body.Files = h.symbolicationAttachments(prep)
				site, now := site, now
				place := places.Split() // the sender gets its answer now, so the room must last
				if h.symb.SubmitWith(ev, body, body.Row.SDKFingerprint, func(ev appingest.Event, body appingest.Body) {
					defer place.Release()
					if place.Accept(site, budgetKey, now, ev).Reason == "" {
						h.storeBody(site, now, body, incomplete{unreadable || body.BadMinidump, body.Unfinished, req.EventLost})
					}
				}) {
					out.attachmentSymbolication = len(prep.Files) - len(body.Files)
					continue
				}
				places.Join(place)
				body.Unfinished = true
			}
			body.Minidump = nil // not processed: the dump is dropped, never stored
			if count(places.Accept(site, budgetKey, now, ev)) {
				body.Attachments, body.Files = prep.Metas, prep.Files
				h.storeBody(site, now, body, incomplete{unreadable, body.Unfinished, req.EventLost})
			}
		case "session", "sessions":
			events, updates, start, err := parseSession(it.Payload, ctx, site, now)
			if err != nil {
				h.stats.Add("session_invalid", 1)
				h.intake.Drop(site, now, dropstats.AppInvalid)
				continue
			}
			var evRes appingest.Outcome
			for _, ev := range events {
				evRes = places.Accept(site, budgetKey, now, ev)
				count(evRes)
			}
			h.productSession(site, start, evRes, len(events) == 1)
			for _, u := range updates {
				if u.Init && len(events) == 1 {
					// The init row's Accept already took the budget. A retried
					// envelope is a duplicate there but the upsert is idempotent,
					// so it still goes through; other refusals do not.
					if evRes.Reason != "" && evRes.Reason != appingest.ReasonDuplicate {
						continue
					}
				} else if res := h.intake.TakeBudget(site, budgetKey, now); res.Reason != "" {
					count(res)
					continue
				}
				if h.sessions != nil && !h.sessions.Enqueue(u) {
					out.unstored++
				}
			}
		case "check_in":
			// Never reads the database: the monitor writer resolves the slug.
			switch ci, err := ParseCheckIn(it.Payload); {
			case err != nil:
				h.stats.Add("checkin_invalid", 1)
				h.intake.Drop(site, now, dropstats.AppCheckInInvalid)
			case h.checkins == nil:
				out.unsupported++
				h.stats.Add("checkin_discarded", 1)
			default:
				ci.SiteID, ci.At = site.ID, checkInAt(now)
				if h.checkins.Enqueue(ci) {
					h.stats.Add("checkin_queued", 1)
				} else {
					h.intake.Drop(site, now, dropstats.AppRateLimited) // the queue is full; it counts its own drops
					out.dropped++
				}
			}
		case "feedback", "user_report":
			item, err := ParseFeedback(it.Type, it.Payload, site, now)
			switch {
			case err != nil:
				h.stats.Add("feedback_invalid", 1)
				h.intake.Drop(site, now, dropstats.AppInvalid)
			case h.feedback == nil:
				out.unsupported++
				h.stats.Add("feedback_discarded", 1)
			case h.feedback.Add(item):
				h.stats.Add("feedback_stored", 1)
				out.reports++
			default:
				h.stats.Add("feedback_dropped", 1)
				out.reportsFull++
				out.unstored++
			}
		case "client_report":
			if counts, err := ParseClientReport(it.Payload); err == nil {
				var total int64
				for _, c := range counts {
					total += c.Quantity
					if h.reports != nil {
						h.reports.Add(site.ID, salts.LocalDay(now, site.TZ), c.Reason, c.Category, c.Quantity)
					}
				}
				h.stats.Add("client_report_discarded", uint64(max(total, 0)))
			} else {
				h.intake.Drop(site, now, dropstats.AppInvalid)
			}
			h.stats.Add("item:client_report", 1)
		case "attachment":
			switch {
			case it.AttachmentType == "event.minidump":
				// Counted above and processed with the event.
			case len(it.Payload) > MaxAttachment:
				h.stats.Add("attachment_too_large", 1)
			default:
				h.stats.Add("item:attachment", 1)
			}
		case "csp":
			if len(csp) == 0 {
				out.unsupported++
			}
		default:
			out.unsupported++
			h.stats.Add("item:"+safeCategory(it.Type), 1)
		}
	}
	return out
}

// incomplete is what an accepted event is stored without.
type incomplete struct {
	unreadable bool // a crash dump that could not be used
	skipped    bool // symbolication had no room for it, or failed
	eventLost  bool // see RequestMeta.EventLost
}

// storeBody queues the details of an accepted event and counts what the event is
// stored without. Skipped symbolication and lost details count once together; the
// other two reasons are independent of them.
func (h *Handler) storeBody(site sites.Site, now time.Time, body appingest.Body, without incomplete) {
	if without.eventLost {
		h.intake.Drop(site, now, dropstats.AppMinidumpEventLost)
	}
	if without.unreadable {
		h.intake.Drop(site, now, dropstats.AppMinidumpUnreadable)
	}
	if h.bodies != nil && !h.bodies.Enqueue(body) {
		h.stats.Add("body_queue_full", 1)
		without.skipped = true
	}
	if without.skipped {
		h.intake.Drop(site, now, dropstats.AppDetailsSkipped)
	}
}

func isFeedbackItem(t string) bool { return t == "feedback" || t == "user_report" }

// applyRow copies the normaliser's extra columns onto the event.
func applyRow(ev *appingest.Event, r appingest.RowExtras) {
	ev.Title, ev.MessageHash, ev.UserHash = r.Title, r.MessageHash, r.UserHash
	ev.Culprit, ev.Transaction, ev.Dist = r.Culprit, r.Transaction, r.Dist
	ev.SDKName, ev.SDKVersion, ev.GroupingVersion = r.SDKName, r.SDKVersion, r.GroupingVersion
	ev.GroupingAlias = r.GroupingAlias
}

// safeCategory keeps a hostile item type from minting unbounded categories.
func safeCategory(t string) string {
	if t == "" || len(t) > 32 {
		return "unknown"
	}
	for _, c := range []byte(t) {
		if !(c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '_' || c == '.') {
			return "unknown"
		}
	}
	return t
}

// clientKey is the in-memory limiter key; the address is never stored.
func (h *Handler) clientKey(r *http.Request) string {
	if ip, ok := clientip.Resolve(r, h.trusted); ok {
		return ip.String()
	}
	return "unknown"
}

func authParamsFromQuery(r *http.Request) authParams {
	var p authParams
	q := r.URL.Query()
	p.addKey(q.Get("sentry_key"))
	p.version = q.Get("sentry_version")
	return p
}

// applyOrigin enforces a key's allowed origins for browser requests. Requests
// without an Origin header (SDKs outside browsers) are not restricted.
func (h *Handler) applyOrigin(w http.ResponseWriter, r *http.Request, key sites.DSNKey) error {
	if len(key.AllowedOrigins) == 0 {
		return nil
	}
	origin := r.Header.Get("Origin")
	if origin == "" {
		return nil
	}
	for _, allowed := range key.AllowedOrigins {
		if strings.EqualFold(allowed, origin) {
			w.Header().Set("Access-Control-Allow-Origin", origin)
			w.Header().Add("Vary", "Origin")
			return nil
		}
	}
	w.Header().Add("Vary", "Origin")
	return errors.New("origin not allowed")
}

func (h *Handler) authFailure(w http.ResponseWriter, siteID int32, now time.Time, err error) {
	if !errors.Is(err, ErrVersion) {
		h.intake.DropRequest(h.sites, siteID, now, dropstats.AppKeyRefused)
	}
	switch {
	case errors.Is(err, ErrVersion):
		h.fail(w, http.StatusBadRequest, "unsupported sentry_version")
	case errors.Is(err, ErrAuthMultiple):
		h.fail(w, http.StatusUnauthorized, "multiple DSN keys")
	case errors.Is(err, ErrAuthMissing):
		h.fail(w, http.StatusUnauthorized, "missing DSN key")
	default:
		h.fail(w, http.StatusUnauthorized, "invalid DSN key")
	}
}

// countBusy counts a request refused for a full queue, unless the drops of its
// events are counted already.
func (h *Handler) countBusy(site sites.Site, now time.Time, out outcome) {
	if out.dropped == 0 {
		h.intake.Drop(site, now, dropstats.AppRequestBusy)
	}
}

// bodyFailure answers a request whose body could not be used. site is empty
// while the project is not proven; such a request is not counted.
func (h *Handler) bodyFailure(w http.ResponseWriter, site sites.Site, now time.Time, err error) {
	if errors.Is(err, errBodyBudget) {
		h.stats.Add("body_budget_full", 1)
		h.intake.Drop(site, now, dropstats.AppRequestBusy)
		w.Header().Set("Retry-After", "5")
		h.fail(w, http.StatusServiceUnavailable, "too many request bytes in flight")
		return
	}
	if errors.Is(err, ErrTooLarge) {
		h.intake.Drop(site, now, dropstats.AppRequestTooLarge)
		h.fail(w, http.StatusRequestEntityTooLarge, "envelope too large")
		return
	}
	h.fail(w, http.StatusBadRequest, "malformed envelope")
}
