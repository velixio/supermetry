package pixels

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
insert into sites(id,org_id,public_id,name,timezone,retention_class,kind) overriding system value values(1,1,'silent000001','S','UTC',30,'pixel');
insert into pixels(id,site_id,public_id,name) overriding system value values(1,1,'p00000000001','P')`); err != nil {
			t.Fatal(err)
		}
		w := NewRecorder(PoolWriter(linked), NewTotalCache())
		w.FlushEvery = 10 * time.Millisecond
		start, stop := testpg.Running(t, w.Run)
		return testpg.Counter{Add: func() { w.View(ViewKey{PixelID: 1, Day: "2026-10-08", Country: "DE", Via: "proxy"}) }, Start: start, Stop: func() { stop(dbretry.StopBy(time.Now().Add(30 * time.Second))) },
			Count: `select coalesce(sum(views),0)::bigint from pixel_views_daily`}
	})
}
