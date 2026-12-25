package db

import (
	"context"
	"testing"
	"time"

	"supermetry/internal/testpg"
)

func TestCheckinStartMigrationKeepsRunningJobs(t *testing.T) {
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
		if migration.version < 341 {
			if err := applyMigration(ctx, conn, migration); err != nil {
				conn.Release()
				t.Fatal(err)
			}
		}
	}
	conn.Release()
	if err := EnsureAppEventPartitions(ctx, pool, time.Now().AddDate(0, -1, 0), time.Now().AddDate(0, 1, 0)); err != nil {
		t.Fatal(err)
	}
	// Monitor 1: a late run took over a missed row. 2: a normal run. 3: a late run, and
	// a newer check-in. 4: a run of long ago.
	if _, err := pool.Exec(ctx, `insert into orgs(name,slug) values('Org','org');
insert into sites(id,org_id,public_id,name,timezone,retention_class,kind) overriding system value values(7,1,'appsite00001','App','UTC',30,'app');
insert into app_monitors(site_id,slug,schedule_type,schedule,last_checkin_at)
  select 7, 'm'||n, 'crontab', '0 2 * * *', date_trunc('hour', now()) - case n when 4 then interval '72 hours' else interval '10 minutes' end from generate_series(1,4) n;
insert into app_checkins(site_id,monitor_id,ts,checkin_id,status)
  select 7, m, date_trunc('hour', now()) - ago::interval, gen_random_uuid(), status
  from (values (1,'20 minutes','in_progress'),(2,'10 minutes','in_progress'),(3,'20 minutes','in_progress'),(3,'10 minutes','ok'),(4,'72 hours','in_progress')) v(m,ago,status)`); err != nil {
		t.Fatal(err)
	}
	if err := Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	var got string
	if err := pool.QueryRow(ctx, `select string_agg(monitor_id||' '||status||' '||coalesce(extract(epoch from started_at-ts)::int::text,'-'), ', ' order by monitor_id, ts) from app_checkins`).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if want := "1 in_progress 600, 2 in_progress -, 3 in_progress -, 3 ok -, 4 timeout -"; got != want {
		t.Fatalf("check-ins = %s, want %s", got, want)
	}
}
