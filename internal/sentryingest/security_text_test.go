package sentryingest

import (
	"encoding/json"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

func TestCSPReportTextIsStorable(t *testing.T) {
	for name, report := range map[string]map[string]any{
		"zero characters":  {"effective-directive": "img\x00-src", "blocked-uri": "in\x00line"},
		"escaped host":     {"effective-directive": "img-src", "blocked-uri": "https://a%FFb/x"},
		"cut in character": {"effective-directive": strings.Repeat("a", 39) + "éé", "blocked-uri": "inline"},
		"long host":        {"effective-directive": "img-src", "blocked-uri": "https://" + strings.Repeat("a", 9000) + "/x"},
	} {
		body, err := json.Marshal(map[string]any{"csp-report": report})
		if err != nil {
			t.Fatal(err)
		}
		events := cspReportEvents(body, time.Now())
		if len(events) != 1 {
			t.Fatalf("%s: %d events", name, len(events))
		}
		for _, s := range []string{events[0].Frames, events[0].Culprit} {
			if !utf8.ValidString(s) || strings.ContainsRune(s, 0) || len(s) > 300 {
				t.Errorf("%s: %.80q", name, s)
			}
		}
	}
}
