package appingest

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/netip"
	"time"

	"supermetry/internal/appproduct"
	"supermetry/internal/clientip"
	"supermetry/internal/dropstats"
	"supermetry/internal/platform/appkeys"
	"supermetry/internal/sites"
)

const (
	keyHeader        = "X-Supermetry-Key"
	ipRequestsPerMin = 60
	unauthorizedBody = `{"error":"unauthorized"}` + "\n"
	badRequestBody   = `{"error":"bad_request"}` + "\n"
	unavailableBody  = `{"error":"unavailable"}` + "\n"
	rateLimitedBody  = `{"error":"rate_limited"}` + "\n"
	allowedHeaders   = "Content-Type, X-Supermetry-Key"
	preflightMaxAgeS = "86400"
	clientIPUnknown  = "unknown"
)

// Handler serves POST /api/public/v1/app-events. The ingest key is the trust
// signal, so there is no bot filter and no allowed-hosts check, and any origin
// may send.
type Handler struct {
	sites   sites.Registry
	intake  *Intake
	product ProductSink
	trusted []netip.Prefix
	now     func() time.Time
	ips     *budgetMap
}

// ProductSink takes screen and custom-event reports. Without one, product
// kinds are dropped as invalid.
type ProductSink interface {
	// Prepare must be followed by Cancel; only Commit stores or counts the hit.
	Prepare(ctx context.Context, site sites.Site, hit appproduct.Hit) *appproduct.Prepared
}

// WithProduct routes the screen and event kinds to the product adapter.
func (h *Handler) WithProduct(sink ProductSink) *Handler {
	h.product = sink
	return h
}

// NewHandler builds the endpoint. now may be nil.
func NewHandler(registry sites.Registry, intake *Intake, trustedProxies []netip.Prefix, now func() time.Time) *Handler {
	if now == nil {
		now = time.Now
	}
	return &Handler{
		sites: registry, intake: intake, trusted: trustedProxies, now: now,
		ips: newBudgetMap(ipRequestsPerMin, time.Minute),
	}
}

type dropped struct {
	Index  int    `json:"index"`
	Reason string `json:"reason"`
}

type warning struct {
	Index  int    `json:"index"`
	Reason string `json:"reason"`
	Tag    string `json:"tag"`
}

type response struct {
	Accepted int       `json:"accepted"`
	Dropped  []dropped `json:"dropped"`
	Warnings []warning `json:"warnings"`
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Access-Control-Allow-Origin", "*")
	if r.Method == http.MethodOptions {
		w.Header().Set("Access-Control-Allow-Methods", "POST, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", allowedHeaders)
		w.Header().Set("Access-Control-Max-Age", preflightMaxAgeS)
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if r.Method != http.MethodPost {
		h.reply(w, http.StatusBadRequest, badRequestBody)
		return
	}
	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, maxRequestBytes))
	if err != nil {
		h.reply(w, http.StatusBadRequest, badRequestBody)
		return
	}
	publicID, events, ok := decodeRequest(body)
	if !ok {
		h.reply(w, http.StatusBadRequest, badRequestBody)
		return
	}
	plain := r.Header.Get(keyHeader)
	site, found := h.sites.ByPublicID(publicID)
	now := h.now()
	if !found || site.Kind != sites.KindApp || site.App == nil {
		h.reply(w, http.StatusUnauthorized, unauthorizedBody)
		return
	}
	var hash [32]byte
	valid := appkeys.Valid(plain) // before hashing, so an overlong key costs nothing
	if valid {
		hash = appkeys.Hash(plain)
		valid = site.App.KeyValid(hash, now)
	}
	if !valid {
		h.intake.Drop(site, now, dropstats.AppKeyRefused)
		h.reply(w, http.StatusUnauthorized, unauthorizedBody)
		return
	}
	if !h.ips.take(h.clientKey(r), now) {
		h.intake.Drop(site, now, dropstats.AppRateLimitedIP)
		w.Header().Set("Retry-After", "1")
		h.reply(w, http.StatusTooManyRequests, rateLimitedBody)
		return
	}

	budgetKey := string(hash[:])
	parsed := parseEvents(events)
	// Without room for a screen or custom event the whole request is refused before
	// anything of it is taken, so the sender can try all of it again.
	products, ok := h.prepareProducts(r.Context(), site, budgetKey, now, parsed)
	defer products.cancel()
	if !ok {
		h.intake.Drop(site, now, dropstats.AppRequestBusy)
		w.Header().Set("Retry-After", "5")
		h.reply(w, http.StatusServiceUnavailable, unavailableBody)
		return
	}

	out := response{Dropped: []dropped{}, Warnings: []warning{}}
	for index, one := range parsed {
		event := one.Event
		if !one.ok {
			h.intake.Drop(site, now, dropstats.AppInvalid)
			out.Dropped = append(out.Dropped, dropped{Index: index, Reason: ReasonInvalid})
			continue
		}
		if event.IsProduct() {
			if reason := h.acceptProduct(site, budgetKey, now, event, products[index]); reason != "" {
				out.Dropped = append(out.Dropped, dropped{Index: index, Reason: reason})
			} else {
				out.Accepted++
			}
			continue
		}
		outcome := h.intake.Accept(site, budgetKey, now, event)
		for _, tag := range outcome.Stripped {
			out.Warnings = append(out.Warnings, warning{Index: index, Reason: ReasonTagNotAllowed, Tag: tag})
		}
		if outcome.Reason != "" {
			out.Dropped = append(out.Dropped, dropped{Index: index, Reason: outcome.Reason})
			continue
		}
		out.Accepted++
	}
	encoded, err := json.Marshal(out)
	if err != nil {
		h.reply(w, http.StatusInternalServerError, badRequestBody)
		return
	}
	h.reply(w, http.StatusAccepted, string(encoded)+"\n")
}

type parsedEvent struct {
	Event
	ok bool
}

func parseEvents(raw []any) []parsedEvent {
	out := make([]parsedEvent, len(raw))
	for i, one := range raw {
		if object, isObject := one.(map[string]any); isObject {
			event, err := ParseEvent(object)
			out[i] = parsedEvent{Event: event, ok: err == nil}
		}
	}
	return out
}

// preparedProducts holds the screens and custom events of a request by their index.
type preparedProducts map[int]*appproduct.Prepared

func (p preparedProducts) cancel() {
	for _, one := range p {
		one.Cancel()
	}
}

// prepareProducts is not ok when a screen or custom event cannot be stored now but
// could be later. A key without budget is left to acceptProduct: its events must not
// cost a database read.
func (h *Handler) prepareProducts(ctx context.Context, site sites.Site, budgetKey string, now time.Time, events []parsedEvent) (preparedProducts, bool) {
	out := preparedProducts{}
	if h.product == nil {
		return out, true
	}
	for i, ev := range events {
		if !ev.ok || !ev.IsProduct() {
			continue
		}
		if len(out) == 0 && !h.intake.budgets.has(budgetKey, now) {
			return out, true
		}
		out[i] = h.product.Prepare(ctx, site, appproduct.Hit{
			SiteID: site.ID, TS: ev.TS, InstallID: ev.InstallID, Screen: ev.Screen, Name: ev.Name, Props: ev.Props,
			Release: ev.Release, Platform: ev.Platform, OSVersion: ev.OSVersion, DeviceClass: ev.DeviceClass,
		})
		if out[i].QueueFull() {
			return out, false
		}
	}
	return out, true
}

// acceptProduct stores one prepared screen or event report and returns the wire
// drop reason, or "" when it was accepted.
func (h *Handler) acceptProduct(site sites.Site, budgetKey string, now time.Time, ev Event, prepared *appproduct.Prepared) string {
	if h.product == nil {
		h.intake.Drop(site, now, dropstats.AppInvalid)
		return ReasonInvalid
	}
	gate, release := h.intake.Gate(site, budgetKey, now, ev.ID)
	if gate.Reason != "" {
		return gate.Reason
	}
	if prepared == nil { // the budget was used up a moment ago
		release()
		h.intake.Drop(site, now, dropstats.AppRateLimited)
		return ReasonRateLimited
	}
	if outcome := prepared.Commit(); outcome.Dropped {
		release()
		return WireReason(outcome.Reason)
	}
	return ""
}

func (h *Handler) reply(w http.ResponseWriter, status int, body string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, body)
}

// clientKey is the in-memory rate-limit key; the address is never stored.
func (h *Handler) clientKey(r *http.Request) string {
	if ip, ok := clientip.Resolve(r, h.trusted); ok {
		return ip.String()
	}
	return clientIPUnknown
}

// decodeRequest parses {"site": string, "events": [1..20 items]}.
func decodeRequest(body []byte) (site string, events []any, ok bool) {
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()
	var request struct {
		Site   any `json:"site"`
		Events any `json:"events"`
	}
	if err := decoder.Decode(&request); err != nil || decoder.More() {
		return "", nil, false
	}
	site, isString := request.Site.(string)
	events, isArray := request.Events.([]any)
	if !isString || site == "" || !isArray || len(events) < 1 || len(events) > maxEventsPerRequest {
		return "", nil, false
	}
	return site, events, true
}
