package sentryingest

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"strings"
	"time"

	"supermetry/internal/clientip"
	"supermetry/internal/dropstats"
	"supermetry/internal/sites"
)

// Limits of the /minidump/ form. The whole decoded body is capped at the
// largest dump plus the JSON event plus room for the other fields.
const (
	minidumpFormExtra   = 256 << 10
	maxMinidumpBody     = MaxMinidump + MaxEventBytes + minidumpFormExtra
	maxMinidumpFields   = 64 << 10 // read bytes of the allowlisted fields, apart from the sentry JSON
	maxInitialScope     = 64 << 10
	maxMinidumpParts    = 100
	maxMinidumpFieldLen = 1 << 10
	minidumpFileField   = "upload_file_minidump"
	// initialScopeField is what the Electron SDK knows at the start of the app: release,
	// environment, user and tags. A crash of a renderer has no event, only this.
	initialScopeField = "sentry___initialScope"
	// maxMinidumpRequests bounds the /minidump/ bodies held in memory at once:
	// each can take up to twice the dump size while it is parsed.
	maxMinidumpRequests = 4
)

var minidumpSlots = make(chan struct{}, maxMinidumpRequests)

var errMinidumpForm = errors.New("malformed minidump form")

// minidumpForm is what the allowlisted parts of a Crashpad upload hold.
type minidumpForm struct {
	file   []byte
	sentry []byte            // the "sentry" JSON event, or the one sent in parts
	scope  []byte            // the JSON of initialScopeField
	fields map[string]string // sentry[...] and Crashpad annotations, by field name
	lost   bool              // an event was sent, but none that can be read
}

// parseMinidumpForm reads the multipart body. Only the dump, the sentry event
// and a few allowlisted fields are read; every other part is skipped unread.
// A dump over MaxMinidump is ErrTooLarge.
func parseMinidumpForm(body []byte, boundary string) (minidumpForm, error) {
	return readMinidumpForm(body, boundary, nil)
}

// readMinidumpForm is parseMinidumpForm with the lease covering the dump and
// the event.
func readMinidumpForm(body []byte, boundary string, lease *bodyLease) (minidumpForm, error) {
	f := minidumpForm{fields: map[string]string{}}
	mr := multipart.NewReader(bytes.NewReader(body), boundary)
	fieldBytes := 0
	var parts eventParts
	for i := 0; ; i++ {
		part, err := mr.NextPart()
		if err == io.EOF {
			if f.sentry == nil {
				f.sentry, err = parts.join(lease)
				f.lost = err == nil && f.sentry == nil && (f.lost || parts.seen)
				return f, err
			}
			f.lost = false
			return f, nil
		}
		if err != nil || i >= maxMinidumpParts {
			return f, errMinidumpForm
		}
		name := part.FormName()
		switch {
		case name == minidumpFileField:
			if f.file != nil {
				continue
			}
			data, err := readGrowing(part, nil, MaxMinidump, lease)
			if errors.Is(err, ErrTooLarge) || errors.Is(err, errBodyBudget) {
				return f, err
			}
			if err != nil {
				return f, errMinidumpForm
			}
			f.file = data
		case name == "sentry":
			if f.sentry != nil { // the first usable one counts, as in Relay
				continue
			}
			data, err := readGrowing(part, nil, MaxEventBytes, lease)
			if errors.Is(err, errBodyBudget) {
				return f, err
			}
			if err != nil && !errors.Is(err, ErrTooLarge) {
				return f, errMinidumpForm
			}
			if err == nil && jsonObject(data) {
				f.sentry = data
				parts.drop(lease)
			} else {
				if text := bytes.TrimSpace(data); err != nil || len(text) > 0 && string(text) != "null" {
					f.lost = true
				}
				lease.release(int64(cap(data)))
			}
		case name == initialScopeField:
			if f.scope != nil {
				continue
			}
			data, err := readGrowing(part, nil, maxInitialScope, lease)
			if errors.Is(err, errBodyBudget) {
				return f, err
			}
			if err != nil && !errors.Is(err, ErrTooLarge) {
				return f, errMinidumpForm
			}
			f.scope = []byte{}
			if err == nil {
				f.scope = data
			}
		case eventPartNumber(name) > 0:
			if f.sentry != nil {
				continue
			}
			err := parts.read(eventPartNumber(name), part, lease)
			if errors.Is(err, errBodyBudget) {
				return f, err
			}
			if err != nil {
				return f, errMinidumpForm
			}
		case minidumpFieldAllowed(name):
			data, err := io.ReadAll(io.LimitReader(part, maxMinidumpFieldLen))
			if err != nil {
				return f, errMinidumpForm
			}
			if fieldBytes += len(data); fieldBytes <= maxMinidumpFields {
				f.fields[name] = string(data)
			}
		}
	}
}

func minidumpFieldAllowed(name string) bool {
	switch name {
	case "prod", "ver", "ptype", "platform", "sentry[release]", "sentry[environment]", "sentry[dist]", "sentry[user][id]":
		return true
	}
	if k, ok := strings.CutPrefix(name, "sentry[tags]["); ok {
		k, ok = strings.CutSuffix(k, "]")
		return ok && k != "" && len(k) <= 64 && !strings.ContainsAny(k, "[]")
	}
	return false
}

// minidumpEvent builds the event JSON of an upload: the sentry JSON when sent,
// overlaid with the bracket fields and the Crashpad annotations.
func minidumpEvent(f minidumpForm, id string) ([]byte, error) {
	m, err := decodeObject(f.sentry)
	if err != nil {
		m = map[string]any{}
		// A readable event has the whole scope of the moment, so what it lacks the
		// app has removed since its start. Without one the start is all there is.
		if scope, err := decodeObject(f.scope); err == nil {
			for _, key := range []string{"release", "environment", "user", "tags"} {
				if scope[key] != nil {
					m[key] = scope[key]
				}
			}
		}
	}
	tags := tagPairs(m["tags"])
	m["event_id"] = id
	if _, ok := m["platform"]; !ok {
		m["platform"] = "native"
	}
	m["level"] = "fatal"
	set := func(key, field string) {
		if v := strings.TrimSpace(f.fields[field]); v != "" {
			m[key] = v
		}
	}
	set("release", "sentry[release]")
	set("environment", "sentry[environment]")
	set("dist", "sentry[dist]")
	if _, ok := m["release"]; !ok {
		set("release", "ver")
	}
	for name, v := range f.fields {
		if k, ok := strings.CutPrefix(name, "sentry[tags]["); ok {
			tags[strings.TrimSuffix(k, "]")] = v
		}
	}
	if v := strings.TrimSpace(f.fields["ptype"]); v != "" {
		if _, ok := tags["process"]; !ok {
			tags["process"] = v
		}
	}
	if len(tags) > 0 {
		m["tags"] = tags
	}
	if v := strings.TrimSpace(f.fields["sentry[user][id]"]); v != "" {
		u, _ := m["user"].(map[string]any)
		if u == nil {
			u = map[string]any{}
		}
		u["id"] = v
		m["user"] = u
	}
	ctxs, _ := m["contexts"].(map[string]any)
	if ctxs == nil {
		ctxs = map[string]any{}
	}
	if v := strings.TrimSpace(f.fields["prod"]); v != "" {
		app, _ := ctxs["app"].(map[string]any)
		if app == nil {
			app = map[string]any{}
		}
		if _, ok := app["app_name"]; !ok {
			app["app_name"] = v
		}
		ctxs["app"] = app
	}
	if v := strings.TrimSpace(f.fields["platform"]); v != "" {
		if _, ok := ctxs["os"]; !ok {
			ctxs["os"] = map[string]any{"name": v}
		}
	}
	if len(ctxs) > 0 {
		m["contexts"] = ctxs
	}
	return json.Marshal(m)
}

func newEventID() string {
	var b [16]byte
	_, _ = rand.Read(b[:])
	return hex.EncodeToString(b[:])
}

func hyphenate(id string) string {
	if len(id) != 32 {
		return id
	}
	return id[:8] + "-" + id[8:12] + "-" + id[12:16] + "-" + id[16:20] + "-" + id[20:]
}

func (h *Handler) minidumpFail(w http.ResponseWriter, status int, detail string) {
	w.Header().Set("X-Sentry-Error", detail)
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.WriteHeader(status)
	_, _ = io.WriteString(w, detail+"\n")
}

func (h *Handler) minidumpBusy(w http.ResponseWriter, site sites.Site, now time.Time) {
	h.stats.Add("body_budget_full", 1)
	h.intake.Drop(site, now, dropstats.AppRequestBusy)
	w.Header().Set("Retry-After", "5")
	h.minidumpFail(w, http.StatusServiceUnavailable, "too many request bytes in flight")
}

// serveMinidump handles POST /api/{id}/minidump/: a Crashpad-style multipart
// upload. It authenticates by DSN key before reading the body, caps the body
// before and after decompression, and sends the dump through the same
// symbolication stage as an envelope attachment. CORS is not offered.
func (h *Handler) serveMinidump(w http.ResponseWriter, r *http.Request, rt route) {
	hdr := w.Header()
	now := h.now()
	if r.Method != http.MethodPost {
		hdr.Set("Allow", "POST")
		h.minidumpFail(w, http.StatusMethodNotAllowed, "method not allowed")
		return
	}
	if !h.ips.allow(h.clientKey(r), now) {
		h.stats.Add("ip_rate_limited", 1)
		h.intake.DropRequest(h.sites, rt.siteID, now, dropstats.AppRateLimitedIP)
		hdr.Set("Retry-After", "60")
		h.minidumpFail(w, http.StatusTooManyRequests, "rate limited")
		return
	}
	// A key travels in the query or a header; there is no envelope header to
	// carry one, so an unauthenticated body is never read.
	site, key, err := Authenticate(r, EnvelopeHeader{}, rt.siteID, h.sites, now)
	if err != nil {
		if !errors.Is(err, ErrVersion) {
			h.intake.DropRequest(h.sites, rt.siteID, now, dropstats.AppKeyRefused)
		}
		switch {
		case errors.Is(err, ErrVersion):
			h.minidumpFail(w, http.StatusBadRequest, "unsupported sentry_version")
		case errors.Is(err, ErrAuthMissing):
			h.minidumpFail(w, http.StatusUnauthorized, "missing DSN key")
		default:
			h.minidumpFail(w, http.StatusUnauthorized, "invalid DSN key")
		}
		return
	}
	mediaType, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != "multipart/form-data" || params["boundary"] == "" {
		h.minidumpFail(w, http.StatusBadRequest, "expected multipart/form-data")
		return
	}
	select {
	case minidumpSlots <- struct{}{}:
	default:
		h.stats.Add("inflight_full", 1)
		h.intake.Drop(site, now, dropstats.AppRequestBusy)
		hdr.Set("Retry-After", "5")
		h.minidumpFail(w, http.StatusServiceUnavailable, "too many requests in flight")
		return
	}
	lease := h.bodyMem.lease()
	defer lease.close()
	form, err := func() (minidumpForm, error) {
		defer func() { <-minidumpSlots }()
		body, err := decodeBodyCaps(r, maxMinidumpBody, maxMinidumpBody, lease)
		if err != nil {
			return minidumpForm{}, err
		}
		defer lease.release(int64(cap(body)))
		return readMinidumpForm(body, params["boundary"], lease)
	}()
	switch {
	case errors.Is(err, errBodyBudget):
		h.minidumpBusy(w, site, now)
		return
	case errors.Is(err, ErrTooLarge):
		h.stats.Add("minidump_too_large", 1)
		h.intake.Drop(site, now, dropstats.AppRequestTooLarge)
		h.minidumpFail(w, http.StatusRequestEntityTooLarge, "minidump too large")
		return
	case err != nil:
		h.minidumpFail(w, http.StatusBadRequest, "malformed upload")
		return
	case form.file == nil:
		h.minidumpFail(w, http.StatusBadRequest, "missing "+minidumpFileField)
		return
	case !bytes.HasPrefix(form.file, []byte("MDMP")):
		h.stats.Add("minidump_invalid", 1)
		h.intake.Drop(site, now, dropstats.AppMinidumpUnreadable)
		h.minidumpFail(w, http.StatusBadRequest, "not a minidump")
		return
	}

	id := newEventID()
	payload, err := minidumpEvent(form, id)
	if len(form.sentry) > 0 && (err != nil || len(payload) > MaxEventBytes) { // the crash counts without its event
		form.sentry, form.lost = nil, true
		payload, err = minidumpEvent(form, id)
	}
	if form.lost {
		h.stats.Add("minidump_event_dropped", 1)
	}
	if err != nil || len(payload) > MaxEventBytes {
		h.minidumpFail(w, http.StatusBadRequest, "invalid event")
		return
	}
	if !h.spike.take(site.ID, 1, now) {
		h.intake.Drop(site, now, dropstats.AppRateLimited)
		h.stats.Add("spike_protection", 1)
		hdr.Set("Retry-After", "60")
		h.minidumpFail(w, http.StatusTooManyRequests, "spike protection")
		return
	}
	req := RequestMeta{UserAgent: r.UserAgent(), SDKClient: collectAuth(r, EnvelopeHeader{}).client, EventLost: form.lost}
	if ip, ok := clientip.Resolve(r, h.trusted); ok {
		req.ClientIP = ip
		if h.geo != nil {
			req.Country = h.geo.Country(ip)
		}
	}
	env := Envelope{
		Header: EnvelopeHeader{EventID: id, SDK: SDKInfo{Name: "minidump.crashpad"}, SentAt: time.Time{}},
		Items: []Item{
			{Type: "event", ContentType: "application/json", Payload: payload},
			{Type: "attachment", AttachmentType: "event.minidump", Filename: "upload_file_minidump.dmp", Payload: form.file},
		},
	}
	form = minidumpForm{}
	if err := h.detachParts(env.Items, lease); err != nil {
		h.minidumpBusy(w, site, now)
		return
	}
	places, ok := h.reserve(site, env, nil, now)
	if !ok {
		hdr.Set("Retry-After", "5")
		h.minidumpFail(w, http.StatusServiceUnavailable, "ingest queue full")
		return
	}
	defer places.Release()
	out := h.process(site, key, env, nil, req, places, now)
	switch {
	case out.accepted == 0 && out.queueFull > 0:
		h.countBusy(site, now, out)
		hdr.Set("Retry-After", "5")
		h.minidumpFail(w, http.StatusServiceUnavailable, "ingest queue full")
	case out.accepted == 0 && out.rateLimited > 0:
		hdr.Set("Retry-After", "60")
		h.minidumpFail(w, http.StatusTooManyRequests, "rate limited")
	default:
		hdr.Set("Content-Type", "text/plain; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_, _ = io.WriteString(w, hyphenate(id))
	}
}
