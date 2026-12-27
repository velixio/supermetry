package sitesvc

import (
	"html"
	"strings"

	"supermetry/internal/tracker"
)

func Snippet(baseURL, trackerPath, eventPath, publicID string, full bool) string {
	_ = eventPath
	_ = full
	source := strings.TrimRight(baseURL, "/") + tracker.SitePath(trackerPath, publicID)
	return `<script defer src="` + html.EscapeString(source) + `"></script>`
}
