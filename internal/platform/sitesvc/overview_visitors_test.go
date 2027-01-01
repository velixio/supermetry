package sitesvc

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"supermetry/internal/closer"
	"supermetry/internal/db"
	"supermetry/internal/minutes"
	"supermetry/internal/platform/store"
	"supermetry/internal/testpg"
)

type overviewReads struct {
	pgx.Tx
	queries []string
	ids     []int32
}

func (r *overviewReads) Read(ctx context.Context, fn func(pgx.Tx) error) error { return fn(r) }

type emptyOverviewRows struct{ pgx.Rows }

func (emptyOverviewRows) Next() bool { return false }
func (emptyOverviewRows) Close()     {}
func (emptyOverviewRows) Err() error { return nil }

func (r *overviewReads) Query(ctx context.Context, sql string, args ...any) (pgx.Rows, error) {
	if len(r.queries) == 0 {
		r.ids = args[0].([]int32)
	}
	r.queries = append(r.queries, strings.ToLower(sql))
	return emptyOverviewRows{}, nil
}

func TestOverviewBatchesVisitorIdentities(t *testing.T) {
	sites := make([]OverviewSite, 100)
	for i := range sites {
		sites[i] = OverviewSite{ID: int32(i + 1), Timezone: "UTC"}
	}
	service := NewOverview(&store.Store{}, nil)
	for _, period := range []OverviewPeriod{Overview24Hours, Overview7Days, Overview30Days} {
		reads := new(overviewReads)
		service.SetReader(reads)
		if _, err := service.figures(t.Context(), sites, period, time.Now()); err != nil {
			t.Fatal(err)
		}
		if len(reads.queries) != 3 {
			t.Fatalf("%s: want one query each for visitors, stored data and sources, got %d", period, len(reads.queries))
		}
		seen := make(map[int32]bool)
		for _, id := range reads.ids {
			seen[id] = true
		}
		for _, site := range sites {
			if !seen[site.ID] {
				t.Errorf("%s: visitor query omitted project %d", period, site.ID)
			}
		}
		sql := reads.queries[0]
		for _, part := range []string{"sessions", "visitor_id", "local_day", "start >=", "start <"} {
			if !strings.Contains(sql, part) {
				t.Errorf("%s: visitor query lacks %q: %s", period, part, sql)
				break
			}
		}
	}
}

func TestOverviewVisitorBeforeAndAfterClose(t *testing.T) {
	pool, _ := testpg.New(t)
	ctx := t.Context()
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	day := time.Date(2026, 10, 12, 0, 0, 0, 0, time.UTC)
	now := day.Add(13 * time.Hour)
	if err := db.EnsurePartitions(ctx, pool, day.AddDate(0, 0, -2), day.AddDate(0, 0, 1)); err != nil {
		t.Fatal(err)
	}
	var site int32
	if err := pool.QueryRow(ctx, `with org as (insert into orgs(name,slug) values('A','a') returning id)
insert into sites(org_id,public_id,name,allowed_hosts,timezone,retention_class,created_at)
select id,'overview0010','A',array['a.example'],'UTC',30,$1 from org returning id`, day.AddDate(0, 0, -3)).Scan(&site); err != nil {
		t.Fatal(err)
	}
	for _, at := range []time.Time{day.Add(10 * time.Hour), day.Add(11 * time.Hour), day.Add(-15 * time.Hour), day.Add(-14 * time.Hour), day.Add(-10 * time.Hour)} {
		if _, err := pool.Exec(ctx, `insert into sessions(site_id,retention_class,session_id,visitor_id,start,last,local_day,pageviews)
values($1,30,$2,7,$3,$3::timestamptz + interval '9 minutes',$4,10)`, site, at.Unix(), at, at); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `insert into events(site_id,retention_class,session_id,visitor_id,ts,local_day,kind,path_id)
select $1,30,$2,7,$3::timestamptz + n * interval '1 minute',$4,0,1 from generate_series(0,9) n`, site, at.Unix(), at, at); err != nil {
			t.Fatal(err)
		}
	}
	if err := minutes.NewStore(pool).Recompute(ctx, day.AddDate(0, 0, -1), now); err != nil {
		t.Fatal(err)
	}
	sites := []OverviewSite{{ID: site, Timezone: "UTC"}}
	check := func(period OverviewPeriod, visitors, previous int64) {
		t.Helper()
		service := NewOverview(&store.Store{Pool: pool}, nil)
		values, err := service.figures(ctx, sites, period, now)
		if err != nil {
			t.Fatal(err)
		}
		got := values[site]
		// The window starts at 14:00 yesterday. A return at exactly 14:00
		// counts again, as does the first visit at 10:00 today.
		if period == Overview24Hours && (got.points[0].Visitors != 1 || got.points[20].Visitors != 1) {
			t.Errorf("hourly visitors: %+v", got.points)
		}
		var sum int64
		for _, point := range got.points {
			sum += point.Visitors
		}
		if got.visitors != visitors || got.previous != previous || sum != visitors {
			t.Errorf("%s: totals %d/%d, sparkline sum %d, want %d/%d", period, got.visitors, got.previous, sum, visitors, previous)
		}
	}
	check(Overview24Hours, 2, 1)
	check(Overview7Days, 2, 0)
	check(Overview30Days, 2, 0)
	if _, err := closer.CloseDay(ctx, pool, []int32{site}, day.AddDate(0, 0, -1)); err != nil {
		t.Fatal(err)
	}
	check(Overview24Hours, 2, 1)
	check(Overview7Days, 2, 0)
	check(Overview30Days, 2, 0)
	if _, err := pool.Exec(ctx, `update day_close set detail_removed_at=now() where site_id=$1`, site); err != nil {
		t.Fatal(err)
	}
	check(Overview7Days, 2, 0)
	service := NewOverview(&store.Store{Pool: pool}, nil)
	figures, err := service.figures(ctx, sites, Overview24Hours, now)
	if err != nil {
		t.Fatal(err)
	}
	if got := figures[site]; got.visitors != 1 || got.previous != 0 {
		t.Errorf("counted visits pending removal: %d/%d", got.visitors, got.previous)
	}
}
