package closer_test

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/closer"
	"supermetry/internal/db"
	"supermetry/internal/retention"
	"supermetry/internal/sites"
	"supermetry/internal/testpg"
)

type registry struct {
	sites []sites.Site
}

func (r registry) ByPublicID(id string) (sites.Site, bool) {
	for _, site := range r.sites {
		if site.PublicID == id {
			return site, true
		}
	}
	return sites.Site{}, false
}

func (r registry) Site(id int32) (sites.Site, bool) {
	for _, site := range r.sites {
		if site.ID == id {
			return site, true
		}
	}
	return sites.Site{}, false
}

func (r registry) All() []sites.Site { return append([]sites.Site(nil), r.sites...) }

func TestDueRespectsLocalMidnightPlus45m(t *testing.T) {
	reg := registry{sites: []sites.Site{
		{ID: 1, TZ: mustLocation(t, "Asia/Kathmandu")},
		{ID: 2, TZ: mustLocation(t, "America/New_York")},
		{ID: 3, TZ: time.UTC},
		{ID: 4, TZ: mustLocation(t, "Asia/Kolkata")},
	}}
	never := func(int32, time.Time) bool { return false }

	tests := []struct {
		name string
		now  time.Time
		site int32
		day  string
		want bool
	}{
		{name: "Kathmandu before quarter-hour boundary", now: utc(2026, 10, 7, 18, 59), site: 1, day: "2026-10-07", want: false},
		{name: "Kathmandu after quarter-hour boundary", now: utc(2026, 10, 7, 19, 1), site: 1, day: "2026-10-07", want: true},
		{name: "Kolkata before half-hour boundary", now: utc(2026, 10, 7, 19, 14), site: 4, day: "2026-10-07", want: false},
		{name: "Kolkata after half-hour boundary", now: utc(2026, 10, 7, 19, 16), site: 4, day: "2026-10-07", want: true},
		{name: "New York spring forward before boundary", now: utc(2026, 3, 9, 4, 44), site: 2, day: "2026-03-08", want: false},
		{name: "New York spring forward after boundary", now: utc(2026, 3, 9, 4, 46), site: 2, day: "2026-03-08", want: true},
		{name: "New York fall back before boundary", now: utc(2026, 11, 2, 5, 44), site: 2, day: "2026-11-01", want: false},
		{name: "New York fall back after boundary", now: utc(2026, 11, 2, 5, 46), site: 2, day: "2026-11-01", want: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := has(closer.Due(tt.now, reg, never), tt.site, tt.day)
			if got != tt.want {
				t.Fatalf("due=%v, want %v", got, tt.want)
			}
		})
	}

	closed := func(site int32, day time.Time) bool {
		return site == 3 && day.Format(time.DateOnly) == "2026-10-07"
	}
	if due := closer.Due(utc(2026, 10, 8, 0, 46), reg, closed); has(due, 3, "2026-10-07") {
		t.Fatal("closed day returned as due")
	}
}

func TestDueReturnsEveryMissingRetainedDayAfterOutage(t *testing.T) {
	reg := registry{sites: []sites.Site{{ID: 1, TZ: time.UTC, Retention: db.Ret30}}}
	created := func(int32) time.Time { return utc(2026, 10, 1, 0, 0) }
	closed := func(_ int32, day time.Time) bool {
		return day.Before(utc(2026, 10, 7, 0, 0))
	}

	due := closer.Due(utc(2026, 10, 10, 0, 46), reg, closed, created)
	for _, value := range []string{"2026-10-07", "2026-10-08", "2026-10-09"} {
		if !has(due, 1, value) {
			t.Errorf("missing catch-up day %s in due=%v", value, due)
		}
	}
	if len(due) != 3 {
		t.Fatalf("due has %d days, want exactly 3: %v", len(due), due)
	}
}

func TestCloseDayMatchesTruthAndIsIdempotent(t *testing.T) {
	pool, _ := testpg.New(t)
	ctx := context.Background()
	loadFixture(t, pool)
	if _, err := pool.Exec(ctx, `
insert into orgs(id,name,slug) overriding system value values (1,'Closer','closer');
insert into sites(id,org_id,public_id,name,timezone,retention_class) overriding system value
values (1,1,'closersite01','Closer','UTC',30);
insert into profiles(id,site_id,external_id,first_seen_at,last_seen_at) overriding system value
values (1,1,'customer-10','2026-10-07 10:00Z','2026-10-07 10:02Z');
update events set profile_id=1 where site_id=1 and session_id=10`); err != nil {
		t.Fatal(err)
	}

	for _, day := range fixtureDays() {
		stats, err := closer.CloseDay(ctx, pool, []int32{1}, day)
		if err != nil {
			t.Fatal(err)
		}
		if day.Equal(fixtureDays()[1]) && (stats.Sessions != 3 || stats.Custom != 1 || stats.Duration <= 0) {
			t.Fatalf("stats=%+v", stats)
		}
	}

	var visitors, visits, pageviews, bounces int
	var duration, engagement, scrollSum, scrollN int64
	if err := pool.QueryRow(ctx, `
		select visitors, visits, pageviews, bounces, duration_ms, engagement_ms, scroll_sum, scroll_n
		from rollup_day where site_id = 1 and day = '2026-10-07'`).Scan(
		&visitors, &visits, &pageviews, &bounces, &duration, &engagement, &scrollSum, &scrollN,
	); err != nil {
		t.Fatal(err)
	}
	if got, want := []any{visitors, visits, pageviews, bounces, duration, engagement, scrollSum, scrollN}, []any{2, 3, 3, 1, int64(100_000), int64(5_000), int64(105), int64(2)}; !reflect.DeepEqual(got, want) {
		t.Fatalf("rollup totals=%v, want %v", got, want)
	}

	var seq, seqEngage []int32
	var seqScroll []int16
	var seqAt []time.Time
	var utmContent, utmTerm int32
	if err := pool.QueryRow(ctx, `
		select seq, seq_engage, seq_scroll, seq_at, utm_content_id, utm_term_id from sessions_closed
		where site_id = 1 and day = '2026-10-07' and session_id = 10`).Scan(
		&seq, &seqEngage, &seqScroll, &seqAt, &utmContent, &utmTerm,
	); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(seq, []int32{7, 11}) || !reflect.DeepEqual(seqEngage, []int32{1_000, 4_000}) || !reflect.DeepEqual(seqScroll, []int16{25, 80}) {
		t.Fatalf("seq=%v engage=%v scroll=%v", seq, seqEngage, seqScroll)
	}
	if len(seqAt) != 2 || !seqAt[0].Equal(utc(2026, 10, 7, 10, 0)) || !seqAt[1].Equal(utc(2026, 10, 7, 10, 0).Add(30*time.Second)) {
		t.Fatalf("seq_at=%v, want page timestamps", seqAt)
	}
	if utmContent != 41 || utmTerm != 42 {
		t.Fatalf("utm_content_id=%d utm_term_id=%d", utmContent, utmTerm)
	}
	var startedAt time.Time
	var profileID *int64
	if err := pool.QueryRow(ctx, `
		select started_at, profile_id from sessions_closed
		where site_id = 1 and day = '2026-10-07' and session_id = 10`).Scan(&startedAt, &profileID); err != nil {
		t.Fatal(err)
	}
	if want := utc(2026, 10, 7, 10, 0); !startedAt.Equal(want) || profileID == nil || *profileID != 1 {
		t.Fatalf("closed identity metadata=%s/%v, want %s/1", startedAt, profileID, want)
	}
	var customSessionID *int64
	if err := pool.QueryRow(ctx, `
		select utm_content_id, utm_term_id, session_id from custom_closed
		where site_id = 1 and day = '2026-10-07' and name_id = 100`).Scan(&utmContent, &utmTerm, &customSessionID); err != nil {
		t.Fatal(err)
	}
	if utmContent != 51 || utmTerm != 52 || customSessionID == nil || *customSessionID != 11 {
		t.Fatalf("custom utm_content_id=%d utm_term_id=%d session_id=%v", utmContent, utmTerm, customSessionID)
	}
	var revenueMicros int64
	var revenueCurrency string
	if err := pool.QueryRow(ctx, `
		select revenue_micros, revenue_currency from custom_closed
		where site_id = 1 and day = '2026-10-07' and name_id = 100`).Scan(&revenueMicros, &revenueCurrency); err != nil {
		t.Fatal(err)
	}
	if revenueMicros != 12_345_678 || revenueCurrency != "USD" {
		t.Fatalf("custom revenue=%d/%q, want 12345678/USD", revenueMicros, revenueCurrency)
	}
	var closedRegion, closedCity, customRegion, customCity int32
	if err := pool.QueryRow(ctx, `
select s.region_id, s.city_id, c.region_id, c.city_id
from sessions_closed s
join custom_closed c using (site_id, day, visitor_id)
where s.site_id=1 and s.day='2026-10-07' and s.session_id=11`).Scan(
		&closedRegion, &closedCity, &customRegion, &customCity,
	); err != nil {
		t.Fatal(err)
	}
	if closedRegion != 61 || closedCity != 71 || customRegion != 61 || customCity != 71 {
		t.Fatalf("closed geo session=%d/%d custom=%d/%d", closedRegion, closedCity, customRegion, customCity)
	}
	for dimension, valueID := range map[int16]int32{9: 61, 10: 71} {
		var rows int
		if err := pool.QueryRow(ctx, `select count(*) from rollup_day_dim where site_id=1 and day='2026-10-07' and dim=$1 and value_id=$2`, dimension, valueID).Scan(&rows); err != nil {
			t.Fatal(err)
		}
		if rows != 1 {
			t.Fatalf("rollup dim=%d value=%d rows=%d", dimension, valueID, rows)
		}
	}

	var customRows, cubeRows, visitorRows, blockRows, closeVersion int
	if err := pool.QueryRow(ctx, `
		select
		  (select count(*) from custom_closed where site_id = 1 and day = '2026-10-07'),
		  (select count(*) from cube_day where site_id = 1 and day = '2026-10-07'),
		  (select count(*) from visitor_day where site_id = 1 and day = '2026-10-07'),
		  (select count(*) from rollup_block_done where site_id = 1 and k = 1 and start_day = '2026-10-06'),
		  (select version from day_close where site_id = 1 and day = '2026-10-07')`).Scan(
		&customRows, &cubeRows, &visitorRows, &blockRows, &closeVersion,
	); err != nil {
		t.Fatal(err)
	}
	if customRows != 1 || cubeRows != 3 || visitorRows != 2 || blockRows != 1 || closeVersion != 1 {
		t.Fatalf("custom=%d cube=%d visitor=%d block=%d version=%d", customRows, cubeRows, visitorRows, blockRows, closeVersion)
	}

	before := rowCounts(t, pool)
	if _, err := closer.CloseDay(ctx, pool, []int32{1}, fixtureDays()[1]); err != nil {
		t.Fatal(err)
	}
	after := rowCounts(t, pool)
	if !reflect.DeepEqual(before, after) {
		t.Fatalf("re-close changed counts %v -> %v", before, after)
	}
	if err := pool.QueryRow(ctx, `select version from day_close where site_id = 1 and day = '2026-10-07'`).Scan(&closeVersion); err != nil {
		t.Fatal(err)
	}
	if closeVersion != 2 {
		t.Fatalf("close version=%d, want 2", closeVersion)
	}
}

func TestCloseDayFoldsDimensionValuesToExactTop200(t *testing.T) {
	pool, _ := testpg.New(t)
	ctx := context.Background()
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	from := utc(2026, 10, 6, 0, 0)
	if err := db.EnsurePartitions(ctx, pool, from, from.AddDate(0, 0, 2)); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `
insert into dict(kind, id, value)
select 13, 1000 + n, 'v' || n from generate_series(1, 201) n;
insert into sessions
  (site_id, retention_class, session_id, visitor_id, start, last, local_day,
   browser_ver_id, pageviews, events, engagement_ms, bounce)
select 1, 30, 10000 + n, 20000 + n,
       '2026-10-06 00:00Z'::timestamptz + n * interval '1 minute',
       '2026-10-06 00:00Z'::timestamptz + n * interval '1 minute',
       '2026-10-06', 1000 + case when n=202 then 1 else n end, 1, 0, 0, true
from generate_series(1, 202) n;
insert into events
  (site_id, retention_class, local_day, ts, visitor_id, session_id, kind, browser_ver_id)
select site_id, retention_class, local_day, start, visitor_id, session_id, 0, browser_ver_id
from sessions where local_day='2026-10-06';
insert into sessions
  (site_id, retention_class, session_id, visitor_id, start, last, local_day,
   browser_ver_id, pageviews, events, engagement_ms, bounce)
values (1,30,20001,30001,'2026-10-07 01:00Z','2026-10-07 01:00Z','2026-10-07',1201,1,0,0,true);
insert into events
  (site_id, retention_class, local_day, ts, visitor_id, session_id, kind, browser_ver_id)
values (1,30,'2026-10-07','2026-10-07 01:00Z',30001,20001,0,1201)`); err != nil {
		t.Fatal(err)
	}

	for _, value := range []time.Time{utc(2026, 10, 6, 0, 0), utc(2026, 10, 7, 0, 0)} {
		if _, err := closer.CloseDay(ctx, pool, []int32{1}, value); err != nil {
			t.Fatal(err)
		}
	}
	assertDimensionFold(t, pool)
	if _, err := closer.CloseDay(ctx, pool, []int32{1}, utc(2026, 10, 6, 0, 0)); err != nil {
		t.Fatal(err)
	}
	assertDimensionFold(t, pool)
}

func assertDimensionFold(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	ctx := context.Background()
	var otherID int32
	if err := pool.QueryRow(ctx, `select id from dict where kind=13 and value='Other'`).Scan(&otherID); err != nil {
		t.Fatal(err)
	}
	var distinct, folded, tiedHighIDFolded, rollupRows, nextDay int
	if err := pool.QueryRow(ctx, `
select
  (select count(distinct browser_ver_id) from sessions_closed where site_id=1 and day='2026-10-06'),
  (select count(*) from sessions_closed where site_id=1 and day='2026-10-06' and browser_ver_id=$1),
	(select count(*) from sessions_closed where site_id=1 and day='2026-10-06' and session_id=10201 and browser_ver_id=$1),
  (select count(*) from rollup_day_dim where site_id=1 and day='2026-10-06' and dim=12),
  (select count(*) from sessions_closed where site_id=1 and day='2026-10-07' and browser_ver_id=1201)`, otherID,
	).Scan(&distinct, &folded, &tiedHighIDFolded, &rollupRows, &nextDay); err != nil {
		t.Fatal(err)
	}
	if distinct != 201 || folded != 1 || tiedHighIDFolded != 1 || rollupRows != 201 || nextDay != 1 {
		t.Fatalf("distinct=%d folded=%d tied high ID=%d rollup rows=%d next day=%d, want 201/1/1/201/1", distinct, folded, tiedHighIDFolded, rollupRows, nextDay)
	}
}

func TestVisitorDayExactForVisitorLevelFilters(t *testing.T) {
	pool, _ := testpg.New(t)
	loadFixture(t, pool)
	if _, err := closer.CloseDay(context.Background(), pool, []int32{1}, fixtureDays()[1]); err != nil {
		t.Fatal(err)
	}

	assertEqualQuery(t, pool,
		`select coalesce(sum(visitors),0) from visitor_day where site_id=1 and country='IN'`,
		`select count(*) from sessions_closed where site_id=1 and country='IN' and flags & 1 = 1`)
}

func TestCloseDayBatchRecordsRowsPerSite(t *testing.T) {
	pool, _ := testpg.New(t)
	loadFixture(t, pool)
	if _, err := closer.CloseDay(context.Background(), pool, []int32{2, 1, 2}, fixtureDays()[1]); err != nil {
		t.Fatal(err)
	}

	rows := make(map[int32]int64)
	result, err := pool.Query(context.Background(), `
		select site_id, rows from day_close where day = '2026-10-07' order by site_id`)
	if err != nil {
		t.Fatal(err)
	}
	defer result.Close()
	for result.Next() {
		var siteID int32
		var count int64
		if err := result.Scan(&siteID, &count); err != nil {
			t.Fatal(err)
		}
		rows[siteID] = count
	}
	if err := result.Err(); err != nil {
		t.Fatal(err)
	}
	if want := map[int32]int64{1: 4, 2: 1}; !reflect.DeepEqual(rows, want) {
		t.Fatalf("day_close rows=%v, want %v", rows, want)
	}
}

func TestCloseDayIncludesEventsAfterLocalMidnightInStartingSession(t *testing.T) {
	pool, _ := testpg.New(t)
	loadFixture(t, pool)
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `
insert into sessions
  (site_id, retention_class, session_id, visitor_id, start, last, local_day,
   entry_path, exit_path, source_id, country, browser_id, os_id, device,
   pageviews, events, engagement_ms, bounce)
values
  (3, 30, 50, 500, '2026-10-08 11:50Z', '2026-10-08 12:10Z', '2026-10-07', 1, 2, 10, 'IN', 20, 30, 1, 2, 0, 0, false);
insert into events
  (site_id, retention_class, local_day, ts, visitor_id, session_id, kind,
   name_id, path_id, source_id, country, browser_id, os_id, device)
values
  (3, 30, '2026-10-07', '2026-10-08 11:50Z', 500, 50, 0, 0, 1, 10, 'IN', 20, 30, 1),
  (3, 30, '2026-10-08', '2026-10-08 12:10Z', 500, 50, 0, 0, 2, 10, 'IN', 20, 30, 1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := closer.CloseDay(ctx, pool, []int32{3}, fixtureDays()[1]); err != nil {
		t.Fatal(err)
	}

	var pageviews int
	var sequence []int32
	if err := pool.QueryRow(ctx, `
		select pageviews, seq from sessions_closed
		where site_id = 3 and day = '2026-10-07' and session_id = 50`).Scan(&pageviews, &sequence); err != nil {
		t.Fatal(err)
	}
	if pageviews != 2 || len(sequence) != 2 {
		t.Fatalf("pageviews=%d seq=%v, want two cross-midnight pageviews", pageviews, sequence)
	}
}

func TestCloseDayBuildsCompletedMonth(t *testing.T) {
	pool, _ := testpg.New(t)
	loadFixture(t, pool)
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `
		insert into day_close (site_id, day, status, version)
		select 1, day::date, 'done', 1
		from generate_series('2026-10-01'::date, '2026-10-31'::date, interval '1 day') day
		where day::date <> '2026-10-07'::date`); err != nil {
		t.Fatal(err)
	}
	if _, err := closer.CloseDay(ctx, pool, []int32{1}, fixtureDays()[1]); err != nil {
		t.Fatal(err)
	}

	var done int
	if err := pool.QueryRow(ctx, `
		select count(*) from rollup_month_done
		where site_id = 1 and month = '2026-10-01'`).Scan(&done); err != nil {
		t.Fatal(err)
	}
	if done != 1 {
		t.Fatalf("month completion rows=%d, want 1", done)
	}
	assertEqualQuery(t, pool,
		`select coalesce(sum(pageviews), 0) from rollup_month_dim where site_id=1 and month='2026-10-01'`,
		`select coalesce(sum(pageviews), 0) from rollup_day_dim where site_id=1 and day='2026-10-07'`)
}

func loadFixture(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	ctx := context.Background()
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if err := db.EnsurePartitions(ctx, pool, utc(2026, 10, 5, 0, 0), utc(2026, 10, 9, 0, 0)); err != nil {
		t.Fatal(err)
	}

	_, err := pool.Exec(ctx, `
insert into dict(kind, id, value) values
  (11, 61, 'Karnataka'), (11, 62, 'California'), (11, 63, 'Bagmati'),
  (12, 71, 'Bengaluru'), (12, 72, 'Testville'), (12, 73, 'Kathmandu');

insert into sessions
  (site_id, retention_class, session_id, visitor_id, start, last, local_day,
   entry_path, exit_path, source_id, country, region_id, city_id, browser_id, os_id, device,
   pageviews, events, engagement_ms, bounce)
values
  (1, 30, 10, 100, '2026-10-07 10:00Z', '2026-10-07 10:01:30Z', '2026-10-07', 1, 2, 10, 'IN', 61, 71, 20, 30, 1, 2, 0, 5000, false),
  (1, 30, 11, 100, '2026-10-07 12:00Z', '2026-10-07 12:00:10Z', '2026-10-07', 0, 0, 11, 'US', 62, 72, 21, 31, 2, 0, 1, 0, false),
  (1, 30, 20, 200, '2026-10-07 14:00Z', '2026-10-07 14:00:00Z', '2026-10-07', 1, 1, 10, 'US', 62, 72, 20, 30, 1, 1, 0, 0, true),
  (1, 30, 30, 300, '2026-10-08 13:00Z', '2026-10-08 13:00:00Z', '2026-10-07', 9, 9, 10, 'US', 62, 72, 20, 30, 1, 1, 0, 0, true),
  (2, 30, 40, 400, '2026-10-07 15:00Z', '2026-10-07 15:00:00Z', '2026-10-07', 3, 3, 12, 'NP', 63, 73, 22, 32, 1, 1, 0, 0, true);

insert into events
  (site_id, retention_class, local_day, ts, visitor_id, session_id, kind,
   name_id, path_id, source_id, utm_content_id, utm_term_id,
	 country, region_id, city_id, browser_id, os_id, device, engagement_ms, scroll_pct, props,
	 revenue_micros, revenue_currency)
values
	(1, 30, '2026-10-07', '2026-10-07 10:00:00Z', 100, 10, 0, 0,   1, 10, 41, 42, 'IN', 61, 71, 20, 30, 1, 0,    0, null, 0, null),
	(1, 30, '2026-10-07', '2026-10-07 10:00:20Z', 100, 10, 2, 0,   1, 10, 0,  0,  'IN', 61, 71, 20, 30, 1, 1000, 25, null, 0, null),
	(1, 30, '2026-10-07', '2026-10-07 10:00:30Z', 100, 10, 0, 0,   2, 10, 0,  0,  'IN', 61, 71, 20, 30, 1, 0,    0, null, 0, null),
	(1, 30, '2026-10-07', '2026-10-07 10:01:30Z', 100, 10, 2, 0,   2, 10, 0,  0,  'IN', 61, 71, 20, 30, 1, 4000, 80, null, 0, null),
	(1, 30, '2026-10-07', '2026-10-07 12:00:00Z', 100, 11, 1, 100, 0, 11, 51, 52, 'US', 62, 72, 21, 31, 2, 0,    0, '{"plan":"pro"}', 12345678, 'USD'),
	(1, 30, '2026-10-07', '2026-10-07 14:00:00Z', 200, 20, 0, 0,   1, 10, 0,  0,  'US', 62, 72, 20, 30, 1, 0,    0, null, 0, null),
	(1, 30, '2026-10-07', '2026-10-08 13:00:00Z', 300, 30, 0, 0,   9, 10, 0,  0,  'US', 62, 72, 20, 30, 1, 0,    0, null, 0, null),
	(2, 30, '2026-10-07', '2026-10-07 15:00:00Z', 400, 40, 0, 0,   3, 12, 0,  0,  'NP', 63, 73, 22, 32, 1, 0,    0, null, 0, null)`)
	if err != nil {
		t.Fatal(err)
	}
}

func fixtureDays() []time.Time {
	return []time.Time{
		time.Date(2026, 10, 6, 0, 0, 0, 0, time.UTC),
		time.Date(2026, 10, 7, 0, 0, 0, 0, time.UTC),
	}
}

func rowCounts(t *testing.T, pool *pgxpool.Pool) map[string]int {
	t.Helper()
	result := make(map[string]int)
	for _, table := range []string{
		"sessions_closed", "custom_closed", "cube_day", "visitor_day", "rollup_day",
		"rollup_day_dim", "rollup_block_dim", "rollup_block_done", "rollup_month_dim",
	} {
		var count int
		if err := pool.QueryRow(context.Background(), "select count(*) from "+table).Scan(&count); err != nil {
			t.Fatal(err)
		}
		result[table] = count
	}
	return result
}

func assertEqualQuery(t *testing.T, pool *pgxpool.Pool, left, right string) {
	t.Helper()
	var got, want int64
	if err := pool.QueryRow(context.Background(), left).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(context.Background(), right).Scan(&want); err != nil {
		t.Fatal(err)
	}
	if got != want {
		t.Fatalf("left=%d right=%d", got, want)
	}
}

func mustLocation(t *testing.T, name string) *time.Location {
	t.Helper()
	location, err := time.LoadLocation(name)
	if err != nil {
		t.Fatal(err)
	}
	return location
}

func has(days map[time.Time][]int32, site int32, day string) bool {
	for candidate, sites := range days {
		if candidate.Format(time.DateOnly) != day {
			continue
		}
		for _, candidateSite := range sites {
			if candidateSite == site {
				return true
			}
		}
	}
	return false
}

func utc(year int, month time.Month, day, hour, minute int) time.Time {
	return time.Date(year, month, day, hour, minute, 0, 0, time.UTC)
}

// Raw partitions follow UTC days, so retention removes a local day of any other
// time zone in two steps. A rebuild in between, and after both, must keep the
// day's totals.
func TestCloseDayKeepsTotalsWhenRawDayExpires(t *testing.T) {
	pool, _ := testpg.New(t)
	ctx := context.Background()
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	day := time.Date(2026, 8, 3, 0, 0, 0, 0, time.UTC)
	if err := db.EnsurePartitions(ctx, pool, day.AddDate(0, 0, -1), day.AddDate(0, 0, 3)); err != nil {
		t.Fatal(err)
	}
	// America/New_York: the local day is 04:00Z to 04:00Z.
	for i, start := range []string{"2026-08-03 15:00Z", "2026-08-03 20:00Z", "2026-08-04 02:00Z"} {
		if _, err := pool.Exec(ctx, `
			with visit as (select $1::int as id, $2::text::timestamptz as at),
			event as (
			  insert into events (site_id, retention_class, local_day, ts, visitor_id, session_id, kind, path_id)
			  select 1, 30, '2026-08-03', at, id, id, 0, 1 from visit
			)
			insert into sessions (site_id, retention_class, session_id, visitor_id, start, last, local_day, entry_path, exit_path, pageviews)
			select 1, 30, id, id, at, at, '2026-08-03', 1, 1, 1 from visit`, i+1, start); err != nil {
			t.Fatal(err)
		}
	}
	reclose := func(when string) {
		t.Helper()
		if _, err := pool.Exec(ctx, `insert into dirty_day(site_id,day,reason) values (1,'2026-08-03','test')`); err != nil {
			t.Fatal(err)
		}
		if _, err := closer.CloseDay(ctx, pool, []int32{1}, day); err != nil {
			t.Fatalf("%s: %v", when, err)
		}
		var visitors, visits, pageviews, dirty int
		if err := pool.QueryRow(ctx, `select visitors,visits,pageviews,(select count(*) from dirty_day) from rollup_day where site_id=1 and day='2026-08-03'`).Scan(&visitors, &visits, &pageviews, &dirty); err != nil {
			t.Fatalf("%s: %v", when, err)
		}
		if visitors != 3 || visits != 3 || pageviews != 3 || dirty != 0 {
			t.Errorf("%s: visitors=%d visits=%d pageviews=%d dirty=%d, want 3/3/3/0", when, visitors, visits, pageviews, dirty)
		}
	}
	reclose("complete raw day")
	for _, partition := range []string{"events_r30_20260803", "sessions_r30_20260803"} {
		if _, err := pool.Exec(ctx, `drop table `+partition); err != nil {
			t.Fatal(err)
		}
	}
	reclose("first half expired")
	for _, partition := range []string{"events_r30_20260804", "sessions_r30_20260804"} {
		if _, err := pool.Exec(ctx, `drop table `+partition); err != nil {
			t.Fatal(err)
		}
	}
	reclose("whole day expired")
	var recreated *string
	if err := pool.QueryRow(ctx, `select to_regclass('events_r30_20260803')::text`).Scan(&recreated); err != nil {
		t.Fatal(err)
	}
	if recreated != nil {
		t.Errorf("rebuilding an expired day created raw partition %s", *recreated)
	}
}

// beforeStatement calls do once, before the first statement that contains text.
type beforeStatement struct {
	text string
	do   func()
	once sync.Once
}

func (b *beforeStatement) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, b.text) {
		b.once.Do(b.do)
	}
	return ctx
}

func (*beforeStatement) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// The retention can begin to detach a partition while a day is closed from it. The day then
// keeps its totals and is closed at the next try.
func TestCloseDayStopsWhenItsRawEventsAreRemovedMeanwhile(t *testing.T) {
	for _, table := range []string{"events", "sessions"} {
		t.Run(table, func(t *testing.T) {
			pool, _ := testpg.New(t)
			loadFixture(t, pool)
			ctx := context.Background()
			day := fixtureDays()[1]
			state := func() (row string) {
				t.Helper()
				if err := pool.QueryRow(ctx, `select concat(to_jsonb(r),(select count(*) from sessions_closed where site_id=1 and day=$1),(select version from day_close where site_id=1 and day=$1))
					from rollup_day r where site_id=1 and day=$1`, day).Scan(&row); err != nil {
					t.Fatal(err)
				}
				return row
			}
			if _, err := closer.CloseDay(ctx, pool, []int32{1}, day); err != nil {
				t.Fatal(err)
			}
			before := state()
			var parent, partition string
			if err := pool.QueryRow(ctx, `select i.inhparent::regclass::text,i.inhrelid::regclass::text from pg_inherits i
				where i.inhrelid=(select tableoid from `+table+` where site_id=1 and local_day=$1 and retention_class<>0 limit 1)`, day).Scan(&parent, &partition); err != nil {
				t.Fatal(err)
			}
			config := pool.Config()
			config.ConnConfig.Tracer = &beforeStatement{text: "insert into visitor_day", do: func() {
				short, cancel := context.WithTimeout(ctx, time.Second)
				defer cancel()
				if _, err := pool.Exec(short, `alter table `+parent+` detach partition `+partition+` concurrently`); err == nil {
					t.Error("the detaching did not wait for the closing")
				}
			}}
			closing, err := pgxpool.NewWithConfig(ctx, config)
			if err != nil {
				t.Fatal(err)
			}
			defer closing.Close()
			if _, err := closer.CloseDay(ctx, closing, []int32{1}, day); err == nil || !strings.Contains(err.Error(), "removed while it was closed") {
				t.Fatalf("closing: %v", err)
			}
			if after := state(); after != before {
				t.Errorf("%s, want %s", after, before)
			}
			if _, err := closer.CloseDay(ctx, pool, []int32{1}, day); err != nil {
				t.Fatal(err)
			}
			visits := func(row string) string { return row[:strings.Index(row, "}")+1] }
			if after := state(); visits(after) != visits(before) {
				t.Errorf("closed again: %s, want %s", after, before)
			}
		})
	}
}

// Retention removes events and sessions one table after the other, so either
// can be missing alone.
func TestCloseDayKeepsTotalsWhenOneRawTableIsMissing(t *testing.T) {
	for _, table := range []string{"events", "sessions"} {
		t.Run(table, func(t *testing.T) {
			pool, _ := testpg.New(t)
			loadFixture(t, pool)
			ctx := context.Background()
			day := fixtureDays()[1]
			totals := func() (row string) {
				t.Helper()
				if _, err := closer.CloseDay(ctx, pool, []int32{1}, day); err != nil {
					t.Fatal(err)
				}
				if err := pool.QueryRow(ctx, `select to_jsonb(r)::text from rollup_day r where site_id=1 and day=$1`, day).Scan(&row); err != nil {
					t.Fatal(err)
				}
				return row
			}
			before := totals()
			tag, err := pool.Exec(ctx, `delete from `+table+` where site_id=1 and session_id=(select min(session_id) from sessions_closed where site_id=1 and day=$1)`, day)
			if err != nil || tag.RowsAffected() == 0 {
				t.Fatalf("removed %d raw rows, err=%v", tag.RowsAffected(), err)
			}
			if after := totals(); after != before {
				t.Errorf("totals=%s, want %s", after, before)
			}
		})
	}
}

// A session without a pageview or custom event is not stored. Its visitor must
// still be counted, on the next session.
func TestCloseDayCountsVisitorWhoseFirstSessionIsNotStored(t *testing.T) {
	pool, _ := testpg.New(t)
	ctx := context.Background()
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	day := time.Date(2026, 8, 3, 0, 0, 0, 0, time.UTC)
	if err := db.EnsurePartitions(ctx, pool, day.AddDate(0, 0, -1), day.AddDate(0, 0, 3)); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `
		insert into events (site_id, retention_class, local_day, ts, visitor_id, session_id, kind, path_id, engagement_ms)
		values (1, 30, '2026-08-03', '2026-08-03 08:00Z', 1, 1, 2, 1, 900),
		       (1, 30, '2026-08-03', '2026-08-03 09:00Z', 1, 2, 0, 1, 0);
		insert into sessions (site_id, retention_class, session_id, visitor_id, start, last, local_day, entry_path, exit_path, pageviews, country)
		values (1, 30, 1, 1, '2026-08-03 08:00Z', '2026-08-03 08:00Z', '2026-08-03', 0, 0, 0, 'FR'),
		       (1, 30, 2, 1, '2026-08-03 09:00Z', '2026-08-03 09:00Z', '2026-08-03', 1, 1, 1, 'IN')`); err != nil {
		t.Fatal(err)
	}
	if _, err := closer.CloseDay(ctx, pool, []int32{1}, day); err != nil {
		t.Fatal(err)
	}
	var got string
	if err := pool.QueryRow(ctx, `
		select concat_ws(' ',r.visitors,r.visits,s.session_id,s.vd_n,s.flags,s.country)
		from rollup_day r join sessions_closed s using (site_id,day) where site_id=1 and day=$1`, day).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if want := "1 1 2 1 255 IN"; got != want {
		t.Errorf("visitors, visits, session, count, flags, country = %s, want %s", got, want)
	}
}

// Closed rows of a day that was never recorded as closed are leftovers, not
// proof that raw events have expired.
func TestCloseDayReplacesRowsOfDayNeverClosed(t *testing.T) {
	pool, _ := testpg.New(t)
	loadFixture(t, pool)
	ctx := context.Background()
	day := fixtureDays()[1]
	if _, err := closer.CloseDay(ctx, pool, []int32{1}, day); err != nil {
		t.Fatal(err)
	}
	var before, after, stray int
	const count = `select count(*),count(*) filter (where session_id=999999) from sessions_closed where site_id=1 and day=$1`
	if err := pool.QueryRow(ctx, count, day).Scan(&before, &stray); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `delete from day_close where site_id=1 and day=$1`, day); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `insert into sessions_closed(site_id,day,visitor_id,session_id,pageviews,custom,duration_ms,engagement_ms,vd_n,flags,seq,seq_engage,seq_scroll)
		values (1,$1,999999,999999,1,0,0,0,1,255,'{}','{}','{}')`, day); err != nil {
		t.Fatal(err)
	}
	if _, err := closer.CloseDay(ctx, pool, []int32{1}, day); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, count, day).Scan(&after, &stray); err != nil {
		t.Fatal(err)
	}
	if before == 0 || after != before || stray != 0 {
		t.Errorf("closed sessions=%d stray=%d, want %d and 0", after, stray, before)
	}
}

// Verified pages count on the day of the event. A visit from the evening before
// leaves some on this day, and their raw events expire before the day's own.
func TestCloseDayFallsBackWhenEarlierSessionExpired(t *testing.T) {
	// After a change of the site's retention the remaining rows have another
	// class than the expired ones.
	for _, class := range []int{30, 90, 0} {
		t.Run(fmt.Sprintf("remaining class %d", class), func(t *testing.T) { testCloseDayEarlierSessionExpired(t, class) })
	}
}

func testCloseDayEarlierSessionExpired(t *testing.T, class int) {
	t.Helper()
	pool, _ := testpg.New(t)
	ctx := context.Background()
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	day := time.Date(2026, 8, 3, 0, 0, 0, 0, time.UTC)
	if err := db.EnsurePartitions(ctx, pool, day.AddDate(0, 0, -1), day.AddDate(0, 0, 3)); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, fmt.Sprintf(`
		insert into events (site_id, retention_class, local_day, ts, visitor_id, session_id, kind, path_id, path_sanitizer_version, path_policy_id)
		values (1, 30, '2026-08-02', '2026-08-03 03:55Z', 1, 1, 0, 1, 1, 'policy'),
		       (1, 30, '2026-08-03', '2026-08-03 04:05Z', 1, 1, 0, 2, 1, 'policy'),
		       (1, %[1]d, '2026-08-03', '2026-08-04 02:00Z', 2, 2, 0, 1, 1, 'policy');
		insert into sessions (site_id, retention_class, session_id, visitor_id, start, last, local_day, entry_path, exit_path, pageviews)
		values (1, 30, 1, 1, '2026-08-03 03:55Z', '2026-08-03 04:05Z', '2026-08-02', 1, 2, 2),
		       (1, %[1]d, 2, 2, '2026-08-04 02:00Z', '2026-08-04 02:00Z', '2026-08-03', 1, 1, 1)`, class)); err != nil {
		t.Fatal(err)
	}
	check := func(when string) {
		t.Helper()
		if _, err := closer.CloseDay(ctx, pool, []int32{1}, day); err != nil {
			t.Fatalf("%s: %v", when, err)
		}
		var visits, verified int
		if err := pool.QueryRow(ctx, `select visits,(select pageviews from verified_page_day where site_id=1 and day=$1 and path_id=0) from rollup_day where site_id=1 and day=$1`, day).Scan(&visits, &verified); err != nil {
			t.Fatal(err)
		}
		if visits != 1 || verified != 2 {
			t.Errorf("%s: visits=%d verified pageviews=%d, want 1/2", when, visits, verified)
		}
	}
	check("complete")
	if _, err := pool.Exec(ctx, `drop table events_r30_20260803, sessions_r30_20260803`); err != nil {
		t.Fatal(err)
	}
	check("first half expired")
}

// After a shorter retention the later events of a visit expire before its start,
// and the raw session is still there.
func TestCloseDayKeepsVisitWhoseLaterEventsExpired(t *testing.T) {
	pool, _ := testpg.New(t)
	ctx := context.Background()
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	day := time.Date(2026, 9, 30, 0, 0, 0, 0, time.UTC)
	if err := db.EnsurePartitions(ctx, pool, day, day.AddDate(0, 0, 1)); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `
		insert into events (site_id, retention_class, local_day, ts, visitor_id, session_id, kind, path_id)
		values (1, 90, '2026-09-30', '2026-09-30 13:59Z', 1, 1, 0, 1), (1, 7, '2026-09-30', '2026-09-30 14:01Z', 1, 1, 0, 2);
		insert into sessions (site_id, retention_class, session_id, visitor_id, start, last, local_day, entry_path, exit_path, pageviews)
		values (1, 90, 1, 1, '2026-09-30 13:59Z', '2026-09-30 14:01Z', '2026-09-30', 1, 2, 2)`); err != nil {
		t.Fatal(err)
	}
	for _, when := range []string{"complete", "later events expired"} {
		if _, err := closer.CloseDay(ctx, pool, []int32{1}, day); err != nil {
			t.Fatal(err)
		}
		var steps, pages int
		if err := pool.QueryRow(ctx, `select (select cardinality(seq) from sessions_closed), (select count(*) from rollup_day_dim where dim=1 and value_id in (1,2) and pageviews>0)`).Scan(&steps, &pages); err != nil {
			t.Fatal(err)
		}
		if steps != 2 || pages != 2 {
			t.Errorf("%s: %d steps, %d pages, want 2 and 2", when, steps, pages)
		}
		if _, err := retention.Run(ctx, pool, time.Date(2026, 10, 9, 10, 0, 0, 0, time.UTC)); err != nil {
			t.Fatal(err)
		}
	}
}

// A visit whose site changed its retention, and that was picked up again after a
// crash, has a raw session in both classes. It is one visit, and its day stays
// one that can be closed again, also if an older version closed it.
func TestCloseDayWithOneVisitInTwoRetentionClasses(t *testing.T) {
	for name, second := range map[string]string{
		"second row has everything":           `'2026-09-30 13:58Z', '2026-09-30 14:01Z', '2026-09-30', 1, 2, 2, 1, 5`,
		"second row has its own class's part": `'2026-09-30 14:00Z', '2026-09-30 14:01Z', '2026-09-30', 2, 2, 1, 1, 6`,
	} {
		t.Run(name, func(t *testing.T) { testCloseDayWithSplitVisit(t, second) })
	}
}

// rowsWhileClosing runs a statement on another connection right before each
// statement that stores the sessions of the day.
type rowsWhileClosing struct {
	t    *testing.T
	pool *pgxpool.Pool
	sql  []string
}

func (r *rowsWhileClosing) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if len(r.sql) > 0 && strings.Contains(data.SQL, "insert into sessions_closed") {
		if _, err := r.pool.Exec(context.Background(), r.sql[0]); err != nil {
			r.t.Error(err)
		}
		r.sql = r.sql[1:]
	}
	return ctx
}

func (*rowsWhileClosing) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// The server writes raw sessions while a day is closed. Each visit is stored once,
// whenever its second row arrives.
func TestCloseDayStoresAVisitOnceIfItsSecondRowArrivesMeanwhile(t *testing.T) {
	const second = `insert into sessions (site_id, retention_class, session_id, visitor_id, start, last, local_day, entry_path, exit_path, pageviews)
		select site_id, 30, session_id, visitor_id, start+interval '1 minute', last, local_day, entry_path, exit_path, pageviews from sessions where retention_class=90 and session_id=`
	const visits = `insert into sessions (site_id, retention_class, session_id, visitor_id, start, last, local_day, entry_path, exit_path, pageviews)
		select 1, 90, n, n, '2026-09-30 10:00Z', '2026-09-30 10:05Z', '2026-09-30', 1, 1, 1 from generate_series(1,3) n`
	for name, tc := range map[string]struct {
		before    string
		meanwhile []string
	}{
		"before the first statement":            {visits, []string{second + "1"}},
		"before each statement":                 {visits, []string{second + "1", second + "2"}},
		"between the statements":                {visits + ";" + second + "1", []string{"select 1", second + "2"}},
		"with the first visits of an empty day": {"select 1", []string{"select 1", visits + ";" + second + "1"}},
	} {
		t.Run(name, func(t *testing.T) {
			pool, _ := testpg.New(t)
			ctx := context.Background()
			if err := db.Migrate(ctx, pool); err != nil {
				t.Fatal(err)
			}
			day := time.Date(2026, 9, 30, 0, 0, 0, 0, time.UTC)
			if err := db.EnsurePartitions(ctx, pool, day, day.AddDate(0, 0, 1)); err != nil {
				t.Fatal(err)
			}
			if _, err := pool.Exec(ctx, `insert into events (site_id, retention_class, local_day, ts, visitor_id, session_id, kind, path_id)
				select 1, 90, '2026-09-30', '2026-09-30 10:00Z', n, n, 0, 1 from generate_series(1,3) n;`+tc.before); err != nil {
				t.Fatal(err)
			}
			config := pool.Config()
			tracer := &rowsWhileClosing{t: t, pool: pool, sql: tc.meanwhile}
			config.ConnConfig.Tracer = tracer
			closing, err := pgxpool.NewWithConfig(ctx, config)
			if err != nil {
				t.Fatal(err)
			}
			defer closing.Close()
			if _, err := closer.CloseDay(ctx, closing, []int32{1}, day); err != nil {
				t.Fatal(err)
			}
			var rows, sessions, total int
			if err := pool.QueryRow(ctx, `select count(*), count(distinct session_id), (select sum(visits) from rollup_day) from sessions_closed`).Scan(&rows, &sessions, &total); err != nil {
				t.Fatal(err)
			}
			if rows != 3 || sessions != 3 || total != 3 || len(tracer.sql) > 0 {
				t.Errorf("%d rows of %d visits, day total %d, %d statements not run; want 3, 3, 3, 0", rows, sessions, total, len(tracer.sql))
			}
		})
	}
}

func testCloseDayWithSplitVisit(t *testing.T, second string) {
	pool, _ := testpg.New(t)
	ctx := context.Background()
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	day := time.Date(2026, 9, 30, 0, 0, 0, 0, time.UTC)
	if err := db.EnsurePartitions(ctx, pool, day, day.AddDate(0, 0, 1)); err != nil {
		t.Fatal(err)
	}
	exec := func(sql string) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	exec(`insert into events (site_id, retention_class, local_day, ts, visitor_id, session_id, kind, path_id, name_id)
		values (1, 90, '2026-09-30', '2026-09-30 13:58Z', 1, 1, 0, 1, 0), (1, 30, '2026-09-30', '2026-09-30 14:00Z', 1, 1, 0, 2, 0),
		       (1, 30, '2026-09-30', '2026-09-30 14:01Z', 1, 1, 1, 2, 7), (1, 30, '2026-09-30', '2026-09-30 15:00Z', 2, 2, 0, 1, 0)`)
	// The time on both pages together is more than an integer holds.
	exec(`insert into events (site_id, retention_class, local_day, ts, visitor_id, session_id, kind, path_id, engagement_ms)
		values (1, 90, '2026-09-30', '2026-09-30 13:59Z', 1, 1, 2, 1, 2147483647), (1, 30, '2026-09-30', '2026-09-30 14:00:30Z', 1, 1, 2, 2, 2147483647)`)
	exec(`insert into sessions (site_id, retention_class, session_id, visitor_id, start, last, local_day, entry_path, exit_path, pageviews, events, source_id)
		values (1, 90, 1, 1, '2026-09-30 13:58Z', '2026-09-30 13:58Z', '2026-09-30', 1, 1, 1, 0, 5),
		       (1, 30, 1, 1, ` + second + `),
		       (1, 30, 2, 2, '2026-09-30 15:00Z', '2026-09-30 15:00Z', '2026-09-30', 1, 1, 1, 0, 0)`)
	expect := func(when, want string) {
		t.Helper()
		var got string
		if err := pool.QueryRow(ctx, `select concat_ws(' ', (select string_agg(session_id||':'||pageviews||'+'||custom||'/'||cardinality(seq)||' '||entry_path||'>'||exit_path||' '||duration_ms||' s'||source_id,',' order by session_id) from sessions_closed),
			(select count(*) from custom_closed), (select visitors||'/'||visits||'/'||pageviews from rollup_day), (select sum(pageviews) from rollup_day_dim where dim=1))`).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Errorf("%s: closed %s, want %s", when, got, want)
		}
	}
	const once = "1:2+1/3 1>2 180000 s5,2:1+0/1 1>1 0 s0 1 2/2/3 3"
	check := func(when string) {
		t.Helper()
		if _, err := closer.CloseDay(ctx, pool, []int32{1}, day); err != nil {
			t.Fatal(err)
		}
		expect(when, once)
	}
	check("first close")
	// What an older version made of the visit: two copies with every event twice.
	exec(`update sessions_closed set seq=seq||seq, seq_engage=seq_engage||seq_engage, seq_scroll=seq_scroll||seq_scroll, seq_at=seq_at||seq_at where session_id=1`)
	exec(`insert into sessions_closed select * from sessions_closed where session_id=1`)
	check("closed twice before")

	// Rebuilding the rollups changes nothing, and the day can still be closed
	// from its raw data afterwards.
	storeRollupLayout(t, pool, closer.NewRollupLayout(currentRollupDimensions, closer.RollupCounterColumns()), 0)
	if _, err := closer.NewRollupBackfill(pool, currentLayout, nil).Run(ctx); err != nil {
		t.Fatal(err)
	}
	expect("rollup backfill", once)
	exec(`insert into events (site_id, retention_class, local_day, ts, visitor_id, session_id, kind, path_id, name_id)
		values (1, 30, '2026-09-30', '2026-09-30 15:01Z', 2, 2, 1, 1, 7)`)
	exec(`update sessions set events=1, last='2026-09-30 15:01Z' where session_id=2`)
	if _, err := closer.CloseDay(ctx, pool, []int32{1}, day); err != nil {
		t.Fatal(err)
	}
	expect("late event after the backfill", "1:2+1/3 1>2 180000 s5,2:1+1/2 1>1 60000 s0 2 2/2/3 3")

	// Of such a day, a missing event is still noticed.
	exec(`update sessions_closed set seq=seq||seq, seq_engage=seq_engage||seq_engage, seq_scroll=seq_scroll||seq_scroll, seq_at=seq_at||seq_at where session_id=1`)
	exec(`insert into sessions_closed select * from sessions_closed where session_id=1`)
	exec(`delete from events where retention_class=90`)
	var log bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&log, nil)))
	defer slog.SetDefault(previous)
	if _, err := closer.CloseDay(ctx, pool, []int32{1}, day); err != nil {
		t.Fatal(err)
	}
	var steps int
	if err := pool.QueryRow(ctx, `select sum(cardinality(seq)) from sessions_closed where session_id=1`).Scan(&steps); err != nil || steps != 12 {
		t.Errorf("%d steps kept, %v; want 12", steps, err)
	}
	if line := log.String(); !strings.Contains(line, "site_id=1") || !strings.Contains(line, "day=2026-09-30") {
		t.Errorf("log %q does not name the site and the day", line)
	}
}

func TestWebVitalsLeaveVisitUnchangedOnBothClosePaths(t *testing.T) {
	pool, _ := testpg.New(t)
	ctx := t.Context()
	day := time.Date(2026, 9, 30, 0, 0, 0, 0, time.UTC)
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if err := db.EnsurePartitions(ctx, pool, day, day.AddDate(0, 0, 1)); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `
		insert into dict(kind,id,value) values(7,45,'Web Vitals');
		insert into events(site_id,retention_class,local_day,ts,visitor_id,session_id,kind,path_id,name_id,engagement_ms)
		values (1,90,'2026-09-30','2026-09-30 12:00Z',1,1,0,1,0,0),
		       (1,30,'2026-09-30','2026-09-30 12:01Z',1,1,2,1,0,5000),
		       (1,30,'2026-09-30','2026-09-30 12:03Z',1,1,1,1,45,7000);
		insert into sessions(site_id,retention_class,session_id,visitor_id,start,last,local_day,entry_path,exit_path,pageviews,events,engagement_ms,bounce)
		values (1,90,1,1,'2026-09-30 12:00Z','2026-09-30 12:01Z','2026-09-30',1,1,1,0,5000,true)`); err != nil {
		t.Fatal(err)
	}
	for _, split := range []bool{false, true} {
		if split {
			if _, err := pool.Exec(ctx, `insert into sessions(site_id,retention_class,session_id,visitor_id,start,last,local_day,entry_path,exit_path,pageviews)
				values (1,30,1,1,'2026-09-30 12:01Z','2026-09-30 12:01Z','2026-09-30',1,1,0)`); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := closer.CloseDay(ctx, pool, []int32{1}, day); err != nil {
			t.Fatal(err)
		}
		var events, duration, engagement, bounces, raw int
		if err := pool.QueryRow(ctx, `select custom,duration_ms,engagement_ms,(select bounces from rollup_day),
			(select count(*) from events where kind=1 and name_id=45) from sessions_closed`).Scan(&events, &duration, &engagement, &bounces, &raw); err != nil {
			t.Fatal(err)
		}
		var steps, customRows int
		if err := pool.QueryRow(ctx, `select cardinality(seq), (select count(*) from custom_closed where name_id=45)
			from sessions_closed`).Scan(&steps, &customRows); err != nil {
			t.Fatal(err)
		}
		if steps != 1 || customRows != 1 {
			t.Errorf("split=%v: got %d visit steps and %d Web Vitals rows, want one of each", split, steps, customRows)
		}
		if events != 0 || duration != 60000 || engagement != 5000 || bounces != 1 || raw != 1 {
			t.Fatalf("split=%v: events=%d duration=%d engagement=%d bounces=%d raw=%d", split, events, duration, engagement, bounces, raw)
		}
	}
}
