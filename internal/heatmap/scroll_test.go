package heatmap

import (
	"context"
	"reflect"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"supermetry/internal/api"
	"supermetry/internal/db"
	"supermetry/internal/testpg"
)

// joinedScrollSQL independently matches reports by the interval between views
// of a path, or between any two views for a report without a view of its path.
const joinedScrollSQL = `
with closed_samples as (
  select sequence.scroll_pct
  from sessions_closed s
  cross join lateral unnest(s.seq,s.seq_scroll) as sequence(code,scroll_pct)
  where s.site_id=$1 and s.day between $5 and $6 and s.device=$8
    and sequence.code > 0 and sequence.code >> 2 = $7
), hot_pageviews as (
  select e.site_id,e.session_id,e.local_day,e.ts,e.path_id,e.device,
         lead(e.ts) over (partition by e.site_id,e.session_id order by e.ts,e.path_id) as next_ts,
         lead(e.ts) over (partition by e.site_id,e.session_id,e.path_id order by e.ts) as next_path_ts
  from events e
  where e.site_id=$1 and e.retention_class=any($2)
    and e.ts >= $3 and e.ts < $4 and e.local_day between $5 and $6 and e.kind=0
    and not exists (
      select 1 from day_close closed
      where closed.site_id=e.site_id and closed.day=e.local_day and closed.status='done'
    )
), hot_samples as (
  select coalesce(max(engagement.scroll_pct),0)::smallint as scroll_pct
  from hot_pageviews pageview
  left join events engagement
    on engagement.site_id=pageview.site_id and engagement.session_id=pageview.session_id
   and engagement.retention_class=any($2) and engagement.kind=2
   and engagement.ts >= pageview.ts
   and ((not exists (select 1 from hot_pageviews v where v.site_id=engagement.site_id and v.session_id=engagement.session_id
                       and v.path_id=engagement.path_id and v.ts <= engagement.ts)
         and (pageview.next_ts is null or engagement.ts < pageview.next_ts))
     or (engagement.path_id=pageview.path_id and (pageview.next_path_ts is null or engagement.ts < pageview.next_path_ts)))
  where pageview.path_id=$7 and pageview.device=$8
  group by pageview.site_id,pageview.session_id,pageview.ts
), sampled as (
  select scroll_pct from closed_samples
  union all
  select scroll_pct from hot_samples
), totals as (
  select count(*)::bigint as pageviews from sampled
)
select band::integer,
       case when totals.pageviews=0 then 0::float8
            else count(*) filter (where sampled.scroll_pct >= band)::float8 / totals.pageviews end,
       totals.pageviews
from generate_series(10,100,10) band
cross join totals
left join sampled on true
group by band,totals.pageviews
order by band`

func TestScrollBandsMatchTheJoin(t *testing.T) {
	pool, _ := testpg.New(t)
	ctx := context.Background()
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	from := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
	if err := db.EnsurePartitions(ctx, pool, from, from.AddDate(0, 0, 9)); err != nil {
		t.Fatal(err)
	}
	// Few different seconds per visit, so many pageviews and reports share one, and
	// repeated rows. Visits last up to two days, some have only pageviews and some
	// only reports. One day in the middle is closed.
	if _, err := pool.Exec(ctx, `select setseed(0.42)`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `
insert into day_close(site_id,day,status) values (1,'2026-10-04','done'),(1,'2026-10-05','pending');
insert into sessions_closed
  (site_id,day,visitor_id,session_id,pageviews,custom,duration_ms,engagement_ms,vd_n,flags,seq,seq_engage,seq_scroll)
values (1,'2026-10-04',1,1,2,0,1000,500,1,0,array[4,8],array[500,0],array[35,90]::smallint[]);
with rows as materialized (
  select 1+(random()<0.1)::int as site_id, case when random()<0.05 then 7 else 30 end as retention_class,
         session_id, '2026-10-02'::timestamptz + (session_id % 5) * interval '1 day'
           + floor(random()*12) * case session_id % 3 when 0 then interval '1 second' else interval '4 hours' end as ts,
         case session_id % 7 when 0 then 0 when 1 then 2 else (random()<0.6)::int*2 end as kind,
         1+floor(random()*3)::int as path_id, floor(random()*11)::int*10 as scroll_pct
  from generate_series(1,400) session_id, generate_series(1,25)
)
insert into events(site_id,retention_class,local_day,ts,visitor_id,session_id,kind,path_id,device,scroll_pct)
select site_id,retention_class,(ts at time zone 'UTC')::date,ts,session_id,session_id,kind,path_id,(session_id+path_id)%3,
       case when kind=2 then scroll_pct else 0 end
from rows, generate_series(1,1+(scroll_pct=50)::int);
analyze events`); err != nil {
		t.Fatal(err)
	}

	sampled := map[bool]int{}
	for _, days := range [][2]int{{0, 8}, {0, 1}, {1, 2}, {2, 4}, {3, 3}, {4, 4}, {5, 8}} {
		for path := int32(1); path <= 4; path++ {
			for device := int16(0); device < 3; device++ {
				req := normalizedRequest{siteID: 1, classes: []int16{30}, device: device,
					from: from.AddDate(0, 0, days[0]), to: from.AddDate(0, 0, days[1]),
					fromTimestamp: from.AddDate(0, 0, days[0]), toTimestamp: from.AddDate(0, 0, days[1]+1)}
				var got, want api.HeatmapResponse
				if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
					if err := queryScroll(ctx, tx, req, path, &got); err != nil {
						return err
					}
					return scanScroll(ctx, tx, joinedScrollSQL, req, path, &want)
				}); err != nil {
					t.Fatal(err)
				}
				if !reflect.DeepEqual(got, want) {
					t.Errorf("days %d to %d, path %d, device %d: got %+v, want %+v", days[0]+1, days[1]+1, path, device, got, want)
				}
				sampled[got.Totals.PageviewsSampled > 0]++
			}
		}
	}
	if sampled[true] < 40 || sampled[false] < 20 {
		t.Errorf("requests with and without pageviews: %v, want many of each", sampled)
	}
}

func TestScrollReportsCountForThePageOfTheirVisit(t *testing.T) {
	const page, other = 5, 6
	type row struct {
		site, visit int
		at          string
		path        int // 0 for a report without a path
		scroll      int
	}
	for name, tc := range map[string]struct {
		rows []row
		want []int // the depths that are counted for page
	}{
		"a visit without the page": {
			rows: []row{{1, 1, "10:00", page, 0}, {1, 1, "10:01", 0, 30}, {1, 2, "10:00", other, 0}, {1, 2, "10:01", 0, 90}},
			want: []int{30},
		},
		"only visits without the page": {
			rows: []row{{1, 2, "10:00", other, 0}, {1, 2, "10:01", 0, 90}},
		},
		"another project has the same visit number": {
			rows: []row{{1, 1, "10:00", page, 0}, {1, 1, "10:01", 0, 30}, {2, 1, "10:00", page, 0}, {2, 1, "10:00:30", other, 0}, {2, 1, "10:01", 0, 90}},
			want: []int{30},
		},
		"another page before and after": {
			rows: []row{{1, 1, "09:58", other, 0}, {1, 1, "09:59", 0, 100}, {1, 1, "10:00", page, 0}, {1, 1, "10:01", 0, 30}, {1, 1, "10:02", other, 0}, {1, 1, "10:03", 0, 90}},
			want: []int{30},
		},
		"navigation at the time of the previous page's report": {
			rows: []row{{1, 1, "10:00", page, 0}, {1, 1, "10:01", page, 90}, {1, 1, "10:01", other, 0}, {1, 1, "10:01", other, 20}},
			want: []int{90},
		},
		"a report for an address without a pageview": {
			rows: []row{{1, 1, "09:59", other, 0}, {1, 1, "10:00", page, 0}, {1, 1, "10:01", 7, 60}},
			want: []int{60},
		},
		"a report at the time of its pageview": {
			rows: []row{{1, 1, "10:00", page, 0}, {1, 1, "10:00", 0, 40}},
			want: []int{40},
		},
		"another page at the same time": {
			rows: []row{{1, 1, "10:00", page, 0}, {1, 1, "10:00", other, 0}, {1, 1, "10:01", 0, 90}},
			want: []int{0},
		},
		"the page again": {
			rows: []row{{1, 1, "10:00", page, 0}, {1, 1, "10:01", 0, 30}, {1, 1, "10:02", other, 0}, {1, 1, "10:03", 0, 90}, {1, 1, "10:04", page, 0}, {1, 1, "10:05", 0, 60}},
			want: []int{30, 60},
		},
		"over midnight": {
			rows: []row{{1, 1, "23:59", page, 0}, {1, 1, "24:01", 0, 70}, {1, 2, "23:59", other, 0}, {1, 2, "24:01", page, 0}, {1, 2, "24:02", 0, 20}},
			want: []int{70, 20},
		},
	} {
		t.Run(name, func(t *testing.T) {
			pool, _ := testpg.New(t)
			ctx := context.Background()
			if err := db.Migrate(ctx, pool); err != nil {
				t.Fatal(err)
			}
			day := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
			if err := db.EnsurePartitions(ctx, pool, day, day.AddDate(0, 0, 2)); err != nil {
				t.Fatal(err)
			}
			for _, r := range tc.rows {
				kind := 0
				if r.path == 0 || r.scroll > 0 {
					kind = 2
				}
				if _, err := pool.Exec(ctx, `
insert into events(site_id,retention_class,local_day,ts,visitor_id,session_id,kind,path_id,scroll_pct)
select $1,30,(ts at time zone 'UTC')::date,ts,$2,$2,$4,$5,$6 from (select '2026-10-01Z'::timestamptz+$3::text::interval as ts) at`,
					r.site, r.visit, r.at, kind, r.path, r.scroll); err != nil {
					t.Fatal(err)
				}
			}
			req := normalizedRequest{siteID: 1, classes: []int16{30}, from: day, to: day.AddDate(0, 0, 1), fromTimestamp: day, toTimestamp: day.AddDate(0, 0, 2)}
			for statement, query := range map[string]string{"scrollSQL": scrollSQL, "joinedScrollSQL": joinedScrollSQL} {
				var got api.HeatmapResponse
				if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
					return scanScroll(ctx, tx, query, req, page, &got)
				}); err != nil {
					t.Fatal(err)
				}
				if got.Totals.PageviewsSampled != int64(len(tc.want)) {
					t.Errorf("%s: %d pageviews, want %d", statement, got.Totals.PageviewsSampled, len(tc.want))
				}
				for _, band := range got.ScrollBands {
					var want float64
					for _, depth := range tc.want {
						if depth >= int(band.Band) {
							want += 1 / float64(len(tc.want))
						}
					}
					if band.Share != want {
						t.Errorf("%s: band %d has %v, want %v", statement, band.Band, band.Share, want)
					}
				}
			}
		})
	}
}

func TestScrollIgnoresMarkedReportsAcrossMidnight(t *testing.T) {
	pool, _ := testpg.New(t)
	ctx := t.Context()
	day := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if err := db.EnsurePartitions(ctx, pool, day, day.AddDate(0, 0, 2)); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `insert into events(site_id,retention_class,local_day,ts,visitor_id,session_id,kind,path_id,scroll_pct) values
	(1,30,'2026-10-01','2026-10-01 23:59+00',1,1,0,5,0),
	(1,30,'2026-10-02','2026-10-02 00:01+00',1,1,2,5,90);
	insert into day_close(site_id,day,status,version,detail_removed_at) values (1,'2026-10-02','done',1,now())`); err != nil {
		t.Fatal(err)
	}
	req := normalizedRequest{siteID: 1, classes: []int16{30}, from: day, to: day, fromTimestamp: day, toTimestamp: day.AddDate(0, 0, 1)}
	var got api.HeatmapResponse
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error { return queryScroll(ctx, tx, req, 5, &got) }); err != nil || got.Totals.PageviewsSampled != 1 {
		t.Fatalf("scroll %+v, %v", got, err)
	}
	for _, band := range got.ScrollBands {
		if band.Share != 0 {
			t.Errorf("band %+v", band)
		}
	}
}
