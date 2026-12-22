package realtime

import (
	"encoding/json"
	"slices"
	"strconv"
	"time"

	"supermetry/internal/dict"
	"supermetry/internal/session"
)

// StreamVersion is the "v" field of every stream frame. It changes only when a
// field changes meaning; new fields may appear at any time.
const StreamVersion = 1

const (
	frameSnapshot  = "snapshot"
	frameDelta     = "delta"
	frameEvent     = "event"
	frameHeartbeat = "heartbeat"

	// eventItems caps the feed entries of one event frame; the rest are counted.
	eventItems = 20
)

// Labels resolves dictionary IDs to the values the realtime API shows.
type Labels interface {
	Value(dict.Kind, int32) (string, bool)
}

// The JSON types below are the whole stream contract: counts, page paths and
// country codes. Never add visitor, session or profile identifiers, addresses,
// User-Agent details or event properties here.

type pageCount struct {
	Page     string `json:"page"`
	Visitors int    `json:"visitors"`
}

type countryCount struct {
	CountryCode string `json:"country_code"`
	Visitors    int    `json:"visitors"`
}

type minuteCount struct {
	Minute   time.Time `json:"minute"`
	Visitors int       `json:"visitors"`
}

type feedItem struct {
	Kind        string `json:"kind"`
	Page        string `json:"page"`
	CountryCode string `json:"country_code"`
	SecondsAgo  int    `json:"seconds_ago"`
}

// siteFrame is a snapshot (every field the stream mode allows) or a delta (only
// the fields that changed).
type siteFrame struct {
	Version           int             `json:"v"`
	SiteID            int32           `json:"site_id"`
	At                time.Time       `json:"at"`
	ActiveVisitors    *int            `json:"active_visitors,omitempty"`
	VisitorsLast30m   *int            `json:"visitors_last_30m,omitempty"`
	PageviewsLast30m  *int            `json:"pageviews_last_30m,omitempty"`
	TopPages          *[]pageCount    `json:"top_pages,omitempty"`
	Countries         *[]countryCount `json:"countries,omitempty"`
	VisitorsPerMinute *[]minuteCount  `json:"visitors_per_minute,omitempty"`
	RecentActivity    *[]feedItem     `json:"recent_activity,omitempty"`
}

type eventFrame struct {
	Version int        `json:"v"`
	SiteID  int32      `json:"site_id"`
	At      time.Time  `json:"at"`
	Items   []feedItem `json:"items"`
	Skipped int        `json:"skipped"`
}

type heartbeatFrame struct {
	Version int       `json:"v"`
	At      time.Time `json:"at"`
}

// siteView is the published state of one site.
type siteView struct {
	at        time.Time
	active    int
	last30m   int
	pageviews int
	pages     []pageCount
	countries []countryCount
	minutes   []minuteCount
	recent    []feedItem
}

func newSiteView(live session.LiveSnapshot, closed []session.MinuteVisitors, labels Labels, now time.Time) siteView {
	view := siteView{
		at: now, active: live.ActiveVisitors, last30m: live.VisitorsLast30m, pageviews: live.Pageviews,
		pages: make([]pageCount, len(live.Pages)), countries: make([]countryCount, len(live.Countries)),
		recent: feedItems(live.Recent, labels, now),
	}
	for i, page := range live.Pages {
		view.pages[i] = pageCount{Page: pathLabel(labels, page.ID), Visitors: page.Visitors}
	}
	for i, country := range live.Countries {
		view.countries[i] = countryCount(country)
	}
	current := now.UTC().Truncate(time.Minute)
	from := current.Add(-29 * time.Minute)
	merged := emptyMinutes(now)
	mergeMinutes(merged, live.VisitorsPerMinute, from, current, false)
	mergeMinutes(merged, closed, from, current, true)
	view.minutes = make([]minuteCount, len(merged))
	for i, minute := range merged {
		view.minutes[i] = minuteCount(minute)
	}
	return view
}

// pathLabel matches how the realtime API renders paths, including the decimal
// ID for a path the dictionary does not hold.
func pathLabel(labels Labels, id int32) string {
	if id == 0 {
		return ""
	}
	if labels != nil {
		if value, ok := labels.Value(dict.Path, id); ok {
			return value
		}
	}
	return strconv.FormatInt(int64(id), 10)
}

// feedItems shows activity stamped after now, from a fast visitor clock, as new.
func feedItems(entries []session.RecentActivity, labels Labels, now time.Time) []feedItem {
	items := make([]feedItem, len(entries))
	for i, entry := range entries {
		kind := "custom"
		if entry.Kind == 0 {
			kind = "pageview"
		}
		items[i] = feedItem{Kind: kind, Page: pathLabel(labels, entry.PathID), CountryCode: entry.CountryCode, SecondsAgo: int(max(0, now.Sub(entry.Timestamp)) / time.Second)}
	}
	return items
}

func (v siteView) snapshot(siteID int32, countsOnly bool) siteFrame {
	frame := siteFrame{Version: StreamVersion, SiteID: siteID, At: v.at, ActiveVisitors: &v.active, VisitorsLast30m: &v.last30m}
	if !countsOnly {
		frame.PageviewsLast30m, frame.TopPages, frame.Countries = &v.pageviews, &v.pages, &v.countries
		frame.VisitorsPerMinute, frame.RecentActivity = &v.minutes, &v.recent
	}
	return frame
}

// delta returns the fields of v that differ from previous, and whether any do.
// Lists are sent whole, except minutes, which carry only changed entries.
func (v siteView) delta(previous siteView, siteID int32, countsOnly bool) (siteFrame, bool) {
	frame := siteFrame{Version: StreamVersion, SiteID: siteID, At: v.at}
	changed := false
	if v.active != previous.active {
		frame.ActiveVisitors, changed = &v.active, true
	}
	if v.last30m != previous.last30m {
		frame.VisitorsLast30m, changed = &v.last30m, true
	}
	if countsOnly {
		return frame, changed
	}
	if v.pageviews != previous.pageviews {
		frame.PageviewsLast30m, changed = &v.pageviews, true
	}
	if !slices.Equal(v.pages, previous.pages) {
		frame.TopPages, changed = &v.pages, true
	}
	if !slices.Equal(v.countries, previous.countries) {
		frame.Countries, changed = &v.countries, true
	}
	var minutes []minuteCount
	for _, minute := range v.minutes {
		if !slices.Contains(previous.minutes, minute) {
			minutes = append(minutes, minute)
		}
	}
	if len(minutes) > 0 {
		frame.VisitorsPerMinute, changed = &minutes, true
	}
	return frame, changed
}

// encodeFrame renders one server-sent event. JSON never contains a raw newline,
// so the payload always fits one data line.
func encodeFrame(id uint64, event string, payload any) []byte {
	data, err := json.Marshal(payload)
	if err != nil {
		// The payload types above cannot fail to marshal.
		panic("realtime: encode stream frame: " + err.Error())
	}
	frame := make([]byte, 0, len(data)+48)
	frame = append(frame, "id: "...)
	frame = strconv.AppendUint(frame, id, 10)
	frame = append(frame, "\nevent: "...)
	frame = append(frame, event...)
	frame = append(frame, "\ndata: "...)
	frame = append(frame, data...)
	return append(frame, "\n\n"...)
}
