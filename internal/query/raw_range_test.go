package query

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	openapi_types "github.com/oapi-codegen/runtime/types"

	"supermetry/internal/api"
	"supermetry/internal/closer"
	"supermetry/internal/db"
	"supermetry/internal/dict"
	"supermetry/internal/privacy"
	"supermetry/internal/querylimit"
	"supermetry/internal/retention"
	"supermetry/internal/sites"
	"supermetry/internal/testpg"
)

type rawSite struct {
	zone     string
	created  string // the site's creation date, 2026-06-01 by default
	first    string // the UTC days with visits
	last     string
	classes  string // the retention class at instant ts, as SQL; 30 by default
	now      time.Time
	current  db.RetentionClass // the setting now; 30 by default, -1 is forever
	skipJobs bool              // leave out the retention run
}

// setupRawSite builds a site the way the product does: raw rows, closed days,
// then the retention job at the given time. Every UTC day has a visit at 00:30,
// 06:00, 12:00, 18:00 and 23:30, each with one pageview and one 10 USD order by customer 1.
func setupRawSite(t *testing.T, options rawSite) *Engine {
	t.Helper()
	pool, _ := testpg.New(t)
	ctx := context.Background()
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if options.zone == "" {
		options.zone = "UTC"
	}
	if options.created == "" {
		options.created = "2026-06-01"
	}
	if options.classes == "" {
		options.classes = "30"
	}
	switch options.current {
	case 0:
		options.current = db.Ret30
	case -1:
		options.current = db.RetForever
	}
	location := mustLocation(t, options.zone)
	first, last := dateForTest(options.first), dateForTest(options.last)
	if err := db.EnsurePartitions(ctx, pool, first.AddDate(0, 0, -1), last.AddDate(0, 0, 3)); err != nil {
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
		values (1,1,'rawrange0001','Raw',$1,$2,$3::date)`, options.zone, int16(options.current), options.created)
	exec(`insert into dict(kind,id,value) values (0,1,'/'),(2,1,'google'),($1,1,'purchase')`, int(dict.EventName))
	exec(`insert into profiles(id,site_id,external_id,first_seen_at,last_seen_at) overriding system value values (1,1,'cust-a',$1,$2)`, first, last)
	days := fmt.Sprintf(`from (select day+at as ts, row_number() over (order by day,at) as n
		from generate_series('%s 00:00Z'::timestamptz,'%s 00:00Z','1 day') day
		cross join unnest(array['00:30','06:00','12:00','18:00','23:30']::interval[]) at) visit
		where ts<$2`, options.first, options.last)
	exec(`insert into sessions(site_id,retention_class,session_id,visitor_id,start,last,local_day,source_id,entry_path,exit_path,pageviews,events)
		select 1,`+options.classes+`,n,100+n,ts,ts,(ts at time zone $1)::date,1,1,1,1,1 `+days, options.zone, options.now)
	exec(`insert into events(site_id,retention_class,local_day,ts,visitor_id,session_id,kind,profile_id,path_id,props)
		select 1,`+options.classes+`,(ts at time zone $1)::date,ts,100+n,n,0,1,1,'{"plan":"pro"}' `+days, options.zone, options.now)
	exec(`insert into events(site_id,retention_class,local_day,ts,visitor_id,session_id,kind,profile_id,name_id,path_id,revenue_micros,revenue_currency)
		select 1,`+options.classes+`,(ts at time zone $1)::date,ts,100+n,n,1,1,1,1,10000000,'USD' `+days, options.zone, options.now)
	today := civilDate(options.now.In(location))
	for day := first.AddDate(0, 0, -1); day.Before(today) && !day.After(last.AddDate(0, 0, 1)); day = day.AddDate(0, 0, 1) {
		if _, err := closer.CloseDay(ctx, pool, []int32{1}, day); err != nil {
			t.Fatal(err)
		}
	}
	if !options.skipJobs {
		if _, err := retention.Run(ctx, pool, options.now); err != nil {
			t.Fatal(err)
		}
	}
	dictionary := dict.New(pool)
	if err := dictionary.Load(ctx); err != nil {
		t.Fatal(err)
	}
	site := sites.Site{ID: 1, PublicID: "rawrange0001", TZ: location, Retention: options.current, ProfilesEnabled: true, RevenueCurrency: "USD", RevenueCurrencyState: sites.RevenueCurrencyConfigured}
	engine := NewEngine(pool, dictionary, vitalsRegistry{site: site})
	engine.SetTrackingMode(privacy.Identified)
	engine.now = func() time.Time { return options.now }
	return engine
}

// firstCompleteDay finds the answer without the engine: the day after the last
// one whose closed visits are not all in the raw tables.
func firstCompleteDay(t *testing.T, engine *Engine) string {
	t.Helper()
	var day *time.Time
	if err := engine.pool.QueryRow(context.Background(), `select max(c.day)+1 from sessions_closed c where not exists (
		select 1 from sessions s where s.site_id=c.site_id and s.session_id=c.session_id) or not exists (
		select 1 from events e where e.site_id=c.site_id and e.session_id=c.session_id)`).Scan(&day); err != nil {
		t.Fatal(err)
	}
	if day == nil {
		return ""
	}
	return day.Format(time.DateOnly)
}

func rawRange(from, to string) api.DateRange {
	return api.DateRange{From: openapi_types.Date{Time: dateForTest(from)}, To: openapi_types.Date{Time: dateForTest(to)}}
}

func rawQuery(from, to string, dimensions ...string) api.QueryRequest {
	dateRange := rawRange(from, to)
	return api.QueryRequest{SiteId: 1, DateRange: &dateRange, Metrics: []api.Metric{api.Visitors}, Dimensions: &dimensions}
}

// rawReports runs every report that reads only raw data.
func rawReports(engine *Engine) map[string]func(from, to string) error {
	ctx := context.Background()
	query := func(dimensions ...string) func(string, string) error {
		return func(from, to string) error {
			_, err := engine.Query(ctx, rawQuery(from, to, dimensions...))
			return err
		}
	}
	return map[string]func(from, to string) error{
		"revenue report": func(from, to string) error {
			_, err := engine.RevenueReport(ctx, 1, RevenueReportRequest{From: dateForTest(from), To: dateForTest(to), Dimension: RevenueByCountry})
			return err
		},
		"revenue customers": func(from, to string) error {
			_, err := engine.RevenueCustomers(ctx, 1, dateForTest(from), dateForTest(to), "", 0)
			return err
		},
		"power users": func(from, to string) error {
			_, err := engine.PowerUsers(ctx, 1, dateForTest(from), dateForTest(to), "", 0, 0)
			return err
		},
		"events": func(from, to string) error {
			_, err := engine.Events(ctx, api.EventExploreRequest{SiteID: 1, From: dateForTest(from), To: dateForTest(to), Limit: 10})
			return err
		},
		"properties": func(from, to string) error {
			_, err := engine.Properties(ctx, api.PropertyExploreRequest{SiteID: 1, From: dateForTest(from), To: dateForTest(to)})
			return err
		},
		"property values": func(from, to string) error {
			_, err := engine.PropertyValues(ctx, api.PropertyValueExploreRequest{SiteID: 1, Key: "plan", From: dateForTest(from), To: dateForTest(to)})
			return err
		},
		"suggestions": func(from, to string) error {
			_, err := engine.Suggestions(ctx, api.SuggestionExploreRequest{SiteID: 1, Dimension: "page", From: dateForTest(from), To: dateForTest(to)})
			return err
		},
		"retention": func(from, to string) error {
			_, err := engine.Retention(ctx, api.RetentionRequest{SiteId: 1, DateRange: rawRange(from, to), Interval: api.RetentionDay})
			return err
		},
		"web vitals": func(from, to string) error {
			_, err := engine.Vitals(ctx, api.VitalsRequest{SiteId: 1, DateRange: rawRange(from, to)})
			return err
		},
		"revenue by hour": func(from, to string) error {
			request := rawQuery(from, to, "hour")
			request.Metrics = []api.Metric{api.TotalRevenue}
			response, err := engine.Query(ctx, request)
			if err == nil && response.Totals["total_revenue"] == 0 {
				err = errors.New("no revenue")
			}
			return err
		},
		"by hour":      query("hour"),
		"weekly hours": query("weekday", "hour_of_day"),
	}
}

// checkRawBoundary runs every report from the first complete day and from the
// day before. An empty boundary means that every range has to work.
func checkRawBoundary(t *testing.T, engine *Engine, boundary, early, today string) {
	t.Helper()
	if actual := firstCompleteDay(t, engine); actual != boundary {
		t.Fatalf("the raw tables are complete from %q, the test expects %q", actual, boundary)
	}
	if boundary == "" {
		for name, run := range rawReports(engine) {
			if err := run(early, today); err != nil {
				t.Errorf("%s from %s with nothing missing: %v", name, early, err)
			}
		}
		return
	}
	dayBefore := dateForTest(boundary).AddDate(0, 0, -1).Format(time.DateOnly)
	want := "date range must start on " + boundary + " or later: this report reads raw data, and raw data of earlier visits has expired"
	for name, run := range rawReports(engine) {
		if err := run(boundary, today); err != nil {
			t.Errorf("%s from the first complete day %s: %v", name, boundary, err)
		}
		err := run(dayBefore, today)
		var refused *api.RawRangeError
		if !errors.As(err, &refused) {
			t.Errorf("%s from %s: error = %v, want a RawRangeError", name, dayBefore, err)
			continue
		}
		if refused.AvailableFrom.Format(time.DateOnly) != boundary || err.Error() != want {
			t.Errorf("%s: available from %s, %q; want %s, %q", name, refused.AvailableFrom.Format(time.DateOnly), err, boundary, want)
		}
	}
}

func TestRawReportsStartWhereTheDataIsComplete(t *testing.T) {
	shortened := "case when ts<'2026-10-11' then 90 else 30 end"
	for name, tt := range map[string]struct {
		site            rawSite
		boundary, today string
		early           string
	}{
		// Retention keeps one day more than the setting, and the days are UTC.
		"UTC, this month on the 31st":                {rawSite{first: "2026-09-20", last: "2026-10-31", now: at("2026-10-31 12:00")}, "2026-09-30", "2026-10-31", ""},
		"UTC, before the job's hour":                 {rawSite{first: "2026-09-20", last: "2026-10-31", now: at("2026-10-31 00:00")}, "2026-09-29", "2026-10-31", ""},
		"Kiritimati, UTC+14":                         {rawSite{zone: "Pacific/Kiritimati", first: "2026-09-20", last: "2026-10-31", now: at("2026-10-31 12:00")}, "2026-10-01", "2026-11-01", ""},
		"Pago Pago, UTC-11":                          {rawSite{zone: "Pacific/Pago_Pago", first: "2026-09-20", last: "2026-10-31", now: at("2026-10-31 12:00")}, "2026-09-30", "2026-10-31", ""},
		"Berlin, clocks go back on the boundary day": {rawSite{zone: "Europe/Berlin", first: "2026-10-15", last: "2026-11-25", now: at("2026-11-25 12:00")}, "2026-10-26", "2026-11-25", ""},
		"New York, clocks go forward":                {rawSite{zone: "America/New_York", created: "2026-01-01", first: "2026-02-28", last: "2026-04-09", now: at("2026-04-09 12:00")}, "2026-03-09", "2026-04-09", ""},
		"91 days at 90 days retention":               {rawSite{first: "2026-07-20", last: "2026-10-31", classes: "90", current: db.Ret90, now: at("2026-10-31 12:00")}, "2026-08-01", "2026-10-31", ""},
		// Longer retention cannot bring back what has expired before.
		"from 30 to 90 days, five days ago": {rawSite{first: "2026-09-10", last: "2026-10-31", classes: "case when ts<'2026-10-26' then 30 else 90 end", current: db.Ret90, now: at("2026-10-31 12:00")}, "2026-09-30", "2026-10-31", ""},
		"longer from noon on":               {rawSite{first: "2026-09-10", last: "2026-10-31", classes: "case when ts<'2026-09-29 12:00Z' then 30 else 90 end", current: db.Ret90, now: at("2026-10-31 12:00")}, "2026-09-30", "2026-10-31", ""},
		"from 7 days to forever":            {rawSite{first: "2026-09-10", last: "2026-10-31", classes: "case when ts<'2026-10-26' then 7 else 0 end", current: -1, now: at("2026-10-31 12:00")}, "2026-10-23", "2026-10-31", ""},
		// Shorter retention: the rows from before the change keep their longer life.
		"from 90 to 30 days, 20 days ago": {rawSite{first: "2026-09-10", last: "2026-10-31", classes: shortened, now: at("2026-10-31 12:00")}, "", "2026-10-31", "2026-09-10"},
		"from 90 to 30 days, 32 days ago": {rawSite{first: "2026-09-10", last: "2026-11-12", classes: shortened, now: at("2026-11-12 12:00")}, "2026-10-12", "2026-11-12", ""},
		"shorter from noon on":            {rawSite{first: "2026-09-10", last: "2026-11-12", classes: "case when ts<'2026-10-11 12:00Z' then 90 else 30 end", now: at("2026-11-12 12:00")}, "2026-10-12", "2026-11-12", ""},
		// Nothing is missing, whatever the site's age and setting.
		"old site, first visit ten days ago": {rawSite{first: "2026-10-21", last: "2026-10-31", now: at("2026-10-31 12:00")}, "", "2026-10-31", "2026-06-01"},
		"forever":                            {rawSite{first: "2026-09-10", last: "2026-10-31", classes: "0", current: -1, now: at("2026-10-31 12:00")}, "", "2026-10-31", "2026-08-15"},
		"a gap where the data expired":       {rawSite{first: "2026-10-05", last: "2026-10-12", now: at("2026-10-31 12:00")}, "", "2026-10-31", "2026-08-15"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			checkRawBoundary(t, setupRawSite(t, tt.site), tt.boundary, tt.early, tt.today)
		})
	}
}

func at(value string) time.Time {
	parsed, err := time.Parse("2006-01-02 15:04", value)
	if err != nil {
		panic(err)
	}
	return parsed
}

// The refusal has to follow the retention job at once, not when a cache expires.
func TestRawStartNoticesDroppedPartitions(t *testing.T) {
	engine := setupRawSite(t, rawSite{first: "2026-09-20", last: "2026-10-31", now: at("2026-10-31 12:00"), skipJobs: true})
	site, _ := engine.registry.Site(1)
	start := func() string {
		t.Helper()
		boundary, err := engine.rawStart(context.Background(), site, dateForTest("2026-01-01"))
		if err != nil {
			t.Fatal(err)
		}
		if boundary.IsZero() {
			return ""
		}
		return boundary.Format(time.DateOnly)
	}
	if got := start(); got != "" {
		t.Fatalf("before the job: available from %q", got)
	}
	if _, err := retention.Run(context.Background(), engine.pool, engine.now()); err != nil {
		t.Fatal(err)
	}
	engine.rawMemo.partitions.expiresAt = time.Time{} // rawPartitionsTTL is over
	if got := start(); got != "2026-09-30" {
		t.Errorf("after the job: available from %q, want 2026-09-30", got)
	}
	// The job drops the events of a day before its sessions and can stop in between.
	if _, err := engine.pool.Exec(context.Background(), `drop table events_r30_20260930`); err != nil {
		t.Fatal(err)
	}
	engine.rawMemo.partitions.expiresAt = time.Time{}
	if got := start(); got != "2026-10-01" {
		t.Errorf("without the events of 30 September: available from %q, want 2026-10-01", got)
	}
}

// A visit that runs past midnight and has expired touches the next day too.
func TestRawStartFollowsVisitsAcrossMidnight(t *testing.T) {
	engine := setupRawSite(t, rawSite{zone: "Pacific/Kiritimati", first: "2026-09-20", last: "2026-10-31", now: at("2026-10-31 12:00"), skipJobs: true})
	ctx := context.Background()
	// Midnight in Kiritimati is 10:00Z. Only one visit of the last lost UTC day is left, 09:50Z to 10:20Z.
	if _, err := engine.pool.Exec(ctx, `delete from sessions_closed where started_at>='2026-09-29' and started_at<'2026-09-30' and started_at<>'2026-09-29 06:00Z'`); err != nil {
		t.Fatal(err)
	}
	if _, err := engine.pool.Exec(ctx, `update sessions_closed set started_at='2026-09-29 09:50Z',duration_ms=1800000 where started_at='2026-09-29 06:00Z'`); err != nil {
		t.Fatal(err)
	}
	if _, err := retention.Run(ctx, engine.pool, engine.now()); err != nil {
		t.Fatal(err)
	}
	site, _ := engine.registry.Site(1)
	boundary, err := engine.rawStart(ctx, site, dateForTest("2026-01-01"))
	if err != nil || boundary.Format(time.DateOnly) != "2026-10-01" {
		t.Errorf("available from %s, %v; want 2026-10-01, the visit reached 30 September", boundary.Format(time.DateOnly), err)
	}
}

// holdPlace takes one of the engine's places until release is called.
func holdPlace(t *testing.T, engine *Engine) (release func()) {
	t.Helper()
	held, free, done := make(chan struct{}), make(chan struct{}), make(chan error, 1)
	go func() {
		done <- engine.read(context.Background(), func(pgx.Tx) error {
			close(held)
			<-free
			return nil
		})
	}()
	select {
	case <-held:
	case err := <-done:
		t.Fatalf("hold a place: %v", err)
	}
	return func() {
		close(free)
		if err := <-done; err != nil {
			t.Error(err)
		}
	}
}

// With a single place, the check may neither keep it from its own report nor
// lose it, whatever the answer is.
func TestRawReportsWorkWithOnePlace(t *testing.T) {
	engine := setupRawSite(t, rawSite{first: "2026-09-25", last: "2026-10-31", now: at("2026-10-31 12:00")})
	engine.SetLimiter(querylimit.NewPlaces(2).Website(0).Within(time.Second)) // waits for a second

	release := holdPlace(t, engine)
	for name, report := range rawReports(engine) {
		if err := report("2026-09-29", "2026-10-31"); !querylimit.IsBusy(err) {
			t.Errorf("%s without a free place: %v, want the busy answer", name, err)
		}
	}
	release()

	for name, report := range rawReports(engine) {
		engine.InvalidateSite(1) // each report checks for itself
		var refused *api.RawRangeError
		if err := report("2026-09-29", "2026-10-31"); !errors.As(err, &refused) || refused.AvailableFrom.Format(time.DateOnly) != "2026-09-30" {
			t.Errorf("%s from the day before: %v, want 2026-09-30 as the first date", name, err)
		}
		engine.InvalidateSite(1)
		if err := report("2026-09-30", "2026-10-31"); err != nil {
			t.Errorf("%s from the first complete day: %v", name, err)
		}
	}
	holdPlace(t, engine)()
}

// Simultaneous first requests share one lookup, and one that gives up does not
// end it for the others.
func TestRawCoverageIsLoadedOnce(t *testing.T) {
	engine := setupRawSite(t, rawSite{first: "2026-09-25", last: "2026-10-31", now: at("2026-10-31 12:00")})
	site, _ := engine.registry.Site(1)
	engine.SetLimiter(querylimit.NewPlaces(2).Website(0))
	release := holdPlace(t, engine)
	impatient, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	results := make(chan error, 8)
	go func() {
		_, err := engine.rawCoverage(impatient, site)
		results <- err
	}()
	time.Sleep(50 * time.Millisecond)
	for range 7 {
		go func() {
			coverage, err := engine.rawCoverage(context.Background(), site)
			if err == nil && coverage.availableFrom.Format(time.DateOnly) != "2026-09-30" {
				err = fmt.Errorf("available from %s", coverage.availableFrom)
			}
			results <- err
		}()
	}
	if err := <-results; !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("impatient request: %v, want its deadline", err)
	}
	waiting := engine.pool.Stat().AcquireCount()
	release()
	for range 7 {
		if err := <-results; err != nil {
			t.Error(err)
		}
	}
	// One lookup: the closed days, the classes, and the visits of two months at most.
	if used := engine.pool.Stat().AcquireCount() - waiting; used > 6 {
		t.Errorf("seven waiting requests used %d connections, want one lookup", used)
	}
}

// A lookup that began before a site changed is of no use to those who ask after
// the change: they get their own, and its answer is the one that is kept.
func TestRawCoverageIsLoadedAgainAfterAChange(t *testing.T) {
	engine := setupRawSite(t, rawSite{first: "2026-09-25", last: "2026-10-31", now: at("2026-10-31 12:00")})
	site, _ := engine.registry.Site(1)
	engine.SetLimiter(querylimit.NewPlaces(2).Website(0))
	exec := func(sql string) {
		t.Helper()
		if _, err := engine.pool.Exec(context.Background(), sql); err != nil {
			t.Fatal(err)
		}
	}
	lookup := func() chan string {
		found := make(chan string, 1)
		go func() {
			coverage, err := engine.rawCoverage(context.Background(), site)
			found <- fmt.Sprint(coverage.availableFrom.Format(time.DateOnly), " ", err)
		}()
		// It has read the closed days when they are cached, and waits for a place.
		for deadline := time.Now().Add(2 * time.Second); time.Now().Before(deadline); time.Sleep(time.Millisecond) {
			engine.closeMemo.metadataMu.RLock()
			_, cached := engine.closeMemo.metadata[site.ID]
			engine.closeMemo.metadataMu.RUnlock()
			if cached {
				break
			}
		}
		return found
	}
	exec(`create table saved as select * from day_close`)
	exec(`delete from day_close`)
	engine.InvalidateSite(site.ID)
	release := holdPlace(t, engine)
	before := lookup()
	exec(`insert into day_close select * from saved`)
	engine.InvalidateSite(site.ID)
	after := lookup()
	release()
	if got := <-before; got != "0001-01-01 <nil>" {
		t.Errorf("lookup before the change: %s, want no first date", got)
	}
	if got := <-after; got != "2026-09-30 <nil>" {
		t.Errorf("lookup after the change: %s, want 2026-09-30", got)
	}
	if got := <-lookup(); got != "2026-09-30 <nil>" {
		t.Errorf("kept answer: %s, want 2026-09-30", got)
	}
}

// The lookups share one place, but may not lock the partitions of all classes and
// months at the same time.
func TestRawLookupsKeepNoLocks(t *testing.T) {
	engine := setupRawSite(t, rawSite{first: "2026-10-25", last: "2026-10-31", now: at("2026-10-31 12:00"),
		classes: "case when ts<'2026-10-28' then 90 else 30 end"})
	partitions, err := engine.currentRawPartitions(context.Background(), engine.rawMemo)
	if err != nil {
		t.Fatal(err)
	}
	err = engine.read(context.Background(), func(tx pgx.Tx) error {
		classes, err := usedClasses(context.Background(), tx, 1)
		if err != nil {
			return err
		}
		if fmt.Sprint(classes) != "[30 90]" {
			t.Errorf("classes = %v, want 30 and 90", classes)
		}
		days := []time.Time{dateForTest("2026-10-28"), dateForTest("2026-10-27")}
		if lost, err := lastLostActivity(context.Background(), tx, 1, days, partitions); err != nil || !lost.IsZero() {
			t.Errorf("lost activity = %v, %v; want none", lost, err)
		}
		var locked int
		err = tx.QueryRow(context.Background(), `select count(*) from pg_locks l join pg_class c on c.oid=l.relation
			where l.pid=pg_backend_pid() and c.relname like 'sessions%'`).Scan(&locked)
		if locked != 0 {
			t.Errorf("%d tables and indexes of the sessions are still locked", locked)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

// The limit counts for the whole lookup, also when it waits for the partitions of
// one class and then of the next.
func TestRawCoverageEndsAtItsLimit(t *testing.T) {
	engine := setupRawSite(t, rawSite{first: "2026-10-25", last: "2026-10-31", now: at("2026-10-31 12:00")})
	site, _ := engine.registry.Site(1)
	before := queryTimeout
	t.Cleanup(func() { queryTimeout = before })
	queryTimeout = 2 * time.Second
	ctx := context.Background()
	lock := func(table string) (release func()) {
		t.Helper()
		tx, err := engine.pool.Begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, `lock table `+table+` in access exclusive mode`); err != nil {
			t.Fatal(err)
		}
		return func() { _ = tx.Rollback(ctx) }
	}
	defer lock("sessions_r30")()
	time.AfterFunc(queryTimeout*6/10, lock("sessions_r7"))
	start := time.Now()
	_, err := engine.rawCoverage(ctx, site)
	if took := time.Since(start); !querylimit.IsTimeout(err) || took < queryTimeout*8/10 || took > queryTimeout*13/10 {
		t.Errorf("the lookup ended after %v with %v, want a timeout at %v", took, err, queryTimeout)
	}
}

func TestRawComparisonBeforeRawDataLeavesTheRangeAnswered(t *testing.T) {
	engine := setupRawSite(t, rawSite{first: "2026-09-20", last: "2026-10-31", now: at("2026-10-31 12:00")})
	previous := api.PreviousPeriod
	compare := func(from string, dimensions ...string) api.QueryResponse {
		t.Helper()
		request := rawQuery(from, "2026-10-30", dimensions...)
		request.Compare = &previous
		response, err := engine.Query(context.Background(), request)
		if err != nil {
			t.Fatalf("%v from %s: %v", dimensions, from, err)
		}
		return response
	}
	for _, dimensions := range [][]string{{"hour"}, {"weekday", "hour_of_day"}} {
		// 16 days: the comparison would start on 2026-09-29.
		response := compare("2026-10-15", dimensions...)
		if response.Totals["visitors"] != 80 {
			t.Errorf("%v: visitors = %v, want 80", dimensions, response.Totals["visitors"])
		}
		if response.Comparison != nil || response.Meta.ComparisonAvailableFrom == nil || response.Meta.ComparisonAvailableFrom.Format(time.DateOnly) != "2026-09-30" {
			t.Errorf("%v: comparison = %+v, available from %v; want none, from 2026-09-30", dimensions, response.Comparison, response.Meta.ComparisonAvailableFrom)
		}
		// 15 days: the comparison starts on 2026-10-01.
		response = compare("2026-10-16", dimensions...)
		if response.Comparison == nil || response.Comparison.Totals["visitors"] != 75 || response.Meta.ComparisonAvailableFrom != nil {
			t.Errorf("%v: comparison = %+v, available from %v; want 75 visitors", dimensions, response.Comparison, response.Meta.ComparisonAvailableFrom)
		}
	}
	// Whole days come from the closed tier, so their comparison is not limited.
	if response := compare("2026-10-11", "time"); response.Comparison == nil || response.Meta.ComparisonAvailableFrom != nil {
		t.Errorf("by day: comparison = %+v", response.Comparison)
	}
}

// After a change from 90 to 30 days, the days before the change are still
// stored under the old class and belong to the reports.
func TestRawReportsCountRowsWrittenBeforeTheRetentionChanged(t *testing.T) {
	engine := setupRawSite(t, rawSite{first: "2026-08-20", last: "2026-10-31", classes: "case when ts<'2026-10-11' then 90 else 30 end", now: at("2026-10-31 12:00")})
	ctx := context.Background()
	from, to := dateForTest("2026-09-01"), dateForTest("2026-10-30") // 60 days
	report, err := engine.RevenueReport(ctx, 1, RevenueReportRequest{From: from, To: to, Dimension: RevenueBySource, Attribution: RevenueAttributionFirstClick, LookbackDays: 1})
	if err != nil {
		t.Fatal(err)
	}
	if report.Orders != 300 || report.Revenue != 3000 || report.Visitors != 300 || len(report.Rows) != 1 || report.Rows[0].Key != "google" || report.Rows[0].Orders != 300 {
		t.Errorf("revenue = %+v, want 300 orders, 3000 USD, 300 visitors, all from google", report)
	}
	customers, err := engine.RevenueCustomers(ctx, 1, from, to, "", 0)
	if err != nil || len(customers) != 1 || customers[0].Orders != 300 {
		t.Errorf("customers = %+v, %v; want one with 300 orders", customers, err)
	}
	events, err := engine.Events(ctx, api.EventExploreRequest{SiteID: 1, From: from, To: to, Limit: 10})
	if err != nil || events.Total != 600 {
		t.Errorf("events = %d, %v; want 600", events.Total, err)
	}
	retained, err := engine.Retention(ctx, api.RetentionRequest{SiteId: 1, DateRange: rawRange("2026-09-01", "2026-10-30"), Interval: api.RetentionDay})
	if err != nil || len(retained.Cohorts) != 60 {
		t.Errorf("retention cohorts = %d, %v; want 60", len(retained.Cohorts), err)
	}
	detail, err := engine.Session(ctx, 1, 1)
	if err != nil || len(detail.Timeline) != 2 {
		t.Errorf("timeline of a visit from August = %+v, %v; want its two events", detail.Timeline, err)
	}
}

func TestRevenueReportNamesTheFirstDayWithVisits(t *testing.T) {
	engine := setupRawSite(t, rawSite{first: "2026-09-20", last: "2026-10-31", now: at("2026-10-31 12:00")})
	run := func(attribution string, from string, lookback int) string {
		t.Helper()
		report, err := engine.RevenueReport(context.Background(), 1, RevenueReportRequest{
			From: dateForTest(from), To: dateForTest("2026-10-30"), Dimension: RevenueBySource, Attribution: attribution, LookbackDays: lookback,
		})
		if err != nil {
			t.Fatal(err)
		}
		if report.VisitsAvailableFrom == nil {
			return ""
		}
		return report.VisitsAvailableFrom.Format(time.DateOnly)
	}
	// The first order is on 2026-10-11 at 00:30.
	if got := run(RevenueAttributionFirstClick, "2026-10-11", 11); got != "" {
		t.Errorf("11 days back to the first complete day: visits from %q, want no note", got)
	}
	if got := run(RevenueAttributionFirstClick, "2026-10-11", 12); got != "2026-09-30" {
		t.Errorf("12 days back: visits from %q, want 2026-09-30", got)
	}
	if got := run(RevenueAttributionEvent, "2026-10-11", 90); got != "" {
		t.Errorf("event attribution: visits from %q, want no note", got)
	}
}

func TestCohortNamesTheFirstDayWithActivity(t *testing.T) {
	engine := setupRawSite(t, rawSite{first: "2026-09-20", last: "2026-10-31", now: at("2026-10-31 12:00")})
	for window, want := range map[int]string{30: "", 31: "", 32: "2026-09-30", 90: "2026-09-30"} {
		cohort := definition("all", window, condActivity("sessions", 1))
		result, err := engine.EvaluateCohort(context.Background(), 1, 0, &cohort, 0, false)
		if err != nil {
			t.Fatal(err)
		}
		got := ""
		if result.DataAvailableFrom != nil {
			got = result.DataAvailableFrom.Format(time.DateOnly)
		}
		if got != want {
			t.Errorf("%d-day window: data from %q, want %q", window, got, want)
		}
	}
}

func TestExpiredSessionTimelineNamesTheFirstDay(t *testing.T) {
	engine := setupRawSite(t, rawSite{first: "2026-09-20", last: "2026-10-31", now: at("2026-10-31 12:00")})
	_, err := engine.Session(context.Background(), 1, 1)
	var refused *api.RawRangeError
	if !errors.As(err, &refused) || !errors.Is(err, api.ErrSessionRawExpired) || refused.AvailableFrom.Format(time.DateOnly) != "2026-09-30" {
		t.Fatalf("error = %v, want an expired timeline available from 2026-09-30", err)
	}
}

// A site that keeps its data forever has every closed day looked at, a month at
// a time. On a server with one place the lookup waits in the queue once, not
// again for each month.
func TestRawCoverageWaitsForOnePlace(t *testing.T) {
	engine := setupRawSite(t, rawSite{first: "2026-08-01", last: "2026-10-31", now: at("2026-10-31 12:00"), classes: "0", current: -1})
	site, _ := engine.registry.Site(1)
	engine.SetLimiter(querylimit.NewPlaces(2).Website(0))
	const readers, each = 16, 50 * time.Millisecond
	stop := make(chan struct{})
	var running sync.WaitGroup
	for range readers {
		running.Go(func() {
			for {
				select {
				case <-stop:
					return
				default:
				}
				if err := engine.read(context.Background(), func(pgx.Tx) error { time.Sleep(each); return nil }); err != nil {
					t.Error(err)
					return
				}
			}
		})
	}
	time.Sleep(5 * each) // all of them wait in the queue
	start := time.Now()
	coverage, err := engine.rawCoverage(context.Background(), site)
	took := time.Since(start)
	close(stop)
	running.Wait()
	if err != nil || !coverage.availableFrom.IsZero() {
		t.Fatalf("coverage = %+v, %v; want nothing missing", coverage, err)
	}
	t.Logf("first lookup with one place and %d readers: %s", readers, took)
	if limit := 2 * readers * each; took > limit {
		t.Errorf("the lookup took %s, want one turn in the queue, less than %s", took, limit)
	}
}
