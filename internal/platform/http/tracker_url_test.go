package platformhttp

import "testing"

func TestRootTrackerURL(t *testing.T) {
	h := handler{deps: Deps{BaseURL: "https://stats.example/", TrackerPath: "/tracker.js"}}
	if got := h.trackerURL("abc123def456"); got != "https://stats.example/abc123def456.js" {
		t.Fatal(got)
	}
}
