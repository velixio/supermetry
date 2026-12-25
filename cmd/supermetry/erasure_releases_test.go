package main

import (
	"context"
	"strings"
	"testing"
	"time"

	"supermetry/internal/apprelease"
	"supermetry/internal/db"
	"supermetry/internal/replay"
	"supermetry/internal/testpg"
)

// Project 1 is due for its erase and 2 lives, both in organization 1. Project 4 is the
// only one of organization 3 and due with it. Project 5 was erased earlier. Nothing was
// erased in organization 2.
const releaseFixture = `
insert into orgs(id,name,slug,deleted_at) overriding system value values
	(1,'One','one',null), (2,'Two','two',null), (3,'Three','three',now()-interval '8 days');
insert into sites(id,org_id,public_id,name,timezone,retention_class,kind,deleted_at,erased_at,deleted_with_org) overriding system value values
	(1,1,'eraserel0001','A','UTC',30,'app',now()-interval '8 days',null,false),
	(2,1,'eraserel0002','B','UTC',30,'app',null,null,false),
	(6,2,'eraserel0006','E','UTC',30,'app',null,null,false),
	(4,3,'eraserel0004','C','UTC',30,'app',now()-interval '8 days',null,true),
	(5,1,'eraserel0005','D','UTC',30,'app',now()-interval '90 days',now()-interval '80 days',false);
insert into users(id,email,name,password_hash) overriding system value values (1,'owner@example.test','O','h') on conflict do nothing;
insert into app_releases(id,org_id,version,site_ids) overriding system value values
	(1,1,'only erased','{1}'), (2,1,'two erased','{5,1}'), (3,1,'both','{1,2}'), (4,1,'living','{2}'),
	(5,1,'all','{}'), (6,3,'other all','{}'), (7,3,'other','{4}'), (8,1,'long erased','{5}');
insert into app_deploys(org_id,release_id,environment,name,site_ids) values
	(1,1,'e','only erased','{}'), (1,3,'e','both','{}'), (1,3,'e','both to erased','{1}'), (1,3,'e','both to two','{1,2}'),
	(1,4,'e','living','{2}'), (1,5,'e','all to erased','{1}'), (1,5,'e','all','{}'), (3,6,'e','other','{}');
insert into app_repositories(id,org_id,name) overriding system value values
	(1,1,'shared'), (2,1,'only erased'), (3,3,'other'), (4,1,'unused'), (5,2,'not used in 2'), (6,2,'two');
insert into app_commits(id,org_id,repository_id,sha,author_name,author_email) overriding system value values
	(1,1,1,'aaaa1','E','erased@example.test'), (2,1,1,'aaaa2','S','shared@example.test'), (3,1,2,'aaaa3','E','erased@example.test'),
	(4,1,1,'aaaa4','L','living@example.test'), (5,3,3,'aaaa5','O','other@example.test'),
	(6,2,6,'aaaa6','U','unused@example.test');
insert into app_commit_files(commit_id,path) select id,'file'||id from app_commits;
insert into app_release_commits(release_id,commit_id,position) values
	(1,1,0),(1,2,1),(2,3,0),(3,2,0),(4,4,0),(5,4,0),(6,5,0),(7,5,0),(8,1,0);
insert into app_release_refs(release_id,repository,commit_sha) values (1,'erased','aaaa1'), (3,'both','aaaa2'), (6,'other','aaaa5');
insert into api_keys(org_id,name,prefix,hash,scopes,site_ids,created_by)
	select org,name,lpad(n::text,8,'0'),sha256(name::bytea),scopes,sites,1 from (values
		(1,1::bigint,'erased','{releases:write}'::text[],'{1}'::int[]), (2,1,'both','{releases:write}','{1,2}'),
		(3,1,'living','{releases:write}','{2}'), (4,1,'every project','{releases:write}',null), (5,1,'reads','{stats:read}','{1}'),
		(6,3,'other','{releases:write}','{4}'), (7,3,'other every project','{releases:write}',null)) k(n,org,name,scopes,sites)`

// releaseState shows what is left of releases, their commits and the upload tokens.
var releaseState = map[string]string{
	"releases":     `select string_agg(version||' '||site_ids::text, ', ' order by id) from app_releases`,
	"deploys":      `select string_agg(name||' '||site_ids::text, ', ' order by id) from app_deploys`,
	"commits":      `select string_agg(sha||' '||author_email, ', ' order by id) from app_commits`,
	"files":        `select string_agg(path, ', ' order by path) from app_commit_files`,
	"refs":         `select string_agg(repository, ', ' order by repository) from app_release_refs`,
	"repositories": `select string_agg(name, ', ' order by id) from app_repositories`,
	"log":          `select string_agg(k.name, ', ' order by k.id) from audit_log a join (values (1,1,'erased'),(5,1,'reads'),(6,3,'other'),(7,3,'other every project')) k(id,org,name) on k.id=a.target_id and k.org=a.org_id where a.action='api_key.erased' and a.metadata='{}' and a.actor_user_id is null`,
	"keys":         `select string_agg(name||' '||coalesce(site_ids::text,'-'), ', ' order by id) from api_keys`,
}

// Erasing a project removes the releases that only it had, with everything that hangs
// on them. What a living project uses stays, and so does what no release uses in an
// organization without an erase.
func TestEraseRemovesReleaseData(t *testing.T) {
	pool, _ := testpg.New(t)
	ctx := context.Background()
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, releaseFixture); err != nil {
		t.Fatal(err)
	}
	if err := eraseDeletedSites(ctx, pool, nil, time.Now()); err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string]string{
		"releases":     "both {2}, living {2}, all {}",
		"deploys":      "both {}, both to two {2}, living {2}, all {}",
		"commits":      "aaaa2 shared@example.test, aaaa4 living@example.test, aaaa6 unused@example.test",
		"files":        "file2, file4, file6",
		"refs":         "both",
		"repositories": "shared, not used in 2, two",
		"keys":         "both {2}, living {2}, every project -",
		"log":          "erased, reads, other, other every project",
	} {
		var got string
		if err := pool.QueryRow(ctx, `select coalesce((`+releaseState[name]+`), '')`).Scan(&got); err != nil {
			t.Fatal(name, err)
		}
		if got != want {
			t.Errorf("%s:\n got %s\nwant %s", name, got, want)
		}
	}
}

// The files of a shared upload stay for the living project, and the ones that only
// erased projects had go from the storage too. A second run changes nothing.
func TestEraseRemovesUploadedFiles(t *testing.T) {
	pool, _ := testpg.New(t)
	ctx := context.Background()
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	blobs, err := replay.NewDiskStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, releaseFixture+`;
insert into app_artifact_bundles(id,org_id,site_ids,checksum,state) overriding system value values
	(1,1,'{1}',repeat('a',40),'ok'), (2,1,'{1,2}',repeat('b',40),'ok'), (3,3,'{}',repeat('c',40),'ok');
insert into app_artifact_files(bundle_id,org_id,site_id,url,type,blob_key) values
	(1,1,1,'u','minified_source','k'), (2,1,1,'u','minified_source','k'), (2,1,2,'u','minified_source','k'), (3,3,null,'u','minified_source','k')`); err != nil {
		t.Fatal(err)
	}
	for org, sums := range map[string][]string{"1": {"a", "b"}, "3": {"c"}} {
		for _, sum := range sums {
			if _, err := blobs.PutIfAbsent(ctx, "bundles/"+org+"/"+strings.Repeat(sum, 40)+"/file", strings.NewReader("x")); err != nil {
				t.Fatal(err)
			}
		}
	}
	for run := range 2 {
		if err := eraseDeletedSites(ctx, pool, blobs, time.Now()); err != nil {
			t.Fatal(err)
		}
		if run == 1 { // what the hourly job does
			if _, err := pool.Exec(ctx, `insert into app_artifact_files(bundle_id,org_id,site_id,url,type,blob_key) values (2,1,1,'late','minified_source','k')`); err != nil {
				t.Fatal(err)
			}
			if err := eraseReleaseData(ctx, pool, blobs); err != nil {
				t.Fatal(err)
			}
		}
		var rows string
		if err := pool.QueryRow(ctx, `select (select string_agg(id||' '||site_ids::text, ', ') from app_artifact_bundles) || '; ' || (select string_agg(bundle_id||' '||site_id, ', ') from app_artifact_files)`).Scan(&rows); err != nil {
			t.Fatal(err)
		}
		left, err := blobs.List(ctx, "bundles/")
		if err != nil {
			t.Fatal(err)
		}
		if rows != "2 {2}; 2 2" || len(left) != 1 || !strings.Contains(left[0].Key, "/bbbb") {
			t.Fatalf("run %d: rows %s, files %v", run, rows, left)
		}
	}
}

// A deploy of a living project can hang on the release of an erased one. It stays: on the
// release that the living project has for the version, else on the emptied one.
func TestEraseKeepsDeploysOfLivingProjects(t *testing.T) {
	pool, _ := testpg.New(t)
	ctx := context.Background()
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, releaseFixture+`;
insert into app_releases(id,org_id,version,site_ids,url,ref,status,date_released) overriding system value values
	(20,1,'no other','{1}','https://example.test/1','main','archived',now()), (21,1,'own','{1}','','','open',null), (22,1,'own','{2}','','','open',null),
	(23,1,'whole','{5,1}','','','open',null), (24,1,'whole','{}','','','open',null);
insert into app_release_commits(release_id,commit_id,position) values (20,1,0), (21,1,0), (22,4,0);
insert into app_release_refs(release_id,repository,commit_sha) values (20,'erased','aaaa1');
insert into app_deploys(org_id,release_id,environment,name,site_ids) values
	(1,20,'e','20 to two','{2}'), (1,20,'e','20 to both','{1,2}'), (1,20,'e','20 to erased','{1}'), (1,20,'e','20','{}'),
	(1,21,'e','21 to two','{2}'), (1,21,'e','21','{}'), (1,23,'e','23 to two','{5,2}')`); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if err := eraseDeletedSites(ctx, pool, nil, time.Now()); err != nil {
			t.Fatal(err)
		}
		if err := eraseReleaseData(ctx, pool, nil); err != nil {
			t.Fatal(err)
		}
		for query, want := range map[string]string{
			`select string_agg(concat_ws(' ', id, site_ids, url, ref, status, date_released), ', ' order by id) from app_releases where id >= 20`: "20 {2}   open, 22 {2}   open, 24 {}   open",
			`select string_agg(concat_ws(' ', name, site_ids, release_id), ', ' order by id) from app_deploys where name ~ '^2'`:                  "20 to two {2} 20, 20 to both {2} 20, 21 to two {2} 22, 23 to two {2} 24",
			`select string_agg(release_id||' '||commit_id, ', ') from app_release_commits where release_id >= 20`:                                 "22 4",
			`select count(*)::text from app_release_refs where release_id >= 20`:                                                                  "0",
		} {
			var got string
			if err := pool.QueryRow(ctx, query).Scan(&got); err != nil {
				t.Fatal(err)
			}
			if got != want {
				t.Errorf("%s:\n got %s\nwant %s", query, got, want)
			}
		}
	}
}

// Each living project uses the same release for a version before and after another project
// is erased, with the same commits and deploys. A shared release that gets shorter must not
// come before the one that a project has of its own.
func TestEraseLeavesLivingProjectsTheirRelease(t *testing.T) {
	pool, _ := testpg.New(t)
	ctx := context.Background()
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, releaseFixture+`;
insert into sites(id,org_id,public_id,name,timezone,retention_class,kind) overriding system value values
	(7,1,'eraserel0007','F','UTC',30,'app'), (8,1,'eraserel0008','G','UTC',30,'app');
insert into app_releases(id,org_id,version,site_ids,ref) overriding system value values
	(30,1,'own','{1,2}','30'), (31,1,'own','{2}','31'),
	(32,1,'older','{2,7}','32'), (33,1,'older','{1,2}','33'),
	(34,1,'one of two','{1,2,7}','34'), (35,1,'one of two','{2}','35'),
	(36,1,'whole','{2,1}','36'), (37,1,'whole','{}','37'),
	(38,1,'deploy of another','{1,2}','38'), (39,1,'deploy of another','{2}','39'),
	(40,1,'chain','{1,2,7}','40'), (41,1,'chain','{1,2}','41'), (42,1,'chain','{5,1,7,8}','42');
insert into app_commits(id,org_id,repository_id,sha) overriding system value select id,1,1,'bbbb'||id from app_releases where id >= 30;
insert into app_release_commits(release_id,commit_id,position) select id,id,0 from app_releases where id >= 30;
insert into app_deploys(org_id,release_id,environment,name,site_ids) select 1,id,'e',id||' none','{}' from app_releases where id >= 30;
insert into app_deploys(org_id,release_id,environment,name,site_ids) select 1,id,'e',id||' two','{1,2}' from app_releases where id >= 30;
insert into app_deploys(org_id,release_id,environment,name,site_ids) values (1,38,'e','38 eight','{8}')`); err != nil {
		t.Fatal(err)
	}
	read := func(query string) (got string) {
		t.Helper()
		if err := pool.QueryRow(ctx, query).Scan(&got); err != nil {
			t.Fatal(err)
		}
		return got
	}
	used := `select string_agg(concat_ws(' ', v.version, s.id, u.id, u.ref,
			(select string_agg(c.sha, '+') from app_release_commits l join app_commits c on c.id=l.commit_id where l.release_id=u.id),
			(select string_agg(d.name, '+' order by d.id) from app_deploys d join app_releases r on r.id=d.release_id
				where r.org_id=1 and r.version=v.version and ` + apprelease.DeployApplies("s.id") + `)), E'\n' order by v.version, s.id)
		from (select distinct version from app_releases where id >= 30) v cross join sites s
		left join app_releases u on u.id=` + apprelease.SiteRow("1", "v.version", "s.id") + `
		where s.id = any('{2,7,8}') and not (v.version='deploy of another' and s.id=8)`
	before := read(used)
	for _, line := range []string{"own 2 31 31 bbbb31 31 none+30 two+31 two", "older 2 32 ", "one of two 7 34 ", "whole 2 36 ", "chain 2 41 ", "chain 7 40 ", "chain 8 42 "} {
		if !strings.Contains("\n"+before, "\n"+line) {
			t.Fatalf("no line %q before the erase:\n%s", line, before)
		}
	}
	for range 2 {
		if err := eraseDeletedSites(ctx, pool, nil, time.Now()); err != nil {
			t.Fatal(err)
		}
		if err := eraseReleaseData(ctx, pool, nil); err != nil {
			t.Fatal(err)
		}
		if after := read(used); after != before {
			t.Errorf("the living projects use\n%s\nbefore the erase\n%s", after, before)
		}
		if got, want := read(`select string_agg(id||' '||site_ids::text||' '||ref, ', ' order by id) from app_releases where id >= 30`),
			"31 {2} 31, 32 {2,7} 32, 34 {7} 34, 35 {2} 35, 36 {2} 36, 37 {} 37, 38 {8} , 39 {2} 39, 40 {7} 40, 41 {2} 41, 42 {8} 42"; got != want {
			t.Errorf("releases:\n got %s\nwant %s", got, want)
		}
	}
}

// A release that cannot be changed does not hold up the others.
func TestEraseGoesOnAfterABadRelease(t *testing.T) {
	pool, _ := testpg.New(t)
	ctx := context.Background()
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, releaseFixture+`;
insert into app_releases(id,org_id,version,site_ids) overriding system value values (30,1,'kept','{1}'), (31,1,'shared','{1,2}');
insert into app_deploys(org_id,release_id,environment,name,site_ids) values (1,30,'e','kept','{2}');
create function refuse() returns trigger language plpgsql as $$ begin raise exception 'refused'; end $$;
create trigger refuse before update or delete on app_releases for each row when (old.version in ('only erased','both')) execute function refuse()`); err != nil {
		t.Fatal(err)
	}
	if err := eraseDeletedSites(ctx, pool, nil, time.Now()); err == nil || !strings.Contains(err.Error(), "refused") {
		t.Fatalf("error = %v", err)
	}
	var got string
	if err := pool.QueryRow(ctx, releaseState["releases"]).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if want := "only erased {1}, both {1,2}, living {2}, all {}, kept {2}, shared {2}"; got != want {
		t.Errorf("releases:\n got %s\nwant %s", got, want)
	}
}

// One step that fails does not hold up the others.
func TestEraseReleaseDataGoesOnAfterAnError(t *testing.T) {
	pool, _ := testpg.New(t)
	ctx := context.Background()
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	blobs, err := replay.NewDiskStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := blobs.PutIfAbsent(ctx, "bundles/1/"+strings.Repeat("a", 40)+"/file", strings.NewReader("x")); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, releaseFixture+`;
insert into app_artifact_bundles(id,org_id,site_ids,checksum,state) overriding system value values (1,1,'{1}',repeat('a',40),'ok');
create function refuse() returns trigger language plpgsql as $$ begin raise exception 'refused'; end $$;
create trigger refuse before delete on app_releases for each row execute function refuse()`); err != nil {
		t.Fatal(err)
	}
	if err := eraseDeletedSites(ctx, pool, blobs, time.Now()); err == nil || !strings.Contains(err.Error(), "app_releases") {
		t.Fatalf("error = %v, want one that names the table", err)
	}
	var keys, bundles int
	if err := pool.QueryRow(ctx, `select (select count(*) from api_keys), (select count(*) from app_artifact_bundles)`).Scan(&keys, &bundles); err != nil {
		t.Fatal(err)
	}
	if left, err := blobs.List(ctx, "bundles/"); err != nil || len(left) != 0 || keys != 3 || bundles != 0 {
		t.Fatalf("%d keys, %d bundles, files %v, %v; want 3 and none", keys, bundles, left, err)
	}
}
