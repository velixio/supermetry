package platformhttp

import (
	"errors"
	"net/http"
	"strings"

	"supermetry/internal/obsmetrics"
	"supermetry/internal/platform/authz"
	coresites "supermetry/internal/sites"
)

// obsMetricsSite resolves an app project whose metrics the caller may read:
// every member role through the private API, and API keys with stats:read
// through the public one. Both are scoped to the one site in the path.
func (h *handler) obsMetricsSite(w http.ResponseWriter, r *http.Request) (coresites.Site, bool) {
	_, site, ok := h.appHealthSite(w, r, authz.ActionStatsRead, h.resourceRoles(r)...)
	return site, ok
}

func obsMetricsError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case writeQueryLimitProblem(w, err):
	case errors.Is(err, obsmetrics.ErrInvalid):
		writeProblem(w, http.StatusBadRequest, "Bad request", strings.TrimPrefix(err.Error(), obsmetrics.ErrInvalid.Error()+": "))
	default:
		appServiceError(w, r, err)
	}
}

func (h *handler) listObsMetrics(w http.ResponseWriter, r *http.Request) {
	site, ok := h.obsMetricsSite(w, r)
	if !ok {
		return
	}
	db, done, err := h.deps.AppReads.Begin(r.Context(), h.deps.Store.Pool)
	if err != nil {
		obsMetricsError(w, r, err)
		return
	}
	defer done()
	metrics, err := obsmetrics.ListMetrics(r.Context(), db, site.ID)
	done() // not held while a slow client reads the answer
	if err != nil {
		obsMetricsError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"metrics": metrics})
}

func (h *handler) queryObsMetrics(w http.ResponseWriter, r *http.Request) {
	site, ok := h.obsMetricsSite(w, r)
	if !ok {
		return
	}
	var query obsmetrics.MetricQuery
	if !decodeJSON(w, r, &query) {
		return
	}
	if err := query.Validate(siteLocation(site)); err != nil {
		obsMetricsError(w, r, err)
		return
	}
	db, done, err := h.deps.AppReads.Begin(r.Context(), h.deps.Store.Pool)
	if err != nil {
		obsMetricsError(w, r, err)
		return
	}
	defer done()
	series, err := obsmetrics.Query(r.Context(), db, site.ID, siteLocation(site), query)
	done()
	if err != nil {
		obsMetricsError(w, r, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"series": series})
}
