package links

import (
	"fmt"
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

// The sum is -1 if the total of the link is another one.
func TestManyClicksAreStoredInSeveralWrites(t *testing.T) {
	testpg.ChunksOfCounts(t, dbretry.CountRows+1000, func(t *testing.T, direct, linked *pgxpool.Pool) testpg.ManyCounts {
		if _, err := direct.Exec(t.Context(), `insert into orgs(id,name,slug) overriding system value values(1,'Org','org');
insert into sites(id,org_id,public_id,name,timezone,retention_class,kind) overriding system value values(1,1,'silent000001','S','UTC',30,'web');
insert into links(id,site_id,slug,name,destination) overriding system value values(1,1,'silent','L','https://example.test/')`); err != nil {
			t.Fatal(err)
		}
		w := NewRecorder(linked, RecorderOptions{FlushEvery: 10 * time.Millisecond})
		start, stop := testpg.Running(t, w.Run)
		return testpg.ManyCounts{Add: func(i int) { w.Click(1, "2026-10-08", "DE", fmt.Sprint("r", i), "desktop") }, Flush: w.Flush, Start: start, Stop: func() { stop(dbretry.StopBy(time.Now().Add(30 * time.Second))) },
			Count: `select case when v.n=l.clicks then v.n else -1 end from links l, (select coalesce(sum(clicks),0)::bigint n from link_clicks_daily) v`}
	})
}

// The sum is -1 if that of the hours is another one.
func TestManyImpressionsAreStoredInSeveralWrites(t *testing.T) {
	testpg.ChunksOfCounts(t, dbretry.CountRows+1000, func(t *testing.T, direct, linked *pgxpool.Pool) testpg.ManyCounts {
		if _, err := direct.Exec(t.Context(), `insert into orgs(id,name,slug) overriding system value values(1,'Org','org');
insert into sites(id,org_id,public_id,name,timezone,retention_class,kind) overriding system value values(1,1,'silent000001','S','UTC',30,'web');
insert into tracking_pixels(site_id,name,tag) values(1,'C','campaign')`); err != nil {
			t.Fatal(err)
		}
		w := NewRecorder(linked, RecorderOptions{FlushEvery: 10 * time.Millisecond})
		w.Views = NewSiteViews()
		w.Views.Register(1, "campaign")
		start, stop := testpg.Running(t, w.Run)
		return testpg.ManyCounts{Add: func(i int) {
			w.Impression(1, time.Date(2026, 10, 8, 10, 0, 0, 0, time.UTC), "campaign", Place{Country: "DE", City: fmt.Sprint("c", i)})
		}, Flush: w.Flush, Start: start, Stop: func() { stop(dbretry.StopBy(time.Now().Add(30 * time.Second))) },
			Count: `select case when d.n=h.n then d.n else -1 end from (select coalesce(sum(impressions),0)::bigint n from pixel_impressions_daily) d, (select coalesce(sum(impressions),0)::bigint n from pixel_impressions_hourly) h`}
	})
}
