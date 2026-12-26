package appproduct

import (
	"context"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"supermetry/internal/db"
	"supermetry/internal/dict"
	"supermetry/internal/dropstats"
	"supermetry/internal/health"
	"supermetry/internal/salts"
	"supermetry/internal/session"
	"supermetry/internal/sites"
	"supermetry/internal/writer"
)

const (
	maxScreenBytes   = 200
	MaxNameBytes     = 64
	maxProps         = 20
	maxPropKeyBytes  = 64
	maxPropValBytes  = 200
	futureSkew       = 5 * time.Minute
	defaultMaxAgeDay = 7
)

var (
	namePattern = regexp.MustCompile(`^[A-Za-z0-9_.:$ -]+$`)

	platforms = map[string]struct{}{
		"ios": {}, "android": {}, "macos": {}, "windows": {}, "linux": {}, "web": {}, "other": {},
	}
)

// ValidName reports whether name is an acceptable custom event name: 1 to 64
// bytes of letters, digits and _.:$ - space, and not starting with "$" (that
// prefix is reserved for system properties).
func ValidName(name string) bool {
	return name != "" && len(name) <= MaxNameBytes && !strings.HasPrefix(name, "$") && namePattern.MatchString(name)
}

// DropRecorder counts dropped hits per site and day.
type DropRecorder interface {
	Record(siteID int32, day time.Time, reason dropstats.Reason, botRule string) bool
}

// Hit is one product hit: a screen view (Screen set) or a custom event (Name
// set). InstallID is raw and only lives in memory until it is hashed with the
// app's secret.
type Hit struct {
	SiteID       int32
	TS           time.Time // zero means now
	InstallID    string
	Screen       string // "" for events
	Name         string // custom event name, "" for screens
	Props        map[string]string
	Release      string
	Platform     string
	OSName       string
	OSVersion    string
	DeviceClass  string
	Locale       string
	Country      string
	Region, City string
	EngagementMS int32
}

// Outcome is the result of Accept. Dropped is set when the hit was refused
// for Reason (dropstats.Reason has no "none" value, so Reason alone cannot say
// accepted). QueueFull asks the client to retry; the hit was not stored.
type Outcome struct {
	Reason    dropstats.Reason
	Dropped   bool
	QueueFull bool
}

// Accepted reports whether the hit was queued.
func (o Outcome) Accepted() bool { return !o.Dropped && !o.QueueFull }

// Adapter feeds product hits into the web writer and session store. It skips
// the web-only gates (hostname allowlist, bot user agent, daily salt, the
// 24 hour age limit) and never reads the database per hit beyond the
// dictionary cache.
type Adapter struct {
	w     *writer.Writer
	sess  session.Store
	dict  *dict.Dict
	daily *dict.DailyLimit
	drops DropRecorder
	now   func() time.Time
}

// New builds an adapter. now may be nil.
func New(w *writer.Writer, sess session.Store, d *dict.Dict, drops DropRecorder, now func() time.Time) *Adapter {
	if now == nil {
		now = time.Now
	}
	return &Adapter{w: w, sess: sess, dict: d, daily: dict.NewDailyLimit(0), drops: drops, now: now}
}

func (a *Adapter) drop(site sites.Site, now time.Time, reason dropstats.Reason) Outcome {
	if a.drops != nil {
		a.drops.Record(site.ID, salts.LocalDay(now, site.TZ), reason, "")
	}
	return Outcome{Reason: reason, Dropped: true}
}

// Accept validates one hit and hands it to the writer and session store.
func (a *Adapter) Accept(ctx context.Context, site sites.Site, h Hit) Outcome {
	return a.accept(ctx, site, h, false)
}

func (a *Adapter) accept(ctx context.Context, site sites.Site, h Hit, system bool) Outcome {
	p := a.prepare(site, h, system)
	defer p.Cancel()
	p.Resolve(ctx)
	return p.Commit()
}

// Prepared is a valid hit with a place in the queue, or says why it has none.
// Resolve finds the ids of its names, and after that Commit cannot fail. Until
// Commit nothing is counted, so a request can be refused as a whole. Cancel gives
// the place back and does nothing after Commit.
type Prepared struct {
	a           *Adapter
	site        sites.Site
	now         time.Time
	outcome     Outcome
	reservation *writer.EventReservation
	hit         Hit
	path        string
	event       writer.Event
	folded      int
}

// QueueFull reports whether the hit cannot be stored now but could be later.
func (p *Prepared) QueueFull() bool { return p.outcome.QueueFull }

// Commit stores the hit, or counts the drop.
func (p *Prepared) Commit() Outcome {
	if p.outcome.Dropped {
		return p.a.drop(p.site, p.now, p.outcome.Reason)
	}
	if p.outcome.QueueFull {
		return p.outcome
	}
	result := p.a.sess.Touch(p.event.Hit)
	p.event.SessionID, p.event.VisitorID = result.SessionID, result.VisitorID
	p.reservation.Commit(p.event)
	if p.a.drops != nil {
		for range p.folded {
			p.a.drops.Record(p.site.ID, salts.LocalDay(p.now, p.site.TZ), dropstats.DimensionOverflow, "")
		}
	}
	return Outcome{}
}

// Cancel must follow every Prepare.
func (p *Prepared) Cancel() { p.reservation.Cancel() }

// Prepare validates one hit and takes a place in the queue for it. It does not
// use the database.
func (a *Adapter) Prepare(site sites.Site, h Hit) *Prepared {
	return a.prepare(site, h, false)
}

// prepare is Prepare; system lets the reserved "$app_open" name through.
func (a *Adapter) prepare(site sites.Site, h Hit, system bool) *Prepared {
	now := a.now()
	p := &Prepared{a: a, site: site, now: now}
	drop := func(reason dropstats.Reason) *Prepared {
		p.outcome = Outcome{Reason: reason, Dropped: true}
		return p
	}
	full := func() *Prepared {
		p.outcome = Outcome{QueueFull: true}
		return p
	}
	if site.App == nil || site.TZ == nil {
		return drop(dropstats.AppInvalid)
	}
	props, ok := buildProps(h)
	path, validPath := screenPath(h.Screen)
	if !ok || h.InstallID == "" || (h.Screen == "") == (h.Name == "") ||
		(h.Name != "" && !(system && h.Name == AppOpenEvent) && !ValidName(h.Name)) || (h.Screen != "" && !validPath) {
		return drop(dropstats.AppInvalid)
	}
	secret := site.App.HashSecret
	if len(secret) == 0 {
		health.AppSecretMissing.Add(1)
		return full()
	}

	ts := h.TS
	if ts.IsZero() || ts.After(now.Add(futureSkew)) {
		if !ts.IsZero() {
			health.IngestClockSkew.Add(1)
		}
		ts = now
	}
	if salts.LocalDay(ts, site.TZ).Before(salts.LocalDay(now, site.TZ).AddDate(0, 0, -maxAgeDays(site))) {
		return drop(dropstats.TooOld)
	}

	reservation, ok := a.w.ReserveEvent()
	if !ok {
		health.AppIngestQueueFull.Add(1)
		return full()
	}
	p.reservation, p.hit, p.path = reservation, h, path
	p.event = writer.Event{
		Hit: session.Hit{
			SiteID: site.ID, Retention: site.Retention, TS: ts, LocalDay: salts.LocalDay(ts, site.TZ),
			VisitorID: VisitorID(secret, h.InstallID), Country: clipBytes(strings.ToUpper(h.Country), 2),
			Device: deviceCode(h.DeviceClass), EngagementMS: max(h.EngagementMS, 0),
		},
		Props: props, ProfileExternalID: ProfileExternalID(secret, h.InstallID),
	}
	if h.Name != "" {
		p.event.Hit.Kind = 1
	}
	return p
}

// Resolve reads the ids of the hit's names, and stores names that are new. When
// that fails, the hit counts as QueueFull.
func (p *Prepared) Resolve(ctx context.Context) {
	if p.outcome.Dropped || p.outcome.QueueFull {
		return
	}
	path := p.path
	if !p.a.w.PathsAllowed(p.site.ID) {
		path = "" // the writer would not store it, and a lookup keeps the text
	}
	ids, err := p.a.dimensions(ctx, p.site.ID, salts.LocalDay(p.now, p.site.TZ), p.hit, path)
	if err != nil {
		p.outcome = Outcome{QueueFull: true}
		return
	}
	hit := &p.event.Hit
	hit.PathID, hit.NameID, hit.Region, hit.City = ids.path, ids.name, ids.region, ids.city
	hit.OS, hit.OSVer, hit.Hostname = ids.os, ids.osVersion, ids.hostname
	p.folded = ids.folded
}

type dimensionIDs struct {
	path, name, region, city, os, osVersion, hostname int32
	folded                                            int // names that became OtherValue
}

// dimensions counts the names on the day they arrive: a hit can be older than the two days
// that the daily limit knows.
func (a *Adapter) dimensions(ctx context.Context, siteID int32, today time.Time, h Hit, path string) (dimensionIDs, error) {
	var out dimensionIDs
	for _, d := range []struct {
		dst   *int32
		kind  dict.Kind
		value string
	}{
		{&out.path, dict.Path, path},
		{&out.name, dict.EventName, h.Name},
		{&out.region, dict.Region, clipBytes(h.Region, 100)},
		{&out.city, dict.City, clipBytes(h.City, 100)},
		{&out.os, dict.OS, clipBytes(h.OSName, 64)},
		{&out.osVersion, dict.OSVersion, clipBytes(h.OSVersion, 32)},
		{&out.hostname, dict.Hostname, platformOf(h.Platform)},
	} {
		if d.value == "" {
			continue
		}
		ids, err := a.dict.IDsForSite(ctx, siteID, d.kind, []string{a.daily.Admit(siteID, today, d.kind, d.value)})
		if err != nil {
			return out, err
		}
		if d.value != dict.OtherValue {
			if stored, ok := a.dict.Value(d.kind, ids[0]); ok && stored == dict.OtherValue {
				out.folded++
			}
		}
		*d.dst = ids[0]
	}
	return out, nil
}

// buildProps validates the user props and merges the reserved ones.
func buildProps(h Hit) (map[string]string, bool) {
	if len(h.Props) > maxProps {
		return nil, false
	}
	out := make(map[string]string, len(h.Props)+3)
	for key, value := range h.Props {
		if key == "" || strings.HasPrefix(key, "$") || len(key) > maxPropKeyBytes || len(value) > maxPropValBytes ||
			!utf8.ValidString(key) || !utf8.ValidString(value) {
			return nil, false
		}
		out[key] = value
	}
	for key, value := range map[string]string{"$release": h.Release, "$device_class": h.DeviceClass, "$locale": h.Locale} {
		if value != "" {
			out[key] = clipBytes(value, maxPropValBytes)
		}
	}
	if len(out) == 0 {
		return nil, true
	}
	return out, true
}

// screenPath turns a screen name into a path dictionary value: clipped to
// 200 bytes with exactly one leading slash.
func screenPath(screen string) (string, bool) {
	if screen == "" {
		return "", true
	}
	if !utf8.ValidString(screen) || strings.ContainsRune(screen, 0) {
		return "", false
	}
	screen = clipBytes(strings.TrimLeft(screen, "/"), maxScreenBytes)
	return "/" + screen, true
}

func platformOf(platform string) string {
	if _, ok := platforms[platform]; ok {
		return platform
	}
	return "other"
}

func deviceCode(class string) int16 {
	switch strings.ToLower(class) {
	case "mobile", "phone":
		return 1
	case "tablet":
		return 2
	default:
		return 0
	}
}

func maxAgeDays(site sites.Site) int {
	days := site.App.MaxReportAgeDays
	if days <= 0 {
		days = defaultMaxAgeDay
	}
	if retention := int(site.Retention); site.Retention != db.RetForever && retention > 0 && retention < days {
		days = retention
	}
	return days
}

// clipBytes cuts s to at most n bytes without splitting a UTF-8 character.
func clipBytes(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return strings.Clone(s[:n]) // not the whole text with it
}
