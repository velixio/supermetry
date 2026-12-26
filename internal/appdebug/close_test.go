package appdebug

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/appingest"
	"supermetry/internal/testpg"
)

// A stop has 90 seconds for everything, so Close may not wait for a flush under way for as
// long as that flush may take. What it had to cut off is written once, if there is time.
func TestCloseDuringAFlush(t *testing.T) {
	const limit = 4 * time.Second
	for name, release := range map[string]time.Duration{ // of the lock that the flush waits for
		"the flush ends soon": limit / 8, "the flush takes too long": limit * 3 / 4, "the database stays busy": 0,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pool, _ := testpg.New(t)
			ctx := context.Background()
			if _, err := pool.Exec(ctx, `insert into orgs(name,slug) values('A','a');
insert into sites(id,org_id,public_id,name,timezone,retention_class,kind) overriding system value values(1,1,'appmiss0001a','A1','UTC',30,'app')`); err != nil {
				t.Fatal(err)
			}
			lock, err := pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = lock.Rollback(ctx) }()
			if _, err := lock.Exec(ctx, `lock table app_missing_debug_files in exclusive mode`); err != nil {
				t.Fatal(err)
			}

			rec := NewMissRecorder(pool, 10*time.Millisecond, 100)
			rec.closeLimit = limit
			im := appingest.DebugImage{Type: "elf", DebugID: idA, CodeFile: "libfixture.so"}
			rec.Missing(1, "elf", im, time.Now())
			rec.Start()
			for waiting := false; !waiting; time.Sleep(10 * time.Millisecond) {
				if err := pool.QueryRow(ctx, `select exists(select 1 from pg_locks where relation='app_missing_debug_files'::regclass and not granted)`).Scan(&waiting); err != nil {
					t.Fatal(err)
				}
			}
			rec.Missing(1, "elf", im, time.Now()) // during the flush
			released := make(chan error, 1)
			if release > 0 {
				time.AfterFunc(release, func() { released <- lock.Rollback(ctx) })
			}
			begin := time.Now()
			rec.Close()
			if took := time.Since(begin); took > limit+limit/4 {
				t.Errorf("Close took %s, its limit is %s", took, limit)
			}
			if release == 0 {
				return
			}
			if err := <-released; err != nil {
				t.Fatal(err)
			}
			var events int64
			if err := pool.QueryRow(ctx, `select coalesce(sum(events),0)::bigint from app_missing_debug_files where site_id=1`).Scan(&events); err != nil {
				t.Fatal(err)
			}
			if events != 2 {
				t.Errorf("%d events are counted, want 2", events)
			}
		})
	}
}

func TestAConnectionFallsSilentAtTheCommit(t *testing.T) {
	testpg.SilentCommit(t, func(t *testing.T, direct, linked *pgxpool.Pool) testpg.Counter {
		if _, err := direct.Exec(t.Context(), `insert into orgs(name,slug) values('A','a');
insert into sites(id,org_id,public_id,name,timezone,retention_class,kind) overriding system value values(1,1,'appmiss0001a','A1','UTC',30,'app')`); err != nil {
			t.Fatal(err)
		}
		rec := NewMissRecorder(linked, 10*time.Millisecond, 100)
		im := appingest.DebugImage{Type: "elf", DebugID: idA, CodeFile: "libfixture.so"}
		return testpg.Counter{Add: func() { rec.Missing(1, "elf", im, time.Now()) }, Start: rec.Start, Stop: func() { rec.CloseBy(time.Now().Add(30 * time.Second)) },
			Count: `select coalesce(sum(events),0)::bigint from app_missing_debug_files where site_id=1`}
	})
}
