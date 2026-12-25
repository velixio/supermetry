package profileerasure

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"supermetry/internal/appingest"
	"supermetry/internal/appproduct"
	"supermetry/internal/approllup"
	"supermetry/internal/db"
	"supermetry/internal/platform/store"
	"supermetry/internal/sites"
)

// linkedFixture is a website with the profile customer-1, linked to an app
// project an hour before the fixture's now.
type linkedFixture struct {
	workerFixture
	app int32
}

func newLinkedFixture(t *testing.T) linkedFixture {
	t.Helper()
	f := linkedFixture{workerFixture: newWorkerFixture(t)}
	ctx := context.Background()
	// The fixture's request was made before there was a link.
	if _, err := f.pool.Exec(ctx, `delete from profile_erasure_requests`); err != nil {
		t.Fatal(err)
	}
	if err := f.pool.QueryRow(ctx, `insert into sites(org_id,public_id,name,timezone,retention_class,kind)
		select org_id,'linkedapp001','App','UTC',30,'app' from sites where id=$1 returning id`, f.siteID).Scan(&f.app); err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(ctx, `insert into app_hash_secrets(site_id,secret) values ($1,$2)`, f.app, appTestSecret); err != nil {
		t.Fatal(err)
	}
	if err := db.EnsureAppEventPartitions(ctx, f.pool, f.now, f.now.AddDate(0, 0, 1)); err != nil {
		t.Fatal(err)
	}
	if err := db.EnsureDailyPartitions(ctx, f.pool, "logs", f.now, f.now.AddDate(0, 0, 1)); err != nil {
		t.Fatal(err)
	}
	f.link(t, f.siteID)
	return f
}

// link links a website to the app as the settings page does.
func (f linkedFixture) link(t *testing.T, siteID int32) {
	t.Helper()
	ctx := context.Background()
	s := &store.Store{Pool: f.pool}
	if err := pgx.BeginFunc(ctx, f.pool, func(tx pgx.Tx) error {
		if err := s.SetAppLink(ctx, tx, siteID, &f.app); err != nil {
			return err
		}
		var orgID int64
		if err := tx.QueryRow(ctx, `select org_id from sites where id=$1`, siteID).Scan(&orgID); err != nil {
			return err
		}
		if err := store.WriteAudit(ctx, tx, store.AuditEntry{OrgID: orgID, Action: "site.app_link_changed", TargetType: "site",
			TargetID: int64(siteID), Metadata: map[string]any{"linked": true, "app_site_id": f.app}}); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `update audit_log set created_at=$1 where action='site.app_link_changed' and target_id=$2`, f.now.Add(-time.Hour), siteID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

// send stores app events through the real queue and writer.
func (f linkedFixture) send(t *testing.T, at time.Time, events ...appingest.Event) {
	t.Helper()
	intake := appingest.NewIntake(appingest.Config{})
	app := sites.Site{ID: f.app, Kind: sites.KindApp, TZ: time.UTC, Retention: db.Ret30, App: &sites.AppConfig{MaxReportAgeDays: 7, HashSecret: appTestSecret}}
	for _, event := range events {
		if out := intake.Accept(app, "test", at, event); out.Reason != "" {
			t.Fatalf("event %s refused: %s", event.ID, out.Reason)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- appingest.NewWriter(f.pool, intake, appingest.WriterConfig{FlushEvery: 5 * time.Millisecond}).Run(ctx)
	}()
	for deadline := time.Now().Add(20 * time.Second); !intake.Settled(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("app events not written")
		}
	}
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}

// report is what the website intake makes of a diagnostic report.
func report(t *testing.T, id, profileID string) appingest.Event {
	t.Helper()
	event, err := appingest.MapDiagnostic(appingest.DiagnosticInput{ID: id, ProfileID: profileID, Props: map[string]string{
		"category": "app_crash", "error_code": "E1", "process": "main", "error_type": "TypeError", "frames": "main.go:1",
		"app_version": "1.0", "platform": "linux", "contact": "me@example.test", "occurrences": "2",
	}})
	if err != nil {
		t.Fatal(err)
	}
	return event
}

func (f linkedFixture) request(t *testing.T, siteID int32, profileID int64, externalID string) Request {
	t.Helper()
	var request Request
	if err := pgx.BeginFunc(context.Background(), f.pool, func(tx pgx.Tx) error {
		var err error
		request, err = f.store.CreateOrGetTx(context.Background(), tx, siteID, profileID, externalID, RequestedByUser(1))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return request
}

func (f linkedFixture) worker() *Worker {
	return NewWorker(f.pool, f.store, f.blobs, fakeWorkerClock{now: f.now})
}

func (f linkedFixture) finish(t *testing.T, request Request) Request {
	t.Helper()
	f.workerFixture.request = request
	finishErasure(t, f.workerFixture, f.worker())
	done, err := f.store.Get(context.Background(), request.ID)
	if err != nil {
		t.Fatal(err)
	}
	return done
}

// named lists the ids of the app's events that still carry the person's hash.
func (f linkedFixture) named(t *testing.T, person string) string {
	t.Helper()
	var ids string
	if err := f.pool.QueryRow(context.Background(), `select coalesce(string_agg(event_id,' ' order by event_id),'') from app_events
		where site_id=$1 and (install_hash=$2 or user_hash=$2)`, f.app, appHashOf(person)).Scan(&ids); err != nil {
		t.Fatal(err)
	}
	return ids
}

// linkedCounts reads a finished request's linked app counts, -1 for null.
func linkedCounts(r Request) string {
	value := func(n *int64) int64 {
		if n == nil {
			return -1
		}
		return *n
	}
	return fmt.Sprint(value(r.LinkedAppEventsAnonymized), value(r.LinkedAppRecordsKept))
}

// totals is what the issue list, the charts and the release page add up.
func (f linkedFixture) totals(t *testing.T) (events, installs string) {
	t.Helper()
	ctx := context.Background()
	if err := approllup.RecomputeDay(ctx, f.pool, f.app, f.now); err != nil {
		t.Fatal(err)
	}
	if err := f.pool.QueryRow(ctx, `select
		concat_ws(' ',(select sum(event_count) from app_issues where site_id=$1),
			(select sum(events)||'/'||sum(crashes) from app_issue_daily where site_id=$1),
			(select sum(events) from app_issue_hourly where site_id=$1),
			(select sum(events)||'/'||sum(crashes) from app_release_daily where site_id=$1),
			(select sum(events) from app_issue_tags where site_id=$1 and key='process')),
		concat_ws(' ',(select sum(installs) from app_issue_daily where site_id=$1),
			(select sum(installs)||'/'||sum(crashed_installs) from app_release_daily where site_id=$1))`, f.app).Scan(&events, &installs); err != nil {
		t.Fatal(err)
	}
	return events, installs
}

func TestWorkerClearsForwardedReportsOfTheLinkedApp(t *testing.T) {
	f := newLinkedFixture(t)
	ctx := context.Background()
	f.send(t, f.now, report(t, "a", "customer-1"), report(t, "b", "customer-1"), report(t, "c", "customer-10"), report(t, "d", "Customer-1"), report(t, "e", ""))
	eventsBefore, installsBefore := f.totals(t)
	if eventsBefore != "10 10/10 10 10/10 10" || installsBefore != "3 3/3" {
		t.Fatalf("before: events %q installs %q", eventsBefore, installsBefore)
	}

	request := f.request(t, f.siteID, f.profileID, "customer-1")
	if string(request.LinkedAppHash) != string(appHashOf("customer-1")) {
		t.Fatalf("request hash = %x", request.LinkedAppHash)
	}
	worker := f.worker()
	worker.batchSize = 1
	f.workerFixture.request = request
	finishErasure(t, f.workerFixture, worker)

	done, err := f.store.Get(ctx, request.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got := linkedCounts(done); got != "2 0" || done.LinkedAppHash != nil {
		t.Errorf("counts = %q hash = %x, want 2 anonymized, 0 kept and no hash", got, done.LinkedAppHash)
	}
	if left := f.named(t, "customer-1") + f.named(t, "customer-10") + f.named(t, "Customer-1"); left != "cd" {
		t.Errorf("events with a hash = %q, want only those of the other two people", left)
	}
	var tags string
	if err := f.pool.QueryRow(ctx, `select string_agg(event_id||(tags->>'category')||(tags->>'error_code')||(tags->>'process')||coalesce(tags->>'contact','-'),' ' order by event_id) from app_events where site_id=$1`, f.app).Scan(&tags); err != nil {
		t.Fatal(err)
	}
	if want := "aapp_crashE1main- bapp_crashE1main- capp_crashE1main[email] dapp_crashE1main[email] eapp_crashE1main[email]"; tags != want {
		t.Errorf("tags = %q, want %q", tags, want)
	}
	eventsAfter, installsAfter := f.totals(t)
	if eventsAfter != eventsBefore || installsAfter != "2 2/2" {
		t.Errorf("after: events %q installs %q, want %q and one install less", eventsAfter, installsAfter, eventsBefore)
	}
	var audit string
	if err := f.pool.QueryRow(ctx, `select concat_ws(' ',metadata->>'linked_app_site_id',metadata->>'linked_app_events_anonymized',metadata->>'linked_app_records_kept') from audit_log where action='profile.erased'`).Scan(&audit); err != nil {
		t.Fatal(err)
	}
	if want := fmt.Sprintf("%d 2 0", f.app); audit != want {
		t.Errorf("audit = %q, want %q", audit, want)
	}
}

func TestWorkerKeepsAndCountsAppRecordsThatMayBeSomeoneElses(t *testing.T) {
	f := newLinkedFixture(t)
	ctx := context.Background()
	hash := appHashOf("customer-1")
	sentry := report(t, "sentry", "customer-1")
	sentry.UserHash, sentry.SDKName = hash, "sentry.python"
	direct := report(t, "direct", "customer-1")
	direct.SessionID = "s"
	ping := appingest.Event{ID: "ping", Kind: "session", InstallID: "customer-1", Occurrences: 1}
	f.send(t, f.now, report(t, "forwarded", "customer-1"), sentry, direct, ping)
	// From before the website was linked.
	f.send(t, f.now.Add(-2*time.Hour), report(t, "early", "customer-1"))
	external := appproduct.ProfileExternalID(appTestSecret, "customer-1")
	for _, statement := range []string{
		`insert into app_sessions(site_id,started,session_hash,install_hash,status,updated_at) values ($1,$2,'s',$3,'ok',$2)`,
		`insert into logs(site_id,ts,rid,observed_at,severity,body,user_hash,source) values ($1,$2,1,$2,9,'x',$3,'otlp')`,
		`insert into app_feedback(site_id,at,message,user_hash) values ($1,$2,'x',$3)`,
	} {
		if _, err := f.pool.Exec(ctx, statement, f.app, f.now, hash); err != nil {
			t.Fatal(err)
		}
	}
	appProfile := addProfile(t, f.workerFixture, f.app, external)
	if _, err := f.pool.Exec(ctx, `insert into events(site_id,retention_class,local_day,ts,visitor_id,session_id,kind,profile_id) values ($1,30,$2::date,$2::timestamptz,1,1,1,$3)`, f.app, f.now, appProfile); err != nil {
		t.Fatal(err)
	}

	done := f.finish(t, f.request(t, f.siteID, f.profileID, "customer-1"))
	if got := linkedCounts(done); got != "1 8" {
		t.Errorf("counts = %q, want 1 anonymized and 8 kept", got)
	}
	if left := f.named(t, "customer-1"); left != "direct early ping sentry" {
		t.Errorf("events with the hash = %q", left)
	}
}

// Each of these alone shows that an SDK in the app sent the event.
func TestWorkerKeepsEventsThatAnAppSDKSent(t *testing.T) {
	f := newLinkedFixture(t)
	var events []appingest.Event
	var want []string
	for id, change := range map[string]func(*appingest.Event){
		"user":        func(e *appingest.Event) { e.UserHash = appHashOf("customer-1") },
		"session":     func(e *appingest.Event) { e.SessionID = "s" },
		"trace":       func(e *appingest.Event) { e.TraceID = make([]byte, 16) },
		"sdk":         func(e *appingest.Event) { e.SDKName = "sentry.go" },
		"environment": func(e *appingest.Event) { e.Environment = "production" },
		"os":          func(e *appingest.Event) { e.OSVersion = "14" },
		"runtime":     func(e *appingest.Event) { e.Runtime = "go 1.26" },
	} {
		event := report(t, id, "customer-1")
		change(&event)
		events = append(events, event)
		want = append(want, id)
	}
	f.send(t, f.now, events...)
	if got := linkedCounts(f.finish(t, f.request(t, f.siteID, f.profileID, "customer-1"))); got != "0 7" {
		t.Errorf("counts = %q, want 0 anonymized and 7 kept", got)
	}
	slices.Sort(want)
	if left := f.named(t, "customer-1"); left != strings.Join(want, " ") {
		t.Errorf("events with the hash = %q, want %q", left, want)
	}
}

func TestWorkerKeepsReportsWhenAnotherWebsiteFeedsTheApp(t *testing.T) {
	for _, stillLinked := range []bool{true, false} {
		t.Run(fmt.Sprintf("still linked %t", stillLinked), func(t *testing.T) {
			f := newLinkedFixture(t)
			other := addSite(t, f.workerFixture, "otherweb0001")
			f.link(t, other)
			statement := `delete from audit_log where target_id=$1`
			if !stillLinked {
				statement = `update sites set settings=settings-'app_link' where id=$1`
			}
			if _, err := f.pool.Exec(context.Background(), statement, other); err != nil {
				t.Fatal(err)
			}
			f.send(t, f.now, report(t, "a", "customer-1"), report(t, "b", "customer-1"))
			if got := linkedCounts(f.finish(t, f.request(t, f.siteID, f.profileID, "customer-1"))); got != "0 2" {
				t.Errorf("counts = %q, want 0 anonymized and 2 kept", got)
			}
			if left := f.named(t, "customer-1"); left != "a b" {
				t.Errorf("events with the hash = %q, want both", left)
			}
		})
	}
}

// What counts is the first link: reports from before the website was unlinked are its own.
func TestWorkerClearsReportsFromBeforeTheWebsiteWasLinkedAgain(t *testing.T) {
	f := newLinkedFixture(t)
	ctx := context.Background()
	if _, err := f.pool.Exec(ctx, `update sites set settings=settings-'app_link' where id=$1`, f.siteID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(ctx, `insert into audit_log(org_id,action,target_type,target_id,metadata)
		select org_id,'site.app_link_changed','site',id,'{"linked": false}' from sites where id=$1`, f.siteID); err != nil {
		t.Fatal(err)
	}
	f.link(t, f.siteID)
	// Linked 3 hours ago, unlinked 2 hours ago, linked again 1 hour ago.
	if _, err := f.pool.Exec(ctx, `update audit_log l set created_at=$1::timestamptz-(4-n)*interval '1 hour'
		from (select id,row_number() over (order by id) as n from audit_log where action='site.app_link_changed') o where o.id=l.id`, f.now); err != nil {
		t.Fatal(err)
	}
	f.send(t, f.now.Add(-4*time.Hour), report(t, "a", "customer-1"))
	f.send(t, f.now.Add(-150*time.Minute), report(t, "b", "customer-1"))
	f.send(t, f.now, report(t, "c", "customer-1"))
	if got := linkedCounts(f.finish(t, f.request(t, f.siteID, f.profileID, "customer-1"))); got != "2 1" {
		t.Errorf("counts = %q, want 2 anonymized and 1 kept", got)
	}
	if left := f.named(t, "customer-1"); left != "a" {
		t.Errorf("events with the hash = %q, want the one from before the first link", left)
	}
}

func TestWorkerLeavesAppsWithoutALinkAlone(t *testing.T) {
	for name, statement := range map[string]string{
		"unlinked":             `update sites set settings=settings-'app_link' where id=$1`,
		"another organization": `with o as (insert into orgs(name,slug) values ('Other','other-org') returning id) update sites set org_id=o.id from o where sites.id<>$1`,
	} {
		t.Run(name, func(t *testing.T) {
			f := newLinkedFixture(t)
			f.send(t, f.now, report(t, "a", "customer-1"))
			if _, err := f.pool.Exec(context.Background(), statement, f.siteID); err != nil {
				t.Fatal(err)
			}
			done := f.finish(t, f.request(t, f.siteID, f.profileID, "customer-1"))
			if got := linkedCounts(done); got != "-1 -1" || done.LinkedAppID != nil {
				t.Errorf("counts = %q app = %v, want none", got, done.LinkedAppID)
			}
			if left := f.named(t, "customer-1"); left != "a" {
				t.Errorf("events with the hash = %q, want a", left)
			}
		})
	}
}

// A report can still be in the app's queue when the first pass runs, and either
// pass can stop halfway. By the second one the profile row is gone.
func TestWorkerResumesLinkedAppAndCatchesLateReports(t *testing.T) {
	f := newLinkedFixture(t)
	ctx := context.Background()
	if _, err := f.pool.Exec(ctx, `create function refuse() returns trigger language plpgsql as $$ begin raise exception 'stopped'; end $$`); err != nil {
		t.Fatal(err)
	}
	f.send(t, f.now, report(t, "a", "customer-1"), report(t, "b", "customer-1"))
	request := f.request(t, f.siteID, f.profileID, "customer-1")
	worker := f.worker()
	worker.batchSize = 1
	run := func(want Status, left string) {
		t.Helper()
		if err := worker.RunOnce(ctx); err != nil {
			t.Fatal(err)
		}
		got, err := f.store.Get(ctx, request.ID)
		if err != nil {
			t.Fatal(err)
		}
		if named := f.named(t, "customer-1"); got.Status != want || named != left {
			t.Fatalf("status %s (%s), events with the hash %q; want %s and %q", got.Status, errorText(got.LastError), named, want, left)
		}
		if _, err := f.pool.Exec(ctx, `update profile_erasure_requests set settle_after=now()-interval '1 second' where settle_after is not null`); err != nil {
			t.Fatal(err)
		}
	}
	block := func(id string) {
		t.Helper()
		if _, err := f.pool.Exec(ctx, `create trigger refuse before update on app_events for each row when (old.event_id='`+id+`') execute function refuse()`); err != nil {
			t.Fatal(err)
		}
	}
	unblock := func() {
		t.Helper()
		if _, err := f.pool.Exec(ctx, `drop trigger refuse on app_events`); err != nil {
			t.Fatal(err)
		}
	}

	block("b")
	run(StatusPending, "b")
	unblock()
	run(StatusSettling, "")
	f.send(t, f.now, report(t, "c", "customer-1"), report(t, "d", "customer-1"))
	block("d")
	run(StatusPending, "d")
	unblock()
	run(StatusSettling, "")
	run(StatusDone, "")
	done, err := f.store.Get(ctx, request.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got := linkedCounts(done); got != "4 0" {
		t.Errorf("counts = %q, want every report counted once", got)
	}
}

func TestTwoWorkersClearLinkedReportsOnce(t *testing.T) {
	f := newLinkedFixture(t)
	f.send(t, f.now, report(t, "a", "customer-1"), report(t, "b", "customer-1"), report(t, "c", "customer-1"))
	request := f.request(t, f.siteID, f.profileID, "customer-1")
	errs := make(chan error, 2)
	for range 2 {
		worker := f.worker()
		worker.batchSize = 1
		go func() { errs <- worker.RunOnce(context.Background()) }()
	}
	for range 2 {
		if err := <-errs; err != nil {
			t.Fatal(err)
		}
	}
	if got := linkedCounts(f.finish(t, request)); got != "3 0" {
		t.Errorf("counts = %q, want 3 anonymized", got)
	}
}

// Two websites with a person of the same ID each send reports to the app.
func TestWorkerClearsOnlyTheReportsOfItsWebsite(t *testing.T) {
	f := newLinkedFixture(t)
	other := addSite(t, f.workerFixture, "otherweb0001")
	f.link(t, other)
	from := func(site int32, id string) appingest.Event {
		event := report(t, id, "customer-1")
		event.SourceSiteID = site
		return event
	}
	// The source counts, not the shape or the time of the link.
	shaped := from(f.siteID, "c")
	shaped.Environment = "production"
	f.send(t, f.now, from(f.siteID, "a"), from(other, "b"), shaped, report(t, "d", "customer-1"))
	f.send(t, f.now.Add(-2*time.Hour), from(f.siteID, "e"))
	if got := linkedCounts(f.finish(t, f.request(t, f.siteID, f.profileID, "customer-1"))); got != "3 2" {
		t.Errorf("counts = %q, want 3 anonymized and 2 kept", got)
	}
	if left := f.named(t, "customer-1"); left != "b d" {
		t.Errorf("events with the hash = %q, want that of the other website and the one without a source", left)
	}
}

// A report without a source is a website's only if it is from before the column, or from
// the day after, when a server without it can still run.
func TestWorkerJudgesReportsWithoutASourceByTheirTime(t *testing.T) {
	for name, c := range map[string]struct {
		statement string // $1 is the time of the reports
		two       bool   // websites linked to the app
		left      string
	}{
		"before the column":          {`update schema_migrations set applied_at=$1::timestamptz+interval '1 second' where version=346`, false, ""},
		"a day after the column":     {`update schema_migrations set applied_at=$1::timestamptz-interval '1 day'+interval '1 second' where version=346`, false, ""},
		"later":                      {`update schema_migrations set applied_at=$1::timestamptz-interval '1 day'-interval '1 second' where version=346`, false, "a"},
		"unknown time":               {`delete from schema_migrations where version=346 and $1::timestamptz is not null`, false, ""},
		"unknown time, two websites": {`delete from schema_migrations where version=346 and $1::timestamptz is not null`, true, "a"},
	} {
		t.Run(name, func(t *testing.T) {
			f := newLinkedFixture(t)
			if c.two {
				f.link(t, addSite(t, f.workerFixture, "otherweb0001"))
			}
			tag, err := f.pool.Exec(context.Background(), c.statement, f.now)
			if err != nil || tag.RowsAffected() != 1 {
				t.Fatalf("%v, %v", tag, err)
			}
			f.send(t, f.now, report(t, "a", "customer-1"))
			f.finish(t, f.request(t, f.siteID, f.profileID, "customer-1"))
			if left := f.named(t, "customer-1"); left != c.left {
				t.Errorf("events with the hash = %q, want %q", left, c.left)
			}
		})
	}
}
