package synth

import (
	"cmp"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"supermetry/internal/localday"
)

// DemoConfig controls the deterministic demo traffic model.
type DemoConfig struct {
	Seed     int64
	TZ       *time.Location
	Visitors float64
	Anchor   time.Time
}

// DemoVisit is one synthetic session. It contains no IP address or user agent.
type DemoVisit struct {
	Start       time.Time
	VisitorKey  uint64
	Host        string
	Referrer    string
	UTMSource   string
	UTMMedium   string
	UTMCampaign string
	UTMContent  string
	UTMTerm     string
	Country     string
	Region      string
	City        string
	Language    string
	Browser     string
	BrowserVer  string
	OS          string
	OSVer       string
	Device      int16
	ScreenW     int
	Profile     *DemoProfile
	Hits        []DemoHit
	Replay      bool
}

// DemoHit is one pageview, custom event, or engagement event in a demo visit.
type DemoHit struct {
	Offset        time.Duration
	Kind          int16
	Path          string
	Name          string
	Props         map[string]string
	RevenueMicros int64
	EngagementMS  int32
	ScrollPct     int16
	Clicks        [][2]int
}

// DemoProfile is the stable identity attached after a synthetic visitor signs up.
type DemoProfile struct {
	ExternalID string
	Traits     map[string]string
}

// Demo generates deterministic traffic for one demo site.
type Demo struct {
	cfg       DemoConfig
	anchorDay int
}

const (
	// The new traffic model assigns different people to the same pool positions.
	demoIdentityVersion uint64 = 1
	demoTagDay          uint64 = 1001
	demoTagVisitorKey   uint64 = 1002
	demoTagPerson       uint64 = 1003
	demoTagBusyVisit    uint64 = 1004
)

// NewDemo builds a demo model. A zero Anchor means the current site-local day.
func NewDemo(cfg DemoConfig) *Demo {
	if cfg.TZ == nil {
		cfg.TZ = time.UTC
	}
	if cfg.Visitors <= 0 {
		cfg.Visitors = 150
	}
	if cfg.Anchor.IsZero() {
		cfg.Anchor = time.Now().In(cfg.TZ)
	}
	cfg.Anchor = cfg.Anchor.In(cfg.TZ)
	return &Demo{cfg: cfg, anchorDay: civilDay(cfg.Anchor)}
}

// Visits returns sessions starting in [from, to), ordered by start time.
// Each overlapping local day is generated in full before the range is filtered.
func (d *Demo) Visits(from, to time.Time) []DemoVisit {
	if !to.After(from) {
		return nil
	}
	day := localday.Start(from.In(d.cfg.TZ), d.cfg.TZ)
	visits := make([]DemoVisit, 0, int(to.Sub(from).Hours()/24*d.cfg.Visitors)+16)
	for day.Before(to) {
		for _, visit := range d.dayVisits(day) {
			if !visit.Start.Before(from) && visit.Start.Before(to) {
				visits = append(visits, visit)
			}
		}
		_, day = localday.Range(day, day, d.cfg.TZ)
	}
	return visits
}

func (d *Demo) dayVisits(day time.Time) []DemoVisit {
	dayNumber := civilDay(day)
	delta := dayNumber - d.anchorDay
	n := d.visitCount(dayNumber)
	launch, extra := d.launch(delta)
	r := rng{key(uint64(d.cfg.Seed), demoTagDay, uint64(dayNumber), 0, 0)}
	visits := make([]DemoVisit, 0, n)
	returnCount := n * 30 / 100
	poolBefore := d.poolSizeBefore(dayNumber)
	if poolBefore == 0 {
		returnCount = 0
	}
	for i := 0; i < n; i++ {
		poolIndex := poolBefore + int64(i-returnCount)
		if i < returnCount {
			poolIndex = r.intn(poolBefore)
			// Only seeded history favours recent signups. Live demos keep their original stream.
			if delta < 0 && i%20 == 0 {
				poolIndex = d.recentSignup(dayNumber, i, poolBefore, poolIndex)
			}
		}
		visitorKey := d.visitorKey(poolIndex)
		channel := launch
		if i < n-extra {
			channel = demoChannels[pickDemoWeighted(&r, len(demoChannels), func(i int) int64 { return demoChannels[i].weight })]
		}
		visit := d.makeVisit(day, dayNumber, delta, i, visitorKey, poolIndex, channel, &r)
		visit.VisitorKey &^= uint64(1) << 62
		visits = append(visits, visit)
	}
	slices.SortStableFunc(visits, func(a, b DemoVisit) int { return a.Start.Compare(b.Start) })
	return visits
}

// BusyVisit returns one deterministic long-running session for watched demos.
func (d *Demo) BusyVisit(start time.Time, busyKey uint64) DemoVisit {
	r := rng{key(uint64(d.cfg.Seed), demoTagBusyVisit, busyKey, 0, 0)}
	visitorKey := key(uint64(d.cfg.Seed), demoTagBusyVisit, busyKey, uint64(start.UnixNano()), demoIdentityVersion)
	visitorKey = visitorKey&^((uint64(1)<<63)|(uint64(1)<<62)) | (uint64(1) << 62)
	geo := demoGeos[pickDemoWeighted(&r, len(demoGeos), func(i int) int64 { return demoGeos[i].weight })]
	place := geo.places[r.intn(int64(len(geo.places)))]
	device := demoDevices[pickDemoWeighted(&r, len(demoDevices), func(i int) int64 { return int64(demoDevices[i].weight) })]
	channel := demoChannels[pickDemoWeighted(&r, len(demoChannels), func(i int) int64 { return demoChannels[i].weight })]
	hits := demoBusyJourney(&r, device.screenW, channel)
	return DemoVisit{
		Start: start, VisitorKey: visitorKey, Host: hostForPath(hits[0].Path),
		Referrer: channel.referrer, UTMSource: channel.source, UTMMedium: channel.medium,
		UTMCampaign: channel.campaign, UTMContent: channel.content, UTMTerm: channel.term,
		Country: geo.country, Region: place[0], City: place[1], Language: geo.language,
		Browser: device.browser, BrowserVer: device.browserVer, OS: device.os, OSVer: device.osVer,
		Device: device.kind, ScreenW: device.screenW, Hits: hits,
	}
}

// BusyTarget returns the desired watched-demo concurrency at the local time.
func BusyTarget(local time.Time) int {
	minWeight, maxWeight := demoHourly[0], demoHourly[0]
	for _, weight := range demoHourly[1:] {
		minWeight = min(minWeight, weight)
		maxWeight = max(maxWeight, weight)
	}
	shape := float64(demoHourly[local.Hour()]-minWeight) / float64(maxWeight-minWeight)
	return 10 + int(math.Round(10*shape))
}

func demoClicks(r *rng, screenW int) [][2]int {
	// The two buttons in the dashboard's sample page are centered at 210 and 470 px.
	x := screenW/2 + int(r.intn(81)) - 40
	y := int(r.intn(120))
	if y < 80 {
		return [][2]int{{x, 190 + y/2}}
	}
	return [][2]int{{x, 450 + y - 80}}
}

func demoBusyJourney(r *rng, screenW int, channel demoChannel) []DemoHit {
	duration := time.Duration(8*60+r.intn(17*60+1)) * time.Second
	hits := make([]DemoHit, 0, int(duration/time.Minute)*2)
	paths := demoRoute(r, channel)
	lastPath := ""
	for offset := time.Duration(0); offset < duration; {
		var path string
		if len(paths) > 0 {
			path, paths = paths[0], paths[1:]
		} else {
			path = demoBusyNextPath(r, lastPath)
		}
		lastPath = path
		page := DemoHit{Offset: offset, Kind: 0, Path: path}
		if path == "/" || path == "/pricing" || strings.HasPrefix(path, "/features/") {
			page.Clicks = demoClicks(r, screenW)
		}
		hits = append(hits, page)
		engagementAt := min(duration, offset+time.Duration(8+r.intn(20))*time.Second)
		scroll := int16(35 + r.intn(66))
		if strings.HasPrefix(path, "/blog/") {
			scroll = int16(75 + r.intn(26))
		}
		hits = append(hits, DemoHit{Offset: engagementAt, Kind: 2, Path: path, EngagementMS: int32((engagementAt - offset).Milliseconds()), ScrollPct: scroll})
		if customAt := engagementAt + time.Second; customAt < duration {
			if custom := demoBusyCustomHit(r, path, customAt); custom != nil {
				hits = append(hits, *custom)
			}
		}
		offset += time.Duration(40+r.intn(111)) * time.Second
	}
	if hits[len(hits)-1].Offset < duration {
		hits = append(hits, DemoHit{Offset: duration, Kind: 2, Path: lastPath, EngagementMS: 1_000})
	}
	slices.SortStableFunc(hits, func(a, b DemoHit) int { return cmp.Compare(a.Offset, b.Offset) })
	return hits
}

func demoVitals(r *rng, path string) map[string]string {
	// Keep the three draws per sample so vitals don't change the rest of the visit.
	paint := rng{s: r.u64()}
	ttfb := 140 + paint.intn(760)
	fcp := ttfb + 300 + paint.intn(850)
	lcp := fcp + 250 + paint.intn(950)
	if path == "/pricing" {
		lcp += 2400
	}
	return map[string]string{
		"lcp":  strconv.FormatInt(lcp, 10),
		"cls":  strconv.FormatInt(r.intn(115), 10),
		"inp":  strconv.FormatInt(45+r.intn(270), 10),
		"fcp":  strconv.FormatInt(fcp, 10),
		"ttfb": strconv.FormatInt(ttfb, 10),
	}
}

func demoBusyCustomHit(r *rng, path string, offset time.Duration) *DemoHit {
	var hit DemoHit
	switch {
	case r.chance(80_000):
		hit = DemoHit{Offset: offset, Kind: 1, Path: path, Name: demoEvents[demoVitalsEvent], Props: demoVitals(r, path)}
	case strings.HasPrefix(path, "/blog/") && r.chance(90_000):
		hit = DemoHit{Offset: offset, Kind: 1, Path: path, Name: demoEvents[demoOutboundEvent], Props: map[string]string{"url": "https://github.com/demo/example"}}
	case strings.HasPrefix(path, "/docs/") && r.chance(100_000):
		hit = DemoHit{Offset: offset, Kind: 1, Path: path, Name: demoEvents[demoDownloadEvent], Props: map[string]string{"url": "/downloads/acme-cloud-guide.pdf"}}
	case path == "/pricing" && r.chance(60_000):
		hit = DemoHit{Offset: offset, Kind: 1, Path: path, Name: demoEvents[demoFormEvent], Props: map[string]string{"form": "request-demo"}}
	default:
		return nil
	}
	return &hit
}

func demoBusyNextPath(r *rng, last string) string {
	pages := demoFeaturePages
	switch {
	case strings.HasPrefix(last, "/docs/"):
		pages = demoDocPages
	case last == "/pricing" || r.chance(300_000):
		pages = demoBlogPages
	case strings.HasPrefix(last, "/features/") && r.chance(450_000):
		return "/pricing"
	}
	index := int(r.intn(int64(len(pages))))
	if pages[index] == last {
		index = (index + 1) % len(pages)
	}
	return pages[index]
}

func (d *Demo) poolSizeBefore(dayNumber int) int64 {
	start := d.anchorDay - DemoWindowDays
	if dayNumber <= start {
		return 0
	}
	var size int64
	for day := start; day < dayNumber; day++ {
		count := d.visitCount(day)
		returns := count * 30 / 100
		if day == start {
			returns = 0
		}
		size += int64(count - returns)
	}
	return size
}

func (d *Demo) poolOriginDay(poolIndex int64) int {
	start := d.anchorDay - DemoWindowDays
	var offset int64
	for day := start; ; day++ {
		count := d.visitCount(day)
		returns := count * 30 / 100
		if day == start {
			returns = 0
		}
		newVisitors := int64(count - returns)
		if poolIndex < offset+newVisitors {
			return day
		}
		offset += newVisitors
	}
}

func (d *Demo) launch(delta int) (demoChannel, int) {
	for i := range demoLaunches {
		launch := &demoLaunches[i]
		if day := delta + launch.daysAgo; day >= 0 && day < len(launch.lift) {
			return launch.channel, int(d.cfg.Visitors*launch.lift[day] + .5)
		}
	}
	return demoChannel{}, 0
}

func (d *Demo) visitCount(dayNumber int) int {
	delta := dayNumber - d.anchorDay
	progress := float64(delta+DemoWindowDays) / DemoWindowDays
	progress = max(0, min(1, progress))
	factor := 0.36 + 0.60*progress
	date := dateOf(dayNumber)
	factor *= demoWeekly[date.Weekday()]
	r := rng{key(uint64(d.cfg.Seed), demoTagDay, uint64(dayNumber), 1, 0)}
	factor *= 0.92 + 0.16*r.f64()
	if delta == -DemoDipDaysAgo {
		factor *= 0.45
	}
	_, extra := d.launch(delta)
	return max(1, int(d.cfg.Visitors*factor+0.5)) + extra
}

func (d *Demo) makeVisit(day time.Time, dayNumber, delta, ordinal int, visitorKey uint64, poolIndex int64, channel demoChannel, r *rng) DemoVisit {
	person := rng{key(uint64(d.cfg.Seed), demoTagPerson, visitorKey, 0, 0)}
	geo := demoGeos[pickDemoWeighted(&person, len(demoGeos), func(i int) int64 { return demoGeos[i].weight })]
	place := geo.places[person.intn(int64(len(geo.places)))]
	device := demoDevices[pickDemoWeighted(&person, len(demoDevices), func(i int) int64 { return int64(demoDevices[i].weight) })]
	hour := pickDemoWeighted(r, len(demoHourly), func(i int) int64 { return demoHourly[i] })
	start := time.Date(day.Year(), day.Month(), day.Day(), max(hour, day.Hour()), int(r.intn(60)), int(r.intn(60)), 0, d.cfg.TZ)
	visit := DemoVisit{
		Start: start, VisitorKey: visitorKey,
		Referrer: channel.referrer, UTMSource: channel.source, UTMMedium: channel.medium,
		UTMCampaign: channel.campaign, UTMContent: channel.content, UTMTerm: channel.term,
		Country: geo.country, Region: place[0], City: place[1], Language: geo.language,
		Browser: device.browser, BrowserVer: device.browserVer, OS: device.os, OSVer: device.osVer,
		Device: device.kind, ScreenW: device.screenW,
		Replay: delta >= -13 && ordinal < 4,
	}
	profile, signupNow := d.profileFor(visitorKey, poolIndex, dayNumber, visit.Country)
	var signup *DemoProfile
	if signupNow {
		signup = profile
	}
	journey := rng{key(uint64(d.cfg.Seed), demoTagDay, uint64(dayNumber), 2, uint64(ordinal))}
	visit.Hits = demoJourney(&journey, device.screenW, signup, channel)
	visit.Host = hostForPath(visit.Hits[0].Path)
	if profile != nil {
		visit.Profile = profile
	}
	return visit
}

func (d *Demo) recentSignup(dayNumber, ordinal int, poolSize, fallback int64) int64 {
	r := rng{key(uint64(d.cfg.Seed), demoTagDay, uint64(dayNumber), 3, uint64(ordinal))}
	// Pool positions increase with signup date. Bound retries for small pools with no signups.
	for range 60 {
		candidate := max(r.intn(poolSize), r.intn(poolSize), r.intn(poolSize), r.intn(poolSize))
		if _, signedUp := d.signup(d.visitorKey(candidate)); signedUp {
			return candidate
		}
	}
	return fallback
}

func (d *Demo) visitorKey(poolIndex int64) uint64 {
	return key(uint64(d.cfg.Seed), demoTagVisitorKey, uint64(poolIndex), 0, demoIdentityVersion)
}

func (d *Demo) signup(visitorKey uint64) (rng, bool) {
	r := rng{key(uint64(d.cfg.Seed), demoTagPerson, visitorKey, 1, 0)}
	signedUp := r.chance(50_000)
	return r, signedUp
}

func (d *Demo) profileFor(visitorKey uint64, poolIndex int64, dayNumber int, country string) (*DemoProfile, bool) {
	r, signedUp := d.signup(visitorKey)
	if !signedUp {
		return nil, false
	}
	signupDay := d.poolOriginDay(poolIndex)
	if dayNumber < signupDay {
		return nil, false
	}
	profile := &DemoProfile{
		ExternalID: fmt.Sprintf("user_%x", visitorKey),
		Traits: map[string]string{
			"plan":         demoPlans[r.intn(int64(len(demoPlans)))],
			"company_size": demoCompanySizes[r.intn(int64(len(demoCompanySizes)))],
			"country":      country,
		},
	}
	return profile, dayNumber == signupDay
}

func demoJourney(r *rng, screenW int, signup *DemoProfile, channel demoChannel) []DemoHit {
	hits := make([]DemoHit, 0, 6)
	offset := time.Duration(0)
	addPage := func(path string, scroll int16) {
		page := DemoHit{Offset: offset, Kind: 0, Path: path}
		if (path == "/" || path == "/pricing" || strings.HasPrefix(path, "/features/")) && r.chance(550_000) {
			page.Clicks = demoClicks(r, screenW)
		}
		hits = append(hits, page)
		dwell := 18 + r.intn(55)
		if strings.HasPrefix(path, "/blog/") || strings.HasPrefix(path, "/docs/") {
			dwell += 25 + r.intn(70)
		}
		offset += time.Duration(dwell) * time.Second
		if scroll > 0 {
			hits = append(hits, DemoHit{Offset: offset, Kind: 2, Path: path, EngagementMS: int32(dwell * 800), ScrollPct: scroll})
			offset += time.Duration(2+r.intn(10)) * time.Second
		}
	}
	addCustom := func(path, name string, props map[string]string, revenue int64) {
		hits = append(hits, DemoHit{Offset: offset, Kind: 1, Path: path, Name: name, Props: props, RevenueMicros: revenue})
		offset += time.Duration(2+r.intn(12)) * time.Second
	}

	if signup != nil {
		addPage("/", 0)
		if r.chance(450_000) {
			addPage(demoFeaturePages[r.intn(int64(len(demoFeaturePages)))], 0)
		}
		addPage("/pricing", int16(55+r.intn(41)))
		addPage("/signup", int16(70+r.intn(26)))
		addCustom("/signup", demoEvents[demoSignupEvent], map[string]string{
			"plan": signup.Traits["plan"], "method": demoSignupMethods[r.intn(int64(len(demoSignupMethods)))],
		}, 0)
		if r.chance(600_000) {
			addPage("/checkout", 90)
			if r.chance(800_000) {
				plan := slices.Index(demoPlans, signup.Traits["plan"])
				addPage("/checkout/success", 100)
				addCustom("/checkout/success", demoEvents[demoPurchaseEvent], map[string]string{"plan": demoPlans[plan]}, []int64{19, 49, 199}[plan]*1_000_000)
			}
		}
		return hits
	}

	paths := demoRoute(r, channel)
	for i, path := range paths {
		last := i == len(paths)-1
		var scroll int16
		// Keep a final engagement beacon and measure article reads even when readers continue.
		if last || strings.HasPrefix(path, "/blog/") {
			scroll = int16(35 + r.intn(66))
		}
		addPage(path, scroll)
		switch {
		case path == "/old-pricing":
			addCustom(path, demoEvents[demoNotFoundEvent], map[string]string{"path": path}, 0)
		case last && strings.HasPrefix(path, "/blog/") && r.chance(150_000):
			addCustom(path, demoEvents[demoOutboundEvent], map[string]string{"url": "https://github.com/demo/example"}, 0)
		case last && strings.HasPrefix(path, "/docs/") && r.chance(180_000):
			addCustom(path, demoEvents[demoDownloadEvent], map[string]string{"url": "/downloads/acme-cloud-guide.pdf"}, 0)
		case last && path == "/pricing" && r.chance(120_000):
			addCustom(path, demoEvents[demoFormEvent], map[string]string{"form": "request-demo"}, 0)
		case i == 0 && r.chance(130_000):
			addCustom(path, demoEvents[demoVitalsEvent], demoVitals(r, path), 0)
		}
	}
	return hits
}

func demoRoute(r *rng, channel demoChannel) []string {
	feature := demoFeaturePages[r.intn(int64(len(demoFeaturePages)))]
	blog := demoBlogPages[r.intn(int64(len(demoBlogPages)))]
	doc := demoDocTopics[r.intn(int64(len(demoDocTopics)))]
	roll := r.intn(100)
	var paths []string
	switch {
	case channel.campaign == "docs-week":
		paths = []string{"/docs/api", "/docs/custom-events", "/docs/revenue"}
	case channel.referrer == "https://github.com/" || channel.referrer == "https://stackoverflow.com/":
		paths = []string{"/docs/getting-started", "/docs/api", doc}
	case channel.referrer == "https://news.ycombinator.com/":
		paths = []string{"/blog/privacy-first-analytics", "/features/analytics", "/pricing"}
	case channel.referrer == "https://www.producthunt.com/" || roll < 32:
		paths = []string{"/", feature, "/pricing", "/signup"}
		if r.chance(400_000) {
			paths = []string{"/", "/pricing", feature, "/signup"}
		}
	case roll < 53:
		paths = []string{blog, feature, "/pricing", "/signup"}
	case roll < 72:
		paths = []string{"/docs/getting-started", doc, "/docs/api"}
		if r.chance(500_000) {
			paths = []string{doc, "/docs/getting-started", "/docs/api"}
		}
	case roll < 87:
		paths = []string{feature, "/pricing", "/signup"}
	case roll < 97:
		paths = []string{"/pricing", feature, "/signup"}
	case roll < 98:
		return []string{"/old-pricing", "/pricing"}
	default:
		return []string{"/account"}
	}
	if r.chance(510_000) {
		return paths[:1]
	}
	if r.chance(190_000) {
		return paths[:2]
	}
	if len(paths) == 4 && r.chance(420_000) {
		return paths
	}
	return paths[:3]
}

func pickDemoWeighted(r *rng, length int, weight func(int) int64) int {
	var total int64
	for i := 0; i < length; i++ {
		total += weight(i)
	}
	x := r.intn(total)
	for i := 0; i < length; i++ {
		x -= weight(i)
		if x < 0 {
			return i
		}
	}
	return length - 1
}

func hostForPath(path string) string {
	if strings.HasPrefix(path, "/docs/") {
		return DemoHosts[1]
	}
	return DemoHosts[0]
}

func civilDay(t time.Time) int {
	y, m, d := t.Date()
	return dayNum(time.Date(y, m, d, 0, 0, 0, 0, time.UTC))
}
