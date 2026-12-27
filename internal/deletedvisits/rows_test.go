package deletedvisits_test

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"supermetry/internal/closer"
	"supermetry/internal/db"
	"supermetry/internal/deletedvisits"
	"supermetry/internal/testpg"
)

// Two people used the browser in visit 1, only the deleted one in visit 2.
func TestDeleteRowsLeavesAVisitThatNamesSomeoneElse(t *testing.T) {
	for name, want := range map[string]struct {
		erasure          bool
		events, sessions string
	}{
		"deletion of a profile": {true, "1", "1"},
		"data purge":            {false, "", ""},
	} {
		t.Run(name, func(t *testing.T) {
			pool, _ := testpg.New(t)
			ctx := context.Background()
			if err := db.Migrate(ctx, pool); err != nil {
				t.Fatal(err)
			}
			day := time.Date(2026, 11, 17, 0, 0, 0, 0, time.UTC)
			if err := db.EnsurePartitions(ctx, pool, day, day.AddDate(0, 0, 1)); err != nil {
				t.Fatal(err)
			}
			if _, err := pool.Exec(ctx, `
				insert into orgs(id,name,slug) overriding system value values (1,'Org','org');
				insert into sites(id,org_id,public_id,name,timezone,retention_class) overriding system value values (1,1,'rows00000001','Site','UTC',30);
				insert into profiles(id,site_id,external_id,first_seen_at,last_seen_at) overriding system value values (7,1,'gone',now(),now()),(8,1,'stays',now(),now());
				insert into events(site_id,retention_class,local_day,ts,visitor_id,session_id,kind,profile_id)
					select 1,30,'2026-11-17','2026-11-17T09:00:00Z',v,v,0,p from (values (1,7),(1,8),(1,null),(2,7),(2,null)) e(v,p);
				insert into sessions(site_id,retention_class,session_id,visitor_id,start,last,local_day)
					select 1,30,v,v,'2026-11-17T09:00:00Z','2026-11-17T09:00:00Z','2026-11-17' from (values (1),(2)) s(v)`); err != nil {
				t.Fatal(err)
			}
			var erasure int64
			if err := pool.QueryRow(ctx, `insert into profile_erasure_requests(site_id,profile_id,external_hash,status,requested_by,completed_at)
				values (1,7,sha256('gone'),'done','user:1',now()) returning id`).Scan(&erasure); err != nil {
				t.Fatal(err)
			}
			if !want.erasure {
				erasure = 0
			}
			at := day.Add(9 * time.Hour)
			if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
				return deletedvisits.DeleteRows(ctx, tx, 1, []deletedvisits.Visit{{ID: 1, Day: day, First: at, Last: at, Erasure: erasure}, {ID: 2, Day: day, First: at, Last: at, Erasure: erasure}})
			}); err != nil {
				t.Fatal(err)
			}
			var events, sessions string
			var nameless int
			if err := pool.QueryRow(ctx, `select (select coalesce(string_agg(session_id::text,' '),'') from events), (select coalesce(string_agg(session_id::text,' '),'') from sessions),
				(select count(*) from events where profile_id is distinct from 8)`).Scan(&events, &sessions, &nameless); err != nil {
				t.Fatal(err)
			}
			if events != want.events || sessions != want.sessions || nameless != 0 {
				t.Errorf("events of %q, visits %q, %d events not of the other person; want %q, %q and none", events, sessions, nameless, want.events, want.sessions)
			}
		})
	}
}

// The events of visits 1 and 2 have expired. Closed visit 1 is of someone else. Visit 3 is
// of two people who were both deleted.
func TestDeleteRowsLeavesAClosedVisitOfSomeoneElse(t *testing.T) {
	pool, _ := testpg.New(t)
	ctx := context.Background()
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	day := time.Date(2026, 11, 17, 0, 0, 0, 0, time.UTC)
	if err := db.EnsurePartitions(ctx, pool, day, day.AddDate(0, 0, 1)); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `
		insert into orgs(id,name,slug) overriding system value values (1,'Org','org');
		insert into sites(id,org_id,public_id,name,timezone,retention_class) overriding system value values (1,1,'rows00000001','Site','UTC',30);
		insert into profiles(id,site_id,external_id,first_seen_at,last_seen_at) overriding system value
			values (7,1,'gone',now(),now()),(8,1,'stays',now(),now()),(9,1,'gone too',now(),now());
		insert into sessions_closed(site_id,day,visitor_id,session_id,pageviews,custom,duration_ms,engagement_ms,vd_n,flags,seq,seq_engage,seq_scroll,profile_id)
			select 1,'2026-11-17',v,v,1,0,0,0,1,0,'{}','{}','{}',p from (values (1,8),(2,7),(3,9)) s(v,p);
		insert into events(site_id,retention_class,local_day,ts,visitor_id,session_id,kind,profile_id)
			select 1,30,'2026-11-17','2026-11-17T09:00:00Z',3,3,0,p from unnest(array[7,9]) p;
		insert into profile_erasure_requests(id,site_id,profile_id,external_hash,status,requested_by,completed_at) overriding system value
			values (1,1,7,sha256('gone'),'done','user:1',now()),(2,1,9,sha256('gone too'),'done','user:1',now())`); err != nil {
		t.Fatal(err)
	}
	at := day.Add(9 * time.Hour)
	var visits []deletedvisits.Visit
	for _, visit := range [][2]int64{{1, 1}, {2, 1}, {3, 1}, {3, 2}} {
		visits = append(visits, deletedvisits.Visit{ID: visit[0], Day: day, First: at, Last: at, Erasure: visit[1]})
	}
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		return deletedvisits.DeleteRows(ctx, tx, 1, visits)
	}); err != nil {
		t.Fatal(err)
	}
	var closed string
	var events int
	if err := pool.QueryRow(ctx, `select (select coalesce(string_agg(session_id::text,' ' order by session_id),'') from sessions_closed),(select count(*) from events)`).Scan(&closed, &events); err != nil || closed != "1" || events != 0 {
		t.Errorf("closed visits %q and %d events are left, %v; want visit 1 and none", closed, events, err)
	}
}

// A visitor came twice and is counted by the first visit. That one is deleted when the raw events of
// the day have expired, so the day is closed again from what is kept.
func TestDeleteRowsKeepsTheVisitorOfAnotherVisit(t *testing.T) {
	pool, _ := testpg.New(t)
	ctx := t.Context()
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	day := time.Date(2026, 11, 17, 0, 0, 0, 0, time.UTC)
	if err := db.EnsurePartitions(ctx, pool, day.AddDate(0, 0, -1), day.AddDate(0, 0, 3)); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `
		insert into events(site_id,retention_class,local_day,ts,visitor_id,session_id,kind,path_id)
			select 1,30,'2026-11-17','2026-11-17T08:00:00Z'::timestamptz+v*interval '1 hour',5,v,0,3 from generate_series(1,2) v;
		insert into sessions(site_id,retention_class,session_id,visitor_id,start,last,local_day,entry_path,exit_path,pageviews)
			select 1,30,v,5,'2026-11-17T08:00:00Z'::timestamptz+v*interval '1 hour','2026-11-17T08:00:00Z'::timestamptz+v*interval '1 hour','2026-11-17',3,3,1 from generate_series(1,2) v`); err != nil {
		t.Fatal(err)
	}
	closeDay := func(want string) {
		t.Helper()
		if _, err := closer.CloseDay(ctx, pool, []int32{1}, day); err != nil {
			t.Fatal(err)
		}
		var got string
		if err := pool.QueryRow(ctx, `select concat_ws(' ',visitors,visits,(select sum(visitors) from rollup_day_dim where dim=7)) from rollup_day`).Scan(&got); err != nil || got != want {
			t.Errorf("visitors, visits, visitors by entry page: %s, %v; want %s", got, err, want)
		}
	}
	closeDay("1 2 1")
	if _, err := pool.Exec(ctx, `delete from events; delete from sessions`); err != nil {
		t.Fatal(err)
	}
	at := day.Add(9 * time.Hour)
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		return deletedvisits.DeleteRows(ctx, tx, 1, []deletedvisits.Visit{{ID: 1, Day: day, First: at, Last: at}})
	}); err != nil {
		t.Fatal(err)
	}
	closeDay("1 1 1")
}

// The visits that are left of a day with final totals are deleted like all others, but the
// day is not closed again: that would count what is left.
func TestDeleteRowsLeavesFinalTotals(t *testing.T) {
	pool, _ := testpg.New(t)
	ctx := t.Context()
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	day := time.Date(2026, 11, 17, 0, 0, 0, 0, time.UTC)
	if err := db.EnsurePartitions(ctx, pool, day, day.AddDate(0, 0, 1)); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `
		insert into sessions_closed(site_id,day,visitor_id,session_id,pageviews,custom,duration_ms,engagement_ms,vd_n,flags,seq,seq_engage,seq_scroll)
			select 1,'2026-11-17',v,v,1,0,0,0,1,0,'{}','{}','{}' from generate_series(1,2) v;
		insert into day_close(site_id,day,status,version,detail_removed_at) values (1,'2026-11-16','done',1,null),(1,'2026-11-17','done',1,now())`); err != nil {
		t.Fatal(err)
	}
	at := day.Add(9 * time.Hour)
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		return deletedvisits.DeleteRows(ctx, tx, 1, []deletedvisits.Visit{{ID: 1, Day: day, First: at, Last: at}})
	}); err != nil {
		t.Fatal(err)
	}
	var closed, again string
	if err := pool.QueryRow(ctx, `select (select string_agg(session_id::text,' ') from sessions_closed),(select string_agg(day::text,' ') from dirty_day)`).Scan(&closed, &again); err != nil || closed != "2" || again != "2026-11-16" {
		t.Errorf("closed visits %q, days to close again %q, %v; want 2 and 2026-11-16", closed, again, err)
	}
}
