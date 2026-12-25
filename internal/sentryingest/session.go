package sentryingest

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"supermetry/internal/appingest"
	"supermetry/internal/appproduct"
	"supermetry/internal/apprelease"
	"supermetry/internal/appsessions"
	"supermetry/internal/sites"
	"supermetry/internal/textcut"
)

// sessionStatuses are the aggregate counters of a Sentry sessions item, in
// the order rows are produced.
var sessionStatuses = []string{"exited", "errored", "crashed", "abnormal"}

// ParseSession turns a `session` or `sessions` item payload into kind=session
// rows and session-state updates. A single session update always yields one
// appsessions.Update (every update, not only init) and, when it carries
// init=true, the v1 kind=session row the fallback path counts. A sessions
// aggregate yields one row per status with a non-zero count, Occurrences set
// to that count, never one row per session, and no Update. A crashed or
// abnormal status sets ExitReason. Row ids are digests of the payload and
// status, so a retried envelope deduplicates.
//
// The Update carries HMACs of sid and did under the app's hash secret, the
// same MAC the event writer applies. An app that has no secret yet (its first
// event has not been written) gets no Update: nothing can be hashed, and the
// v1 row still counts the session.
func ParseSession(raw []byte, ctx EventContext, site sites.Site, now time.Time) ([]appingest.Event, []appsessions.Update, error) {
	events, updates, _, err := parseSession(raw, ctx, site, now)
	return events, updates, err
}

// parseSession is ParseSession plus the product session start: non-nil only
// for a single session update with init=true, carrying the raw did (possibly
// empty) for the product adapter, which hashes it and never stores it.
func parseSession(raw []byte, ctx EventContext, site sites.Site, now time.Time) ([]appingest.Event, []appsessions.Update, *appproduct.SessionStart, error) {
	m, err := decodeObject(raw)
	if err != nil {
		return nil, nil, nil, err
	}
	attrs := asMap(m["attrs"])
	base := appingest.Event{
		Kind:        "session",
		Release:     clip(str(attrs["release"]), apprelease.MaxLength),
		Environment: clip(str(attrs["environment"]), 32),
		Occurrences: 1,
	}
	ua := ctx.UserAgent
	if ua == "" {
		ua = str(attrs["user_agent"])
	}
	client := parseUA(ua)
	osName := ""
	osVersion := ""
	if client != nil {
		osName = client.OS
		base.OSVersion = clip(client.OSVersion, 32)
		osVersion = base.OSVersion
	}
	base.Platform = platformOf(osName, "", client != nil, ctx.SDKName)
	digest := sha256.Sum256(raw)
	id := func(suffix string) string {
		sum := sha256.Sum256([]byte(hex.EncodeToString(digest[:]) + "|" + suffix))
		return hex.EncodeToString(sum[:16])
	}

	if aggs := asList(m["aggregates"]); aggs != nil || m["aggregates"] != nil {
		var out []appingest.Event
		for i, a := range aggs {
			am := asMap(a)
			if am == nil {
				continue
			}
			ts := sessionTime(am["started"], ctx, site, now)
			for _, status := range sessionStatuses {
				n := asInt(am[status])
				if n < 1 {
					continue
				}
				e := base
				e.ID = id(strconv.Itoa(i) + "|" + status)
				e.TS = ts
				e.Occurrences = min(n, 1_000_000)
				e.ExitReason = aggregateExitReason(status)
				out = append(out, e)
			}
		}
		return out, nil, nil, nil
	}

	sid := clip(str(m["sid"]), 64)
	if sid == "" {
		return nil, nil, nil, ErrInvalid
	}
	init, _ := m["init"].(bool)
	started := sessionTime(firstNonNil(m["started"], m["timestamp"]), ctx, site, now)
	did := appproduct.UserID(userIDString(m["did"]))

	var events []appingest.Event
	var start *appproduct.SessionStart
	if init {
		start = &appproduct.SessionStart{
			Started: started, InstallID: did, Release: base.Release, Environment: base.Environment,
			Platform: base.Platform, OSName: osName, OSVersion: osVersion, Country: ctx.Country,
		}
		e := base
		e.ID = id("session|" + sid)
		e.TS = started
		e.SessionID = sid
		e.InstallID = did
		e.ExitReason = exitReasonOf(str(m["status"]))
		events = []appingest.Event{e}
	}

	var secret []byte
	if site.App != nil {
		secret = site.App.HashSecret
	}
	sessionHash := HashUser(secret, sid)
	if sessionHash == nil {
		return events, nil, start, nil
	}
	rawStarted, ok := parseTime(m["started"])
	if !ok {
		// Without `started` the key would fall back to `timestamp`, which changes
		// on every update and would split one session into several rows.
		ctx.Stats.Add("session_no_started", 1)
		return events, nil, start, nil
	}
	u := appsessions.Update{
		SiteID: site.ID, SessionHash: sessionHash, InstallHash: HashUser(secret, did), Started: sessionKeyTime(rawStarted, started, now),
		Release: base.Release, Environment: base.Environment, Platform: base.Platform,
		Status: sessionStatus(str(m["status"])), Errors: min(max(asInt(m["errors"]), 0), 1_000_000), Init: init,
	}
	if d, ok := seconds(m["duration"]); ok && d >= 0 && d < 1e9 {
		ms := int64(d * 1000)
		u.DurationMS = &ms
	}
	return events, []appsessions.Update{u}, start, nil
}

// sessionEventCount is how many events parseSession makes of an item.
func sessionEventCount(raw []byte) int {
	m, err := decodeObject(raw)
	if err != nil {
		return 0
	}
	if m["aggregates"] != nil {
		n := 0
		for _, a := range asList(m["aggregates"]) {
			am := asMap(a)
			for _, status := range sessionStatuses {
				if asInt(am[status]) >= 1 {
					n++
				}
			}
		}
		return n
	}
	if init, _ := m["init"].(bool); init && str(m["sid"]) != "" {
		return 1
	}
	return 0
}

// sessionKeyTime is the start time used in the app_sessions key, so every
// update of one session must produce the same value. The raw `started` is used
// when it is plausible (within 31 days back and futureSkew ahead). A device
// with a wildly wrong clock gets the skew-corrected time instead, truncated to
// the minute so updates from the same clock agree despite sent_at jitter of a
// few seconds (a correction landing across a minute boundary can still split a
// session; that needs a broken clock and is accepted).
func sessionKeyTime(raw, corrected, now time.Time) time.Time {
	if !raw.Before(now.Add(-31*24*time.Hour)) && !raw.After(now.Add(futureSkew)) {
		return raw
	}
	return corrected.Truncate(time.Minute)
}

func seconds(v any) (float64, bool) {
	switch t := v.(type) {
	case json.Number:
		f, err := t.Float64()
		return f, err == nil
	case float64:
		return t, true
	}
	return 0, false
}

// sessionStatus maps an SDK status onto the stored set. `unhandled` (newer
// SDKs) is a crash; anything unknown counts as ok, the lowest rank.
func sessionStatus(s string) string {
	switch s {
	case "exited", "errored", "abnormal", "crashed":
		return s
	case "unhandled":
		return "crashed"
	}
	return "ok"
}

func firstNonNil(vals ...any) any {
	for _, v := range vals {
		if v != nil {
			return v
		}
	}
	return nil
}

// aggregateExitReason is exitReasonOf plus errored: an aggregate has no
// per-session row, so the status rides on the row to keep the errored count.
func aggregateExitReason(status string) string {
	if status == "errored" {
		return status
	}
	return exitReasonOf(status)
}

func exitReasonOf(status string) string {
	switch status {
	case "crashed", "abnormal":
		return status
	}
	return ""
}

// sessionTime is the session start with the same skew and future handling as
// events; an out-of-range value falls back to now. Age is left to the intake.
func sessionTime(v any, ctx EventContext, site sites.Site, now time.Time) time.Time {
	ts, ok := parseTime(v)
	if !ok {
		return now
	}
	if !ctx.SentAt.IsZero() {
		if skew := now.Sub(ctx.SentAt); skew > skewCorrectAfter || skew < -skewCorrectAfter {
			ts = ts.Add(skew)
		}
	}
	if ts.After(now.Add(futureSkew)) {
		return now
	}
	return ts
}

// ParseClientReport reads the discarded-event counts of a client report.
// Entries with a non-positive quantity are skipped; counts of the same reason
// and category are summed.
func ParseClientReport(raw []byte) ([]ClientReportCount, error) {
	m, err := decodeObject(raw)
	if err != nil {
		return nil, err
	}
	type key struct{ reason, category string }
	sums := map[key]int64{}
	var order []key
	for _, d := range asList(m["discarded_events"]) {
		dm := asMap(d)
		if dm == nil {
			continue
		}
		q := int64(asInt(dm["quantity"]))
		if q < 1 {
			continue
		}
		k := key{token(str(dm["reason"]), 64), token(str(dm["category"]), 32)}
		if k.reason == "" || k.category == "" {
			continue
		}
		if _, seen := sums[k]; !seen {
			order = append(order, k)
		}
		sums[k] = min(sums[k]+q, 1_000_000_000)
	}
	out := make([]ClientReportCount, 0, len(order))
	for _, k := range order {
		out = append(out, ClientReportCount{Reason: k.reason, Category: k.category, Quantity: sums[k]})
	}
	return out, nil
}

func token(s string, limit int) string {
	// Each character becomes one byte, so more than this cannot be in the result.
	s = textcut.Own(cutUTF8(strings.TrimSpace(s), limit*utf8.UTFMax), s)
	return clip(reToken.ReplaceAllString(s, "_"), limit)
}
