package demo

import (
	"bufio"
	"compress/gzip"
	"context"
	"encoding/json"
	"strconv"
	"strings"
	"testing"
	"time"

	"supermetry/internal/alerts"
	"supermetry/internal/api"
	"supermetry/internal/heatmap"
	"supermetry/internal/links"
	"supermetry/internal/platform/cohorts"
	platformgoals "supermetry/internal/platform/goals"
	"supermetry/internal/privacy"
	"supermetry/internal/query"
	"supermetry/internal/replay"
	"supermetry/internal/sites"
	"supermetry/internal/synth"
)

type definitionInvalidations struct{ count int }

func (d *definitionInvalidations) Invalidate() error {
	d.count++
	return nil
}

func TestSeedExamples(t *testing.T) {
	f := newSeedFixture(t)
	ctx := context.Background()
	var ownerID int64
	if err := f.data.Pool.QueryRow(ctx, `insert into users(email,name,password_hash) values ('demo-owner@demo.example','Demo owner','hash') returning id`).Scan(&ownerID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.data.Pool.Exec(ctx, `insert into memberships(org_id,user_id,role) values ($1,$2,'owner')`, f.orgID, ownerID); err != nil {
		t.Fatal(err)
	}
	blobs, err := replay.NewDiskStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	index := replay.NewIndexWriter(f.data.Pool, 5*time.Millisecond, nil)
	indexCtx, stopIndex := context.WithCancel(context.Background())
	indexDone := make(chan error, 1)
	go func() { indexDone <- index.Run(indexCtx) }()
	invalidations := &definitionInvalidations{}
	f.service.deps.Blobs = blobs
	f.service.deps.Index = index
	f.service.deps.Alerts = alerts.New(f.data, nil, nil)
	f.service.deps.Definitions = invalidations

	site := f.create("UTC")
	stopIndex()
	if err := <-indexDone; err != nil {
		t.Fatal(err)
	}

	definitions := platformgoals.New(f.data, time.Hour)
	t.Cleanup(definitions.Close)
	engine := query.NewEngine(f.data.Pool, f.dict, f.registry)
	engine.SetTrackingMode(privacy.Identified)
	engine.SetGoalLookup(definitions)
	dateRange := demoRange("2026-10-08", "2026-10-10")
	goals := definitions.Goals(site.ID)
	if len(goals) != 4 {
		t.Fatalf("goals = %d, want 4", len(goals))
	}
	for _, goal := range goals {
		result, queryErr := engine.Query(ctx, api.QueryRequest{
			SiteId: site.ID, DateRange: &dateRange, Metrics: []api.Metric{api.Visits},
			Filters: &[]api.Filter{{Dimension: "goal_id", Operator: api.Is, Values: []string{strconv.FormatInt(goal.ID, 10)}}},
		})
		if queryErr != nil || result.Totals[string(api.Visits)] <= 0 {
			t.Errorf("goal %q conversions = %#v, err=%v", goal.Name, result.Totals, queryErr)
		}
	}

	var rawSteps []byte
	if err := f.data.Pool.QueryRow(ctx, `select steps from funnels where site_id=$1 and name='Signup flow'`, site.ID).Scan(&rawSteps); err != nil {
		t.Fatal(err)
	}
	var steps []api.FunnelStep
	if err := json.Unmarshal(rawSteps, &steps); err != nil {
		t.Fatal(err)
	}
	funnel, err := engine.Funnel(ctx, api.FunnelRequest{SiteId: site.ID, DateRange: dateRange, Steps: steps})
	if err != nil {
		t.Fatal(err)
	}
	if len(funnel.Steps) != 4 {
		t.Fatalf("funnel steps = %d, want 4", len(funnel.Steps))
	}
	for index, step := range funnel.Steps {
		if step.Visitors <= 0 {
			t.Errorf("funnel step %d visitors = %d", index, step.Visitors)
		}
	}

	assertResourceCounts(t, f, site.ID)
	assertHeatmaps(t, f, site.ID)
	if project, ok := f.registry.Site(site.ID); !ok || !project.HeatmapsEnabled || !project.Demo {
		t.Fatal("demo heatmaps are not enabled")
	}
	report, err := heatmap.New(engine, f.registry).Query(ctx, api.HeatmapRequest{
		SiteId: site.ID, DateRange: dateRange, Path: "/", Device: api.HeatmapDeviceDesktop,
	})
	if err != nil || len(report.ScrollBands) != 10 || report.ScrollBands[0].Share <= report.ScrollBands[9].Share {
		t.Fatalf("demo scroll reach = %v, err=%v", report.ScrollBands, err)
	}
	assertReplays(t, f, blobs, site.ID)
	if invalidations.count != 1 {
		t.Fatalf("definition invalidations = %d, want 1", invalidations.count)
	}
	var customID int64
	if err := f.data.Pool.QueryRow(ctx, `insert into annotations(site_id,day,text,created_by) values ($1,'2026-10-10','Keep me',$2) returning id`, site.ID, ownerID).Scan(&customID); err != nil {
		t.Fatal(err)
	}
	if err := f.service.SeedNow(ctx, site.ID); err == nil {
		t.Fatal("SeedNow() reseeded an already-ready demo")
	}
	var customExists bool
	if err := f.data.Pool.QueryRow(ctx, `select exists(select 1 from annotations where id=$1)`, customID).Scan(&customExists); err != nil {
		t.Fatal(err)
	}
	if !customExists {
		t.Fatal("SeedNow() deleted a user-created annotation")
	}

	audiences, err := cohorts.New(f.data).List(ctx, site.ID)
	if err != nil || len(audiences) != 2 {
		t.Fatalf("demo cohorts = %d, want 2, err=%v", len(audiences), err)
	}
	for _, audience := range audiences {
		if _, err := query.NormalizeCohortDefinition(audience.Definition); err != nil {
			t.Errorf("demo cohort %q: %v", audience.Name, err)
		}
	}
	shortLinks, err := links.List(ctx, f.data.Pool, site.ID)
	if err != nil || len(shortLinks) != 2 {
		t.Fatalf("demo links = %d, want 2, err=%v", len(shortLinks), err)
	}
	destinations := map[string]string{
		"API guide":       "https://github.com/velixio/supermetry/blob/main/docs/api.md",
		"Product updates": "https://supermetry.com/",
	}
	for _, link := range shortLinks {
		if want, ok := destinations[link.Name]; !ok || link.Destination != want {
			t.Errorf("demo link %q has the wrong destination", link.Name)
		}
		delete(destinations, link.Name)
		stats, err := links.ClickStats(ctx, f.data.Pool, link.ID, "2026-09-20", "2026-10-10")
		if err != nil || len(stats.Daily) != 21 || stats.Total != link.Clicks {
			t.Errorf("demo link %q: %d days, %d of %d clicks, err=%v", link.Name, len(stats.Daily), stats.Total, link.Clicks, err)
		}
	}
}

func TestSeedPreservesExistingLinksAndCohorts(t *testing.T) {
	f := newSeedFixture(t)
	var linkID, cohortID int64
	f.service.deps.SeedStep = func(ctx context.Context, siteID int32) error {
		if err := f.data.Pool.QueryRow(ctx, `insert into links(site_id,slug,name,destination)
			values ($1,'my-link','API guide','https://supermetry.com/') returning id`, siteID).Scan(&linkID); err != nil {
			return err
		}
		return f.data.Pool.QueryRow(ctx, `insert into cohorts(site_id,name,definition)
			values ($1,'Returning blog readers','{}') returning id`, siteID).Scan(&cohortID)
	}
	site := f.create("UTC")
	ctx := context.Background()
	var seeded bool
	if err := f.data.Pool.QueryRow(ctx, `select demo_seeded_at is not null from sites where id=$1`, site.ID).Scan(&seeded); err != nil || !seeded {
		t.Fatalf("seeded=%t, err=%v", seeded, err)
	}
	for table, want := range map[string]int64{"links": linkID, "cohorts": cohortID} {
		var count int
		var id int64
		if err := f.data.Pool.QueryRow(ctx, `select count(*), min(id) from `+table+` where site_id=$1`, site.ID).Scan(&count, &id); err != nil {
			t.Fatal(err)
		}
		if count != 1 || id != want {
			t.Errorf("%s has %d rows, first id %d, want only id %d", table, count, id, want)
		}
	}
}

func TestSeedWithoutOwnerSkipsAuthoredExamples(t *testing.T) {
	f := newSeedFixture(t)
	site := f.create("UTC")
	ctx := context.Background()
	var seeded bool
	if err := f.data.Pool.QueryRow(ctx, `select demo_seeded_at is not null from sites where id=$1`, site.ID).Scan(&seeded); err != nil {
		t.Fatal(err)
	}
	counts := make(map[string]int)
	for _, table := range []string{"goals", "funnels", "annotations", "segments", "alerts"} {
		var count int
		if err := f.data.Pool.QueryRow(ctx, `select count(*) from `+table+` where site_id=$1`, site.ID).Scan(&count); err != nil {
			t.Fatal(err)
		}
		counts[table] = count
	}
	if !seeded || counts["goals"] != 4 || counts["funnels"] != 1 || counts["alerts"] != 1 || counts["annotations"] != 0 || counts["segments"] != 0 {
		t.Fatalf("seeded=%t resource counts=%v", seeded, counts)
	}
}

func TestSeedRequiresFeatureDependencies(t *testing.T) {
	f := newSeedFixture(t)
	ctx := context.Background()
	var siteID int32
	if err := f.data.Pool.QueryRow(ctx, `
		insert into sites(org_id,public_id,name,allowed_hosts,timezone,retention_class,is_demo)
		values ($1,'missingdeps1','Missing dependencies',array['www.demo.example'],'UTC',90,true)
		returning id`, f.orgID).Scan(&siteID); err != nil {
		t.Fatal(err)
	}
	if err := f.registry.Invalidate(); err != nil {
		t.Fatal(err)
	}
	service := New(Deps{
		Pool: f.data.Pool, Registry: f.registry, Dict: f.dict,
		Now: func() time.Time { return seedNow }, Window: 1, Visitors: 1,
	})
	t.Cleanup(service.Close)
	if err := service.SeedNow(ctx, siteID); err == nil || !strings.Contains(err.Error(), "not configured") {
		t.Fatalf("SeedNow() missing dependencies error = %v", err)
	}
}

func TestWriteReplaysRequiresPersistedIndex(t *testing.T) {
	f := newSeedFixture(t)
	ctx := context.Background()
	var siteID int32
	if err := f.data.Pool.QueryRow(ctx, `
		insert into sites(org_id,public_id,name,allowed_hosts,timezone,retention_class,is_demo)
		values ($1,'replayack001','Replay acknowledgment',array['www.demo.example'],'UTC',90,true)
		returning id`, f.orgID).Scan(&siteID); err != nil {
		t.Fatal(err)
	}
	blobs, err := replay.NewDiskStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	f.service.deps.Blobs = blobs
	f.service.deps.Index = replay.NewIndexWriter(f.data.Pool, time.Hour, nil)
	started := time.Date(2026, 10, 10, 10, 0, 0, 0, time.UTC)
	recording := demoReplay{
		visit:     synth.DemoVisit{Start: started, ScreenW: 1440, Hits: []synth.DemoHit{{Kind: 0, Path: "/"}}},
		sessionID: 41, localDay: started,
	}
	waitCtx, cancel := context.WithTimeout(ctx, 50*time.Millisecond)
	defer cancel()
	err = f.service.writeReplays(waitCtx, sites.Site{ID: siteID}, []demoReplay{recording})
	if err == nil {
		t.Fatal("writeReplays() succeeded without a running index writer")
	}
}

func assertResourceCounts(t *testing.T, f *seedFixture, siteID int32) {
	t.Helper()
	ctx := context.Background()
	for table, want := range map[string]int{"annotations": 2, "segments": 2, "alerts": 1} {
		var got int
		if err := f.data.Pool.QueryRow(ctx, `select count(*) from `+table+` where site_id=$1`, siteID).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Errorf("%s rows = %d, want %d", table, got, want)
		}
	}
	var enabled bool
	var channels []int64
	if err := f.data.Pool.QueryRow(ctx, `select enabled,channel_ids from alerts where site_id=$1`, siteID).Scan(&enabled, &channels); err != nil {
		t.Fatal(err)
	}
	if enabled || len(channels) != 0 {
		t.Errorf("demo alert enabled=%v channels=%v", enabled, channels)
	}
}

func assertHeatmaps(t *testing.T, f *seedFixture, siteID int32) {
	t.Helper()
	rows, err := f.data.Pool.Query(context.Background(), `
		select distinct d.value, h.gx, h.gy from heatmap_cells h
		join dict d on d.id=h.path_id and d.kind=0
		where h.site_id=$1 and d.value in ('/','/pricing')`, siteID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	paths := map[string]bool{}
	for rows.Next() {
		var path string
		var gx, gy int
		if err := rows.Scan(&path, &gx, &gy); err != nil {
			t.Fatal(err)
		}
		if gx < 35 || gx > 65 || (gy < 9 || gy > 11) && (gy < 22 || gy > 24) {
			t.Errorf("click outside the demo buttons on %s: %d,%d", path, gx, gy)
		}
		paths[path] = true
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if !paths["/"] || !paths["/pricing"] {
		t.Fatalf("heatmap paths = %v, want / and /pricing", paths)
	}
}

func assertReplays(t *testing.T, f *seedFixture, blobs replay.BlobStore, siteID int32) {
	t.Helper()
	ctx := context.Background()
	rows, err := f.data.Pool.Query(ctx, `select blob_key, started_at, last_seen_at, pages from replay_sessions where site_id=$1 order by started_at`, siteID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	count := 0
	for rows.Next() {
		var key string
		var start, end time.Time
		var pages int
		if err := rows.Scan(&key, &start, &end, &pages); err != nil {
			t.Fatal(err)
		}
		reader, err := blobs.Open(ctx, key)
		if err != nil {
			t.Fatal(err)
		}
		gzipReader, err := gzip.NewReader(reader)
		if err != nil {
			reader.Close()
			t.Fatal(err)
		}
		fullSnapshot := false
		var snapshots int
		var last int64
		scanner := bufio.NewScanner(gzipReader)
		for scanner.Scan() {
			var event struct {
				Type      int   `json:"type"`
				Timestamp int64 `json:"timestamp"`
			}
			if err := json.Unmarshal(scanner.Bytes(), &event); err != nil {
				t.Fatal(err)
			}
			fullSnapshot = fullSnapshot || event.Type == 2
			if event.Type == 2 {
				snapshots++
			}
			last = max(last, event.Timestamp)
		}
		if err := scanner.Err(); err != nil {
			t.Fatal(err)
		}
		if err := gzipReader.Close(); err != nil {
			t.Fatal(err)
		}
		if err := reader.Close(); err != nil {
			t.Fatal(err)
		}
		if end.After(seedNow) {
			t.Errorf("recording ends at %v after cutoff %v", end, seedNow)
		}
		if pages != snapshots || end.UnixMilli() != last || !end.After(start) {
			t.Errorf("replay index %d pages ending %v (start %v), recording %d pages ending %v", pages, end, start, snapshots, time.UnixMilli(last))
		}
		if !fullSnapshot {
			t.Errorf("replay blob %q has no full snapshot", key)
		}
		count++
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if count == 0 {
		t.Fatal("replay_sessions has no rows")
	}
}
