package dropstats_test

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/dbretry"
	"supermetry/internal/dropstats"
	"supermetry/internal/testpg"
)

func TestAConnectionFallsSilentAtTheCommit(t *testing.T) {
	testpg.SilentCommit(t, func(t *testing.T, direct, linked *pgxpool.Pool) testpg.Counter {
		if _, err := direct.Exec(t.Context(), `insert into orgs(id,name,slug) overriding system value values(1,'Org','org');
insert into sites(id,org_id,public_id,name,timezone,retention_class,kind) overriding system value values(1,1,'silent000001','S','UTC',30,'web');`); err != nil {
			t.Fatal(err)
		}
		w := dropstats.New(linked, dropstats.Options{MaxSites: 10, FlushEvery: 10 * time.Millisecond})
		day := time.Date(2026, 10, 10, 0, 0, 0, 0, time.UTC)
		start, stop := testpg.Running(t, w.Run)
		return testpg.Counter{Add: func() { w.Record(1, day, dropstats.RateLimitedSite, "") }, Start: start, Stop: func() { stop(dbretry.StopBy(time.Now().Add(30 * time.Second))) },
			Count: `select coalesce(sum(count),0)::bigint from site_drop_daily`}
	})
}
