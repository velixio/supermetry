package query

import (
	"context"
	"math"
	"math/rand"
	"testing"
	"time"

	"supermetry/internal/api"
	"supermetry/internal/closer"
	"supermetry/internal/db"
	"supermetry/internal/dict"
	"supermetry/internal/privacy"
	"supermetry/internal/sites"
	"supermetry/internal/testpg"
)

func TestSameClockTime(t *testing.T) {
	for name, tt := range map[string]struct {
		zone, day, now, want string
	}{
		"UTC":                                       {"UTC", "2026-10-06", "2026-10-07T07:00:00Z", "2026-10-06T07:00:00Z"},
		"summer to winter: the day before":          {"Europe/Berlin", "2026-10-24", "2026-10-25T09:00:00+01:00", "2026-10-24T09:00:00+02:00"},
		"the time that comes twice: the first":      {"Europe/Berlin", "2026-10-25", "2026-10-26T02:30:00+01:00", "2026-10-25T02:30:00+02:00"},
		"now is the second of the two":              {"Europe/Berlin", "2026-10-24", "2026-10-25T02:30:00+01:00", "2026-10-24T02:30:00+02:00"},
		"after the clocks went back":                {"Europe/Berlin", "2026-10-25", "2026-10-26T03:00:00+01:00", "2026-10-25T03:00:00+01:00"},
		"the time that was skipped: the change":     {"Europe/Berlin", "2026-03-29", "2026-03-30T02:30:00+02:00", "2026-03-29T03:00:00+02:00"},
		"before the clocks went forward":            {"Europe/Berlin", "2026-03-29", "2026-03-30T01:55:00+02:00", "2026-03-29T01:55:00+01:00"},
		"after the clocks went forward":             {"Europe/Berlin", "2026-03-29", "2026-03-30T03:00:00+02:00", "2026-03-29T03:00:00+02:00"},
		"west: skipped":                             {"America/New_York", "2026-03-08", "2026-03-09T02:10:00-04:00", "2026-03-08T03:00:00-04:00"},
		"west: twice":                               {"America/New_York", "2026-11-01", "2026-11-02T01:10:00-05:00", "2026-11-01T01:10:00-04:00"},
		"half an hour: skipped":                     {"Australia/Lord_Howe", "2026-10-04", "2026-10-05T02:10:00+11:00", "2026-10-04T02:30:00+11:00"},
		"midnight skipped":                          {"Africa/Cairo", "2026-04-24", "2026-04-25T00:20:00+03:00", "2026-04-24T01:00:00+03:00"},
		"UTC+14":                                    {"Pacific/Kiritimati", "2026-10-06", "2026-10-07T00:05:00+14:00", "2026-10-06T00:05:00+14:00"},
		"previous year, the other side of a change": {"Europe/Berlin", "2025-10-28", "2026-10-28T12:00:00+01:00", "2025-10-28T12:00:00+01:00"},
	} {
		t.Run(name, func(t *testing.T) {
			now, err := time.Parse(time.RFC3339, tt.now)
			if err != nil {
				t.Fatal(err)
			}
			if got := sameClockTime(dateForTest(tt.day), now.In(mustLocation(t, tt.zone))).Format(time.RFC3339); got != tt.want {
				t.Errorf("got %s, want %s", got, tt.want)
			}
		})
	}
}

func TestCompareUntilIsValidated(t *testing.T) {
	site := sites.Site{ID: 1, TZ: time.UTC, RevenueCurrency: "USD", RevenueCurrencyState: sites.RevenueCurrencyConfigured}
	until, previous := api.CompareUntilNow, api.PreviousPeriod
	base := func() api.QueryRequest {
		request := rawQuery("2026-10-07", "2026-10-07")
		request.Compare, request.CompareUntil = &previous, &until
		return request
	}
	if _, problem := Normalize(base(), site, at("2026-10-07 12:00")); problem != nil {
		t.Fatal(problemDetail(problem))
	}
	for want, change := range map[string]func(*api.QueryRequest){
		`unknown compare_until "noon"`:                          func(r *api.QueryRequest) { other := api.QueryRequestCompareUntil("noon"); r.CompareUntil = &other },
		"compare_until requires compare":                        func(r *api.QueryRequest) { r.Compare = nil },
		"compare_until cannot be combined with dimensions":      func(r *api.QueryRequest) { r.Dimensions = &[]string{"country"} },
		"compare_until cannot be combined with revenue metrics": func(r *api.QueryRequest) { r.Metrics = []api.Metric{api.TotalRevenue} },
	} {
		request := base()
		change(&request)
		if _, problem := Normalize(request, site, at("2026-10-07 12:00")); problem == nil || problemDetail(problem) != want {
			t.Errorf("problem = %v, want %q", problem, want)
		}
	}
}

type cutEvent struct {
	ts         time.Time
	kind       int16 // 0 page view, 1 event, 2 engagement
	path       int32
	engagement int64
}

type cutVisit struct {
	id, visitor int64
	source      int32
	events      []cutEvent
}

func (v cutVisit) day(location *time.Location) time.Time {
	return civilDate(v.events[0].ts.In(location))
}

// until is the visit as it was at the cut, by the rules of internal/session.
func (v cutVisit) until(cut time.Time) (sums Sums, exit int32) {
	var last time.Time
	for _, event := range v.events {
		if !event.ts.Before(cut) {
			continue
		}
		last = event.ts
		switch event.kind {
		case 0:
			sums.Pageviews++
			exit = event.path
		case 1:
			sums.Events++
		case 2:
			sums.EngagementMS += event.engagement
		}
	}
	if last.IsZero() {
		return Sums{}, 0
	}
	sums.Visits = 1
	sums.DurationMS = last.Sub(v.events[0].ts).Milliseconds()
	if sums.Pageviews == 1 && sums.Events == 0 {
		sums.Bounces = 1
	}
	return sums, exit
}

type cutSite struct {
	engine   *Engine
	visits   []cutVisit
	location *time.Location
}

// setupCutSite stores random visits on every civil date from first to last, some
// across midnight, and closes the days before today, as the product does.
func setupCutSite(t *testing.T, zone, first, last string, now time.Time) *cutSite {
	t.Helper()
	pool, _ := testpg.New(t)
	ctx := context.Background()
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if err := db.EnsurePartitions(ctx, pool, dateForTest(first).AddDate(0, 0, -2), dateForTest(last).AddDate(0, 0, 3)); err != nil {
		t.Fatal(err)
	}
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`insert into orgs(id,name,slug) overriding system value values (1,'Org','org')`)
	exec(`insert into sites(id,org_id,public_id,name,timezone,retention_class,created_at) overriding system value
		values (1,1,'cutsite00001','Cut',$1,0,$2::date)`, zone, first)
	exec(`insert into dict(kind,id,value) values (0,1,'/'),(0,2,'/pricing'),(0,3,'/docs'),(2,1,'google'),(2,2,'bing'),($1,1,'signup')`, int(dict.EventName))

	site := &cutSite{location: mustLocation(t, zone)}
	random := rand.New(rand.NewSource(7))
	for day := dateForTest(first); !day.After(dateForTest(last)); day = day.AddDate(0, 0, 1) {
		start := time.Date(day.Year(), day.Month(), day.Day(), 0, 0, 0, 0, site.location)
		length := start.AddDate(0, 0, 1).Sub(start)
		for range 60 {
			visit := cutVisit{id: int64(len(site.visits) + 1), visitor: int64(1 + random.Intn(40)), source: int32(1 + random.Intn(2))}
			moment := start.Add(time.Duration(random.Int63n(int64(length/time.Second))) * time.Second)
			visit.events = append(visit.events, cutEvent{ts: moment, path: int32(1 + random.Intn(3))})
			for range random.Intn(6) {
				moment = moment.Add(time.Duration(1+random.Intn(25*60)) * time.Second)
				event := cutEvent{ts: moment, kind: int16(random.Intn(3)), path: int32(1 + random.Intn(3))}
				if event.kind == 2 {
					event.engagement = int64(1000 * random.Intn(60))
				}
				visit.events = append(visit.events, event)
			}
			if !visit.events[0].ts.Before(now) {
				continue
			}
			site.visits = append(site.visits, visit)
			total, exit := visit.until(now)
			var end time.Time
			for _, event := range visit.events {
				if !event.ts.Before(now) {
					break
				}
				end = event.ts
				name := 0
				if event.kind == 1 {
					name = 1
				}
				exec(`insert into events(site_id,retention_class,local_day,ts,visitor_id,session_id,kind,name_id,path_id,source_id,engagement_ms)
					values (1,0,$1,$2,$3,$4,$5,$6,$7,$8,$9)`, civilDate(event.ts.In(site.location)), event.ts, visit.visitor, visit.id, event.kind, name, event.path, visit.source, event.engagement)
			}
			exec(`insert into sessions(site_id,retention_class,session_id,visitor_id,start,last,local_day,source_id,entry_path,exit_path,pageviews,events,engagement_ms,bounce)
				values (1,0,$1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,$12)`, visit.id, visit.visitor, visit.events[0].ts, end, visit.day(site.location), visit.source,
				visit.events[0].path, exit, total.Pageviews, total.Events, total.EngagementMS, total.Bounces == 1)
		}
	}
	today := civilDate(now.In(site.location))
	for day := dateForTest(first); day.Before(today) && !day.After(dateForTest(last)); day = day.AddDate(0, 0, 1) {
		if _, err := closer.CloseDay(ctx, pool, []int32{1}, day); err != nil {
			t.Fatal(err)
		}
	}
	dictionary := dict.New(pool)
	if err := dictionary.Load(ctx); err != nil {
		t.Fatal(err)
	}
	site.engine = NewEngine(pool, dictionary, vitalsRegistry{site: sites.Site{ID: 1, PublicID: "cutsite00001", TZ: site.location, Retention: db.RetForever}})
	site.engine.SetTrackingMode(privacy.Identified)
	site.engine.now = func() time.Time { return now }
	return site
}

var cutMetrics = []api.Metric{api.Visitors, api.Visits, api.Pageviews, api.Events, api.BounceRate, api.VisitDuration, api.ViewsPerVisit, api.EngagementTime}

// want counts the visits of the days from..to with only the events before the cut.
func (s *cutSite) want(from, to string, cut time.Time, keep func(cutVisit) bool) map[string]float64 {
	var total Sums
	visitors := make(map[[2]int64]bool)
	for _, visit := range s.visits {
		day := visit.day(s.location)
		if day.Before(dateForTest(from)) || day.After(dateForTest(to)) || !keep(visit) {
			continue
		}
		until := cut
		if day.Before(dateForTest(to)) {
			until = s.engine.now()
		}
		sums, _ := visit.until(until)
		if sums.Visits > 0 {
			visitors[[2]int64{day.Unix(), visit.visitor}] = true
		}
		total.add(sums)
	}
	total.Visitors = int64(len(visitors))
	return finalMetrics(cutMetrics, total, Sums{}, nil)
}

func (s *cutSite) query(t *testing.T, from, to string, compare api.QueryRequestCompare, filters ...api.Filter) api.QueryResponse {
	t.Helper()
	until := api.CompareUntilNow
	request := rawQuery(from, to)
	request.Metrics, request.Compare, request.CompareUntil, request.Filters = cutMetrics, &compare, &until, &filters
	response, err := s.engine.Query(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	return response
}

func checkTotals(t *testing.T, got, want map[string]float64) {
	t.Helper()
	if want["visits"] < 5 {
		t.Fatalf("only %v visits before the cut: the test shows nothing", want["visits"])
	}
	checkFewTotals(t, got, want)
}

func checkFewTotals(t *testing.T, got, want map[string]float64) {
	t.Helper()
	for _, metric := range cutMetrics {
		if math.Abs(got[string(metric)]-want[string(metric)]) > 0.001 {
			t.Errorf("%s = %v, want %v", metric, got[string(metric)], want[string(metric)])
		}
	}
}

func TestComparisonUntilTheSameHour(t *testing.T) {
	everyone := func(cutVisit) bool { return true }
	for name, tt := range map[string]struct {
		zone, first, now string
		from, to         string
		compare          api.QueryRequestCompare
		wantFrom, wantTo string
		cut              string
	}{
		"today and yesterday":                {"UTC", "2026-10-05", "2026-10-07T07:03:20Z", "2026-10-07", "2026-10-07", api.PreviousPeriod, "2026-10-06", "2026-10-06", "2026-10-06T07:00:00Z"},
		"three days":                         {"UTC", "2026-10-01", "2026-10-07T15:59:59Z", "2026-10-05", "2026-10-07", api.PreviousPeriod, "2026-10-02", "2026-10-04", "2026-10-04T15:55:00Z"},
		"yesterday is not closed yet":        {"UTC", "2026-10-05", "2026-10-07T07:00:00Z", "2026-10-07", "2026-10-07", api.PreviousPeriod, "2026-10-06", "2026-10-06", "2026-10-06T07:00:00Z"},
		"the clocks went back yesterday":     {"Europe/Berlin", "2026-10-24", "2026-10-26T09:00:00+01:00", "2026-10-26", "2026-10-26", api.PreviousPeriod, "2026-10-25", "2026-10-25", "2026-10-25T09:00:00+01:00"},
		"the clocks went back today":         {"Europe/Berlin", "2026-10-23", "2026-10-25T09:00:00+01:00", "2026-10-25", "2026-10-25", api.PreviousPeriod, "2026-10-24", "2026-10-24", "2026-10-24T09:00:00+02:00"},
		"the clocks went forward yesterday":  {"Europe/Berlin", "2026-03-28", "2026-03-30T09:00:00+02:00", "2026-03-30", "2026-03-30", api.PreviousPeriod, "2026-03-29", "2026-03-29", "2026-03-29T09:00:00+02:00"},
		"the clocks went forward today":      {"Europe/Berlin", "2026-03-27", "2026-03-29T09:00:00+02:00", "2026-03-29", "2026-03-29", api.PreviousPeriod, "2026-03-28", "2026-03-28", "2026-03-28T09:00:00+01:00"},
		"a zone with a half hour":            {"Asia/Kolkata", "2026-10-05", "2026-10-07T09:33:00+05:30", "2026-10-07", "2026-10-07", api.PreviousPeriod, "2026-10-06", "2026-10-06", "2026-10-06T09:30:00+05:30"},
		"UTC+14":                             {"Pacific/Kiritimati", "2026-10-05", "2026-10-07T06:00:00+14:00", "2026-10-07", "2026-10-07", api.PreviousPeriod, "2026-10-06", "2026-10-06", "2026-10-06T06:00:00+14:00"},
		"UTC-11":                             {"Pacific/Pago_Pago", "2026-10-05", "2026-10-07T20:00:00-11:00", "2026-10-07", "2026-10-07", api.PreviousPeriod, "2026-10-06", "2026-10-06", "2026-10-06T20:00:00-11:00"},
		"previous year: 28 February in 2028": {"Europe/Berlin", "2027-02-26", "2028-02-29T10:00:00+01:00", "2028-02-28", "2028-02-29", api.PreviousYear, "2027-02-28", "2027-02-28", "2027-02-28T10:00:00+01:00"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			now, err := time.Parse(time.RFC3339, tt.now)
			if err != nil {
				t.Fatal(err)
			}
			last := tt.to
			if tt.compare == api.PreviousYear {
				last = "2027-03-02" // a year of partitions and closed days adds nothing
			}
			site := setupCutSite(t, tt.zone, tt.first, last, now)
			if name == "yesterday is not closed yet" {
				if _, err := site.engine.pool.Exec(context.Background(), `delete from day_close where day='2026-10-06'`); err != nil {
					t.Fatal(err)
				}
			}
			got := site.query(t, tt.from, tt.to, tt.compare)
			if got.Comparison == nil || got.Comparison.Until == nil {
				t.Fatalf("no cut in %+v", got)
			}
			if until := got.Comparison.Until.Format(time.RFC3339); until != tt.cut {
				t.Errorf("until = %s, want %s", until, tt.cut)
			}
			dates := got.Comparison.DateRange
			if dates.From.Format(time.DateOnly) != tt.wantFrom || dates.To.Format(time.DateOnly) != tt.wantTo {
				t.Errorf("dates = %v, want %s to %s", dates, tt.wantFrom, tt.wantTo)
			}
			cut, _ := time.Parse(time.RFC3339, tt.cut)
			checkTotals(t, got.Comparison.Totals, site.want(tt.wantFrom, tt.wantTo, cut, everyone))
		})
	}
}

func TestComparisonUntilRightAfterMidnight(t *testing.T) {
	berlin := mustLocation(t, "Europe/Berlin")
	site := setupCutSite(t, "Europe/Berlin", "2026-10-05", "2026-10-07", time.Date(2026, 10, 7, 2, 0, 0, 0, berlin))
	for _, minutes := range []int{0, 3, 6, 34} {
		now := time.Date(2026, 10, 7, 0, minutes, 0, 0, berlin)
		site.engine.now = func() time.Time { return now }
		cut := time.Date(2026, 10, 6, 0, minutes-minutes%5, 0, 0, berlin)
		got := site.query(t, "2026-10-07", "2026-10-07", api.PreviousPeriod)
		if got.Comparison == nil || got.Comparison.Until == nil || !got.Comparison.Until.Equal(cut) {
			t.Fatalf("%d minutes after midnight: comparison = %+v, want a cut at %v", minutes, got.Comparison, cut)
		}
		checkFewTotals(t, got.Comparison.Totals, site.want("2026-10-06", "2026-10-06", cut, func(cutVisit) bool { return true }))
	}
}

// The stored days stay those of the zone that the site had then.
func TestComparisonUntilAfterTheZoneWasChanged(t *testing.T) {
	for _, tt := range []struct{ old, zone, now string }{
		{"Europe/Berlin", "America/New_York", "2026-10-07T09:00:00-04:00"},
		{"America/New_York", "Europe/Berlin", "2026-10-07T15:00:00+02:00"},
		{"Pacific/Kiritimati", "Pacific/Pago_Pago", "2026-10-07T09:00:00-11:00"},
	} {
		t.Run(tt.old+" to "+tt.zone, func(t *testing.T) {
			t.Parallel()
			now, err := time.Parse(time.RFC3339, tt.now)
			if err != nil {
				t.Fatal(err)
			}
			site := setupCutSite(t, tt.old, "2026-10-04", "2026-10-07", now)
			site.engine.registry = vitalsRegistry{site: sites.Site{ID: 1, PublicID: "cutsite00001", TZ: mustLocation(t, tt.zone), Retention: db.RetForever}}
			got := site.query(t, "2026-10-07", "2026-10-07", api.PreviousPeriod)
			checkTotals(t, got.Comparison.Totals, site.want("2026-10-06", "2026-10-06", now.AddDate(0, 0, -1), func(cutVisit) bool { return true }))
		})
	}
}

// An event may arrive late and be older than the first one of its visit.
func TestComparisonUntilCountsALateEvent(t *testing.T) {
	now := time.Date(2026, 10, 7, 13, 0, 0, 0, time.UTC)
	site := setupCutSite(t, "UTC", "2026-10-05", "2026-10-07", now)
	if _, err := site.engine.pool.Exec(context.Background(), `insert into events(site_id,retention_class,local_day,ts,visitor_id,session_id,kind,name_id,path_id)
		select site_id,retention_class,local_day,start-interval '29 minutes',visitor_id,session_id,0,0,1 from sessions where local_day='2026-10-06' order by start limit 1`); err != nil {
		t.Fatal(err)
	}
	want := site.want("2026-10-06", "2026-10-06", now.AddDate(0, 0, -1), func(cutVisit) bool { return true })
	got := site.query(t, "2026-10-07", "2026-10-07", api.PreviousPeriod).Comparison.Totals
	if got["pageviews"] != want["pageviews"]+1 {
		t.Errorf("pageviews = %v, want %v", got["pageviews"], want["pageviews"]+1)
	}
}

func TestComparisonUntilTheSameHourWithFilters(t *testing.T) {
	now := time.Date(2026, 10, 7, 13, 0, 0, 0, time.UTC)
	cut := now.AddDate(0, 0, -1)
	site := setupCutSite(t, "UTC", "2026-10-05", "2026-10-07", now)
	happened := func(visit cutVisit, match func(cutEvent) bool) bool {
		for _, event := range visit.events {
			if event.ts.Before(cut) && match(event) {
				return true
			}
		}
		return false
	}
	is := func(dimension, value string) api.Filter {
		return api.Filter{Dimension: dimension, Operator: api.Is, Values: []string{value}}
	}
	for name, tt := range map[string]struct {
		filter api.Filter
		keep   func(cutVisit) bool
	}{
		"source": {is("source", "google"), func(v cutVisit) bool { return v.source == 1 }},
		"entry":  {is("entry", "/pricing"), func(v cutVisit) bool { return v.events[0].path == 2 }},
		// The page and the event at that moment, not those of the whole visit.
		"exit":  {is("exit", "/docs"), func(v cutVisit) bool { _, exit := v.until(cut); return exit == 3 }},
		"event": {is("event", "signup"), func(v cutVisit) bool { return happened(v, func(e cutEvent) bool { return e.kind == 1 }) }},
	} {
		t.Run(name, func(t *testing.T) {
			got := site.query(t, "2026-10-07", "2026-10-07", api.PreviousPeriod, tt.filter)
			checkTotals(t, got.Comparison.Totals, site.want("2026-10-06", "2026-10-06", cut, tt.keep))
		})
	}
	t.Run("page", func(t *testing.T) {
		var visits, pageviews float64
		for _, visit := range site.visits {
			if visit.day(time.UTC) != dateForTest("2026-10-06") {
				continue
			}
			views := 0
			for _, event := range visit.events {
				if event.ts.Before(cut) && event.kind == 0 && event.path == 2 {
					views++
				}
			}
			if views > 0 {
				visits++
				pageviews += float64(views)
			}
		}
		totals := site.query(t, "2026-10-07", "2026-10-07", api.PreviousPeriod, is("page", "/pricing")).Comparison.Totals
		if visits < 5 || totals["visits"] != visits || totals["pageviews"] != pageviews {
			t.Errorf("visits %v, page views %v; want %v, %v", totals["visits"], totals["pageviews"], visits, pageviews)
		}
	})
}

func TestComparisonUntilNeedsARangeThatEndsToday(t *testing.T) {
	now := time.Date(2026, 10, 7, 13, 0, 0, 0, time.UTC)
	site := setupCutSite(t, "UTC", "2026-10-03", "2026-10-07", now)
	got := site.query(t, "2026-10-06", "2026-10-06", api.PreviousPeriod)
	if got.Comparison == nil || got.Comparison.Until != nil {
		t.Fatalf("a day that is over has a cut: %+v", got.Comparison)
	}
	checkTotals(t, got.Comparison.Totals, site.want("2026-10-05", "2026-10-05", now, func(cutVisit) bool { return true }))
}

// The cut is part of the cache key: five minutes later there is a new answer,
// and the answer for the whole day stays apart.
func TestComparisonUntilIsCachedForItsCut(t *testing.T) {
	now := time.Date(2026, 10, 7, 13, 1, 0, 0, time.UTC)
	site := setupCutSite(t, "UTC", "2026-10-05", "2026-10-07", now)
	site.engine.SetCache(NewCache(1 << 20))
	ctx := context.Background()
	everyone := func(cutVisit) bool { return true }
	check := func(clock time.Time, cut time.Time, want int) {
		t.Helper()
		site.engine.now = func() time.Time { return clock }
		got := site.query(t, "2026-10-07", "2026-10-07", api.PreviousPeriod)
		checkTotals(t, got.Comparison.Totals, site.want("2026-10-06", "2026-10-06", cut, everyone))
		// Each cut keeps its raw part and its finished response.
		if n := len(site.engine.cache.entries); n != 2*want {
			t.Errorf("at %s: %d cached answers, want %d", clock.Format(time.TimeOnly), n, 2*want)
		}
	}
	cut := time.Date(2026, 10, 6, 13, 0, 0, 0, time.UTC)
	check(now, cut, 1)
	check(now.Add(3*time.Minute), cut, 1)
	check(now.Add(4*time.Hour), cut.Add(4*time.Hour), 2)
	whole := rawQuery("2026-10-06", "2026-10-06")
	whole.Metrics = cutMetrics
	response, err := site.engine.Query(ctx, whole)
	if err != nil {
		t.Fatal(err)
	}
	checkTotals(t, response.Totals, site.want("2026-10-06", "2026-10-06", now, everyone))
}

// Only the last day of the comparison is cut and needs raw rows. The days before it can have
// only totals, which answer or refuse as in every other report.
func TestComparisonUntilAfterDaysWithoutVisits(t *testing.T) {
	now := time.Date(2026, 10, 7, 13, 0, 0, 0, time.UTC)
	site := setupCutSite(t, "UTC", "2026-10-02", "2026-10-07", now)
	ctx := context.Background()
	if _, err := closer.NewRollupBackfill(site.engine.pool, CurrentRollupLayout(), nil).Run(ctx); err != nil {
		t.Fatal(err)
	}
	remove := func(removed string) {
		t.Helper()
		version, err := site.engine.WriteDetailTotals(ctx, 1, dateForTest(removed))
		if err != nil {
			t.Fatal(err)
		}
		if err := closer.MarkDetailsRemoved(ctx, site.engine.pool, CurrentRollupLayout(), 1, dateForTest(removed), version, closer.Marker{By: "test"}); err != nil {
			t.Fatal(err)
		}
		for table, column := range map[string]string{"events": "local_day", "sessions": "local_day", "sessions_closed": "day", "custom_closed": "day"} {
			if _, err := site.engine.pool.Exec(ctx, `delete from `+table+` where `+column+`=$1`, removed); err != nil {
				t.Fatal(err)
			}
		}
		site.engine.InvalidateSite(1)
	}
	refused := func(got api.QueryResponse, from string) {
		t.Helper()
		if got.Comparison != nil || got.Meta.ComparisonAvailableFrom == nil || got.Meta.ComparisonAvailableFrom.Format(time.DateOnly) != from {
			t.Errorf("comparison %+v, available from %v; want none, from %s", got.Comparison, got.Meta.ComparisonAvailableFrom, from)
		}
	}
	everyone := func(cutVisit) bool { return true }
	cut := time.Date(2026, 10, 4, 13, 0, 0, 0, time.UTC)
	ask := func(filters ...api.Filter) api.QueryResponse {
		return site.query(t, "2026-10-05", "2026-10-07", api.PreviousPeriod, filters...)
	}
	remove("2026-10-02")
	got := ask()
	if got.Comparison == nil {
		t.Fatalf("no comparison: %+v", got.Meta)
	}
	checkTotals(t, got.Comparison.Totals, site.want("2026-10-02", "2026-10-04", cut, everyone))
	refused(ask(api.Filter{Dimension: "page", Operator: api.Is, Values: []string{"/pricing"}}), "2026-10-03")
	// The totals have no number for a goal that was added later.
	site.engine.SetGoalLookup(classGoals{1: {{ID: 9, SiteID: 1, Kind: "event", Match: "exact", Value: "signup"}}})
	refused(ask(api.Filter{Dimension: "goal_id", Operator: api.Is, Values: []string{"9"}}), "2026-10-03")
	remove("2026-10-04")
	refused(ask(), "2026-10-05")
}

func TestComparisonUntilWithoutRawRows(t *testing.T) {
	compare, until := api.PreviousPeriod, api.CompareUntilNow
	ask := func(t *testing.T, engine *Engine, from, to string) api.QueryResponse {
		t.Helper()
		request := rawQuery(from, to)
		request.Compare, request.CompareUntil = &compare, &until
		response, err := engine.Query(context.Background(), request)
		if err != nil {
			t.Fatal(err)
		}
		return response
	}
	t.Run("expired", func(t *testing.T) {
		engine := setupRawSite(t, rawSite{first: "2026-09-10", last: "2026-10-31", now: at("2026-10-31 12:00")})
		// The last day of the comparison is 30 September, the first with raw rows.
		if got := ask(t, engine, "2026-10-01", "2026-10-31"); got.Comparison == nil || got.Comparison.Until == nil {
			t.Errorf("no comparison: %+v", got.Meta)
		}
		got := ask(t, engine, "2026-09-30", "2026-10-31")
		if got.Comparison != nil || got.Meta.ComparisonAvailableFrom == nil || got.Meta.ComparisonAvailableFrom.Format(time.DateOnly) != "2026-09-30" {
			t.Errorf("comparison %+v, available from %v; want none, from 2026-09-30", got.Comparison, got.Meta.ComparisonAvailableFrom)
		}
		if got.Totals["visitors"] == 0 {
			t.Error("the range itself has no answer")
		}
	})
	t.Run("only imported", func(t *testing.T) {
		engine := setupRawSite(t, rawSite{first: "2026-10-31", last: "2026-10-31", now: at("2026-10-31 12:00")})
		if _, err := engine.pool.Exec(context.Background(), `with i as (insert into imports(site_id,source,status,file_name) values (1,'plausible','completed','a.zip') returning id)
			insert into imported_day(site_id,import_id,day,visitors,visits,pageviews,bounces,visit_duration_s) select 1,id,d::date,500,500,500,0,0 from i, unnest(array['2026-10-29','2026-10-30']) d`); err != nil {
			t.Fatal(err)
		}
		got := ask(t, engine, "2026-10-31", "2026-10-31")
		if got.Comparison != nil || got.Meta.ComparisonAvailableFrom == nil {
			t.Errorf("part of a day is compared with a whole imported day: %+v", got.Comparison)
		}
	})
}

func TestComparisonUntilIgnoresWebVitalsInVisit(t *testing.T) {
	now := time.Date(2026, 10, 7, 13, 0, 0, 0, time.UTC)
	site := setupCutSite(t, "UTC", "2026-10-05", "2026-10-07", now)
	if _, err := site.engine.pool.Exec(t.Context(), `
		insert into dict(kind,id,value) values(7,2,'Web Vitals');
		insert into events(site_id,retention_class,local_day,ts,visitor_id,session_id,kind,name_id,path_id)
		select site_id,retention_class,local_day,last+interval '1 minute',visitor_id,session_id,1,2,1 from sessions where local_day='2026-10-06'`); err != nil {
		t.Fatal(err)
	}
	want := site.want("2026-10-06", "2026-10-06", now.AddDate(0, 0, -1), func(cutVisit) bool { return true })
	got := site.query(t, "2026-10-07", "2026-10-07", api.PreviousPeriod).Comparison.Totals
	checkTotals(t, got, want)
}
