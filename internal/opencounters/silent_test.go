package opencounters

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/dbretry"
	"supermetry/internal/testpg"
)

func TestAConnectionFallsSilentAtTheCommit(t *testing.T) {
	testpg.SilentCommit(t, func(t *testing.T, direct, linked *pgxpool.Pool) testpg.Counter {
		if _, err := direct.Exec(t.Context(), `insert into orgs(id,name,slug) overriding system value values(1,'Org','org');
insert into sites(id,org_id,public_id,name,timezone,retention_class,kind) overriding system value values(1,1,'silent000001','S','UTC',30,'web');`); err != nil {
			t.Fatal(err)
		}
		w := NewRecorder(PoolStore(linked), 60, 60)
		w.FlushEvery = 10 * time.Millisecond
		start, stop := testpg.Running(t, w.Run)
		return testpg.Counter{Add: func() { w.View("github.com/silent", "2026-10-08") }, Start: start, Stop: func() { stop(dbretry.StopBy(time.Now().Add(30 * time.Second))) },
			Count: `select coalesce(sum(views),0)::bigint from open_counter_views_daily`}
	})
}
