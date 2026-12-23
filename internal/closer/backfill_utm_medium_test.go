package closer_test

import (
	"context"
	"testing"
	"time"

	"supermetry/internal/closer"
	"supermetry/internal/db"
	"supermetry/internal/testpg"
)

// The closed tables have one partition per month, and the first row of every
// partition has the same ctid. Only the tagged row of October needs the
// backfill; the first rows of the other months must stay as they are.
func TestBackfillUTMMediumLeavesOtherMonthsAlone(t *testing.T) {
	pool, _ := testpg.New(t)
	ctx := context.Background()
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if err := db.EnsurePartitions(ctx, pool, utc(2026, 10, 7, 0, 0), utc(2026, 12, 8, 0, 0)); err != nil {
		t.Fatal(err)
	}
	// October: tagged, not filled yet. November: not tagged. December: tagged,
	// with a raw medium (13) that differs from the derived one (11).
	if _, err := pool.Exec(ctx, `
insert into sessions (site_id,retention_class,session_id,visitor_id,start,last,local_day,entry_path,exit_path,
  source_id,utm_source_id,medium_id,utm_medium_id,campaign_id,pageviews,events,bounce)
values
 (1,30,107,1007,'2026-10-07 12:00Z','2026-10-07 12:03Z','2026-10-07',1,1,10,10,11,0,0,1,1,false),
 (1,30,108,1008,'2026-11-07 12:00Z','2026-11-07 12:03Z','2026-11-07',1,1,20,0,21,0,0,1,1,false),
 (1,30,109,1009,'2026-12-07 12:00Z','2026-12-07 12:03Z','2026-12-07',1,1,10,10,11,13,0,1,1,false);
insert into events (site_id,retention_class,local_day,ts,visitor_id,session_id,kind,name_id,path_id,
  source_id,utm_source_id,medium_id,utm_medium_id)
values
 (1,30,'2026-10-07','2026-10-07 12:00Z',1007,107,0,0,1,10,10,11,0),
 (1,30,'2026-10-07','2026-10-07 12:01Z',1007,107,1,30,1,10,10,11,0),
 (1,30,'2026-11-07','2026-11-07 12:00Z',1008,108,0,0,1,20,0,21,0),
 (1,30,'2026-11-07','2026-11-07 12:01Z',1008,108,1,30,1,20,0,21,0),
 (1,30,'2026-12-07','2026-12-07 12:00Z',1009,109,0,0,1,10,10,11,13),
 (1,30,'2026-12-07','2026-12-07 12:01Z',1009,109,1,30,1,10,10,11,13)`); err != nil {
		t.Fatal(err)
	}
	for _, month := range []time.Month{10, 11, 12} {
		if _, err := closer.CloseDay(ctx, pool, []int32{1}, utc(2026, month, 7, 0, 0)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := pool.Exec(ctx, `update custom_closed set event_raw_utm_medium_id=null where day='2026-10-07'`); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"sessions_closed", "custom_closed"} {
		// Closing a day may rewrite its rows; compact them to the first position.
		if _, err := pool.Exec(ctx, `vacuum full `+table); err != nil {
			t.Fatal(err)
		}
		var rows, positions int
		if err := pool.QueryRow(ctx, `select count(*), count(distinct ctid) from `+table).Scan(&rows, &positions); err != nil {
			t.Fatal(err)
		}
		if rows != 3 || positions != 1 {
			t.Fatalf("%s: %d rows at %d positions, want 3 at the same one", table, rows, positions)
		}
	}
	state := func(query string) string {
		t.Helper()
		var got string
		if err := pool.QueryRow(ctx, query).Scan(&got); err != nil {
			t.Fatal(err)
		}
		return got
	}
	const sessions = `select string_agg(utm_medium_id::text, ' ' order by day) from sessions_closed`
	const custom = `select string_agg(utm_medium_id::text||'/'||coalesce(event_raw_utm_medium_id::text,'-'), ' ' order by day) from custom_closed`
	t.Logf("before: sessions %s, custom events %s", state(sessions), state(custom))

	result, err := closer.BackfillUTMMedium(ctx, pool, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	if result.Sessions != 1 || result.Custom != 1 || result.CustomEvent != 1 {
		t.Errorf("changed rows = %+v, want 1 in each step", result)
	}
	if got, want := state(sessions), "11 0 13"; got != want {
		t.Errorf("sessions by month = %s, want %s", got, want)
	}
	if got, want := state(custom), "11/11 0/0 13/13"; got != want {
		t.Errorf("custom events by month = %s, want %s", got, want)
	}

	// The step for custom events moved the October row before the event step ran.
	// Run again with only the event's medium missing, so that the event step
	// meets the rows at the same position too.
	for _, query := range []string{
		`update custom_closed set event_raw_utm_medium_id=null where day='2026-10-07'`,
		`vacuum full custom_closed`,
	} {
		if _, err := pool.Exec(ctx, query); err != nil {
			t.Fatal(err)
		}
	}
	if got := state(`select count(distinct ctid)::text from custom_closed`); got != "1" {
		t.Fatalf("custom events at %s positions, want 1", got)
	}
	if _, err := closer.BackfillUTMMedium(ctx, pool, 0, nil); err != nil {
		t.Fatal(err)
	}
	if got, want := state(custom), "11/11 0/0 13/13"; got != want {
		t.Errorf("custom events by month after the event step = %s, want %s", got, want)
	}
}
