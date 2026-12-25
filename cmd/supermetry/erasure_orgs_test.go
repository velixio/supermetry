package main

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/db"
	"supermetry/internal/platform/authz"
	platformhttp "supermetry/internal/platform/http"
	"supermetry/internal/platform/orgs"
	"supermetry/internal/platform/store"
	"supermetry/internal/replay"
	"supermetry/internal/retention"
	"supermetry/internal/testpg"
)

// orgTables lists the tables that belong to an organization and not to one project: with
// a column org_id or a foreign key to orgs, or with a foreign key to such a table. Rows
// that always have a project go with it: TestEraseCoversEveryTable looks at them.
func orgTables(t *testing.T, pool *pgxpool.Pool) map[string]string {
	t.Helper()
	rows, err := pool.Query(context.Background(), `with recursive t as (
  select oid, relname::text as name from pg_class c where relnamespace = current_schema()::regnamespace and relkind in ('r', 'p') and not relispartition and relname not in ('orgs', 'sites')
    and not exists (select 1 from pg_attribute a where a.attrelid = c.oid and a.attname = 'site_id' and a.attnotnull and not a.attisdropped)
), linked(oid, name, how) as (
  select t.oid, t.name, a.attname::text from t join pg_attribute a on a.attrelid = t.oid and not a.attisdropped
  where a.attname in ('org_id', 'org_ids') or exists (select 1 from pg_constraint k where k.conrelid = t.oid and k.contype = 'f' and k.confrelid = 'orgs'::regclass and a.attnum = any(k.conkey))
  union
  select t.oid, t.name, l.name from linked l join pg_constraint k on k.confrelid = l.oid and k.contype = 'f' join t on t.oid = k.conrelid
) select name, string_agg(distinct how, ', ') from linked group by name`)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	var name, how string
	if _, err := pgx.ForEachRow(rows, []any{&name, &how}, func() error { out[name] = how; return nil }); err != nil {
		t.Fatal(err)
	}
	return out
}

// orgColumns says for each column of an organization what an erase does with it, as
// siteColumns does.
var orgColumns = map[string]string{
	"name": `"Erased organization"`, "slug": `"erased-1"`, "erased_at": "set",
	"id": "", "created_at": "", "deleted_at": "", "deletion_notified_at": "", "deletion_reminded_at": "", "deleted_by_kind": "",
	"deleted_by_user_id": "", "github_star_repo_limit": "", "replay_retention_cap_days": "", "erase_requested_at": "",
}

const orgJSON = `select key, value::text from orgs o, jsonb_each(to_jsonb(o)) where o.id = 1`

// keptOrgTables are the tables that still have rows of an organization after its erase,
// each with a reason. A new table with a link to an organization is either erased or
// listed here.
var keptOrgTables = map[string]string{
	"audit_log": "says what was done, also after the erase",
}

// filledOrgs is a database in which every table that belongs to organizations has a row of
// organization 1 and one of organization 2. Organization 1 was deleted 8 days ago with a
// waiting time: its project 11 is erased, but later than any date of the organization in
// these tests. User 1 belongs to both, user 3 only to organization 1.
type filledOrgs struct {
	pool   *pgxpool.Pool
	tables map[string]string
	others map[string][]string // the rows that are not of organization 1
	all    map[string][]string
}

func newFilledOrgs(t *testing.T) *filledOrgs {
	t.Helper()
	pool, _ := testpg.New(t)
	ctx := context.Background()
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	f := &filledOrgs{pool: pool, tables: orgTables(t, pool)}
	projects := siteTables(t, pool)
	checkAllTablesKnown(t, pool, projects)
	for name := range f.tables {
		if _, ok := projects[name]; !ok && !strings.Contains(otherTables["an organization"]+" ", name) {
			t.Errorf("otherTables does not say that %s belongs to an organization", name)
		}
	}
	for _, name := range strings.Fields(otherTables["an organization"]) {
		if _, ok := f.tables[name]; !ok && name != "orgs" && name != "deletion_notice_sends" {
			t.Errorf("orgTables does not find %s", name)
		}
	}
	f.exec(t, `insert into orgs(id,name,slug,deleted_at,deleted_by_kind) overriding system value values (1,'Private company','private-company',now()-interval '8 days','owner'),(2,'Two','two',null,null);
insert into sites(id,org_id,public_id,name,timezone,retention_class,deleted_at,erased_at,settings) overriding system value values (11,1,'organisation','Erased project','UTC',30,now()-interval '8 days',now()+interval '1 hour',jsonb_build_object('erase_version','`+retention.EraseVersion+`'));
insert into users(id,email,name,password_hash,is_admin) overriding system value values (1,'both@example.test','Both','h',true),(2,'two@example.test','Two','h',false),(3,'one@example.test','One','h',false) on conflict do nothing;
do $$ declare c record; begin
  for c in select conrelid::regclass::text as t, conname from pg_constraint
    where contype = 'c' and connamespace = current_schema()::regnamespace and coninhcount = 0 and conrelid not in (0, 'orgs'::regclass) loop
    execute format('alter table %s drop constraint %I', c.t, c.conname);
  end loop;
end $$`)
	special := map[string]string{"app_artifact_bundles.state": "'ok'", "app_dif_uploads.state": "'ok'"}
	for table := range f.tables {
		special[table+".site_id"], special[table+".site_ids"] = "null", "'{}'"
	}
	fill := func(org int) {
		t.Helper()
		if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
			// Foreign keys are not checked here, so the order does not matter.
			if _, err := tx.Exec(ctx, `set local session_replication_role = replica`); err != nil {
				return err
			}
			for table := range f.tables {
				if err := fillTable(ctx, tx, table, org, special); err != nil {
					return fmt.Errorf("fill %s: %w", table, err)
				}
			}
			return nil
		}); err != nil {
			t.Fatal(err)
		}
	}
	fill(2)
	f.exec(t, `insert into memberships(org_id,user_id,role) values (2,1,'admin');
insert into deletion_notice_sends(target_type,target_id,kind,deleted_at,user_id,sent_at) values ('org',2,'scheduled',now(),1,now()),('site',1,'scheduled',now(),1,now());
select setval(pg_get_serial_sequence('audit_log', 'id'), 100);
insert into audit_log(org_id,action,target_type,target_id,metadata) values (2,'organization.renamed','organization',2,'{"from":"Private before","to":"Two"}')`)
	f.tables["deletion_notice_sends"] = "target_id"
	f.others = tableRows(t, pool, f.tables)
	delete(f.tables, "deletion_notice_sends")
	fill(1)
	f.exec(t, `insert into memberships(org_id,user_id,role) values (1,3,'owner');
insert into deletion_notice_sends(target_type,target_id,kind,deleted_at,user_id,sent_at) values ('org',1,'scheduled',now(),3,now());
insert into audit_log(org_id,action,target_type,target_id,metadata) values (1,'organization.deleted','organization',1,'{"scheduled":true}'),
 (1,'organization.renamed','organization',1,'{"from":"Private before","to":"Private company"}'),
 (1,'invitation.created','invitation',5,'{"email":"private@example.test","role":"viewer","site_ids":[1,2],"tags":["private"],"sites":[{"name":"private"}],"count":3,"billing_admin":false}'),
 (null,'instance.organization.deleted','organization',1,'{"slug":"private-company","sites_tombstoned":2}')`)
	f.tables["deletion_notice_sends"] = "target_id"
	f.all = tableRows(t, pool, f.tables)
	return f
}

func (f *filledOrgs) exec(t *testing.T, sql string) {
	t.Helper()
	if _, err := f.pool.Exec(context.Background(), sql); err != nil {
		t.Fatal(err)
	}
}

func (f *filledOrgs) text(t *testing.T, sql string) (out string) {
	t.Helper()
	if err := f.pool.QueryRow(context.Background(), sql).Scan(&out); err != nil {
		t.Fatal(err)
	}
	return out
}

const (
	orgOne   = `select o::text from orgs o where id=1`
	orgTwo   = `select o::text from orgs o where id=2`
	allUsers = `select string_agg(u::text,';' order by id) from users u`
)

// checkErased looks at what is left of organization 1.
func (f *filledOrgs) checkErased(t *testing.T) {
	t.Helper()
	after := tableRows(t, f.pool, f.tables)
	for _, table := range slices.Sorted(maps.Keys(f.tables)) {
		reason, kept := keptOrgTables[table]
		switch {
		case len(f.all[table]) <= len(f.others[table]):
			t.Errorf("%s had no row of the organization before the erase", table)
		case kept && len(after[table]) < len(f.all[table]): // an entry about the erase is new
			t.Errorf("%s loses a row in an erase: remove it from keptOrgTables (%s)", table, reason)
		case !kept && len(after[table]) > len(f.others[table]):
			t.Errorf("%s (linked by %s) keeps rows of an erased organization: erase them, or add it to keptOrgTables with a reason", table, f.tables[table])
		case !kept && !slices.Equal(after[table], f.others[table]):
			t.Errorf("%s: the rows of the other organization changed", table)
		}
		for _, row := range f.others[table] {
			if kept && !slices.Contains(after[table], row) {
				t.Errorf("%s: a row of the other organization changed: %s", table, row)
			}
		}
	}
	for table := range keptOrgTables {
		if _, ok := f.tables[table]; !ok {
			t.Errorf("keptOrgTables names %s, which is not a table of organizations", table)
		}
	}
	if got, want := f.text(t, `select concat_ws(' ',name,slug,deleted_at is not null,erased_at is not null) from orgs where id=1`), "Erased organization erased-1 t t"; got != want {
		t.Errorf("the organization = %q, want %q", got, want)
	}
	if got, want := f.text(t, `select string_agg(concat_ws(' ',action,target_id,metadata),'; ' order by action) from audit_log
		where org_id is distinct from 2 and action in ('organization.deleted','organization.renamed','invitation.created','instance.organization.deleted')`),
		`instance.organization.deleted 1 {"sites_tombstoned": 2}; invitation.created 5 {"count": 3, "site_ids": [1, 2], "billing_admin": false}; organization.deleted 1 {"scheduled": true}; organization.renamed 1 {}`; got != want {
		t.Errorf("entries of the audit log = %s, want %s", got, want)
	}
	if got, want := f.text(t, `select coalesce(string_agg(concat_ws(' ',org_id,actor_user_id,target_type,target_id,metadata-'erased_at'),';'),'') from audit_log where action='organization.erased'`), "1 organization 1 {}"; got != want {
		t.Errorf("audit log = %q, want %q", got, want)
	}
}

// TestEraseOrganizationCoversEveryTable erases an organization that has a row in every
// table that belongs to organizations, and looks at what is left.
func TestEraseOrganizationCoversEveryTable(t *testing.T) {
	f := newFilledOrgs(t)
	other, users, org := f.text(t, orgTwo), f.text(t, allUsers), rowJSON(t, f.pool, orgJSON)
	blobs, err := replay.NewDiskStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for range 2 { // the second run finds nothing to do
		if err := eraseDeletedSites(context.Background(), f.pool, blobs, time.Now()); err != nil {
			t.Fatal(err)
		}
		f.checkErased(t)
	}
	checkColumns(t, "orgs", orgColumns, org, rowJSON(t, f.pool, orgJSON))
	if got := f.text(t, `select coalesce(string_agg(concat_ws(' ',org_id,target_type,target_id,metadata),';'),'') from audit_log where action='api_key.erased'`); got != "1 api_key 1 {}" {
		t.Errorf("entry about the key = %q", got)
	}
	if err := orgs.New(&store.Store{Pool: f.pool}).AdminRestore(context.Background(), 1, 1, time.Now()); !errors.Is(err, store.ErrNotFound) {
		t.Errorf("restore by an instance admin = %v, want ErrNotFound", err)
	}
	if f.text(t, orgTwo) != other {
		t.Error("the other organization was changed")
	}
	if f.text(t, allUsers) != users {
		t.Error("a user was changed")
	}
}

// TestEraseLeavesOrganizationsThatWait: an organization that can still be restored, or
// whose erase is not finished, keeps everything. What an earlier release left of an erased
// one goes.
func TestEraseLeavesOrganizationsThatWait(t *testing.T) {
	f := newFilledOrgs(t)
	ctx := context.Background()
	blobs, err := replay.NewDiskStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	erase := func() error { return eraseDeletedSites(ctx, f.pool, blobs, time.Now()) }
	leftovers := func() error {
		if err := eraseLeftovers(ctx, f.pool, blobs, time.Now()); err != nil {
			return err
		}
		if err := eraseOrgLeftovers(ctx, f.pool, time.Now(), true); err != nil { // once a day
			return err
		}
		return eraseReleaseData(ctx, f.pool, blobs) // its own job
	}
	for _, step := range []struct {
		set  string
		jobs []func() error
	}{
		{`update orgs set deleted_at=null where id=1`, []func() error{erase, leftovers}},
		{`update orgs set deleted_at=now() where id=1`, []func() error{erase, leftovers}},
		{`update orgs set deleted_at=now()-interval '6 days 23 hours' where id=1`, []func() error{erase, leftovers}},
		{`update orgs set deleted_at=now()-interval '30 days' where id=1`, []func() error{leftovers}},
		{`update orgs set erase_requested_at=now() where id=1`, []func() error{leftovers}},
	} {
		f.exec(t, step.set)
		org := f.text(t, orgOne)
		for _, job := range step.jobs {
			if err := job(); err != nil {
				t.Fatal(err)
			}
		}
		if f.text(t, orgOne) != org || !maps.EqualFunc(tableRows(t, f.pool, f.tables), f.all, slices.Equal) {
			t.Fatalf("%s: an organization that is not erased was changed", step.set)
		}
	}

	// As an earlier release marked it.
	f.exec(t, `update orgs set erased_at='2026-12-01',erase_requested_at=null where id=1`)
	if err := leftovers(); err != nil {
		t.Fatal(err)
	}
	f.checkErased(t)
	org := f.text(t, orgOne)
	if got := f.text(t, `select (erased_at='2026-12-01')::text from orgs where id=1`); got != "true" {
		t.Error("the date of the erase changed")
	}
	// A row that a request wrote at the time of the erase.
	f.exec(t, `insert into notification_settings(org_id) values (1)`)
	if err := leftovers(); err != nil {
		t.Fatal(err)
	}
	f.checkErased(t)
	if f.text(t, orgOne) != org {
		t.Error("the organization changed again")
	}
}

// TestEraseOrganizationAfterAnError: the access goes first, an error does not hold up
// another organization, the erase goes on at the next run, and there is no way back.
func TestEraseOrganizationAfterAnError(t *testing.T) {
	f := newFilledOrgs(t)
	ctx := context.Background()
	f.exec(t, `insert into orgs(id,name,slug,deleted_at) overriding system value values (3,'Three','erased-1',now());
create function refuse() returns trigger language plpgsql as $$ begin raise exception 'refused'; end $$;
create trigger refuse before delete on github_star_events for each row execute function refuse()`)
	if err := eraseDeletedSites(ctx, f.pool, nil, time.Now()); err == nil {
		t.Fatal("the error is lost")
	}
	if got, want := f.text(t, `select concat_ws(' ',(select count(*) from api_keys where org_id=1),(select count(*) from memberships where org_id=1),
		(select count(*) from notification_channels where org_id=1),(select count(*) from github_star_repos where org_id=1 and (enabled or token_enc is not null)),
		(select count(*) from github_star_repos where org_id=1),
		(select string_agg(concat_ws('/',name,erased_at is not null),',' order by id) from orgs where id in (1,3)))`), "0 0 0 0 1 Private company/f,Erased organization/t"; got != want {
		t.Fatalf("after an error = %q, want %q", got, want)
	}
	f.exec(t, `insert into memberships(org_id,user_id,role) values (1,3,'owner'); update orgs set deleted_at=now() where id=1`)
	if err := orgs.New(&store.Store{Pool: f.pool}).Restore(ctx, 3, 1, time.Now()); !errors.Is(err, orgs.ErrNotRestorable) {
		t.Fatal("an organization is restored in the middle of its erase")
	}
	f.exec(t, `drop trigger refuse on github_star_events; update orgs set slug='erased-1' where id=3`)
	if err := eraseDeletedSites(ctx, f.pool, nil, time.Now()); err != nil {
		t.Fatal(err)
	}
	// Organization 3 has the address that this one would get.
	if got := f.text(t, `select concat_ws(' ',name,slug ~ '^erased-1-[0-9a-f]{32}$',erased_at is not null) from orgs where id=1`); got != "Erased organization t t" {
		t.Fatalf("organization = %q", got)
	}
}

// TestOldOrganizationsAreLookedAtOnceADay: the frequent job looks only at organizations
// that were erased in the last days.
func TestOldOrganizationsAreLookedAtOnceADay(t *testing.T) {
	f := newFilledOrgs(t)
	ctx := context.Background()
	f.exec(t, `update orgs set erased_at=now()-interval '4 days' where id=1`)
	before := tableRows(t, f.pool, f.tables)
	if err := eraseOrgLeftovers(ctx, f.pool, time.Now(), false); err != nil {
		t.Fatal(err)
	}
	if !maps.EqualFunc(tableRows(t, f.pool, f.tables), before, slices.Equal) {
		t.Error("the frequent job looked at an old organization")
	}
	if err := eraseOrgLeftovers(ctx, f.pool, time.Now(), true); err != nil {
		t.Fatal(err)
	}
	// Release data has its own job. Without a storage it keeps the rows of uploads, which
	// know the names of the files.
	blobs, err := replay.NewDiskStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := eraseReleaseData(ctx, f.pool, blobs); err != nil {
		t.Fatal(err)
	}
	f.checkErased(t)
	f.exec(t, `update orgs set erased_at=now()-interval '2 days' where id=1; insert into notification_settings(org_id) values (1)`)
	if err := eraseOrgLeftovers(ctx, f.pool, time.Now(), false); err != nil {
		t.Fatal(err)
	}
	f.checkErased(t)
}

// TestOrganizationWaitsForAProjectDeletedEarlier: the only project was deleted on its own 6
// days before the organization. It is erased a day later, but the organization has its own
// 7 days, whoever deleted it, and can be restored until then.
func TestOrganizationWaitsForAProjectDeletedEarlier(t *testing.T) {
	const day = 24 * time.Hour
	for _, by := range []string{"owner", "admin"} {
		for _, end := range []string{"restored", "erased"} {
			t.Run(by+" "+end, func(t *testing.T) {
				pool, _ := testpg.New(t)
				ctx := context.Background()
				if err := db.Migrate(ctx, pool); err != nil {
					t.Fatal(err)
				}
				if _, err := pool.Exec(ctx, `insert into users(id,email,name,password_hash,is_admin) overriding system value values (101,'root@example.test','Root','h',true),(102,'owner@example.test','Owner','h',false);
insert into orgs(id,name,slug) overriding system value values (50,'Acme','acme-waits'),(51,'Other','other-lives');
insert into memberships(org_id,user_id,role) values (50,102,'owner');
insert into notification_settings(org_id) values (50);
insert into sites(id,org_id,public_id,name,timezone,retention_class,is_demo,deleted_at) overriding system value values
 (60,50,'waitsearlier','Real','UTC',30,false,now()-interval '6 days'),(61,50,'waitsdemo001','Demo','UTC',30,true,null)`); err != nil {
					t.Fatal(err)
				}
				data := &store.Store{Pool: pool}
				services, organizations := platformhttp.Services{Store: data}, orgs.New(data)
				restore := func(now time.Time) error {
					if by == "admin" {
						return organizations.AdminRestore(ctx, 101, 50, now)
					}
					return organizations.Restore(ctx, 102, 50, now)
				}
				var err error
				if by == "admin" {
					err = services.AdminDeleteOrg(ctx, 101, 50)
				} else {
					err = services.DeleteOrg(ctx, authz.Principal{UserID: 102, OrgID: 50, Role: authz.RoleOwner}, 50)
				}
				if err != nil {
					t.Fatal(err)
				}
				deleted := time.Now()
				state := func() (out string) {
					t.Helper()
					if err := pool.QueryRow(ctx, `select concat_ws(' ',name,deleted_at is not null,erased_at is not null,erase_requested_at is not null,
						(select count(*) from memberships where org_id=50),(select count(*) from notification_settings where org_id=50),
						(select count(*) from sites where org_id=50 and erased_at is not null)) from orgs where id=50`).Scan(&out); err != nil {
						t.Fatal(err)
					}
					return out
				}
				for _, step := range []struct {
					after time.Duration
					want  string
				}{{0, "Acme t f f 1 1 1"}, {2 * day, "Acme t f f 1 1 2"}, {7*day - time.Hour, "Acme t f f 1 1 2"}} {
					if err := eraseDeletedSites(ctx, pool, nil, deleted.Add(step.after)); err != nil {
						t.Fatal(err)
					}
					if got := state(); got != step.want {
						t.Fatalf("after %s = %q, want %q", step.after, got, step.want)
					}
				}
				if by == "owner" {
					if list, err := store.DeletedOrgsForOwner(ctx, pool, 102, deleted.Add(6*day)); err != nil || len(list) != 1 {
						t.Fatalf("organizations that the owner can restore = %v, %v", list, err)
					}
				}
				if end == "restored" {
					if err := restore(deleted.Add(7*day - time.Hour)); err != nil {
						t.Fatal(err)
					}
					if err := eraseDeletedSites(ctx, pool, nil, deleted.Add(30*day)); err != nil {
						t.Fatal(err)
					}
					if got := state(); got != "Acme f f f 1 1 2" {
						t.Fatalf("a restored organization = %q", got)
					}
					return
				}
				if err := eraseDeletedSites(ctx, pool, nil, deleted.Add(7*day+time.Minute)); err != nil {
					t.Fatal(err)
				}
				if got := state(); got != "Erased organization t t f 0 0 2" {
					t.Fatalf("after the waiting time = %q", got)
				}
				if err := restore(deleted.Add(7*day + time.Minute)); err == nil {
					t.Fatal("an erased organization is restored")
				}
			})
		}
	}
}
