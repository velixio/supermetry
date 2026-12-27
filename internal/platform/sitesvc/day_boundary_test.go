package sitesvc

import (
	"fmt"
	"testing"
	"time"

	"supermetry/internal/db"
	"supermetry/internal/platform/store"
	"supermetry/internal/session"
	"supermetry/internal/testpg"
)

// Each of the last 14 days has 100 visitors plus the day of the month.
func TestOverviewAroundADayWithoutMidnight(t *testing.T) {
	for _, tt := range []struct{ zone, today string }{
		{"America/Santiago", "2026-09-06"}, {"America/Santiago", "2026-09-08"}, {"America/Santiago", "2026-10-20"}, {"Africa/Cairo", "2026-04-26"}, {"Asia/Tokyo", "2026-10-20"},
	} {
		t.Run(tt.zone+" "+tt.today, func(t *testing.T) {
			pool, _ := testpg.New(t)
			ctx := t.Context()
			if err := db.Migrate(ctx, pool); err != nil {
				t.Fatal(err)
			}
			loc, err := time.LoadLocation(tt.zone)
			if err != nil {
				t.Fatal(err)
			}
			now, _ := time.ParseInLocation("2006-01-02 15:04", tt.today+" 12:00", loc)
			var user, org int64
			var site int32
			for _, q := range []struct {
				sql  string
				args []any
				into any
			}{
				{`insert into users(email,name,password_hash,is_admin) values ('a@example.test','A','x',false) returning id`, nil, &user},
				{`insert into orgs(name,slug) values('A','a') returning id`, nil, &org},
			} {
				if err := pool.QueryRow(ctx, q.sql, q.args...).Scan(q.into); err != nil {
					t.Fatal(err)
				}
			}
			if err := pool.QueryRow(ctx, `insert into sites(org_id,public_id,name,allowed_hosts,timezone,retention_class,created_at) values($1,'dayboundary1','A',array['a.example'],$2,30,$3) returning id`, org, tt.zone, now.AddDate(0, 0, -60)).Scan(&site); err != nil {
				t.Fatal(err)
			}
			if _, err := pool.Exec(ctx, `insert into memberships(org_id,user_id,role,site_ids) values($1,$2,'owner',null)`, org, user); err != nil {
				t.Fatal(err)
			}
			var want string
			var sum, previous int64
			for back := 13; back >= 0; back-- {
				at := now.AddDate(0, 0, -back)
				n := int64(100 + at.Day())
				if _, err := pool.Exec(ctx, `insert into visitors_per_minute(site_id,minute,visitors,pageviews,events) values($1,$2,$3,$3,0)`, site, at, n); err != nil {
					t.Fatal(err)
				}
				insertOverviewVisits(t, pool, site, db.Ret30, at, n)
				if back < 7 {
					want += fmt.Sprintf(" %s:%d", at.Format("01-02"), n)
					sum += n
				} else {
					previous += n
				}
			}
			service := NewOverview(&store.Store{Pool: pool}, session.NewMemory(1, overviewClock{now}))
			service.SetClock(func() time.Time { return now })
			list, _, err := service.List(ctx, user, Overview7Days, "", 1)
			if err != nil {
				t.Fatal(err)
			}
			var got string
			for _, p := range list[0].Sparkline {
				got += fmt.Sprintf(" %s:%d", p.Start.Format("01-02"), p.Visitors)
			}
			if got != want {
				t.Errorf("days:\n got%s\nwant%s", got, want)
			}
			if list[0].Visitors != sum || list[0].PreviousVisitors != previous {
				t.Errorf("visitors %d, want %d; previous %d, want %d", list[0].Visitors, sum, list[0].PreviousVisitors, previous)
			}
		})
	}
}
