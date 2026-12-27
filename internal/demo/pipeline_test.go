package demo

import (
	"testing"

	"supermetry/internal/dict"
	"supermetry/internal/enrich"
	"supermetry/internal/synth"
)

func TestDemoDirectRevenue(t *testing.T) {
	classifier, err := enrich.NewSourceClassifier()
	if err != nil {
		t.Fatal(err)
	}
	visits := []synth.DemoVisit{{
		Host: "example.com",
		Hits: []synth.DemoHit{{Kind: 1, Name: "Purchase", RevenueMicros: 749_000_000}},
	}}
	values, sources, mediums := demoDimensionValues(visits, classifier)
	if got := enrich.Channel(sources[0], mediums[0]); got != enrich.ChannelDirect {
		t.Errorf("channel for source %q and medium %q = %q, want Direct", sources[0], mediums[0], got)
	}
	if len(values[dict.Source]) != 0 || len(values[dict.Medium]) != 0 {
		t.Errorf("direct visit would add dictionary entries for sources %q and mediums %q", values[dict.Source], values[dict.Medium])
	}
}

func TestDemoHeatmapClicks(t *testing.T) {
	for _, width := range []int{390, 820, 1440} {
		points := [][2]int{{width / 2, 210}, {width / 4, 470}}
		clicks := heatmapClicks(width, points)
		if clicks[0] != [2]int{500, 210} || clicks[1][0] < 248 || clicks[1][0] > 250 || clicks[1][1] != 470 {
			t.Errorf("width %d: heatmap points %v", width, clicks)
		}
		if points[0][0] != width/2 {
			t.Error("replay coordinates changed")
		}
	}
}
