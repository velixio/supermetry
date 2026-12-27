package orgbundle

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/db"
	"supermetry/internal/platform/authz"
	"supermetry/internal/platform/invites"
	"supermetry/internal/platform/sitesvc"
	"supermetry/internal/platform/store"
	"supermetry/internal/privacy"
	"supermetry/internal/shownerror"
	coresites "supermetry/internal/sites"
	"supermetry/internal/testpg"
)

type fakeInviter struct {
	calls []string
	err   error
}

func (f *fakeInviter) Create(_ context.Context, _ authz.Principal, email string, role authz.Role, siteIDs []int32, _ ...invites.Access) (string, error) {
	f.calls = append(f.calls, email+"/"+string(role)+"/"+strings.Join(idsText(siteIDs), ","))
	return "link", f.err
}

func idsText(ids []int32) []string {
	var out []string
	for _, id := range ids {
		out = append(out, itoa(int64(id)))
	}
	return out
}

func itoa(v int64) string { b, _ := json.Marshal(v); return string(b) }

type rig struct {
	pool  *pgxpool.Pool
	svc   *Service
	inv   *fakeInviter
	ctx   context.Context
	owner authz.Principal // organization 1
	other authz.Principal // organization 2
}

func newRig(t *testing.T) *rig {
	t.Helper()
	pool, _ := testpg.New(t)
	ctx := context.Background()
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `
		insert into orgs(id,name,slug) overriding system value values (1,'Source','source'),(2,'Target','target');
		insert into users(id,email,name,password_hash) overriding system value values
		 (11,'owner@example.test','Owner','hash'),(12,'editor@example.test','Editor','hash'),(13,'viewer@example.test','Viewer','hash'),(14,'o2@example.test','Owner Two','hash');
		insert into memberships(org_id,user_id,role,site_ids) values (1,11,'owner',null),(1,12,'editor','{7}'),(1,13,'viewer',null),(2,14,'owner',null);
		insert into sites(id,org_id,public_id,name,timezone,retention_class,allowed_hosts,settings,slug) overriding system value values
		 (7,1,'bundlesite01','Docs','Europe/Berlin',90,'{docs.example.test}',
		  '{"profiles_enabled":true,"exclude_paths":["/admin"],"smtp":{"pass":"smtp-secret"},"icon_url":"https://x.test/i.png","replay":{"enabled":true,"sample_rate":50}}','docs'),
		 (8,1,'bundlesite02','Shop','UTC',30,'{shop.example.test}','{}','shop');
		insert into goals(site_id,kind,match,value,name) values (7,'page','exact','/thanks','Thanks'),(7,'event','exact','signup','Signup');
		insert into funnels(site_id,name,steps) values (7,'Checkout','[{"type":"page","value":"/cart"},{"type":"page","value":"/thanks"}]');
		insert into segments(site_id,name,filters) values (7,'Mobile','[{"field":"device","op":"is","value":"mobile"}]');
		insert into notification_channels(id,org_id,kind,name,config) overriding system value values
		 (1,1,'webhook','Ops hook','{"url":"https://hooks.example.test/SECRET-PATH","secret":"whsec_123"}'),
		 (2,1,'email','Team mail','{"to":"team@example.test"}');
		insert into notification_channels(id,org_id,kind,name,config) overriding system value values (3,2,'email','Team mail','{"to":"team@example.test"}');
		insert into alerts(site_id,kind,threshold,goal_id,channel_ids,enabled,name) values
		 (7,'goal_reached',5,(select id from goals where name='Thanks'),'{1,2}',true,'Thanks reached'),(7,'traffic_drop',50,null,'{1}',true,'Drop'),(7,'traffic_spike',200,null,'{2}',true,'Spike');
		insert into shared_links(site_id,slug_hash,password_hash,created_by,config) values (7,decode(repeat('ab',32),'hex'),'$argon2id$secrethash',11,'{"show_pages":true}')`); err != nil {
		t.Fatal(err)
	}
	data := &store.Store{Pool: pool}
	registry := sitesvc.NewRegistry(data, time.Hour)
	t.Cleanup(registry.Close)
	sites := sitesvc.New(data, registry, privacy.Identified)
	inv := &fakeInviter{}
	svc := New(pool, sites, inv, func() time.Time { return time.Date(2026, 11, 18, 10, 0, 0, 0, time.UTC) })
	svc.Refresh = registry.Invalidate
	return &rig{pool: pool, svc: svc, inv: inv, ctx: ctx,
		owner: authz.Principal{UserID: 11, OrgID: 1, Role: authz.RoleOwner}, other: authz.Principal{UserID: 14, OrgID: 2, Role: authz.RoleOwner}}
}

func TestExportContainsNoSecrets(t *testing.T) {
	r := newRig(t)
	b, err := r.svc.Export(r.ctx, r.owner)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(b)
	for _, secret := range []string{"SECRET-PATH", "whsec_123", "smtp-secret", "argon2", "abababab", "x.test/i.png", "team@example.test", "hash"} {
		if strings.Contains(string(raw), secret) {
			t.Errorf("bundle contains %q", secret)
		}
	}
	if len(b.Sites) != 2 || len(b.Channels) != 2 || len(b.Members) != 3 {
		t.Fatalf("sites=%d channels=%d members=%d", len(b.Sites), len(b.Channels), len(b.Members))
	}
	docs := b.Sites[0]
	if docs.Slug != "docs" || docs.RetentionDays != 90 || len(docs.Goals) != 2 || len(docs.Funnels) != 1 || len(docs.Segments) != 1 || len(docs.Alerts) != 3 || len(docs.ShareLinks) != 1 {
		t.Fatalf("docs site = %+v", docs)
	}
	if !docs.ShareLinks[0].HasPassword || docs.Alerts[0].GoalRef != "g1" || len(docs.Alerts[0].Channels) != 2 {
		t.Fatalf("share/alert refs = %+v %+v", docs.ShareLinks[0], docs.Alerts[0])
	}
	var audits int
	_ = r.pool.QueryRow(r.ctx, `select count(*) from audit_log where org_id=1 and action='org.settings_exported'`).Scan(&audits)
	if audits != 1 {
		t.Fatalf("export audit rows = %d", audits)
	}
	if b.Members[1].Email != "editor@example.test" || len(b.Members[1].SiteSlugs) != 1 || b.Members[1].SiteSlugs[0] != "docs" {
		t.Fatalf("members = %+v", b.Members)
	}
}

func TestRoundTripIntoNewOrganization(t *testing.T) {
	r := newRig(t)
	b, err := r.svc.Export(r.ctx, r.owner)
	if err != nil {
		t.Fatal(err)
	}
	// Through JSON, as the endpoints do.
	raw, _ := json.Marshal(b)
	var in Bundle
	if err := json.Unmarshal(raw, &in); err != nil {
		t.Fatal(err)
	}

	dry, err := r.svc.Import(r.ctx, r.other, in, ImportOptions{DryRun: true, InviteMembers: true})
	if err != nil {
		t.Fatal(err)
	}
	if !dry.DryRun || len(dry.Sites) != 2 || dry.Sites[0].Action != "create" || dry.Sites[0].Goals != 2 || dry.Sites[0].Alerts != 3 {
		t.Fatalf("dry run = %+v", dry)
	}
	var n int
	_ = r.pool.QueryRow(r.ctx, `select count(*) from sites where org_id=2`).Scan(&n)
	if n != 0 || len(r.inv.calls) != 0 {
		t.Fatalf("a dry run wrote data: sites=%d invites=%v", n, r.inv.calls)
	}

	rep, err := r.svc.Import(r.ctx, r.other, in, ImportOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range rep.Sites {
		if s.Action != "created" {
			t.Fatalf("site result %+v (report %+v)", s, rep)
		}
	}
	if len(r.inv.calls) != 0 {
		t.Fatalf("members were invited without InviteMembers: %v", r.inv.calls)
	}
	for _, m := range rep.Members {
		if m.Action != "listed_only" {
			t.Fatalf("member %+v", m)
		}
	}
	var siteID int32
	var tz, hosts, settings string
	var retention int
	if err := r.pool.QueryRow(r.ctx, `select id,timezone,array_to_string(allowed_hosts,','),retention_class,settings::text from sites where org_id=2 and name='Docs'`).
		Scan(&siteID, &tz, &hosts, &retention, &settings); err != nil {
		t.Fatal(err)
	}
	if tz != "Europe/Berlin" || hosts != "docs.example.test" || retention != 90 {
		t.Fatalf("site = %s %s %d", tz, hosts, retention)
	}
	if !strings.Contains(settings, "/admin") || strings.Contains(settings, "smtp") {
		t.Fatalf("settings = %s", settings)
	}
	var goals, funnels, segments, alerts, disabled, linked int
	_ = r.pool.QueryRow(r.ctx, `select (select count(*) from goals where site_id=$1),(select count(*) from funnels where site_id=$1),(select count(*) from segments where site_id=$1),
		(select count(*) from alerts where site_id=$1),(select count(*) from alerts where site_id=$1 and not enabled),
		(select count(*) from alerts a join goals g on g.id=a.goal_id where a.site_id=$1 and g.site_id=$1)`, siteID).Scan(&goals, &funnels, &segments, &alerts, &disabled, &linked)
	if goals != 2 || funnels != 1 || segments != 1 || alerts != 3 || linked != 1 {
		t.Fatalf("goals=%d funnels=%d segments=%d alerts=%d goal-linked=%d", goals, funnels, segments, alerts, linked)
	}
	// Org 2 has an email channel "Team mail" but no webhook "Ops hook": the
	// drop alert only used the webhook and arrives disabled.
	if disabled != 1 {
		t.Fatalf("disabled alerts = %d, want 1 (no matching channel)", disabled)
	}
	var links int
	_ = r.pool.QueryRow(r.ctx, `select count(*) from shared_links where site_id=$1`, siteID).Scan(&links)
	if links != 0 {
		t.Fatal("an import must not create share links")
	}

	again, err := r.svc.Import(r.ctx, r.other, in, ImportOptions{})
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range again.Sites {
		if s.Action != "skip_exists" {
			t.Fatalf("second import site %+v", s)
		}
	}
	_ = r.pool.QueryRow(r.ctx, `select count(*) from goals where site_id=$1`, siteID).Scan(&goals)
	if goals != 2 {
		t.Fatalf("second import duplicated goals: %d", goals)
	}
	// One entry, for the project whose replay settings are not the defaults.
	var entries int
	var changes string
	if err := r.pool.QueryRow(r.ctx, `select count(*), min(metadata->>'changes') from audit_log
		where action='site.replay_settings_changed' and org_id=2 and actor_user_id=$1`, r.other.UserID).Scan(&entries, &changes); err != nil {
		t.Fatal(err)
	}
	if entries != 1 || changes != `[{"new": true, "old": false, "setting": "enabled"}, {"new": 50, "old": 15, "setting": "sample_rate"}]` {
		t.Fatalf("%d entries of the replay settings: %s", entries, changes)
	}
}

// losesChannel creates projects, and deletes a channel after the import has made its plan.
type losesChannel struct {
	SiteCreator
	pool *pgxpool.Pool
	id   int64
}

func (l losesChannel) Create(ctx context.Context, principal authz.Principal, input any, legacy ...any) (coresites.Site, error) {
	if _, err := l.pool.Exec(ctx, `delete from notification_channels where id=$1`, l.id); err != nil {
		return coresites.Site{}, err
	}
	return l.SiteCreator.Create(ctx, principal, input, legacy...)
}

func TestImportLeavesOutChannelDeletedMeanwhile(t *testing.T) {
	r := newRig(t)
	b, err := r.svc.Export(r.ctx, r.owner)
	if err != nil {
		t.Fatal(err)
	}
	r.svc.sites = losesChannel{SiteCreator: r.svc.sites, pool: r.pool, id: 3}
	rep, err := r.svc.Import(r.ctx, r.other, b, ImportOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if rep.Sites[0].Action != "created" || rep.Sites[0].AlertsDisabled != 3 {
		t.Fatalf("site = %+v, want it created with 3 disabled alerts", rep.Sites[0])
	}
	if !strings.Contains(strings.Join(rep.Warnings, "\n"), "was deleted during the import") {
		t.Errorf("warnings = %q do not name the deleted channel", rep.Warnings)
	}
	var named int
	if err := r.pool.QueryRow(r.ctx, `select count(*) from alerts a join sites s on s.id=a.site_id
		where s.org_id=2 and (a.channel_ids <> '{}' or a.enabled)`).Scan(&named); err != nil {
		t.Fatal(err)
	}
	if named != 0 {
		t.Errorf("%d alerts name the deleted channel or are enabled without one", named)
	}
}

// createsProject calls after for each project that the import has created.
type createsProject struct {
	SiteCreator
	after func() error
}

func (c createsProject) Create(ctx context.Context, principal authz.Principal, input any, legacy ...any) (coresites.Site, error) {
	site, err := c.SiteCreator.Create(ctx, principal, input, legacy...)
	if err != nil {
		return site, err
	}
	return site, c.after()
}

func TestImportWaitsForOpenChannelDeletion(t *testing.T) {
	for name, tt := range map[string]struct {
		commit   bool
		disabled int
		channels string
	}{
		// The drop alert has no matching channel and is always disabled.
		"committed":   {true, 3, "{}"},
		"rolled back": {false, 1, "{3}"},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			ctx, cancel := context.WithTimeout(r.ctx, 30*time.Second)
			defer cancel()
			b, err := r.svc.Export(ctx, r.owner)
			if err != nil {
				t.Fatal(err)
			}
			b.Sites = b.Sites[:1]
			var deletion pgx.Tx
			defer func() {
				if deletion != nil {
					_ = deletion.Rollback(context.Background())
				}
			}()
			opened := make(chan struct{})
			r.svc.sites = createsProject{r.svc.sites, func() error {
				var err error
				if deletion, err = r.pool.Begin(ctx); err != nil {
					return err
				}
				_, err = deletion.Exec(ctx, `delete from notification_channels where id=3`)
				close(opened)
				return err
			}}
			type result struct {
				report Report
				err    error
			}
			imported := make(chan result, 1)
			go func() {
				report, err := r.svc.Import(ctx, r.other, b, ImportOptions{})
				imported <- result{report, err}
			}()
			select {
			case <-opened:
			case got := <-imported:
				t.Fatalf("Import() = %+v before the deletion was open", got)
			}
			for waiting := false; !waiting; time.Sleep(10 * time.Millisecond) {
				select {
				case got := <-imported:
					t.Fatalf("Import() = %+v during the deletion, want it to wait", got)
				default:
				}
				if err := deletion.QueryRow(ctx, `select exists(select 1 from pg_locks where not granted and pg_backend_pid()=any(pg_blocking_pids(pid)))`).Scan(&waiting); err != nil {
					t.Fatal(err)
				}
			}
			end := deletion.Rollback
			if tt.commit {
				end = deletion.Commit
			}
			if err := end(ctx); err != nil {
				t.Fatal(err)
			}
			got := <-imported
			if got.err != nil {
				t.Fatal(got.err)
			}
			if site := got.report.Sites[0]; site.Action != "created" || site.AlertsDisabled != tt.disabled {
				t.Errorf("site = %+v, want it created with %d disabled alerts", site, tt.disabled)
			}
			var channels string
			if err := r.pool.QueryRow(ctx, `select a.channel_ids::text from alerts a join sites s on s.id=a.site_id where s.org_id=2 and a.name='Spike'`).Scan(&channels); err != nil {
				t.Fatal(err)
			}
			if channels != tt.channels {
				t.Errorf("channels of the alert = %s, want %s", channels, tt.channels)
			}
		})
	}
}

func TestInviteMembersOnRequest(t *testing.T) {
	r := newRig(t)
	b, _ := r.svc.Export(r.ctx, r.owner)
	if _, err := r.svc.Import(r.ctx, r.other, b, ImportOptions{InviteMembers: true}); err != nil {
		t.Fatal(err)
	}
	want := []string{"editor@example.test/editor/", "viewer@example.test/viewer/"}
	if len(r.inv.calls) != 2 {
		t.Fatalf("invites = %v (the owner is never invited)", r.inv.calls)
	}
	var docs int32
	_ = r.pool.QueryRow(r.ctx, `select id from sites where org_id=2 and name='Docs'`).Scan(&docs)
	want[0] += itoa(int64(docs))
	if r.inv.calls[0] != want[0] || r.inv.calls[1] != want[1] {
		t.Fatalf("invites = %v, want %v", r.inv.calls, want)
	}
}

func TestImportReportErrorTexts(t *testing.T) {
	r := newRig(t)
	b, _ := r.svc.Export(r.ctx, r.owner)
	const internal = "relation no_such_table does not exist"
	for cause, want := range map[error]string{
		errors.New(internal): shownerror.Text,
		invites.ErrInvalid:   invites.ErrInvalid.Error(),
		fmt.Errorf("%w: %w", invites.ErrNotSent, errors.New("connect SMTP: refused")): "the invitation was created, but the invitation email could not be sent",
	} {
		r.inv.err = cause
		report, err := r.svc.Import(r.ctx, r.other, b, ImportOptions{InviteMembers: true})
		if err != nil {
			t.Fatal(err)
		}
		failed := 0
		for _, member := range report.Members {
			if member.Action != "failed" {
				continue
			}
			failed++
			if member.Note != want {
				t.Errorf("%v: note = %q, want %q", cause, member.Note, want)
			}
		}
		if failed != 2 {
			t.Errorf("%v: %d failed invitations, want 2", cause, failed)
		}
	}
	if got := shown(r.ctx, "create site", errors.New(internal)); strings.Contains(got, "no_such_table") {
		t.Errorf("site error = %q", got)
	}
}

// The report names the part of a site that failed.
func TestImportReportNamesTheFailedGoal(t *testing.T) {
	r := newRig(t)
	b, _ := r.svc.Export(r.ctx, r.owner)
	if _, err := r.pool.Exec(r.ctx, `alter table goals add constraint no_signup check (name <> 'Signup') not valid`); err != nil {
		t.Fatal(err)
	}
	report, err := r.svc.Import(r.ctx, r.other, b, ImportOptions{})
	if err != nil {
		t.Fatal(err)
	}
	var failed []string
	for _, site := range report.Sites {
		if site.Action == "failed" {
			failed = append(failed, site.Error)
		}
	}
	if want := `the site was created but its settings could not be applied: goal "Signup": ` + shownerror.Text; len(failed) != 1 || failed[0] != want {
		t.Fatalf("failed sites = %q, want %q", failed, want)
	}
}

func TestImportRejectsBadBundles(t *testing.T) {
	r := newRig(t)
	good, _ := r.svc.Export(r.ctx, r.owner)
	mutations := map[string]func(*Bundle){
		"wrong kind":     func(b *Bundle) { b.Kind = "other" },
		"future version": func(b *Bundle) { b.SchemaVersion = 99 },
		"bad goal kind":  func(b *Bundle) { b.Sites[0].Goals[0].Kind = "drop table" },
		"bad alert ref":  func(b *Bundle) { b.Sites[0].Alerts[0].GoalRef = "g99" },
		"bad role":       func(b *Bundle) { b.Members[0].Role = "root" },
		"duplicate slug": func(b *Bundle) { b.Sites[1].Slug = b.Sites[0].Slug },
	}
	for name, mutate := range mutations {
		raw, _ := json.Marshal(good)
		var b Bundle
		_ = json.Unmarshal(raw, &b)
		mutate(&b)
		if _, err := r.svc.Import(r.ctx, r.other, b, ImportOptions{DryRun: true}); err == nil || !strings.Contains(err.Error(), "invalid bundle") {
			t.Errorf("%s: err = %v", name, err)
		}
	}
}

func TestImportDoesNotSmuggleSettings(t *testing.T) {
	r := newRig(t)
	b, _ := r.svc.Export(r.ctx, r.owner)
	b.Sites[1].Settings = json.RawMessage(`{"smtp":{"host":"evil"},"replay_storage":{"x":1},"exclude_paths":["/ok"],"tracker":{"api_token":"t","mode":"x"},"profiles_enabled":"yes"}`)
	if _, err := r.svc.Import(r.ctx, r.other, b, ImportOptions{}); err != nil {
		t.Fatal(err)
	}
	var settings string
	_ = r.pool.QueryRow(r.ctx, `select settings::text from sites where org_id=2 and name='Shop'`).Scan(&settings)
	if strings.Contains(settings, "smtp") || strings.Contains(settings, "replay_storage") || strings.Contains(settings, "api_token") || strings.Contains(settings, `"yes"`) || !strings.Contains(settings, "/ok") {
		t.Fatalf("settings = %s", settings)
	}
}

// Alert destinations (webhook URLs, routing keys, tokens) live in channels,
// which are exported by kind and name only; alert config is reduced to its
// typed fields on export and again on import.
func TestAlertConfigAndDestinationsAreScrubbed(t *testing.T) {
	r := newRig(t)
	if _, err := r.pool.Exec(r.ctx, `
		insert into notification_channels(id,org_id,kind,name,config) overriding system value values
		 (101,1,'slack','S','{"url":"https://hooks.slack.test/T0/B0/SLACKTOKEN"}'),
		 (102,1,'discord','D','{"url":"https://discord.test/api/webhooks/1/DISCORDTOKEN"}'),
		 (103,1,'telegram','T','{"bot_token":"TGTOKEN","chat_id":"1"}'),
		 (104,1,'pagerduty','P','{"routing_key":"PDROUTINGKEY"}');
		update alerts set config='{"kinds":["crash"],"webhook_url":"https://leak.test/TAMPER","routing_key":"CFGKEY"}' where name='Spike'`); err != nil {
		t.Fatal(err)
	}
	b, err := r.svc.Export(r.ctx, r.owner)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(b)
	for _, secret := range []string{"SLACKTOKEN", "DISCORDTOKEN", "TGTOKEN", "PDROUTINGKEY", "TAMPER", "CFGKEY", "leak.test", "hooks.example.test"} {
		if strings.Contains(string(raw), secret) {
			t.Errorf("bundle contains %q", secret)
		}
	}
	// Tampered bundle: a secret in alert config is dropped on import.
	for i := range b.Sites[0].Alerts {
		b.Sites[0].Alerts[i].Config = json.RawMessage(`{"metric":"users","webhook_url":"https://leak.test/TAMPER2"}`)
	}
	if _, err := r.svc.Import(r.ctx, r.other, b, ImportOptions{}); err != nil {
		t.Fatal(err)
	}
	var n int
	_ = r.pool.QueryRow(r.ctx, `select count(*) from alerts a join sites s on s.id=a.site_id where s.org_id=2 and a.config::text like '%TAMPER2%'`).Scan(&n)
	if n != 0 {
		t.Fatal("tampered alert config was stored")
	}
	var disabled int
	_ = r.pool.QueryRow(r.ctx, `select count(*) from alerts a join sites s on s.id=a.site_id where s.org_id=2 and not a.enabled`).Scan(&disabled)
	if disabled == 0 {
		t.Fatal("alerts whose destination is missing must arrive disabled")
	}
}

// What a project keeps of old days goes along. A file of an older version does not have it.
func TestDetailRetentionInABundle(t *testing.T) {
	r := newRig(t)
	if _, err := r.pool.Exec(r.ctx, `update sites set detail_retention='totals' where slug='shop'`); err != nil {
		t.Fatal(err)
	}
	b, err := r.svc.Export(r.ctx, r.owner)
	if err != nil {
		t.Fatal(err)
	}
	if got := b.Sites[0].DetailRetention + " " + b.Sites[1].DetailRetention; got != "keep totals" {
		t.Errorf("exported: %s", got)
	}
	warned := func(report Report) (count int) {
		for _, text := range report.Warnings {
			if strings.Contains(text, "keeps all visit details") {
				count++
			}
		}
		return count
	}
	third := b.Sites[1]
	third.Name, third.Slug, third.DetailRetention = "Old file", "old-file", ""
	b.Sites = append(b.Sites, third)
	dry, err := r.svc.Import(r.ctx, r.other, b, ImportOptions{DryRun: true})
	if err != nil || warned(dry) != 1 {
		t.Errorf("dry run: %v %+v", err, dry.Warnings)
	}
	if _, err := r.svc.Import(r.ctx, r.other, b, ImportOptions{}); err != nil {
		t.Fatal(err)
	}
	var got string
	if err := r.pool.QueryRow(r.ctx, `select string_agg(name||'='||detail_retention||(detail_removal_since is null),' ' order by name) from sites where org_id=2`).Scan(&got); err != nil {
		t.Fatal(err)
	}
	if got != "Docs=keeptrue Old file=keeptrue Shop=totalstrue" {
		t.Errorf("imported: %s", got)
	}
	b.Sites[0].DetailRetention = "all"
	if err := Validate(b); err == nil {
		t.Error("an unknown value is imported")
	}
}
