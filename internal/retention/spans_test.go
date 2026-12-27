package retention_test

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/db"
	"supermetry/internal/retention"
	"supermetry/internal/spanrollup"
	"supermetry/internal/testpg"
)

func spansFixture(t *testing.T, settings string) (*pgxpool.Pool, time.Time) {
	t.Helper()
	pool, _ := testpg.New(t)
	ctx := context.Background()
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `insert into orgs(name,slug) values('Org','org')`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `insert into sites(id,org_id,public_id,name,timezone,retention_class,kind,settings) overriding system value
		values(1,1,'appspan001ab','App','UTC',30,'app',$1::jsonb)`, settings); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 11, 18, 3, 0, 0, 0, time.UTC)
	if err := db.EnsureDailyPartitions(ctx, pool, "spans", now.AddDate(0, 0, -20), now.AddDate(0, 0, 1)); err != nil {
		t.Fatal(err)
	}
	return pool, now
}

func TestRunDropsExpiredSpanPartitions(t *testing.T) {
	pool, now := spansFixture(t, `{}`)
	dropped, err := retention.Run(context.Background(), pool, now)
	if err != nil {
		t.Fatal(err)
	}
	// 14 days plus one day of slack: the cutoff is 2026-11-03 03:00, so
	// 2026-11-02 is the newest dropped day and 2026-11-03 stays.
	if !containsPrefix(dropped, "spans_20261102") || !containsPrefix(dropped, "spans_20261029") {
		t.Fatalf("expected old span days dropped, got %v", dropped)
	}
	if containsPrefix(dropped, "spans_20261103") || containsPrefix(dropped, "spans_20261118") {
		t.Fatalf("dropped an unexpired span day: %v", dropped)
	}
}

func TestRunShortensSpanRetentionWhenEveryProjectAsks(t *testing.T) {
	pool, now := spansFixture(t, `{"app":{"span_retention_days":3}}`)
	dropped, err := retention.Run(context.Background(), pool, now)
	if err != nil {
		t.Fatal(err)
	}
	if !containsPrefix(dropped, "spans_20261113") || containsPrefix(dropped, "spans_20261114") {
		t.Fatalf("3 + 1 days: want 11-13 dropped and 11-14 kept, got %v", dropped)
	}
}

func TestEraseRemovesSpans(t *testing.T) {
	pool, now := spansFixture(t, `{}`)
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `insert into sites(id,org_id,public_id,name,timezone,retention_class,kind) overriding system value
		values(2,1,'appspan002ab','Other','UTC',30,'app')`); err != nil {
		t.Fatal(err)
	}
	for _, site := range []int{1, 2} {
		if _, err := pool.Exec(ctx, `insert into spans(site_id,start_ts,duration_us,bucket,trace_id,span_id,segment_id,is_segment,name)
			values($1,$2,10,1,decode(repeat('01',16),'hex'),decode(repeat('02',8),'hex'),decode(repeat('02',8),'hex'),true,'t')`, site, now); err != nil {
			t.Fatal(err)
		}
	}
	if err := retention.Erase(ctx, pool, 1, 10, 0); err != nil {
		t.Fatal(err)
	}
	var one, two int
	if err := pool.QueryRow(ctx, `select count(*) filter (where site_id=1), count(*) filter (where site_id=2) from spans`).Scan(&one, &two); err != nil || one != 0 || two != 1 {
		t.Fatalf("after erase: site1=%d site2=%d %v", one, two, err)
	}
}

func TestRunDropsExpiredMetricPartitions(t *testing.T) {
	pool, now := spansFixture(t, `{}`)
	if err := db.EnsureDailyPartitions(context.Background(), pool, "metric_points", now.AddDate(0, 0, -20), now.AddDate(0, 0, 1)); err != nil {
		t.Fatal(err)
	}
	dropped, err := retention.Run(context.Background(), pool, now)
	if err != nil {
		t.Fatal(err)
	}
	if !containsPrefix(dropped, "metric_points_20261102") || !containsPrefix(dropped, "metric_points_20261029") {
		t.Fatalf("expected old metric days dropped, got %v", dropped)
	}
	if containsPrefix(dropped, "metric_points_20261103") || containsPrefix(dropped, "metric_points_20261118") {
		t.Fatalf("dropped an unexpired metric day: %v", dropped)
	}
}

func TestRunFinishesPendingSpanHoursBeforeDrop(t *testing.T) {
	pool, now := spansFixture(t, `{}`)
	ctx := t.Context()
	h := now.AddDate(0, 0, -18)
	if _, err := pool.Exec(ctx, `insert into spans(site_id,start_ts,duration_us,bucket,trace_id,span_id,segment_id,is_segment,name)
values(1,$1,10,1,decode(repeat('01',16),'hex'),decode(repeat('02',8),'hex'),decode(repeat('02',8),'hex'),true,'items')`, h); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `insert into span_hour_state(site_id,local_hour,status) values(1,$1,'dirty')`, h); err != nil {
		t.Fatal(err)
	}
	dropped, err := retention.Run(ctx, pool, now)
	if err != nil || !containsPrefix(dropped, "spans_20261031") {
		t.Fatalf("dropped %v: %v", dropped, err)
	}
	var n int64
	if err := pool.QueryRow(ctx, `select count from span_hourly where site_id=1 and local_hour=$1 and is_segment and name='items'`, h).Scan(&n); err != nil || n != 1 {
		t.Fatalf("count %d: %v", n, err)
	}
}

func TestRecreatedSpanPartitionDoesNotReopenFinishedTotals(t *testing.T) {
	pool, now := spansFixture(t, `{"app":{"span_retention_days":3}}`)
	ctx := t.Context()
	h := now.AddDate(0, 0, -5)
	write := func(duration int) {
		t.Helper()
		if _, err := pool.Exec(ctx, `insert into spans(site_id,start_ts,duration_us,bucket,trace_id,span_id,segment_id,is_segment,name)
values(1,$1,$2,1,decode(repeat('01',16),'hex'),decode(repeat('02',8),'hex'),decode(repeat('02',8),'hex'),true,'items')`, h, duration); err != nil {
			t.Fatal(err)
		}
		if err := spanrollup.MarkDirty(ctx, pool, 1, []time.Time{h}); err != nil {
			t.Fatal(err)
		}
	}
	write(10)
	if err := spanrollup.RecomputeHour(ctx, pool, 1, time.UTC, h); err != nil {
		t.Fatal(err)
	}

	// Another server holds the removal lock. The first run cannot expire
	// anything, so a late span must still be included.
	other, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Rollback(ctx)
	if _, err := other.Exec(ctx, `select pg_advisory_xact_lock(hashtext('supermetry:retention:' || current_schema()))`); err != nil {
		t.Fatal(err)
	}
	if dropped, err := retention.Run(ctx, pool, now); err != nil || len(dropped) != 0 {
		t.Fatalf("while locked: %v, %v", dropped, err)
	}
	if err := other.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	write(20)
	if dropped, err := retention.Run(ctx, pool, now); err != nil || !containsPrefix(dropped, "spans_20261113") {
		t.Fatalf("after unlock: %v, %v", dropped, err)
	}
	if err := db.EnsureDailyPartitions(ctx, pool, "spans", h, h.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	write(100)
	if err := spanrollup.BeforeExpiry(ctx, pool, 1, time.UTC, now); err != nil {
		t.Fatal(err)
	}
	var sum int64
	var status string
	if err := pool.QueryRow(ctx, `select sum_us,status from span_hourly join span_hour_state using(site_id,local_hour)
where site_id=1 and local_hour=$1`, h).Scan(&sum, &status); err != nil || sum != 30 || status != "done" {
		t.Fatalf("sum %d state %q: %v", sum, status, err)
	}
}
