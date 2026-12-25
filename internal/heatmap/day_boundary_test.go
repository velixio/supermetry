package heatmap

import (
	"testing"
	"time"

	openapi_types "github.com/oapi-codegen/runtime/types"

	"supermetry/internal/api"
	"supermetry/internal/sites"
)

func TestHeatmapOfADayWithoutAMidnight(t *testing.T) {
	location, err := time.LoadLocation("America/Santiago")
	if err != nil {
		t.Fatal(err)
	}
	day := openapi_types.Date{Time: time.Date(2026, 9, 5, 0, 0, 0, 0, time.UTC)}
	req, err := normalize(api.HeatmapRequest{SiteId: 1, Path: "/", Device: "desktop", DateRange: api.DateRange{From: day, To: day}}, sites.Site{ID: 1, TZ: location})
	if err != nil || !req.fromTimestamp.Equal(time.Date(2026, 9, 5, 4, 0, 0, 0, time.UTC)) || !req.toTimestamp.Equal(time.Date(2026, 9, 6, 4, 0, 0, 0, time.UTC)) {
		t.Errorf("%s to %s, %v", req.fromTimestamp, req.toTimestamp, err)
	}
}
