package sitesvc

import (
	"testing"
	"time"

	"supermetry/internal/db"
	"supermetry/internal/platform/store"
	"supermetry/internal/session"
	"supermetry/internal/testpg"
)

// Each day has another number of visitors, so that a missing or an extra day shows. The older
// days are closed, the others are not.
func TestOverviewComparesWithTheWholePeriodBefore(t *testing.T) {
	pool, _ := testpg.New(t)
	ctx := t.Context()
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	var user, org int64
	if err := pool.QueryRow(ctx, `insert into users(email,name,password_hash,is_admin) values ('a@example.test','A','x',false) returning id`).Scan(&user); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `insert into orgs(name,slug) values('A','a') returning id`).Scan(&org); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `insert into memberships(org_id,user_id,role) values($1,$2,'owner')`, org, user); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 10, 20, 15, 30, 0, 0, time.UTC)
	if err := db.EnsureClosedPartitions(ctx, pool, now.AddDate(0, 0, -72), now); err != nil {
		t.Fatal(err)
	}
	type want struct{ current, previous int64 }
	wants := map[OverviewPeriod]map[string]want{Overview7Days: {}, Overview30Days: {}}
	for _, zone := range []string{"America/Los_Angeles", "America/Sao_Paulo", "UTC", "Europe/Berlin", "Asia/Tokyo", "Pacific/Auckland"} {
		location, err := time.LoadLocation(zone)
		if err != nil {
			t.Fatal(err)
		}
		var site int32
		if err := pool.QueryRow(ctx, `insert into sites(org_id,public_id,name,allowed_hosts,timezone,retention_class,created_at) values($1,substr(md5($2),1,12),$2,array['a.example'],$2,90,$3) returning id`, org, zone, now.AddDate(-1, 0, 0)).Scan(&site); err != nil {
			t.Fatal(err)
		}
		local := now.In(location)
		for back := range 70 {
			day := time.Date(local.Year(), local.Month(), local.Day()-back, 0, 0, 0, 0, time.UTC)
			visitors := int64(1000 + back*back)
			for period, days := range map[OverviewPeriod]int{Overview7Days: 7, Overview30Days: 30} {
				w := wants[period][zone]
				if back < days {
					w.current += visitors
				} else if back < 2*days {
					w.previous += visitors
				}
				wants[period][zone] = w
			}
			if back < 10 {
				at := time.Date(local.Year(), local.Month(), local.Day()-back, 0, 30, 0, 0, location) // UTC can have another date
				if _, err := pool.Exec(ctx, `insert into visitors_per_minute(site_id,minute,visitors,pageviews,events) values($1,$2,$3,$3,0)`, site, at, visitors); err != nil {
					t.Fatal(err)
				}
				insertOverviewVisits(t, pool, site, db.Ret90, at, visitors)
			} else if _, err := pool.Exec(ctx, `insert into rollup_day(site_id,day,visitors,visits,pageviews,bounces,duration_ms,engagement_ms,scroll_sum,scroll_n) values($1,$2,$3,$3,$3,0,0,0,0,0)`, site, day, visitors); err != nil {
				t.Fatal(err)
			}
		}
	}
	service := NewOverview(&store.Store{Pool: pool}, session.NewMemory(1, overviewClock{now}))
	service.SetClock(func() time.Time { return now })
	for period, zones := range wants {
		list, _, err := service.List(ctx, user, period, "", OverviewMaxLimit)
		if err != nil {
			t.Fatal(err)
		}
		if len(list) != len(zones) {
			t.Fatalf("%d projects, want %d", len(list), len(zones))
		}
		for _, site := range list {
			w := zones[site.Timezone]
			change := float64(w.current-w.previous) / float64(w.previous) * 100
			if site.Visitors != w.current || site.PreviousVisitors != w.previous || site.ChangePercent == nil || *site.ChangePercent != change {
				t.Errorf("%s, %s: %d visitors, %d before; want %d, %d before (%.1f%%)", period, site.Timezone, site.Visitors, site.PreviousVisitors, w.current, w.previous, change)
			}
		}
	}
}
