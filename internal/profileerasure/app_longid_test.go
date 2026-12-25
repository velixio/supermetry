package profileerasure

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"supermetry/internal/appproduct"
	"supermetry/internal/db"
	"supermetry/internal/sentryingest"
)

// Intake shortens a long user id before hashing. An erasure for the whole id
// must find those rows, and older logs that carry the hash of the whole id.
func TestEraseUserWithLongID(t *testing.T) {
	f := newAppFixture(t)
	ctx := context.Background()
	day := time.Date(2026, 11, 17, 0, 0, 0, 0, time.UTC)
	if err := db.EnsureDailyPartitions(ctx, f.pool, "logs", day, day.AddDate(0, 0, 1)); err != nil {
		t.Fatal(err)
	}
	id := strings.Repeat("a", 127) + "é" + strings.Repeat("z", 100)
	stored := sentryingest.HashUser(appTestSecret, appproduct.UserID(id))
	if _, err := f.pool.Exec(ctx, `update app_events set user_hash=$1 where site_id=7 and event_id='a'`, stored); err != nil {
		t.Fatal(err)
	}
	for i, hash := range [][]byte{stored, appHashOf(id), appHashOf("bob")} {
		if _, err := f.pool.Exec(ctx, `insert into logs(site_id,ts,rid,observed_at,severity,body,user_hash,source)
values (7,'2026-11-17T10:00:00Z',$1,'2026-11-17T10:00:00Z',9,'x',$2,'otlp')`, i, hash); err != nil {
			t.Fatal(err)
		}
	}
	r := f.create(t, 7, "\x00"+id)
	if again := f.create(t, 7, id); again.ID != r.ID || len(again.LogHashes) != 1 {
		t.Fatalf("repeat = %+v, want request %d with one log hash", again, r.ID)
	}
	w := f.worker()
	if err := w.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	var events, logs, open int
	if err := f.pool.QueryRow(ctx, `select (select count(*) from app_events where site_id=7 and user_hash=$1),
 (select count(*) from logs where site_id=7), (select count(*) from app_erasure_requests where status<>'done')`, stored).Scan(&events, &logs, &open); err != nil {
		t.Fatal(err)
	}
	if events != 0 || logs != 1 || open != 0 {
		t.Fatalf("left: events=%d logs=%d open requests=%d, want 0, 1 (bob) and 0", events, logs, open)
	}
	if got, err := f.store.GetForSite(ctx, r.ID, 7); err != nil || got.Status != "done" {
		t.Fatalf("request: %+v %v", got, err)
	}
}

// Two long ids with the same start share one request. When the second arrives
// while the worker runs, the request must not end without its logs.
func TestEraseLongIDAddedWhileRunning(t *testing.T) {
	f := newAppFixture(t)
	ctx := context.Background()
	day := time.Date(2026, 11, 17, 0, 0, 0, 0, time.UTC)
	if err := db.EnsureDailyPartitions(ctx, f.pool, "logs", day, day.AddDate(0, 0, 1)); err != nil {
		t.Fatal(err)
	}
	start := strings.Repeat("a", 128)
	if _, err := f.pool.Exec(ctx, `insert into logs(site_id,ts,rid,observed_at,severity,body,user_hash,source)
values (7,'2026-11-17T10:00:00Z',1,'2026-11-17T10:00:00Z',9,'x',$1,'otlp')`, appHashOf(start+"two")); err != nil {
		t.Fatal(err)
	}
	logs := func() (n int) {
		t.Helper()
		if err := f.pool.QueryRow(ctx, `select count(*) from logs where site_id=7`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	r := f.create(t, 7, start+"one")
	claimed, err := f.store.Claim(ctx, 1)
	if err != nil || len(claimed) != 1 || claimed[0].ID != r.ID {
		t.Fatalf("claim = %+v %v", claimed, err)
	}
	if second := f.create(t, 7, start+"two"); second.ID != r.ID || second.Status != StatusRunning || len(second.LogHashes) != 2 {
		t.Fatalf("second = %+v", second)
	}
	w := f.worker()
	if err := w.process(ctx, claimed[0]); err != nil {
		t.Fatal(err)
	}
	if got, err := f.store.GetForSite(ctx, r.ID, 7); err != nil || got.Status != StatusPending || got.Attempts != 0 || logs() != 1 {
		t.Fatalf("request: %+v %v, %d logs; want it to wait for another pass, without a failed attempt", got, err, logs())
	}
	if _, err := f.pool.Exec(ctx, `update app_erasure_requests set retry_after=null`); err != nil {
		t.Fatal(err)
	}
	if err := w.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if got, err := f.store.GetForSite(ctx, r.ID, 7); err != nil || got.Status != StatusDone || logs() != 0 {
		t.Fatalf("request: %+v %v, %d logs; want it done without a log of the second id", got, err, logs())
	}
}

func TestEraseAppInstallWithLongID(t *testing.T) {
	f := newAppFixture(t)
	ctx := context.Background()
	day := time.Date(2026, 11, 17, 0, 0, 0, 0, time.UTC)
	if err := db.EnsureAppActiveDayPartitions(ctx, f.pool, day, day.AddDate(0, 0, 1)); err != nil {
		t.Fatal(err)
	}
	id := strings.Repeat("a", 200)
	if _, err := f.pool.Exec(ctx, `insert into app_active_day(site_id,day,visitor_id,events,screens,sessions,engagement_ms) values(7,'2026-11-17',$1,0,1,1,0)`,
		appproduct.VisitorID(appTestSecret, id[:128])); err != nil {
		t.Fatal(err)
	}
	err := pgx.BeginFunc(ctx, f.pool, func(tx pgx.Tx) error {
		_, n, err := EraseAppInstall(ctx, tx, New(f.pool), 7, id, appTestSecret, RequestedByUser(5))
		if n != 1 {
			t.Errorf("deleted %d rows, want 1", n)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}
