package retention_test

import (
	"context"
	"testing"
	"time"

	"supermetry/internal/db"
	"supermetry/internal/feedbackcopy"
	"supermetry/internal/retention"
	"supermetry/internal/testpg"
)

func TestRunDropsExpiredAppEventPartitions(t *testing.T) {
	pool, _ := testpg.New(t)
	ctx := context.Background()
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `insert into orgs(name,slug) values('Org','org');
insert into sites(id,org_id,public_id,name,timezone,retention_class,kind) overriding system value values(1,1,'appret001abc','App','UTC',30,'app')`); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 10, 7, 3, 0, 0, 0, time.UTC)
	if err := db.EnsureAppEventPartitions(ctx, pool, now.AddDate(0, -3, 0), now.AddDate(0, 0, 1)); err != nil {
		t.Fatal(err)
	}
	dropped, err := retention.Run(ctx, pool, now)
	if err != nil {
		t.Fatal(err)
	}
	if !containsPrefix(dropped, "app_events_202607") || !containsPrefix(dropped, "app_events_202608") {
		t.Fatalf("expected July and August app_events partitions dropped, got %v", dropped)
	}
	if containsPrefix(dropped, "app_events_202609") || containsPrefix(dropped, "app_events_202610") {
		t.Fatalf("dropped an unexpired app_events partition: %v", dropped)
	}
}

// Stored feedback gets the hash of its user from these events.
func TestRunKeepsAppEventsWhileFeedbackIsCopied(t *testing.T) {
	pool, _ := testpg.New(t)
	ctx := context.Background()
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 10, 7, 3, 0, 0, 0, time.UTC)
	if err := db.EnsureAppEventPartitions(ctx, pool, now.AddDate(0, -3, 0), now); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `insert into orgs(name,slug) values('Org','org');
insert into sites(id,org_id,public_id,name,timezone,retention_class,kind) overriding system value values(1,1,'appret003abc','App','UTC',30,'app');
update instance_settings set settings='{"app_feedback_user_copy": {"after": 0}}'`); err != nil {
		t.Fatal(err)
	}
	dropped, err := retention.Run(ctx, pool, now)
	if err != nil {
		t.Fatal(err)
	}
	if containsPrefix(dropped, "app_events_") || containsPrefix(dropped, "app_event_bodies_") || !containsPrefix(dropped, "app_event_attachments_") {
		t.Fatalf("dropped %v, want attachments and neither events nor bodies", dropped)
	}
	if err := feedbackcopy.Job(pool).Run(ctx); err != nil {
		t.Fatal(err)
	}
	if dropped, err = retention.Run(ctx, pool, now); err != nil || !containsPrefix(dropped, "app_events_") || !containsPrefix(dropped, "app_event_bodies_") {
		t.Fatalf("dropped after the copy: %v (%v)", dropped, err)
	}
}

func TestRunDropsTheOthersWhenTheFeedbackCopyCannotBeRead(t *testing.T) {
	pool, _ := testpg.New(t)
	ctx := context.Background()
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 10, 7, 3, 0, 0, 0, time.UTC)
	if err := db.EnsureAppEventPartitions(ctx, pool, now.AddDate(0, -3, 0), now); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `insert into orgs(name,slug) values('Org','org');
insert into sites(id,org_id,public_id,name,timezone,retention_class,kind) overriding system value values(1,1,'appret005abc','App','UTC',30,'app');
update instance_settings set settings='{"app_feedback_user_copy": {"after": 0, "started": "soon"}}';
create function refuse_settings() returns trigger language plpgsql as $$ begin raise exception 'refused'; end $$;
create trigger refuse_settings before update on instance_settings for each row execute function refuse_settings()`); err != nil {
		t.Fatal(err)
	}
	dropped, err := retention.Run(ctx, pool, now)
	if err != nil || containsPrefix(dropped, "app_events_") || containsPrefix(dropped, "app_event_bodies_") || !containsPrefix(dropped, "app_event_attachments_") {
		t.Fatalf("dropped %v (%v), want attachments and neither events nor bodies", dropped, err)
	}
	// Without the error, a start that is no time counts from now.
	if _, err := pool.Exec(ctx, `drop trigger refuse_settings on instance_settings`); err != nil {
		t.Fatal(err)
	}
	if dropped, err = retention.Run(ctx, pool, now); err != nil || containsPrefix(dropped, "app_events_") {
		t.Fatalf("dropped with a new start: %v (%v), want no events", dropped, err)
	}
	if dropped, err = retention.Run(ctx, pool, now.Add(feedbackcopy.MaxWait)); err != nil || !containsPrefix(dropped, "app_events_") || !containsPrefix(dropped, "app_event_bodies_") {
		t.Fatalf("dropped at the limit: %v (%v), want events and bodies", dropped, err)
	}
}

func TestRunKeepsAppEventsForTheFeedbackCopyAtMostSevenDays(t *testing.T) {
	pool, _ := testpg.New(t)
	ctx := context.Background()
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 10, 7, 3, 0, 0, 0, time.UTC)
	if err := db.EnsureAppEventPartitions(ctx, pool, now.AddDate(0, -3, 0), now); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `insert into orgs(name,slug) values('Org','org');
insert into sites(id,org_id,public_id,name,timezone,retention_class,kind) overriding system value values(1,1,'appret004abc','App','UTC',30,'app');
insert into app_feedback(site_id,at,message) values(1,'2026-10-01T00:00:00Z','old');
update instance_settings set settings='{"app_feedback_user_copy": {"after": 0}}'`); err != nil {
		t.Fatal(err)
	}
	for _, at := range []time.Time{now, now.Add(feedbackcopy.MaxWait - time.Second)} {
		dropped, err := retention.Run(ctx, pool, at)
		if err != nil || containsPrefix(dropped, "app_events_") || containsPrefix(dropped, "app_event_bodies_") {
			t.Fatalf("dropped at %s: %v (%v), want neither events nor bodies", at, dropped, err)
		}
	}
	end := now.Add(feedbackcopy.MaxWait)
	dropped, err := retention.Run(ctx, pool, end)
	if err != nil || !containsPrefix(dropped, "app_events_") || !containsPrefix(dropped, "app_event_bodies_") {
		t.Fatalf("dropped at the limit: %v (%v), want events and bodies", dropped, err)
	}
	if open, started, err := feedbackcopy.Open(ctx, pool, end); err != nil || !open || !started.Equal(now) {
		t.Fatalf("copy after the limit: open %v, started %s, %v", open, started, err)
	}
	if err := feedbackcopy.Job(pool).Run(ctx); err != nil {
		t.Fatal(err)
	}
	if open, _, err := feedbackcopy.Open(ctx, pool, end); err != nil || open {
		t.Fatalf("copy with what is left: open %v, %v", open, err)
	}
}

func TestRunKeepsAppEventsWhenASiteKeepsForever(t *testing.T) {
	pool, _ := testpg.New(t)
	ctx := context.Background()
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `insert into orgs(name,slug) values('Org','org');
insert into sites(id,org_id,public_id,name,timezone,retention_class,kind) overriding system value values(1,1,'appret002abc','App','UTC',0,'app')`); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 10, 7, 3, 0, 0, 0, time.UTC)
	if err := db.EnsureAppEventPartitions(ctx, pool, now.AddDate(0, -3, 0), now); err != nil {
		t.Fatal(err)
	}
	dropped, err := retention.Run(ctx, pool, now)
	if err != nil {
		t.Fatal(err)
	}
	if containsPrefix(dropped, "app_events_") {
		t.Fatalf("forever retention must keep app_events: %v", dropped)
	}
}

func TestRunDeletesExpiredAppRollupsAndEraseRemovesThem(t *testing.T) {
	pool, _ := testpg.New(t)
	ctx := context.Background()
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `insert into orgs(name,slug) values('Org','org');
insert into sites(id,org_id,public_id,name,timezone,retention_class,kind) overriding system value values
 (1,1,'appret003abc','App','UTC',30,'app'), (2,1,'appret004abc','Forever','UTC',0,'app');
insert into app_issues(id,site_id,fingerprint,kind,first_seen,last_seen) overriding system value values
 (1,1,'a','crash',now(),now()), (2,2,'b','crash',now(),now())`); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 10, 7, 3, 0, 0, 0, time.UTC)
	if err := db.EnsureAppActiveDayPartitions(ctx, pool, time.Date(2026, 8, 1, 0, 0, 0, 0, time.UTC), time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)); err != nil {
		t.Fatal(err)
	}
	for _, site := range []int{1, 2} {
		for _, day := range []string{"2026-08-01", "2026-10-06"} {
			for _, q := range []string{
				`insert into app_active_day(site_id,day,visitor_id,events,screens,sessions,engagement_ms) values($1::int,$2::date,9,0,1,1,0)`,
				`insert into app_issue_daily(site_id,issue_id,day,events) values($1::int,$1::int,$2::date,1)`,
				`insert into app_release_daily(site_id,day,release,platform,events) values($1::int,$2::date,'1.0','linux',1)`,
				`insert into app_session_daily(site_id,day,release,environment,platform,sessions) values($1::int,$2::date,'1.0','production','linux',1)`,
				`insert into app_issue_hourly(site_id,issue_id,hour,events) values($1::int,$1::int,$2::date + time '05:00',1)`,
				`insert into app_client_reports(site_id,day,reason,category,quantity) values($1::int,$2::date,'sample_rate','error',1)`,
				`insert into span_hourly(site_id,local_hour,is_segment,name,op,group_hash,release,environment,platform,count,errors,sum_us,buckets,bucket_counts) values($1::int,$2::date + time '05:00',true,'t','o',0,'','','',1,0,1,'{1}','{1}')`,
				`insert into span_hour_state(site_id,local_hour,status) values($1::int,$2::date + time '05:00','done')`,
			} {
				if _, err := pool.Exec(ctx, q, site, day); err != nil {
					t.Fatal(err)
				}
			}
		}
	}
	if _, err := pool.Exec(ctx, `insert into span_groups(site_id,group_hash,op,description) values(1,5,'db.query','q')`); err != nil {
		t.Fatal(err)
	}
	if _, err := retention.Run(ctx, pool, now); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"app_issue_daily", "app_release_daily", "app_session_daily", "app_issue_hourly", "app_client_reports", "app_active_day", "span_hourly", "span_hour_state"} {
		var s1, s2 int
		if err := pool.QueryRow(ctx, `select count(*) filter (where site_id=1), count(*) filter (where site_id=2) from `+table).Scan(&s1, &s2); err != nil {
			t.Fatal(err)
		}
		if s1 != 1 || s2 != 2 {
			t.Fatalf("%s: site 1 has %d rows (want 1), forever site has %d (want 2)", table, s1, s2)
		}
	}
	if err := retention.Erase(ctx, pool, 1, 10, 0); err != nil {
		t.Fatal(err)
	}
	for _, table := range []string{"app_issue_daily", "app_release_daily", "app_session_daily", "app_issue_hourly", "app_client_reports", "app_active_day", "span_hourly", "span_hour_state", "span_groups"} {
		var n int
		if err := pool.QueryRow(ctx, `select count(*) from `+table+` where site_id=1`).Scan(&n); err != nil || n != 0 {
			t.Fatalf("%s rows left after erase: %d %v", table, n, err)
		}
	}
}

func TestRunDropsExpiredAppEventBodyPartitions(t *testing.T) {
	pool, _ := testpg.New(t)
	ctx := context.Background()
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `insert into orgs(name,slug) values('Org','org');
insert into sites(id,org_id,public_id,name,timezone,retention_class,kind) overriding system value values(1,1,'appbod001abc','App','UTC',365,'app')`); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 10, 7, 3, 0, 0, 0, time.UTC)
	if err := db.EnsureAppEventPartitions(ctx, pool, now.AddDate(0, -3, 0), now.AddDate(0, 0, 1)); err != nil {
		t.Fatal(err)
	}
	dropped, err := retention.Run(ctx, pool, now)
	if err != nil {
		t.Fatal(err)
	}
	// Bodies live 30 days even though the project keeps events for a year.
	if !containsPrefix(dropped, "app_event_bodies_202607") || !containsPrefix(dropped, "app_event_bodies_202608") {
		t.Fatalf("expected July and August bodies dropped, got %v", dropped)
	}
	if !containsPrefix(dropped, "app_event_attachments_202607") || !containsPrefix(dropped, "app_event_attachments_202608") || containsPrefix(dropped, "app_event_attachments_202610") {
		t.Fatalf("attachments must follow the body retention, got %v", dropped)
	}
	if containsPrefix(dropped, "app_event_bodies_202609") || containsPrefix(dropped, "app_event_bodies_202610") || containsPrefix(dropped, "app_events_") {
		t.Fatalf("dropped too much: %v", dropped)
	}
}

func TestRunDropsExpiredAppSessionPartitionsAndEraseRemovesRows(t *testing.T) {
	pool, _ := testpg.New(t)
	ctx := context.Background()
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `insert into orgs(name,slug) values('Org','org');
insert into sites(id,org_id,public_id,name,timezone,retention_class,kind) overriding system value values(1,1,'appses001abc','App','UTC',30,'app')`); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 10, 7, 3, 0, 0, 0, time.UTC)
	if err := db.EnsureAppEventPartitions(ctx, pool, now.AddDate(0, -3, 0), now.AddDate(0, 0, 1)); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `insert into app_sessions(site_id,started,session_hash,release,status,updated_at)
values (1,'2026-10-06T00:00:00Z','\x01','1.0','ok',now())`); err != nil {
		t.Fatal(err)
	}
	dropped, err := retention.Run(ctx, pool, now)
	if err != nil {
		t.Fatal(err)
	}
	if !containsPrefix(dropped, "app_sessions_202607") || !containsPrefix(dropped, "app_sessions_202608") {
		t.Fatalf("expected July and August sessions dropped, got %v", dropped)
	}
	if containsPrefix(dropped, "app_sessions_202610") {
		t.Fatalf("dropped the current month: %v", dropped)
	}
	if err := retention.Erase(ctx, pool, 1, 10, 0); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := pool.QueryRow(ctx, `select count(*) from app_sessions where site_id=1`).Scan(&n); err != nil || n != 0 {
		t.Fatalf("app_sessions rows left after erase: %d %v", n, err)
	}
}
