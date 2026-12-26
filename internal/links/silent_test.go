package links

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
insert into sites(id,org_id,public_id,name,timezone,retention_class,kind) overriding system value values(1,1,'silent000001','S','UTC',30,'web');
insert into links(id,site_id,slug,name,destination) overriding system value values(1,1,'silent','L','https://example.test/')`); err != nil {
			t.Fatal(err)
		}
		w := NewRecorder(linked, RecorderOptions{FlushEvery: 10 * time.Millisecond})
		start, stop := testpg.Running(t, w.Run)
		return testpg.Counter{Add: func() { w.Click(1, "2026-10-08", "DE", "", "desktop") }, Start: start, Stop: func() { stop(dbretry.StopBy(time.Now().Add(30 * time.Second))) },
			Count: `select coalesce(sum(clicks),0)::bigint from link_clicks_daily`}
	})
}
