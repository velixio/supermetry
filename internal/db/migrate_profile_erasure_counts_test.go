package db

import (
	"context"
	"testing"

	"supermetry/internal/testpg"
)

func TestProfileErasureCountsMigrationClearsFinishedWorkLists(t *testing.T) {
	t.Parallel()
	pool, _ := testpg.New(t)
	ctx := context.Background()
	migrations, err := loadMigrations()
	if err != nil {
		t.Fatal(err)
	}
	conn, err := pool.Acquire(ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, migration := range migrations {
		if migration.version >= 334 {
			break
		}
		if err := applyMigration(ctx, conn, migration); err != nil {
			conn.Release()
			t.Fatal(err)
		}
	}
	conn.Release()
	if _, err := pool.Exec(ctx, `
		with org as (insert into orgs(name,slug) values ('Counts','counts') returning id),
		site as (insert into sites(org_id,public_id,name,timezone,retention_class) select id,'countsite001','Counts','UTC',30 from org returning id),
		request as (
			insert into profile_erasure_requests(site_id,profile_id,external_hash,status,requested_by,completed_at)
			select id,n,decode(repeat('0'||n,32),'hex'),(array['done','running','failed'])[n],'user:1',case when n=1 then now() end
			from site cross join generate_series(1,3) n returning id
		)
		insert into profile_erasure_sessions(request_id,session_id,visitor_id,local_day,first_ts,last_ts)
		select id,1,1,'2026-08-03',now(),now() from request`); err != nil {
		t.Fatal(err)
	}
	if err := Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	var kept string
	var known int
	if err := pool.QueryRow(ctx, `
		select (select string_agg(r.status,' ' order by r.status) from profile_erasure_sessions k join profile_erasure_requests r on r.id=k.request_id where not k.trimmed),
		       (select count(*) from profile_erasure_requests where num_nonnulls(custom_events_kept,shared_sessions_kept)>0)`).Scan(&kept, &known); err != nil {
		t.Fatal(err)
	}
	if kept != "failed running" || known != 0 {
		t.Fatalf("work lists kept for %q, %d requests claim known counts; want unfinished ones only and none", kept, known)
	}
}
