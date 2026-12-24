package closer_test

import (
	"context"
	"math"
	"testing"

	"supermetry/internal/closer"
	"supermetry/internal/db"
	"supermetry/internal/testpg"
)

// The time on one page is a sum of reports and can be more than an integer holds.
func TestCloseDayWithVeryLongTimeOnPage(t *testing.T) {
	pool, _ := testpg.New(t)
	ctx := context.Background()
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	day := utc(2026, 11, 7, 0, 0)
	if err := db.EnsurePartitions(ctx, pool, day, utc(2026, 11, 9, 0, 0)); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `
insert into sessions (site_id,retention_class,session_id,visitor_id,start,last,local_day,entry_path,exit_path,pageviews,events,bounce)
values (1,30,107,1007,'2026-11-07 12:00Z','2026-11-07 12:03Z','2026-11-07',1,1,1,0,true),
       (1,30,108,1008,'2026-11-07 12:00Z','2026-11-07 12:03Z','2026-11-07',1,1,1,0,true);
insert into events (site_id,retention_class,local_day,ts,visitor_id,session_id,kind,path_id,engagement_ms)
values (1,30,'2026-11-07','2026-11-07 12:00Z',1007,107,0,1,0),
       (1,30,'2026-11-07','2026-11-07 12:01Z',1007,107,2,1,2147483647),
       (1,30,'2026-11-07','2026-11-07 12:02Z',1007,107,2,1,2147483647),
       (1,30,'2026-11-07','2026-11-07 12:00Z',1008,108,0,1,0),
       (1,30,'2026-11-07','2026-11-07 12:01Z',1008,108,2,1,9000)`); err != nil {
		t.Fatal(err)
	}
	if _, err := closer.CloseDay(ctx, pool, []int32{1}, day); err != nil {
		t.Fatal(err)
	}
	for session, want := range map[int64]int32{107: math.MaxInt32, 108: 9000} {
		var got int32
		if err := pool.QueryRow(ctx, `select seq_engage[1] from sessions_closed where session_id=$1`, session).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Errorf("session %d: %d ms on the page, want %d", session, got, want)
		}
	}
}
