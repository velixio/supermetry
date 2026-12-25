package dict_test

import (
	"bytes"
	"context"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/db"
	"supermetry/internal/dict"
	"supermetry/internal/health"
	"supermetry/internal/testpg"
)

// Every column that can hold an entry keeps it.
func TestGarbageCollectKnowsEveryReference(t *testing.T) {
	pool, _ := testpg.New(t)
	ctx := context.Background()
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	day := time.Date(2026, 10, 10, 0, 0, 0, 0, time.UTC)
	if err := db.EnsurePartitions(ctx, pool, day, day.AddDate(0, 0, 1)); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `insert into dict(kind,id,value,created_at) overriding system value select k,i,'v'||k||'-'||i,now()-interval '2 days' from unnest(array[0,1,4,5,6,7]) k, generate_series(1,60) i`); err != nil {
		t.Fatal(err)
	}
	id := int32(0)
	want := map[dict.Kind]map[int32]bool{}
	use := func(kind dict.Kind) int32 {
		id++
		if want[kind] == nil {
			want[kind] = map[int32]bool{}
		}
		want[kind][id] = true
		return id
	}
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := pool.Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	P, C, T, M, N := dict.Path, dict.Campaign, dict.UTMContent, dict.UTMTerm, dict.EventName
	exec(`insert into events(site_id,retention_class,local_day,ts,visitor_id,session_id,kind,path_id,referrer_id,campaign_id,utm_content_id,utm_term_id,name_id)
values(1,30,$1::timestamptz::date,$1::timestamptz,1,1,1,$2,$3,$4,$5,$6,$7)`, day, use(P), use(dict.Referrer), use(C), use(T), use(M), use(N))
	exec(`insert into sessions(site_id,retention_class,session_id,visitor_id,start,last,local_day,pageviews,events,entry_path,exit_path,campaign_id,utm_content_id,utm_term_id)
values(1,30,1,1,$1::timestamptz,$1::timestamptz,$1::timestamptz::date,1,1,$2,$3,$4,$5,$6)`, day, use(P), use(P), use(C), use(T), use(M))
	for _, table := range []string{"sessions_closed", "custom_closed", "rollup_day_dim", "rollup_month_dim", "rollup_block_dim", "heatmap_cells", "verified_page_sessions", "verified_page_day"} {
		fill(t, pool, table)
	}
	exec(`update sessions_closed set entry_path=$1,exit_path=$2,campaign_id=$3,utm_content_id=$4,utm_term_id=$5,seq=array[$6::int<<2|1,-$7::int]`,
		use(P), use(P), use(C), use(T), use(M), use(P), use(N))
	exec(`update custom_closed set path_id=$1,entry_path=$2,exit_path=$3,campaign_id=$4,event_utm_campaign_id=$5,utm_content_id=$6,event_utm_content_id=$7,utm_term_id=$8,event_utm_term_id=$9,name_id=$10`,
		use(P), use(P), use(P), use(C), use(C), use(T), use(T), use(M), use(M), use(N))
	exec(`update rollup_day_dim set dim=1,value_id=$1`, use(P))
	exec(`update rollup_month_dim set dim=18,value_id=$1`, use(C))
	exec(`update rollup_block_dim set dim=8,value_id=$1`, use(P))
	exec(`update heatmap_cells set path_id=$1`, use(P))
	exec(`update verified_page_sessions set path_id=$1`, use(P))
	exec(`update verified_page_day set path_id=$1`, use(P))

	d := dict.New(pool)
	if _, err := d.GarbageCollect(ctx, 7); err != nil {
		t.Fatal(err)
	}
	rows, err := pool.Query(ctx, `select kind,id,gc_marked_at is null from dict`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var kind dict.Kind
		var id int32
		var kept bool
		if err := rows.Scan(&kind, &id, &kept); err != nil {
			t.Fatal(err)
		}
		if kept != want[kind][id] {
			t.Errorf("kind %d id %d: kept %v, used %v", kind, id, kept, want[kind][id])
		}
	}
	if rows.Err() != nil {
		t.Fatal(rows.Err())
	}
}

// The cleanup neither waits for a day close nor makes the intake wait for one.
func TestGarbageCollectDoesNotNeedTheDayCloseLock(t *testing.T) {
	pool, _ := testpg.New(t)
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `insert into dict(kind,value,created_at) values(0,'/unused',now()-interval '2 days')`); err != nil {
		t.Fatal(err)
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	if _, err := tx.Exec(ctx, `select pg_advisory_xact_lock(7469002)`); err != nil {
		t.Fatal(err)
	}
	if _, err := dict.New(pool).GarbageCollect(ctx, 0); err != nil {
		t.Fatal(err)
	}
	var marked bool
	if err := pool.QueryRow(ctx, `select gc_marked_at is not null from dict where value='/unused'`).Scan(&marked); err != nil || !marked {
		t.Fatalf("marked %v, %v", marked, err)
	}
}

// fill inserts one row with a zero value in each required column.
func fill(t *testing.T, pool *pgxpool.Pool, table string) {
	t.Helper()
	var columns, values string
	if err := pool.QueryRow(context.Background(), `
select string_agg(quote_ident(attname), ','), string_agg(case
  when typcategory='A' then '''{}'''
  when typname='date' then '''2026-10-10''' when typname='timestamptz' then '''2026-10-10'''
  when typcategory='N' then case when attname='retention_class' then '30' else '1' end
  when typname='bytea' then '''\x01''' when typname='bool' then 'false' when typname='jsonb' then '''{}''' else '''x''' end, ',')
from pg_attribute join pg_type on pg_type.oid=atttypid
where attrelid=$1::regclass and attnum>0 and not attisdropped and attnotnull and not atthasdef and attidentity=''`, table).Scan(&columns, &values); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(context.Background(), "insert into "+table+"("+columns+") values("+values+")"); err != nil {
		t.Fatalf("%s: %v", table, err)
	}
}

// A marked name takes up room until it is deleted, so the fill level and the warnings
// count it like the admission does.
func TestFillCountsNamesThatWaitForTheirDeletion(t *testing.T) {
	pool, _ := testpg.New(t)
	ctx := context.Background()
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	level := func() float64 {
		t.Helper()
		for _, names := range health.DimensionDictionaryFill() {
			if names.Kind == dict.Campaign.Label() {
				return names.Fill
			}
		}
		t.Fatal("no fill level")
		return 0
	}
	var logs bytes.Buffer
	d := dict.New(pool, dict.WithMaxEntriesPerKind(101), dict.WithLogger(slog.New(slog.NewTextHandler(&logs, nil))))
	step := func(name string, want float64, warnings int) {
		t.Helper()
		if got := level(); got != want {
			t.Errorf("%s: fill level %v, want %v", name, got, want)
		}
		if got := strings.Count(logs.String(), "dictionary capacity warning"); got != warnings {
			t.Errorf("%s: %d warnings, want %d:\n%s", name, got, warnings, logs.String())
		}
	}
	admitted := func(value string) bool {
		t.Helper()
		ids, err := d.IDsForSite(ctx, 1, dict.Campaign, []string{value})
		if err != nil {
			t.Fatal(err)
		}
		got, _ := d.Value(dict.Campaign, ids[0])
		return got == value
	}
	add := func(first, last int) {
		t.Helper()
		values := make([]string, 0, last-first)
		for i := first; i < last; i++ {
			values = append(values, fmt.Sprintf("campaign-%d", i))
		}
		if _, err := d.IDsForSite(ctx, 1, dict.Campaign, values); err != nil {
			t.Fatal(err)
		}
	}
	collect := func(want int64) {
		t.Helper()
		if deleted, err := d.GarbageCollect(ctx, 30); err != nil || deleted != want {
			t.Fatalf("GarbageCollect() = %d, %v, want %d", deleted, err, want)
		}
	}
	load := func() {
		t.Helper()
		if err := d.Load(ctx); err != nil {
			t.Fatal(err)
		}
	}

	add(0, 79)
	step("79 of 100", 0.79, 0)
	add(79, 100)
	step("full", 1, 2)
	if admitted("new") {
		t.Fatal("a full kind admits a name")
	}
	if _, err := pool.Exec(ctx, `update dict set created_at=now()-interval '2 days'`); err != nil {
		t.Fatal(err)
	}
	collect(0)
	if got := d.Len(dict.Campaign); got != 1 {
		t.Fatalf("%d names in memory after the marking, want only Other", got)
	}
	step("marked", 1, 2)
	load()
	step("marked and loaded", 1, 2)
	if admitted("new") {
		t.Fatal("marked names make room before they are deleted")
	}
	step("marked, after a refused name", 1, 2)

	if _, err := pool.Exec(ctx, `update dict set gc_marked_at=now()-interval '2 days' where gc_marked_at is not null and value<>'campaign-7'`); err != nil {
		t.Fatal(err)
	}
	collect(99)
	step("deleted", 0.01, 2)
	load()
	step("deleted and loaded", 0.01, 2)
	if !admitted("new") {
		t.Fatal("no room after the deletion")
	}
	add(200, 298)
	step("full again on the same day", 1, 2)
}
