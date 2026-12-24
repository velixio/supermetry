package appquery_test

import (
	"context"
	"testing"
	"time"
)

// Several releases have one version. Each project uses one of them: the one with
// the fewest projects that names it, else the one of the whole organization.
func TestEachProjectUsesOneReleaseOfAVersion(t *testing.T) {
	e := setup(t)
	ctx := context.Background()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := e.f.Pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	e.scope.OrgID = 1
	issue := e.f.Issues["I2"]
	exec(`insert into sites(id,org_id,public_id,name,timezone,retention_class,kind) overriding system value values
		(8,1,'appfix000002','B','UTC',90,'app'),(9,1,'appfix000003','C','UTC',90,'app')`)
	exec(`insert into orgs(name,slug) values('Other','other')`)
	exec(`update app_issues set first_release='1.0' where id=$1`, issue)
	exec(`insert into app_repositories(id,org_id,name) overriding system value values(1,1,'acme/app')`)
	exec(`insert into app_releases(id,org_id,version,site_ids,ref) overriding system value values
		(1,1,'1.0','{8}','eight'),(2,1,'1.0','{}','all'),(3,1,'1.0','{7,8}','both'),(4,1,'1.0','{7}','seven'),(5,1,'1.0','{7}','later'),(6,2,'1.0','{7}','other')`)
	// Every release has one commit that changed the file of the crash, and one
	// deploy that names no project. The one with the lower number is earlier.
	exec(`insert into app_commits(id,org_id,repository_id,sha,message,author_name) overriding system value select g,1,1,'abc000'||g,'c','Dev' from generate_series(1,6) g`)
	exec(`insert into app_commit_files(commit_id,path) select g,'src/pay.ts' from generate_series(1,6) g`)
	exec(`insert into app_release_commits(release_id,commit_id,position) select g,g,0 from generate_series(1,6) g`)
	exec(`insert into app_deploys(release_id,org_id,environment,date_finished) select g,case when g=6 then 2 else 1 end,'env'||g,'2026-11-15T10:00:00Z'::timestamptz+g*interval '1 minute' from generate_series(1,6) g`)
	exec(`insert into app_deploys(release_id,org_id,site_ids,environment,date_finished) values(1,1,'{7}','named','2026-11-15T10:10:00Z')`)
	det, err := e.q.Issue(ctx, e.scope, issue, full())
	if err != nil {
		t.Fatal(err)
	}
	exec(`insert into app_event_bodies(site_id,ts,event_id,body) values($1,$2,$3,$4)`, e.f.SiteID, det.LatestEvents[0].TS, det.LatestEvents[0].EventID,
		`{"exceptions":[{"frames":[{"filename":"app:///src/pay.ts","in_app":true}]}]}`)

	check := func(site int32, ref string, envs ...string) {
		t.Helper()
		scope := e.scope
		scope.SiteID = site
		rel, err := e.q.ReleaseDetail(ctx, scope, full(), "1.0")
		if err != nil {
			t.Fatal(err)
		}
		if rel.Ref != ref || rel.CommitCount != 1 {
			t.Errorf("project %d: release %q with %d commits, want %q", site, rel.Ref, rel.CommitCount, ref)
		}
		deploys, err := e.q.Deploys(ctx, scope, full(), "1.0")
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, d := range deploys {
			got = append(got, d.Environment)
		}
		if len(got) != len(envs) || len(rel.Deploys) != len(envs) {
			t.Fatalf("project %d: deploys %v, want %v", site, got, envs)
		}
		for i := range envs {
			if got[i] != envs[i] {
				t.Errorf("project %d: deploys %v, want %v", site, got, envs)
			}
		}
	}
	suspect := func(sha string, minute int) {
		t.Helper()
		det, err := e.q.Issue(ctx, e.scope, issue, full())
		if err != nil {
			t.Fatal(err)
		}
		if len(det.SuspectCommits) != 1 || det.SuspectCommits[0].SHA != sha {
			t.Errorf("suspects = %+v, want %s", det.SuspectCommits, sha)
		}
		if at := det.IntroducedIn.DeployAt; at == nil || !at.Equal(time.Date(2026, 11, 15, 10, minute, 0, 0, time.UTC)) {
			t.Errorf("deployed at %v, want minute %d", at, minute)
		}
	}
	check(7, "seven", "named", "env4")
	check(8, "eight", "env1")
	check(9, "all", "env2")
	suspect("abc0004", 4)
	exec(`delete from app_releases where id in (4,5)`)
	check(7, "both", "named", "env3")
	suspect("abc0003", 3)
	exec(`delete from app_releases where id=3`)
	check(7, "all", "named", "env2")
	suspect("abc0002", 2)
	exec(`delete from app_releases where id=2`)
	if det, err = e.q.Issue(ctx, e.scope, issue, full()); err != nil || len(det.SuspectCommits) != 0 {
		t.Errorf("suspects from another project's release: %+v, %v", det.SuspectCommits, err)
	}
	if deploys, err := e.q.Deploys(ctx, e.scope, full(), ""); err != nil || len(deploys) != 1 || deploys[0].Environment != "named" {
		t.Errorf("deploys = %+v, %v", deploys, err)
	}
}
