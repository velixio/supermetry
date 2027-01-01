package sitesvc

import (
	"context"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/db"
	"supermetry/internal/platform/store"
	"supermetry/internal/realtime"
	"supermetry/internal/session"
	"supermetry/internal/testpg"
)

type overviewClock struct{ now time.Time }

func (c overviewClock) Now() time.Time { return c.now }

func insertOverviewVisits(t *testing.T, pool *pgxpool.Pool, site int32, class db.RetentionClass, at time.Time, n int64) {
	t.Helper()
	if err := db.EnsureClassPartitions(t.Context(), pool, class, at, at.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(t.Context(), `
insert into sessions(site_id,retention_class,session_id,visitor_id,start,last,local_day,pageviews)
select $1,$2,i,i,$3,$3,$4,1 from generate_series(1,$5::bigint) i`, site, class, at, at.Format(time.DateOnly), n); err != nil {
		t.Fatal(err)
	}
}

func TestOverviewListsOnlyMembershipSitesWithTimezoneBucketsAndPagination(t *testing.T) {
	pool, _ := testpg.New(t)
	ctx := context.Background()
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 10, 12, 12, 30, 0, 0, time.UTC)
	var userID, adminID int64
	if err := pool.QueryRow(ctx, `insert into users(email,name,password_hash,is_admin) values ('member@example.test','Member','x',false) returning id`).Scan(&userID); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `insert into users(email,name,password_hash,is_admin) values ('admin@example.test','Admin','x',true) returning id`).Scan(&adminID); err != nil {
		t.Fatal(err)
	}
	var orgA, orgB, foreignOrg int64
	for _, target := range []struct {
		name, slug string
		id         *int64
	}{{"Alpha", "alpha", &orgA}, {"Beta", "beta", &orgB}, {"Foreign", "foreign", &foreignOrg}} {
		if err := pool.QueryRow(ctx, `insert into orgs(name,slug) values($1,$2) returning id`, target.name, target.slug).Scan(target.id); err != nil {
			t.Fatal(err)
		}
	}
	var siteA, siteB, hidden, foreign int32
	for _, target := range []struct {
		orgID      int64
		publicID   string
		name, host string
		timezone   string
		id         *int32
	}{{orgA, "overview0001", "A", "a.example", "Asia/Kathmandu", &siteA}, {orgB, "overview0002", "B", "b.example", "UTC", &siteB}, {orgA, "overview0003", "Hidden", "hidden.example", "UTC", &hidden}, {foreignOrg, "overview0004", "Foreign", "foreign.example", "UTC", &foreign}} {
		if err := pool.QueryRow(ctx, `insert into sites(org_id,public_id,name,allowed_hosts,timezone,retention_class,created_at) values($1,$2,$3,array[$4],$5,30,$6) returning id`, target.orgID, target.publicID, target.name, target.host, target.timezone, now.Add(time.Duration(*target.id)*time.Second)).Scan(target.id); err != nil {
			// Pointer values are zero before Scan; stable ordering is supplied below.
			t.Fatal(err)
		}
	}
	if _, err := pool.Exec(ctx, `update sites set created_at=$2 where id=$1`, siteA, now.Add(-2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `update sites set created_at=$2,is_demo=true where id=$1`, siteB, now.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `insert into memberships(org_id,user_id,role,site_ids) values($1,$2,'viewer',array[$3::int]),($4,$2,'editor',null),($5,$6,'owner',null)`, orgA, userID, siteA, orgB, foreignOrg, adminID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `insert into visitors_per_minute(site_id,minute,visitors,pageviews,events) values($1,$2,2,2,0),($1,$3,3,3,0),($4,$2,4,4,0),($5,$2,99,99,0)`, siteA, now.Add(-15*time.Minute), now.Add(-25*time.Hour), siteB, foreign); err != nil {
		t.Fatal(err)
	}
	loc, err := time.LoadLocation("Asia/Kathmandu")
	if err != nil {
		t.Fatal(err)
	}
	insertOverviewVisits(t, pool, siteA, db.Ret30, now.Add(-15*time.Minute).In(loc), 2)
	insertOverviewVisits(t, pool, siteA, db.Ret30, now.Add(-25*time.Hour).In(loc), 3)
	insertOverviewVisits(t, pool, siteB, db.Ret30, now.Add(-15*time.Minute), 4)
	insertOverviewVisits(t, pool, foreign, db.Ret30, now.Add(-15*time.Minute), 99)
	if _, err := pool.Exec(ctx, `insert into site_last_event(site_id,last_event_at) values($1,$2)`, siteA, now.Add(-time.Minute)); err != nil {
		t.Fatal(err)
	}
	memory := session.NewMemory(1, overviewClock{now})
	memory.RecordActivity(session.Activity{SiteID: siteA, Timestamp: now.Add(-time.Minute), VisitorID: 7, Kind: 0})
	service := NewOverview(&store.Store{Pool: pool}, memory)
	service.SetClock(func() time.Time { return now })

	first, cursor, err := service.List(ctx, userID, Overview24Hours, "", 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(first) != 1 || first[0].ID != siteA || cursor == "" || first[0].Visitors != 2 || first[0].PreviousVisitors != 3 || first[0].LiveVisitors != 1 {
		t.Fatalf("first page=%+v cursor=%q", first, cursor)
	}
	if first[0].ChangePercent == nil || *first[0].ChangePercent < -33.34 || *first[0].ChangePercent > -33.33 {
		t.Fatalf("change percent=%v, want about -33.33", first[0].ChangePercent)
	}
	if len(first[0].Sparkline) != 24 || first[0].Sparkline[23].Start.Minute() != 0 || first[0].Sparkline[23].Start.Location().String() != "Asia/Kathmandu" {
		t.Fatalf("Kathmandu sparkline=%+v", first[0].Sparkline)
	}
	second, next, err := service.List(ctx, userID, Overview24Hours, cursor, 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(second) != 1 || second[0].ID != siteB || next != "" {
		t.Fatalf("second page=%+v next=%q; hidden=%d foreign=%d", second, next, hidden, foreign)
	}
	if first[0].IsDemo || !second[0].IsDemo {
		t.Fatal("expected only the second project to be a demo")
	}
	adminSites, _, err := service.List(ctx, adminID, Overview24Hours, "", OverviewMaxLimit)
	if err != nil || len(adminSites) != 1 || adminSites[0].ID != foreign {
		t.Fatalf("instance admin sites=%+v error=%v", adminSites, err)
	}
}

func TestOverviewRejectsInvalidPeriodLimitAndCursor(t *testing.T) {
	service := &Overview{}
	if _, err := ParseOverviewPeriod("year"); err == nil {
		t.Fatal("invalid period accepted")
	}
	for _, limit := range []int{0, OverviewMaxLimit + 1} {
		if _, _, err := service.List(context.Background(), 1, Overview24Hours, "", limit); err == nil {
			t.Fatalf("limit %d accepted", limit)
		}
	}
}

// A database built without legacy zone aliases rejects names such as
// Asia/Calcutta that Go resolves, which used to fail the whole overview.
func TestOverviewAcceptsTimezoneNamesThePostgresBuildDoesNotKnow(t *testing.T) {
	pool, _ := testpg.New(t)
	ctx := context.Background()
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 10, 12, 20, 30, 0, 0, time.UTC)
	var userID int64
	if err := pool.QueryRow(ctx, `insert into users(email,name,password_hash,is_admin) values ('legacy@example.test','Legacy','x',false) returning id`).Scan(&userID); err != nil {
		t.Fatal(err)
	}
	var orgID int64
	if err := pool.QueryRow(ctx, `insert into orgs(name,slug) values('Legacy','legacy') returning id`).Scan(&orgID); err != nil {
		t.Fatal(err)
	}
	var siteID int32
	if err := pool.QueryRow(ctx, `insert into sites(org_id,public_id,name,allowed_hosts,timezone,retention_class,created_at) values($1,'legacyzone01','Legacy',array['legacy.example'],'Asia/Calcutta',30,$2) returning id`, orgID, now.Add(-time.Hour)).Scan(&siteID); err != nil {
		t.Fatal(err)
	}
	var appID int32
	if err := pool.QueryRow(ctx, `insert into sites(org_id,public_id,name,allowed_hosts,timezone,retention_class,kind,created_at) values($1,'legacyzone02','App',array[]::text[],'Asia/Calcutta',30,'app',$2) returning id`, orgID, now).Scan(&appID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `insert into memberships(org_id,user_id,role,site_ids) values($1,$2,'owner',null)`, orgID, userID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `insert into visitors_per_minute(site_id,minute,visitors,pageviews,events) values($1,$2,5,5,0)`, siteID, now.Add(-15*time.Minute)); err != nil {
		t.Fatal(err)
	}
	zone, err := time.LoadLocation("Asia/Calcutta")
	if err != nil {
		t.Fatal(err)
	}
	insertOverviewVisits(t, pool, siteID, db.Ret30, now.Add(-15*time.Minute).In(zone), 5)
	service := NewOverview(&store.Store{Pool: pool}, session.NewMemory(1, overviewClock{now}))
	service.SetClock(func() time.Time { return now })

	// 30 days ago it was already 13 September in Calcutta: the 12th has expired, the 13th has not.
	for _, app := range []struct {
		day  string
		kept bool
	}{{"2026-09-12", false}, {"2026-09-13", true}} {
		if _, err := pool.Exec(ctx, `insert into app_release_daily(site_id,day,release,platform,events,crashes) values($1,$2,'1','ios',1,0)`, appID, app.day); err != nil {
			t.Fatal(err)
		}
		clear(service.cache)
		for _, period := range []OverviewPeriod{Overview24Hours, Overview7Days, Overview30Days} {
			items, _, err := service.List(ctx, userID, period, "", OverviewMaxLimit)
			if err != nil {
				t.Fatalf("%s: %v", period, err)
			}
			if len(items) != 2 || items[0].ID != siteID || items[0].Visitors != 5 || items[1].ID != appID || items[1].HasData != app.kept {
				t.Fatalf("%s, release of %s: items=%+v, want 5 web visitors and app data %v", period, app.day, items, app.kept)
			}
		}
	}
}

func TestOverviewReturnsSiteKind(t *testing.T) {
	pool, _ := testpg.New(t)
	ctx := context.Background()
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 10, 12, 12, 30, 0, 0, time.UTC)
	var userID, orgID int64
	if err := pool.QueryRow(ctx, `insert into users(email,name,password_hash) values ('kind@example.test','Kind','x') returning id`).Scan(&userID); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `insert into orgs(name,slug) values ('Kinds','kinds') returning id`).Scan(&orgID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `insert into memberships(org_id,user_id,role) values($1,$2,'owner')`, orgID, userID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `insert into sites(org_id,public_id,name,allowed_hosts,timezone,retention_class,kind,created_at) values($1,'kindweb00001','Web',array['w.example'],'UTC',30,'web',$2),($1,'kindapp00001','Desk',array[]::text[],'UTC',90,'app',$3)`, orgID, now.Add(-2*time.Hour), now.Add(-time.Hour)); err != nil {
		t.Fatal(err)
	}
	service := NewOverview(&store.Store{Pool: pool}, session.NewMemory(1, overviewClock{now}))
	service.SetClock(func() time.Time { return now })
	items, _, err := service.List(ctx, userID, Overview24Hours, "", 10)
	if err != nil || len(items) != 2 || items[0].Kind != "web" || items[1].Kind != "app" {
		t.Fatalf("items=%+v err=%v", items, err)
	}
	if items[0].HasData || items[1].HasData {
		t.Fatal("new projects should be empty")
	}
	cutoff := now.AddDate(0, 0, -90)
	if err := db.EnsureAppEventPartitions(ctx, pool, cutoff.Add(-time.Second), now); err != nil {
		t.Fatal(err)
	}
	t.Run("expired app activity in shared partitions", func(t *testing.T) {
		if _, err := pool.Exec(ctx, `insert into app_events(site_id,ts,received_at,event_id,kind) values($1,$2,$2,'expired','error')`, items[1].ID, cutoff.Add(-time.Second)); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `insert into app_release_daily(site_id,day,release,platform,events,crashes) values($1,$2,'1','ios',1,0)`, items[1].ID, cutoff.AddDate(0, 0, -1)); err != nil {
			t.Fatal(err)
		}
		clear(service.cache)
		got, _, err := service.List(ctx, userID, Overview24Hours, "", 10)
		if err != nil || len(got) != 2 || got[1].HasData {
			t.Fatalf("items=%+v err=%v", got, err)
		}
	})
	t.Run("completed import without a tracker event", func(t *testing.T) {
		if _, err := pool.Exec(ctx, `insert into imports(site_id,source,status,file_name) values ($1,'umami','completed','history.csv')`, items[0].ID); err != nil {
			t.Fatal(err)
		}
		clear(service.cache)
		got, _, err := service.List(ctx, userID, Overview24Hours, "", 10)
		if err != nil || len(got) != 2 || !got[0].HasData || got[0].LastEventAt != nil {
			t.Fatalf("items=%+v err=%v", got, err)
		}
		if _, err := pool.Exec(ctx, `delete from imports where site_id=$1`, items[0].ID); err != nil {
			t.Fatal(err)
		}
	})
	if _, err := pool.Exec(ctx, `insert into app_events(site_id,ts,received_at,event_id,kind) values($1,$2,$2,'a','error')`, items[1].ID, now.Add(-48*time.Hour)); err != nil {
		t.Fatal(err)
	}
	t.Run("app events outside the window", func(t *testing.T) {
		clear(service.cache)
		got, _, err := service.List(ctx, userID, Overview24Hours, "", 10)
		if err != nil || len(got) != 2 || !got[1].HasData || got[1].LastEventAt != nil {
			t.Fatalf("items=%+v err=%v", got, err)
		}
	})
	t.Run("pixel views without a web event", func(t *testing.T) {
		if _, err := pool.Exec(ctx, `update sites set kind='pixel' where id=$1`, items[0].ID); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `with p as (insert into pixels(site_id, public_id, name) values($1,'pixel0000001','Badge') returning id)
			insert into pixel_views_daily(pixel_id, day, via, views) select id,'2026-10-10','direct',1 from p`, items[0].ID); err != nil {
			t.Fatal(err)
		}
		clear(service.cache)
		got, _, err := service.List(ctx, userID, Overview24Hours, "", 10)
		if err != nil || len(got) != 2 || !got[0].HasData || got[0].LastEventAt != nil {
			t.Fatalf("items=%+v err=%v", got, err)
		}
	})
}

func TestOverviewHighlightsFromRollupsAndAppTables(t *testing.T) {
	pool, _ := testpg.New(t)
	ctx := context.Background()
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 10, 12, 12, 30, 0, 0, time.UTC)
	if err := db.EnsurePartitions(ctx, pool, now.AddDate(0, 0, -16), now.AddDate(0, 0, 2)); err != nil {
		t.Fatal(err)
	}
	var userID, orgID int64
	if err := pool.QueryRow(ctx, `insert into users(email,name,password_hash,is_admin) values ('hl@example.test','HL','x',false) returning id`).Scan(&userID); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `insert into orgs(name,slug) values('HL','hl') returning id`).Scan(&orgID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `insert into memberships(org_id,user_id,role,site_ids) values($1,$2,'owner',null)`, orgID, userID); err != nil {
		t.Fatal(err)
	}
	var webID, appID int32
	for _, target := range []struct {
		kind, publicID string
		id             *int32
		offset         time.Duration
	}{{"web", "highlight001", &webID, -2 * time.Hour}, {"app", "highlight002", &appID, -time.Hour}} {
		if err := pool.QueryRow(ctx, `insert into sites(org_id,public_id,kind,name,allowed_hosts,timezone,retention_class,created_at) values($1,$2,$3,$2,array['h.example'],'UTC',30,$4) returning id`,
			orgID, target.publicID, target.kind, now.Add(target.offset)).Scan(target.id); err != nil {
			t.Fatal(err)
		}
	}
	var sourceID int32
	if err := pool.QueryRow(ctx, `insert into dict(kind,value) values(2,'google.com') returning id`).Scan(&sourceID); err != nil {
		t.Fatal(err)
	}
	// Thirteen closed days before 2026-10-12 at 40 visitors a day; the newest seven
	// carry source rows with 15 visitors from google.com.
	for offset := 1; offset <= 13; offset++ {
		day := time.Date(2026, 10, 12, 0, 0, 0, 0, time.UTC).AddDate(0, 0, -offset)
		if _, err := pool.Exec(ctx, `insert into rollup_day(site_id,day,visitors,visits,pageviews,bounces,duration_ms,engagement_ms,scroll_sum,scroll_n) values($1,$2,40,40,40,0,0,0,0,0)`, webID, day); err != nil {
			t.Fatal(err)
		}
		if offset > 7 {
			continue
		}
		if _, err := pool.Exec(ctx, `insert into rollup_day_dim(site_id,day,dim,value_id,visitors,visits,pageviews,bounces,duration_ms,engagement_ms,scroll_sum,scroll_n) values($1,$2,2,$3,15,15,15,0,0,0,0,0),($1,$2,2,0,25,25,25,0,0,0,0,0)`, webID, day, sourceID); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := pool.Exec(ctx, `insert into app_issues(site_id,fingerprint,kind,first_seen,last_seen) values($1,'a','crash',$2,$2),($1,'b','crash',$2,$2),($1,'old','crash',$3,$3)`, appID, now.Add(-time.Hour), now.AddDate(0, 0, -30)); err != nil {
		t.Fatal(err)
	}
	// Crash-free users: 100% in the previous seven days, 90% in the last seven.
	if _, err := pool.Exec(ctx, `insert into app_session_daily(site_id,day,release,environment,platform,sessions,users,crashed_users) values($1,'2026-10-10','1','p','ios',50,100,10),($1,'2026-10-03','1','p','ios',50,100,0)`, appID); err != nil {
		t.Fatal(err)
	}
	if err := db.EnsureAppEventPartitions(ctx, pool, now.AddDate(0, 0, -1), now.AddDate(0, 0, 1)); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `insert into app_events(site_id,ts,received_at,event_id,kind,level,occurrences) values
		($1,$2,$2,'a','error','fatal',2), ($1,$2,$2,'b','session','',10),
		($1,$3,$3,'c','error','',4), ($1,$4,$4,'d','error','',8)`,
		appID, now, now.Add(-23*time.Hour), now.Add(-24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `insert into app_release_daily(site_id,day,release,platform,events,crashes) values
		($1,'2026-10-12','1','ios',6,2), ($1,'2026-10-12','2','ios',1,0),
		($1,'2026-10-06','1','ios',3,1), ($1,'2026-10-05','1','ios',5,1)`, appID); err != nil {
		t.Fatal(err)
	}
	service := NewOverview(&store.Store{Pool: pool}, session.NewMemory(1, overviewClock{now}))
	service.SetClock(func() time.Time { return now })
	items, _, err := service.List(ctx, userID, Overview7Days, "", OverviewMaxLimit)
	if err != nil || len(items) != 2 {
		t.Fatalf("items=%+v err=%v", items, err)
	}
	web, app := items[0], items[1]
	if web.App != nil || app.App == nil || app.App.Events != 22 || app.App.Crashes != 3 ||
		!slices.Equal(app.App.Series, []int64{3, 0, 0, 0, 0, 12, 7}) {
		t.Fatalf("daily activity web=%+v app=%+v", web.App, app.App)
	}
	hourly, _, err := service.List(ctx, userID, Overview24Hours, "", OverviewMaxLimit)
	if err != nil || len(hourly) != 2 {
		t.Fatalf("hourly items=%+v err=%v", hourly, err)
	}
	if got := hourly[1].App; got == nil || got.Events != 6 || got.Crashes != 2 || len(got.Series) != 24 || got.Series[0] != 4 || got.Series[23] != 2 {
		t.Fatalf("hourly activity=%+v", got)
	}
	// Window is today plus six closed days (240) against seven earlier days (280): -14.3%.
	if len(web.Highlights) != 2 || web.Highlights[0].Kind != HighlightVisitorsChange || *web.Highlights[0].Percent != -14.3 ||
		web.Highlights[1].Kind != HighlightTopSource || web.Highlights[1].Name != "google.com" || *web.Highlights[1].Share != 0.375 {
		t.Fatalf("web highlights=%+v", web.Highlights)
	}
	if got := kinds(app.Highlights); len(got) != 2 || got[0] != HighlightNewIssues || got[1] != HighlightCrashFreeDrop {
		t.Fatalf("app highlights=%+v", app.Highlights)
	}
	if *app.Highlights[0].Count != 2 || *app.Highlights[1].Points != 10 {
		t.Fatalf("app highlight values=%+v", app.Highlights)
	}

	t.Run("retention excludes expired rollups while preserving bucket positions", func(t *testing.T) {
		if _, err := pool.Exec(ctx, `update sites set retention_class=7 where id=$1`, appID); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `insert into app_release_daily(site_id,day,release,platform,events,crashes) values($1,'2026-10-04','1','ios',50,30)`, appID); err != nil {
			t.Fatal(err)
		}
		rows, _, err := service.List(ctx, userID, Overview30Days, "", OverviewMaxLimit)
		if err != nil || len(rows) != 2 {
			t.Fatalf("items=%+v err=%v", rows, err)
		}
		if a := rows[1].App; a == nil || a.Events != 27 || a.Crashes != 4 || a.Series[21] != 0 || a.Series[22] != 5 {
			t.Fatalf("activity=%+v", a)
		}
	})

	t.Run("recent crashes overtake partial rollups without counting events twice", func(t *testing.T) {
		if _, err := pool.Exec(ctx, `insert into app_events(site_id,ts,received_at,event_id,kind,occurrences)
			values($1,$2,$2,'fresh','crash',7)`, appID, now); err != nil {
			t.Fatal(err)
		}
		service.SetClock(func() time.Time { return now.Add(overviewCacheTTL) })
		for period, want := range map[OverviewPeriod]struct{ events, crashes int64 }{
			Overview7Days: {24, 10}, Overview30Days: {29, 11},
		} {
			rows, _, err := service.List(ctx, userID, period, "", OverviewMaxLimit)
			if err != nil || len(rows) != 2 {
				t.Fatalf("%s: items=%+v err=%v", period, rows, err)
			}
			if a := rows[1].App; a == nil || a.Events != want.events || a.Crashes != want.crashes || a.Series[len(a.Series)-1] != 9 {
				t.Fatalf("%s: activity=%+v", period, a)
			}
		}
	})

	var otherID int32
	if err := pool.QueryRow(ctx, `insert into dict(kind,value) values(2,'Other') on conflict (kind,value) do update set value=excluded.value returning id`).Scan(&otherID); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `update rollup_day_dim set value_id=$2 where site_id=$1 and dim=2 and value_id=0`, webID, otherID); err != nil {
		t.Fatal(err)
	}
	var id int32
	var name string
	var visitors, total int64
	on := []time.Time{now.AddDate(0, 0, -1)}
	if err := pool.QueryRow(ctx, topSourceSQL, []int32{webID}, on, on).Scan(&id, &name, &visitors, &total); err != nil || id != webID || name != "google.com" || visitors != 15 || total != 40 {
		t.Errorf("top source when Other is first: %d %s %d of %d, %v", id, name, visitors, total, err)
	}
}

type overviewLiveStore struct {
	*session.Memory
	batches int
}

func (s *overviewLiveStore) LiveSnapshots(queries []session.LiveQuery, window time.Duration, now time.Time) []session.LiveSnapshot {
	s.batches++
	snapshots := s.Memory.LiveSnapshots(queries, window, now)
	slices.Reverse(snapshots)
	return snapshots
}

func TestOverviewBatchesLiveVisitors(t *testing.T) {
	now := time.Date(2026, 12, 27, 12, 0, 0, 0, time.UTC)
	sessions := &overviewLiveStore{Memory: session.NewMemory(4, overviewClock{now})}
	for _, activity := range []session.Activity{
		{SiteID: 2, VisitorID: 1, Timestamp: now},
		{SiteID: 2, VisitorID: 1, Timestamp: now.Add(-time.Minute)},
		{SiteID: 2, VisitorID: 2, Timestamp: now.Add(-realtime.LiveWindow)},
		{SiteID: 1, VisitorID: 1, Timestamp: now},
		{SiteID: 1, VisitorID: 3, Timestamp: now.Add(-6 * time.Minute)},
		{SiteID: 3, VisitorID: 4, Timestamp: now.Add(time.Minute)},
	} {
		sessions.RecordActivity(activity)
	}
	items := []OverviewSite{{ID: 2, Name: "Docs", Visitors: 5}, {ID: 3, Role: "owner"}, {ID: 1, Domain: "shop.example"}, {ID: 2, Role: "viewer"}}
	want := append([]OverviewSite(nil), items...)
	for i := range want {
		want[i].LiveVisitors = realtime.RichSnapshot(sessions, want[i].ID, now).ActiveVisitors
	}
	NewOverview(nil, sessions).setLiveVisitors(items, now)
	if sessions.batches != 1 || !reflect.DeepEqual(items, want) {
		t.Fatalf("got %d batches and %+v, want one batch and %+v", sessions.batches, items, want)
	}
}
