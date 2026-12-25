package obslogs

import (
	"bytes"
	"context"
	"testing"
	"time"

	"supermetry/internal/db"
	"supermetry/internal/testpg"
)

func TestLateRecordsOfErasedUsersAreLeftOut(t *testing.T) {
	pool, _ := testpg.New(t)
	ctx := context.Background()
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	user, whole, other := bytes.Repeat([]byte{1}, 32), bytes.Repeat([]byte{2}, 32), bytes.Repeat([]byte{3}, 32)
	if _, err := pool.Exec(ctx, `insert into orgs(name,slug) values('Org','org');
insert into sites(id,org_id,public_id,name,timezone,retention_class,kind) overriding system value values(1,1,'applogs00001','App','UTC',30,'app')`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `insert into app_erasure_requests(site_id,user_hash,log_hashes,status,requested_by,completed_at) values (1,$1,array[$2::bytea],'done','user:1',now())`, user, whole); err != nil {
		t.Fatal(err)
	}
	if err := db.EnsureDailyPartitions(ctx, pool, "logs", now.AddDate(0, 0, -1), now.AddDate(0, 0, 1)); err != nil {
		t.Fatal(err)
	}
	w := &Writer{pool: pool}
	at := func(body string, hash []byte, ago time.Duration) queued {
		return queued{rec: Record{SiteID: 1, TS: now, Observed: now, Severity: 9, Body: body, UserHash: hash, Source: SourceOTLP}, at: now.Add(-ago)}
	}
	batch := []queued{at("late", user, 10*time.Minute), at("late whole", whole, 10*time.Minute), at("other", other, 10*time.Minute), at("nobody", nil, 10*time.Minute), at("new", user, 0)}
	if err := w.copy(ctx, batch); err != nil {
		t.Fatal(err)
	}
	var stored string
	if err := pool.QueryRow(ctx, `select string_agg(body,', ' order by body) from logs`).Scan(&stored); err != nil || stored != "new, nobody, other" {
		t.Fatalf("stored: %s, %v", stored, err)
	}
	if _, err := pool.Exec(ctx, `alter table app_erasure_requests rename to away`); err != nil {
		t.Fatal(err)
	}
	if err := w.copy(ctx, batch[2:3]); err == nil {
		t.Fatal("stored without the comparison")
	}
}
