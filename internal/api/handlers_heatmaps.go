package api

import (
	"context"
	"net/http"
)

type heatmapService interface {
	Query(context.Context, HeatmapRequest) (HeatmapResponse, error)
}

func (h *handlers) heatmapRequest(w http.ResponseWriter, r *http.Request) {
	if h.heatmaps == nil {
		writeInternal(w, r, errNotConfigured("heatmap"))
		return
	}
	var request HeatmapRequest
	if problem := decodeJSON(w, r, &request); problem != nil {
		writeProblem(w, *problem)
		return
	}
	if !authorizeRequest(w, r, request.SiteId, "stats:read") {
		return
	}
	response, err := h.heatmaps.Query(r.Context(), request)
	if err != nil {
		writeQueryError(w, r, err)
		return
	}
	writeJSON(w, r, http.StatusOK, response)
}
