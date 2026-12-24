package closer_test

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/closer"
	"supermetry/internal/db"
	"supermetry/internal/testpg"
)

func pageReportsPool(t *testing.T, day time.Time) *pgxpool.Pool {
	t.Helper()
	pool, _ := testpg.New(t)
	ctx := context.Background()
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if err := db.EnsurePartitions(ctx, pool, day, day.AddDate(0, 0, 2)); err != nil {
		t.Fatal(err)
	}
	return pool
}

func TestCloseDayGivesReportsToTheirPage(t *testing.T) {
	ctx, day := context.Background(), utc(2026, 11, 7, 0, 0)
	pool := pageReportsPool(t, day)
	if _, err := pool.Exec(ctx, `
insert into sessions (site_id,retention_class,session_id,visitor_id,start,last,local_day,entry_path,exit_path,pageviews,events,bounce)
values (1,30,107,1007,'2026-11-07 12:00Z','2026-11-07 12:09Z','2026-11-07',1,2,4,1,false);
insert into events (site_id,retention_class,local_day,ts,visitor_id,session_id,kind,name_id,path_id,engagement_ms,scroll_pct)
select 1,30,'2026-11-07',at::timestamptz,1007,107,kind,name,path,ms,scroll from (values
 ('2026-11-07 12:00Z',2,0,1,1,1),     -- before the first page: belongs to none
 ('2026-11-07 12:01Z',0,0,1,0,0),
 ('2026-11-07 12:01Z',2,0,1,10,20),   -- same moment as its page
 ('2026-11-07 12:02Z',2,0,1,30,10),
 ('2026-11-07 12:03Z',1,5,1,0,0),
 ('2026-11-07 12:04Z',2,0,1,100,5),   -- after a custom event: still the page before it
 ('2026-11-07 12:05Z',0,0,2,0,0),     -- a page without a report
 ('2026-11-07 12:06Z',0,0,1,0,0),     -- two pages at one moment: the later one in order
 ('2026-11-07 12:06Z',0,0,3,0,0),
 ('2026-11-07 12:07Z',2,0,3,7,90)
) v(at,kind,name,path,ms,scroll)`); err != nil {
		t.Fatal(err)
	}
	if _, err := closer.CloseDay(ctx, pool, []int32{1}, day); err != nil {
		t.Fatal(err)
	}
	var pages, times, scroll []int32
	if err := pool.QueryRow(ctx, `
select array_agg(code >> 2 order by at, code desc), array_agg(ms order by at, code desc), array_agg(pct::int order by at, code desc)
from sessions_closed, unnest(seq,seq_engage,seq_scroll,seq_at) entry(code,ms,pct,at)
where session_id=107 and code > 0`).Scan(&pages, &times, &scroll); err != nil {
		t.Fatal(err)
	}
	if want := []int32{1, 2, 3, 1}; !slices.Equal(pages, want) {
		t.Errorf("pages %v, want %v", pages, want)
	}
	if want := []int32{140, 0, 7, 0}; !slices.Equal(times, want) {
		t.Errorf("times %v, want %v", times, want)
	}
	if want := []int32{20, 0, 90, 0}; !slices.Equal(scroll, want) {
		t.Errorf("scroll %v, want %v", scroll, want)
	}
}

// The work grows with the number of events of a visit, not with its square:
// with a join of pages and reports, this visit took about a minute.
func TestCloseDayWithAVeryLongVisit(t *testing.T) {
	ctx, day := context.Background(), utc(2026, 11, 7, 0, 0)
	pool := pageReportsPool(t, day)
	if _, err := pool.Exec(ctx, `
insert into sessions (site_id,retention_class,session_id,visitor_id,start,last,local_day,entry_path,exit_path,pageviews,events,bounce)
values (1,30,107,1007,'2026-11-07 12:00Z','2026-11-07 12:09Z','2026-11-07',1,1,40000,0,false);
insert into events (site_id,retention_class,local_day,ts,visitor_id,session_id,kind,path_id,engagement_ms)
select 1,30,'2026-11-07',timestamptz '2026-11-07 12:00Z'+n*interval '1 ms',1007,107,2*(n%2),1,100*(n%2)
from generate_series(0,79999) n`); err != nil {
		t.Fatal(err)
	}
	limited, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	if _, err := closer.CloseDay(limited, pool, []int32{1}, day); err != nil {
		t.Fatal(err)
	}
	var pages, sum int
	if err := pool.QueryRow(ctx, `select cardinality(seq), (select sum(ms) from unnest(seq_engage) ms) from sessions_closed where session_id=107`).Scan(&pages, &sum); err != nil {
		t.Fatal(err)
	}
	if pages != 40_000 || sum != 4_000_000 {
		t.Errorf("%d pages with %d ms, want 40000 with 4000000", pages, sum)
	}
}
