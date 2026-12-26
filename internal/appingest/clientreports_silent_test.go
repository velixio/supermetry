package appingest

import (
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/dbretry"
	"supermetry/internal/testpg"
)

func TestClientReportsWhenAConnectionFallsSilentAtTheCommit(t *testing.T) {
	testpg.SilentCommit(t, func(t *testing.T, direct, linked *pgxpool.Pool) testpg.Counter {
		if _, err := direct.Exec(t.Context(), `insert into orgs(id,name,slug) overriding system value values(1,'Org','org');
insert into sites(id,org_id,public_id,name,timezone,retention_class,kind) overriding system value values(1,1,'silent000001','S','UTC',30,'app');`); err != nil {
			t.Fatal(err)
		}
		w := NewClientReports(linked, 10*time.Millisecond)
		start, stop := testpg.Running(t, w.Run)
		return testpg.Counter{Add: func() { w.Add(1, time.Now(), "ratelimit_backoff", "error", 1) }, Start: start, Stop: func() { stop(dbretry.StopBy(time.Now().Add(30 * time.Second))) },
			Count: `select coalesce(sum(quantity),0)::bigint from app_client_reports`}
	})
}

func TestManyClientReportsAreStoredInSeveralWrites(t *testing.T) {
	testpg.ChunksOfCounts(t, dbretry.CountRows+1000, func(t *testing.T, direct, linked *pgxpool.Pool) testpg.ManyCounts {
		if _, err := direct.Exec(t.Context(), `insert into orgs(id,name,slug) overriding system value values(1,'Org','org');
insert into sites(id,org_id,public_id,name,timezone,retention_class,kind) overriding system value values(1,1,'silent000001','S','UTC',30,'app');
`); err != nil {
			t.Fatal(err)
		}
		w := NewClientReports(linked, 10*time.Millisecond)
		start, stop := testpg.Running(t, w.Run)
		return testpg.ManyCounts{Add: func(i int) { w.Add(1, time.Date(2026, 10, 8, 0, 0, 0, 0, time.UTC), fmt.Sprint("r", i), "error", 1) }, Flush: w.Flush, Start: start, Stop: func() { stop(dbretry.StopBy(time.Now().Add(30 * time.Second))) },
			Count: `select coalesce(sum(quantity),0)::bigint from app_client_reports`}
	})
}
