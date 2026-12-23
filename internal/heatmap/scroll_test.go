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

// joinedScrollSQL joins each pageview with the reports up to the next one. It
// says what scrollSQL has to return.
const joinedScrollSQL = `
with closed_samples as (
  select sequence.scroll_pct
  from sessions_closed s
  cross join lateral unnest(s.seq,s.seq_scroll) as sequence(code,scroll_pct)
  where s.site_id=$1 and s.day between $5 and $6 and s.device=$8
    and sequence.code > 0 and sequence.code >> 2 = $7
), hot_pageviews as (
  select e.site_id,e.session_id,e.local_day,e.ts,e.path_id,e.device,
         lead(e.ts) over (partition by e.site_id,e.session_id order by e.ts,e.path_id) as next_ts
  from events e
  where e.site_id=$1 and e.retention_class=$2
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
   and engagement.retention_class=$2 and engagement.kind=2
   and engagement.ts >= pageview.ts
   and (pageview.next_ts is null or engagement.ts < pageview.next_ts)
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
				req := normalizedRequest{siteID: 1, retentionClass: 30, device: device,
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
