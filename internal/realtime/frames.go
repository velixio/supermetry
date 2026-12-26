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

// The JSON types below are the whole stream contract. They have what the polled
// realtime answer has, for the same readers: counts by page, source, place,
// device class, browser and system family, and event name. Never add visitor,
// session or profile identifiers, addresses, User-Agent details or event
// properties here.

type pageCount struct {
	Page     string `json:"page"`
	Visitors int    `json:"visitors"`
}

type countryCount struct {
	CountryCode string `json:"country_code"`
	Visitors    int    `json:"visitors"`
}

type sourceCount struct {
	Source   string `json:"source"`
	Visitors int    `json:"visitors"`
}

type locationCount struct {
	Label       string `json:"label"`
	CountryCode string `json:"country_code"`
	Visitors    int    `json:"visitors"`
}

type labelCount struct {
	Label    string `json:"label"`
	Visitors int    `json:"visitors"`
}

type eventCount struct {
	Name  string `json:"name"`
	Count int    `json:"count"`
}

type minuteCount struct {
	Minute   time.Time `json:"minute"`
	Visitors int       `json:"visitors"`
}

type feedItem struct {
	Kind        string    `json:"kind"`
	Page        string    `json:"page"`
	EventName   string    `json:"event_name"`
	CountryCode string    `json:"country_code"`
	City        string    `json:"city"`
	Device      string    `json:"device"`
	Browser     string    `json:"browser"`
	Source      string    `json:"source"`
	Timestamp   time.Time `json:"timestamp"`
	SecondsAgo  int       `json:"seconds_ago"`
}

// detailLists are sent at most every DetailsInterval.
type detailLists struct {
	EntryPages       *[]pageCount     `json:"top_entry_pages,omitempty"`
	Sources          *[]sourceCount   `json:"top_sources,omitempty"`
	Regions          *[]locationCount `json:"regions,omitempty"`
	Cities           *[]locationCount `json:"cities,omitempty"`
	Devices          *[]labelCount    `json:"devices,omitempty"`
	Browsers         *[]labelCount    `json:"browsers,omitempty"`
	OperatingSystems *[]labelCount    `json:"operating_systems,omitempty"`
	Events           *[]eventCount    `json:"events,omitempty"`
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
	detailLists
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
	details   detailLists // complete, or empty before the first
}

func newSiteView(live session.LiveSnapshot, closed []session.MinuteVisitors, labels Labels, now time.Time) siteView {
	view := siteView{
		at: now, active: live.ActiveVisitors, last30m: live.VisitorsLast30m, pageviews: live.Pageviews,
		pages: make([]pageCount, len(live.Pages)), countries: make([]countryCount, len(live.Countries)),
		recent: feedItems(live.Recent, labels, now),
	}
	for i, page := range live.Pages {
		view.pages[i] = pageCount{Page: label(labels, dict.Path, page.ID), Visitors: page.Visitors}
	}
	if live.Details != nil {
		view.details = newDetailLists(live.Details, labels)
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

func newDetailLists(details *session.LiveDetails, labels Labels) detailLists {
	named := func(kind dict.Kind) func(session.ActiveValue) labelCount {
		return func(value session.ActiveValue) labelCount {
			return labelCount{label(labels, kind, value.ID), value.Visitors}
		}
	}
	located := func(kind dict.Kind) func(session.ActiveLocation) locationCount {
		return func(value session.ActiveLocation) locationCount {
			return locationCount{label(labels, kind, value.ID), value.CountryCode, value.Visitors}
		}
	}
	return detailLists{
		EntryPages: list(details.EntryPages, func(value session.ActiveValue) pageCount {
			return pageCount{label(labels, dict.Path, value.ID), value.Visitors}
		}),
		Sources: list(details.Sources, func(value session.ActiveValue) sourceCount {
			return sourceCount{label(labels, dict.Source, value.ID), value.Visitors}
		}),
		Regions: list(details.Regions, located(dict.Region)), Cities: list(details.Cities, located(dict.City)),
		Devices: list(details.Devices, func(value session.ActiveValue) labelCount {
			return labelCount{DeviceLabel(int16(value.ID)), value.Visitors}
		}),
		Browsers: list(details.Browsers, named(dict.Browser)), OperatingSystems: list(details.OperatingSystems, named(dict.OS)),
		Events: list(details.Events, func(value session.ActiveEvent) eventCount {
			return eventCount{label(labels, dict.EventName, value.NameID), value.Count}
		}),
	}
}

func list[From, To any](values []From, convert func(From) To) *[]To {
	converted := make([]To, len(values))
	for i, value := range values {
		converted[i] = convert(value)
	}
	return &converted
}

// changed returns the lists of d that differ from previous, and whether any do.
func (d detailLists) changed(previous detailLists) (lists detailLists, differ bool) {
	lists = detailLists{
		EntryPages: ifChanged(d.EntryPages, previous.EntryPages, &differ), Sources: ifChanged(d.Sources, previous.Sources, &differ),
		Regions: ifChanged(d.Regions, previous.Regions, &differ), Cities: ifChanged(d.Cities, previous.Cities, &differ),
		Devices: ifChanged(d.Devices, previous.Devices, &differ), Browsers: ifChanged(d.Browsers, previous.Browsers, &differ),
		OperatingSystems: ifChanged(d.OperatingSystems, previous.OperatingSystems, &differ), Events: ifChanged(d.Events, previous.Events, &differ),
	}
	return lists, differ
}

func ifChanged[T comparable](now, before *[]T, differ *bool) *[]T {
	if now == nil || before != nil && slices.Equal(*now, *before) {
		return nil
	}
	*differ = true
	return now
}

// DeviceLabel names a device class like the realtime API.
func DeviceLabel(device int16) string {
	switch device {
	case 0:
		return "Desktop"
	case 1:
		return "Mobile"
	case 2:
		return "Tablet"
	default:
		return "Unknown"
	}
}

// label matches how the realtime API renders names, including the decimal ID
// for one that the dictionary does not hold.
func label(labels Labels, kind dict.Kind, id int32) string {
	if id == 0 {
		return ""
	}
	if labels != nil {
		if value, ok := labels.Value(kind, id); ok {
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
		items[i] = feedItem{
			Kind: kind, Page: label(labels, dict.Path, entry.PathID), EventName: label(labels, dict.EventName, entry.NameID), CountryCode: entry.CountryCode,
			City: label(labels, dict.City, entry.CityID), Device: DeviceLabel(entry.Device), Browser: label(labels, dict.Browser, entry.BrowserID),
			Source: label(labels, dict.Source, entry.SourceID), Timestamp: entry.PlacedAt().UTC(), SecondsAgo: int(max(0, now.Sub(entry.Timestamp)) / time.Second),
		}
	}
	return items
}

func (v siteView) snapshot(siteID int32, countsOnly bool) siteFrame {
	frame := siteFrame{Version: StreamVersion, SiteID: siteID, At: v.at, ActiveVisitors: &v.active, VisitorsLast30m: &v.last30m}
	if !countsOnly {
		frame.PageviewsLast30m, frame.TopPages, frame.Countries = &v.pageviews, &v.pages, &v.countries
		frame.VisitorsPerMinute, frame.RecentActivity, frame.detailLists = &v.minutes, &v.recent, v.details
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
	lists, differ := v.details.changed(previous.details)
	frame.detailLists = lists
	return frame, changed || differ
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
