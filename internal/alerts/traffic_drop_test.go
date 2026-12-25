package alerts

import (
	"context"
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
