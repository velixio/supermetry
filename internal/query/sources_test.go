package query

import (
	"slices"
	"testing"

	"supermetry/internal/api"
)

// An anonymous answer passes on only the sources that api knows. A new route has to be there.
func TestAnonymousAnswersKeepEverySource(t *testing.T) {
	sources := []string{"imported"}
	for route := Route(0); route.String() != "unknown"; route++ {
		sources = append(sources, route.String())
	}
	if !slices.Contains(sources, "detail_totals") || !slices.Contains(sources, "hot") {
		t.Fatalf("not all routes have a name: %v", sources)
	}
	answer := api.SanitizeAnonymousResponse(api.QueryResponse{Meta: api.QueryMeta{SourcesUsed: sources}}, api.QueryRequest{Metrics: []api.Metric{api.Visits}})
	if !slices.Equal(answer.Meta.SourcesUsed, sources) {
		t.Errorf("sources %v, want %v", answer.Meta.SourcesUsed, sources)
	}
}
