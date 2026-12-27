package platformhttp

import (
	"errors"
	"mime"
	"net/http"
	"strconv"
	"strings"
	"time"

	"supermetry/internal/appattach"
	"supermetry/internal/appquery"
	"supermetry/internal/apprelease"
	"supermetry/internal/platform/authz"
	"supermetry/internal/querylimit"
	"supermetry/internal/sentryingest"
	coresites "supermetry/internal/sites"
)

const (
	maxReleaseParam     = apprelease.MaxLength
	maxEnvironmentParam = 32
	maxPlatformParam    = 32
	maxIssueQuery       = 100
)

// appHealthSite resolves an app project the caller may use. Reads need
// stats.read (every member role); a change needs site.edit (owner, admin and
// editor, the "member" of the product language).
func (h *handler) appHealthSite(w http.ResponseWriter, r *http.Request, action authz.Action, roles ...authz.Role) (authz.Principal, coresites.Site, bool) {
	principal, site, ok := h.sitePrincipal(w, r, action, roles...)
	if !ok {
		return principal, site, false
	}
	if site.Kind != coresites.KindApp || h.deps.Store == nil {
		writeProblem(w, http.StatusNotFound, "Not found", "not an app project")
		return principal, site, false
	}
	// The handler reads with r's context, and the limit shares the places for
	// expensive reads between callers.
	*r = *r.WithContext(querylimit.WithCaller(r.Context(), queryCaller(principal)))
	return principal, site, true
}

// queryCaller names a principal for the query limit, as the MCP tools do.
func queryCaller(p authz.Principal) string {
	if p.UserID != 0 {
		return "user:" + strconv.FormatInt(p.UserID, 10)
	}
	return "key:" + strconv.FormatInt(p.KeyID, 10)
}

func (h *handler) appReadSite(w http.ResponseWriter, r *http.Request) (coresites.Site, bool) {
	_, site, ok := h.appHealthSite(w, r, authz.ActionStatsRead, linkRoles()...)
	return site, ok
}

func (h *handler) appQuerier() *appquery.Querier {
	return appquery.New(h.deps.Store.Pool, h.deps.Now).WithLimit(h.deps.AppReads)
}

func appScope(site coresites.Site) appquery.Scope {
	return appquery.Scope{SiteID: site.ID, OrgID: site.OrgID, TZ: siteLocation(site), RetentionDays: int(site.Retention)}
}

// appFilter reads from, to, release, environment and platform.
func appFilter(w http.ResponseWriter, r *http.Request, site coresites.Site, now time.Time) (appquery.Filter, bool) {
	from, to, ok := statsRange(w, r, site, now)
	if !ok {
		return appquery.Filter{}, false
	}
	var f appquery.Filter
	var err error
	if f.From, err = time.Parse(time.DateOnly, from); err == nil {
		f.To, err = time.Parse(time.DateOnly, to)
	}
	if err != nil {
		writeProblem(w, http.StatusBadRequest, "Bad request", "from and to must be dates as YYYY-MM-DD")
		return f, false
	}
	query := r.URL.Query()
	for _, p := range []struct {
		name string
		max  int
		dst  *string
	}{
		{"release", maxReleaseParam, &f.Release}, {"environment", maxEnvironmentParam, &f.Environment}, {"platform", maxPlatformParam, &f.Platform},
	} {
		v := query.Get(p.name)
		if len(v) > p.max {
			writeProblem(w, http.StatusBadRequest, "Bad request", p.name+" is too long")
			return f, false
		}
		*p.dst = v
	}
	return f, true
}

// appQueryError maps appquery errors onto problem responses.
func appQueryError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case writeQueryLimitProblem(w, err):
	case errors.Is(err, appquery.ErrNotFound):
		writeProblem(w, http.StatusNotFound, "Not found", "issue not found")
	case errors.Is(err, appquery.ErrRange), errors.Is(err, appquery.ErrInvalid):
		writeProblem(w, http.StatusBadRequest, "Bad request", strings.TrimPrefix(err.Error(), appquery.ErrInvalid.Error()+": "))
	default:
		appServiceError(w, r, err)
	}
}

// writeAppRows answers with a report that is a list, and with the first day of which it has
// all events if the range starts before that day.
func (h *handler) writeAppRows(w http.ResponseWriter, r *http.Request, site coresites.Site, f appquery.Filter, body map[string]any) {
	from, err := h.appQuerier().DataAvailableFrom(r.Context(), appScope(site), f)
	if err != nil {
		appQueryError(w, r, err)
		return
	}
	if from != "" {
		body["data_available_from"] = from
	}
	writeJSON(w, http.StatusOK, body)
}

func (h *handler) getAppOverview(w http.ResponseWriter, r *http.Request) {
	site, ok := h.appReadSite(w, r)
	if !ok {
		return
	}
	f, ok := appFilter(w, r, site, h.deps.Now())
	if !ok {
		return
	}
	out, err := h.appQuerier().Overview(r.Context(), appScope(site), f)
	if err != nil {
		appQueryError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (h *handler) listAppIssues(w http.ResponseWriter, r *http.Request) {
	principal, site, ok := h.appHealthSite(w, r, authz.ActionStatsRead, linkRoles()...)
	if !ok {
		return
	}
	in, ok := h.appIssueQuery(w, r, principal, site)
	if !ok {
		return
	}
	var err error
	if raw := r.URL.Query().Get("limit"); raw != "" {
		if in.Limit, err = strconv.Atoi(raw); err != nil || in.Limit < 1 {
			writeProblem(w, http.StatusBadRequest, "Bad request", "limit must be a positive integer")
			return
		}
	}
	if raw := r.URL.Query().Get("offset"); raw != "" {
		if in.Offset, err = strconv.Atoi(raw); err != nil || in.Offset < 0 {
			writeProblem(w, http.StatusBadRequest, "Bad request", "offset must be a non-negative integer")
			return
		}
	}
	out, err := h.appQuerier().Issues(r.Context(), appScope(site), in)
	if err != nil {
		appQueryError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (h *handler) getAppIssue(w http.ResponseWriter, r *http.Request) {
	h.readAppIssue(w, r, false)
}

func (h *handler) getAppIssueBreakdowns(w http.ResponseWriter, r *http.Request) {
	h.readAppIssue(w, r, true)
}

func (h *handler) readAppIssue(w http.ResponseWriter, r *http.Request, onlyBreakdowns bool) {
	site, ok := h.appReadSite(w, r)
	if !ok {
		return
	}
	id, err := parseInt64(r.PathValue("issue"))
	if err != nil {
		writeProblem(w, http.StatusNotFound, "Not found", "issue not found")
		return
	}
	f, ok := appFilter(w, r, site, h.deps.Now())
	if !ok {
		return
	}
	q := h.appQuerier()
	if onlyBreakdowns {
		rows, err := q.IssueBreakdowns(r.Context(), appScope(site), id, f)
		if err != nil {
			appQueryError(w, r, err)
			return
		}
		writeJSON(w, http.StatusOK, map[string]any{"breakdowns": rows})
		return
	}
	read := q.Issue
	switch r.URL.Query().Get("breakdowns") {
	case "", "true":
	case "false":
		read = q.IssueWithoutBreakdowns
	default:
		writeProblem(w, http.StatusBadRequest, "Bad request", "breakdowns must be true or false")
		return
	}
	out, err := read(r.Context(), appScope(site), id, f)
	if err != nil {
		appQueryError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// listAppIssueEvents pages through the events of one issue.
func (h *handler) listAppIssueEvents(w http.ResponseWriter, r *http.Request) {
	site, ok := h.appReadSite(w, r)
	if !ok {
		return
	}
	id, err := parseInt64(r.PathValue("issue"))
	if err != nil {
		writeProblem(w, http.StatusNotFound, "Not found", "issue not found")
		return
	}
	var in appquery.IssueEventsQuery
	if in.Filter, ok = appFilter(w, r, site, h.deps.Now()); !ok {
		return
	}
	query := r.URL.Query()
	in.Cursor = query.Get("cursor")
	if raw := query.Get("limit"); raw != "" {
		if in.Limit, err = strconv.Atoi(raw); err != nil || in.Limit < 1 {
			writeProblem(w, http.StatusBadRequest, "Bad request", "limit must be a positive integer")
			return
		}
	}
	switch query.Get("order") {
	case "", "newest":
	case "oldest":
		in.OldestFirst = true
	default:
		writeProblem(w, http.StatusBadRequest, "Bad request", "order must be newest or oldest")
		return
	}
	out, err := h.appQuerier().IssueEvents(r.Context(), appScope(site), id, in)
	if err != nil {
		appQueryError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

func (h *handler) getAppEvent(w http.ResponseWriter, r *http.Request) {
	site, ok := h.appReadSite(w, r)
	if !ok {
		return
	}
	id := r.PathValue("event_id")
	if len(id) == 0 || len(id) > 64 {
		writeProblem(w, http.StatusNotFound, "Not found", "event not found")
		return
	}
	out, err := h.appQuerier().Event(r.Context(), appScope(site), id)
	if err != nil {
		appQueryError(w, r, err)
		return
	}
	if values, requested := r.URL.Query()["resolve"]; requested {
		if len(values) != 1 || values[0] != "proguard" {
			writeProblem(w, http.StatusBadRequest, "Bad request", "resolve must be proguard")
			return
		}
		w.Header().Set("Cache-Control", "no-store")
		writeJSON(w, http.StatusOK, struct {
			appquery.EventBody
			Preview sentryingest.Preview `json:"preview"`
		}{out, h.deps.AppPreview.Resolve(r.Context(), site.ID, out.Body)})
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// getAppEventAttachment serves one stored attachment of an event. The bytes
// are attacker-controlled, so: only PNG, JPEG and WebP are shown inline, every
// other type goes out as an opaque download, and nosniff plus a sandboxing CSP
// keep a browser from ever treating the response as a page.
func (h *handler) getAppEventAttachment(w http.ResponseWriter, r *http.Request) {
	site, ok := h.appReadSite(w, r)
	if !ok {
		return
	}
	id := r.PathValue("event_id")
	idx, err := strconv.Atoi(r.PathValue("idx"))
	if len(id) == 0 || len(id) > 64 || err != nil {
		writeProblem(w, http.StatusNotFound, "Not found", "attachment not found")
		return
	}
	a, err := appattach.Get(r.Context(), h.deps.Store.Pool, site.ID, id, idx)
	if err != nil {
		if errors.Is(err, appattach.ErrNotFound) {
			writeProblem(w, http.StatusNotFound, "Not found", "attachment not found")
			return
		}
		appServiceError(w, r, err)
		return
	}
	contentType, disposition := "application/octet-stream", "attachment"
	switch {
	case appattach.Inline(a.ContentType):
		contentType, disposition = a.ContentType, "inline"
	case a.ContentType == appattach.TypeText:
		contentType = "text/plain; charset=utf-8"
	case a.ContentType == appattach.TypeJSON:
		contentType = "application/json"
	}
	name := strings.Map(func(r rune) rune {
		if r < 0x20 || r == 0x7f || r == '"' || r == '\\' || r == '/' {
			return -1
		}
		return r
	}, a.Name)
	if name == "" {
		name = "attachment"
	}
	cd := mime.FormatMediaType(disposition, map[string]string{"filename": name})
	if cd == "" {
		cd = disposition
	}
	hdr := w.Header()
	hdr.Set("Content-Type", contentType)
	hdr.Set("Content-Disposition", cd)
	hdr.Set("Content-Length", strconv.Itoa(len(a.Data)))
	hdr.Set("X-Content-Type-Options", "nosniff")
	hdr.Set("Content-Security-Policy", "default-src 'none'; sandbox")
	hdr.Set("Cross-Origin-Resource-Policy", "same-origin")
	hdr.Set("Cache-Control", "private, no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(a.Data)
}

func (h *handler) getAppCompatibility(w http.ResponseWriter, r *http.Request) {
	site, ok := h.appReadSite(w, r)
	if !ok {
		return
	}
	f, ok := appFilter(w, r, site, h.deps.Now())
	if !ok {
		return
	}
	rows, err := h.appQuerier().Compatibility(r.Context(), appScope(site), f)
	if err != nil {
		appQueryError(w, r, err)
		return
	}
	h.writeAppRows(w, r, site, f, map[string]any{"rows": rows})
}

func (h *handler) getAppReleases(w http.ResponseWriter, r *http.Request) {
	site, ok := h.appReadSite(w, r)
	if !ok {
		return
	}
	f, ok := appFilter(w, r, site, h.deps.Now())
	if !ok {
		return
	}
	rows, err := h.appQuerier().Releases(r.Context(), appScope(site), f)
	if err != nil {
		appQueryError(w, r, err)
		return
	}
	h.writeAppRows(w, r, site, f, map[string]any{"releases": rows})
}
