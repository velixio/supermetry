package alerts

import (
	"context"
	"math"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/closer"
	"supermetry/internal/db"
	"supermetry/internal/dict"
	"supermetry/internal/localday"
	"supermetry/internal/query"
	"supermetry/internal/sites"
	"supermetry/internal/testpg"
)

// dropSite is a website whose visits are stored as its clock advances.
type dropSite struct {
	pool   *pgxpool.Pool
	site   sites.Site
	dict   *dict.Dict
	stored time.Time // visits before this are in the database
	closed time.Time // the next local day to close
	visits int
	every  func(time.Time) time.Duration // the time from one visitor to the next, or 0 for none
}

func newDropSite(t *testing.T, zone string, start time.Time, every func(time.Time) time.Duration) *dropSite {
	t.Helper()
	pool, _ := testpg.New(t)
	ctx := context.Background()
	location := mustLocation(t, zone)
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if err := db.EnsurePartitions(ctx, pool, start.AddDate(0, 0, -2), start.AddDate(0, 0, 20)); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `insert into orgs(id,name,slug) overriding system value values (1,'Org','org')`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `insert into sites(id,org_id,public_id,name,timezone,retention_class,created_at) overriding system value
		values (1,1,'dropsite0001','Drop',$1,0,$2)`, zone, start); err != nil {
		t.Fatal(err)
	}
	dictionary := dict.New(pool)
	if err := dictionary.Load(ctx); err != nil {
		t.Fatal(err)
	}
	return &dropSite{pool: pool, dict: dictionary, stored: start, closed: civilDateIn(start, location), every: every,
		site: sites.Site{ID: 1, PublicID: "dropsite0001", TZ: location, Retention: db.RetForever}}
}

// advance stores the visits until now and closes the days that are over.
func (s *dropSite) advance(t *testing.T, now time.Time) {
	t.Helper()
	ctx := context.Background()
	for s.stored.Before(now) {
		step := s.every(s.stored)
		if step > 0 {
			s.visits++
			if _, err := s.pool.Exec(ctx, `insert into sessions(site_id,retention_class,session_id,visitor_id,start,last,local_day,pageviews,events,engagement_ms,bounce)
				values (1,0,$1,$1,$2,$2,$3,1,0,0,true)`, s.visits, s.stored, civilDateIn(s.stored, s.site.TZ)); err != nil {
				t.Fatal(err)
			}
			if _, err := s.pool.Exec(ctx, `insert into events(site_id,retention_class,local_day,ts,visitor_id,session_id,kind)
				values (1,0,$1,$2,$3,$3,0)`, civilDateIn(s.stored, s.site.TZ), s.stored, s.visits); err != nil {
				t.Fatal(err)
			}
		} else {
			step = 10 * time.Minute
		}
		s.stored = s.stored.Add(step)
	}
	for ; s.closed.Before(civilDateIn(now, s.site.TZ)); s.closed = s.closed.AddDate(0, 0, 1) {
		if _, err := closer.CloseDay(ctx, s.pool, []int32{1}, s.closed); err != nil {
			t.Fatal(err)
		}
	}
}

// fires runs the alert at now, as if it had not fired before.
func (s *dropSite) fires(t *testing.T, now time.Time, threshold float64) bool {
	t.Helper()
	s.advance(t, now)
	registry := staticRegistry{site: s.site}
	source := NewEngineSource(query.NewEngine(s.pool, s.dict, registry), staticGoals{})
	repo := &fakeRepository{alerts: []Alert{{ID: 1, SiteID: 1, Kind: AlertTrafficDrop, Threshold: threshold, ChannelIDs: []int64{1}, Enabled: true}}}
	deliverer := &fakeDeliverer{}
	if err := NewEvaluator(repo, source, registry, &fakeActiveVisitors{}, deliverer, func() time.Time { return now }).Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	return len(deliverer.notifications) > 0
}

func steady(time.Time) time.Duration { return 10 * time.Minute }

// daily has most of its visitors in the daytime, like most websites.
func daily(location *time.Location) func(time.Time) time.Duration {
	return func(at time.Time) time.Duration {
		if hour := at.In(location).Hour(); hour >= 8 && hour < 20 {
			return 6 * time.Minute
		}
		return time.Hour
	}
}

func TestTrafficDropStaysQuietWhileTrafficIsTheSame(t *testing.T) {
	newYork := mustLocation(t, "America/New_York")
	for _, test := range []struct {
		name, zone string
		first      time.Time // the local day the alert is watched
		every      func(time.Time) time.Duration
	}{
		{"steady", "UTC", time.Date(2026, 10, 14, 0, 0, 0, 0, time.UTC), steady},
		{"more by day", "America/New_York", localday.Start(time.Date(2026, 10, 14, 0, 0, 0, 0, time.UTC), newYork), daily(newYork)},
		// The clocks go back on 1 November, between the two periods.
		{"clocks changed", "America/New_York", localday.Start(time.Date(2026, 11, 3, 0, 0, 0, 0, time.UTC), newYork), daily(newYork)},
	} {
		t.Run(test.name, func(t *testing.T) {
			site := newDropSite(t, test.zone, test.first.AddDate(0, 0, -10), test.every)
			for minutes := 5; minutes < 24*60; minutes += 60 {
				now := test.first.Add(time.Duration(minutes) * time.Minute)
				if site.fires(t, now, 90) {
					t.Errorf("fires at %s although the traffic is that of a week earlier", now.In(site.site.TZ).Format("15:04"))
				}
			}
		})
	}
}

// Visitors stop coming at different times of the day. With a threshold of 50 %, and
// as many visitors in every hour, the last 24 hours are below it after 12 hours.
func TestTrafficDropFiresAfterVisitorsStop(t *testing.T) {
	for _, hour := range []int{0, 6, 11, 18, 23} {
		stop := time.Date(2026, 10, 14, hour, 0, 0, 0, time.UTC)
		site := newDropSite(t, "UTC", stop.AddDate(0, 0, -10), func(at time.Time) time.Duration {
			if at.Before(stop) {
				return 10 * time.Minute
			}
			return 0
		})
		fired := -1
		for hours := 1; hours <= 48 && fired < 0; hours++ {
			if site.fires(t, stop.Add(time.Duration(hours)*time.Hour+5*time.Minute), 50) {
				fired = hours
			}
		}
		t.Logf("visitors stop at %02d:00: fires after %d hours", hour, fired)
		if fired != 12 {
			t.Errorf("visitors stop at %02d:00: fires after %d hours, want 12", hour, fired)
		}
	}
}

func TestBeyondChance(t *testing.T) {
	for _, test := range []struct {
		before, now uint64
		want        bool
	}{
		{0, 0, false}, {0, 5, false}, {5, 5, false}, {4, 9, false},
		{4, 1, false}, {12, 0, false}, {13, 0, true},
		{20, 4, false}, {25, 4, true},
		{15, 1, false}, // exactly at the border: 14² = 12.25 × 16
		{100, 25, true}, {100, 79, false}, {1000, 790, true},
		{math.MaxInt32, math.MaxInt32 - 1000, false}, {math.MaxInt32, 0, true},
		{1 << 53, 0, true}, {1 << 53, 1 << 52, true}, {1 << 53, 1<<53 - 1, false}, {0, 1 << 53, false},
	} {
		if got := beyondChance(test.before, test.now); got != test.want {
			t.Errorf("from %d to %d visitors: %t, want %t", test.before, test.now, got, test.want)
		}
	}
}

// The percentage and the size of the drop must both be met, in both comparisons.
func TestTrafficDropNeedsPercentAndSize(t *testing.T) {
	now := time.Date(2026, 10, 14, 12, 0, 0, 0, time.UTC)
	for _, test := range []struct {
		threshold, before, now float64
		want                   bool
	}{
		{25, 13, 0, true}, {25, 12, 0, false},
		{25, 20, 4, false}, {25, 25, 4, true},
		{25, 10000, 2499, true}, {25, 10000, 2500, false},
		{80, 200, 150, false}, {80, 200, 135, true}, {80, 200, 165, false},
		{80, 10000, 7999, true}, {80, 10000, 8000, false},
		{100, 0, 0, false}, {200, 50, 60, false},
	} {
		for _, wholeDay := range []bool{false, true} {
			repo := &fakeRepository{alerts: []Alert{{ID: 1, SiteID: 1, Kind: AlertTrafficDrop, Threshold: test.threshold, ChannelIDs: []int64{1}, Enabled: true}}}
			source := &fakeMetricSource{drop: VisitorDrop{Value: test.now, Baseline: test.before, WholeDay: wholeDay}}
			registry := staticRegistry{site: sites.Site{ID: 1, TZ: time.UTC}}
			if err := NewEvaluator(repo, source, registry, &fakeActiveVisitors{}, &fakeDeliverer{}, func() time.Time { return now }).Run(context.Background()); err != nil {
				t.Fatal(err)
			}
			if got := len(repo.marked) > 0; got != test.want {
				t.Errorf("%v %% of %v, now %v, whole day %t: fires %t, want %t", test.threshold, test.before, test.now, wholeDay, got, test.want)
			}
		}
	}
}

// hourlyUntil has a visitor at the start of each of the first hours of a day, and none
// from stop on.
func hourlyUntil(stop time.Time, hours int) func(time.Time) time.Duration {
	return func(at time.Time) time.Duration {
		if at.Before(stop) && at.Hour() < hours && at.Minute() == 0 {
			return time.Hour
		}
		return 0
	}
}

func TestTrafficDropToZeroOnASmallSite(t *testing.T) {
	stop := time.Date(2026, 10, 14, 0, 0, 0, 0, time.UTC)
	for _, wholeDay := range []bool{false, true} {
		for visitors, want := range map[int]bool{12: false, 13: true} {
			site := newDropSite(t, "UTC", stop.AddDate(0, 0, -10), hourlyUntil(stop, visitors))
			if wholeDay {
				// Imported numbers in between: only complete days can be compared.
				if _, err := site.pool.Exec(context.Background(), `with i as (insert into imports(site_id,source,status,file_name) values (1,'plausible','completed','a.zip') returning id)
					insert into imported_day(site_id,import_id,day,visitors,visits,pageviews,bounces,visit_duration_s) select 1,id,'2026-10-10',500,500,500,0,0 from i`); err != nil {
					t.Fatal(err)
				}
			}
			now := stop.Add(24*time.Hour + 5*time.Minute)
			site.advance(t, now)
			drop, err := NewEngineSource(query.NewEngine(site.pool, site.dict, staticRegistry{site: site.site}), staticGoals{}).VisitorDrop(context.Background(), site.site, now)
			if err != nil {
				t.Fatal(err)
			}
			if drop.Value != 0 || drop.Baseline != float64(visitors) || drop.WholeDay != wholeDay {
				t.Fatalf("VisitorDrop() = %+v, want 0 after %d visitors, whole day %t", drop, visitors, wholeDay)
			}
			if got := site.fires(t, now, 25); got != want {
				t.Errorf("from %d visitors to 0, whole day %t: fires %t, want %t", visitors, wholeDay, got, want)
			}
		}
	}
}

// At 90 % the last 24 hours are low enough after 3 hours without visitors, but only
// after 19 hours is the drop from 24 visitors to 5 more than chance. The hours between
// must not start the pause of the alert.
func TestTrafficDropHeldBackDoesNotStartThePause(t *testing.T) {
	stop := time.Date(2026, 10, 14, 0, 0, 0, 0, time.UTC)
	site := newDropSite(t, "UTC", stop.AddDate(0, 0, -10), hourlyUntil(stop, 24))
	registry := staticRegistry{site: site.site}
	source := NewEngineSource(query.NewEngine(site.pool, site.dict, registry), staticGoals{})
	repo := &fakeRepository{alerts: []Alert{{ID: 1, SiteID: 1, Kind: AlertTrafficDrop, Threshold: 90, ChannelIDs: []int64{1}, Enabled: true}}}
	deliverer := &fakeDeliverer{}
	now := stop
	evaluator := NewEvaluator(repo, source, registry, &fakeActiveVisitors{}, deliverer, func() time.Time { return now })
	for hour := 1; hour <= 19; hour++ {
		// The visitor of 00:00 leaves the last 24 hours at 00:05 of the next day.
		now = stop.Add(time.Duration(hour-1)*time.Hour + 5*time.Minute)
		site.advance(t, now)
		if err := evaluator.Run(context.Background()); err != nil {
			t.Fatal(err)
		}
		if fired := len(deliverer.notifications) > 0; fired != (hour == 19) {
			t.Fatalf("hour %d without visitors: fired %t; last fired at %v", hour, fired, repo.alerts[0].LastFiredAt)
		}
		if hour < 19 && (repo.alerts[0].LastFiredAt != nil || repo.alerts[0].DeliveryState != nil) {
			t.Fatalf("hour %d: a drop that was held back is stored as fired", hour)
		}
	}
}
