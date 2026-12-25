package profileerasure

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/appingest"
	"supermetry/internal/db"
	"supermetry/internal/lateerase"
	"supermetry/internal/replay"
	"supermetry/internal/sites"
)

// lateApp has a running event writer whose database refuses the events that are called
// "waits" until recovers is called.
type lateApp struct {
	*testing.T
	pool   *pgxpool.Pool
	app    sites.Site
	intake *appingest.Intake
}

func newLateApp(t *testing.T, pool *pgxpool.Pool, app int32) *lateApp {
	t.Helper()
	l := &lateApp{T: t, pool: pool, intake: appingest.NewIntake(appingest.Config{}),
		app: sites.Site{ID: app, Kind: sites.KindApp, TZ: time.UTC, App: &sites.AppConfig{MaxReportAgeDays: 7, HashSecret: appTestSecret}}}
	// The function reads a switch: to drop the trigger, recovers would need a lock on a
	// table that the writer uses at that moment, which can end in a deadlock.
	l.exec(`create table refusing as select 1`)
	l.exec(`create function refuse() returns trigger language plpgsql as $$ begin
if exists (select from refusing) then raise exception 'injected'; end if; return new; end $$`)
	l.exec(`create trigger refuse before insert on app_events for each row when (new.event_id like 'waits%') execute function refuse()`)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- appingest.NewWriter(pool, l.intake, appingest.WriterConfig{FlushEvery: 5 * time.Millisecond}).Run(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Error(err)
		}
	})
	return l
}

func (l *lateApp) exec(sql string, args ...any) {
	l.Helper()
	if _, err := l.pool.Exec(context.Background(), sql, args...); err != nil {
		l.Fatal(err)
	}
}

// arrives accepts an event that arrived some time ago, and stores its details at once.
func (l *lateApp) arrives(ago time.Duration, e appingest.Event) {
	l.Helper()
	at := time.Now().Add(-ago)
	e.TS = at
	if e.Kind == "" {
		e.Kind, e.Level, e.Fingerprint, e.Occurrences = "error", "error", "fp", 1
	}
	if out := l.intake.Accept(l.app, "test", at, e); out.Reason != "" {
		l.Fatalf("event %s refused: %s", e.ID, out.Reason)
	}
	l.exec(`insert into app_event_bodies(site_id,ts,event_id,body,size) values ($1,$2,$3,'{}',2)`, l.app.ID, at, e.ID)
	l.exec(`insert into app_event_attachments(site_id,ts,event_id,idx,name,content_type,size,data) values ($1,$2,$3,0,'log.txt','text/plain',2,'\x6869')`, l.app.ID, at, e.ID)
	l.exec(`insert into app_feedback(site_id,event_id,at,message) values ($1,$2,$3,'text')`, l.app.ID, e.ID, at)
}

func (l *lateApp) recovers() {
	l.Helper()
	l.exec(`delete from refusing`)
}

// stored waits for the event and says which hashes and how many details it has.
func (l *lateApp) stored(id string) string {
	l.Helper()
	for deadline := time.Now().Add(30 * time.Second); ; time.Sleep(20 * time.Millisecond) {
		var user, install bool
		var details int
		var tags string
		err := l.pool.QueryRow(context.Background(), `select user_hash is not null,install_hash is not null,tags::text,
			(select count(*) from app_event_bodies c where c.site_id=e.site_id and c.event_id=e.event_id)
			+(select count(*) from app_event_attachments c where c.site_id=e.site_id and c.event_id=e.event_id)
			+(select count(*) from app_feedback c where c.site_id=e.site_id and c.event_id=e.event_id)
			from app_events e where e.site_id=$1 and e.event_id=$2`, l.app.ID, id).Scan(&user, &install, &tags, &details)
		if err == nil {
			return fmt.Sprintf("user %t, install %t, details %d, tags %s", user, install, details, tags)
		}
		if time.Now().After(deadline) {
			l.Fatalf("event %s: %v", id, err)
		}
	}
}

func (l *lateApp) want(id, want string) {
	l.Helper()
	if got := l.stored(id); got != want {
		l.Errorf("event %s: %s; want %s", id, got, want)
	}
}

func (l *lateApp) notStored(id string) {
	l.Helper()
	var n int
	if err := l.pool.QueryRow(context.Background(), `select count(*) from app_events where event_id=$1`, id).Scan(&n); err != nil || n != 0 {
		l.Fatalf("%d events %s, %v", n, id, err)
	}
}

func lateAppFixture(t *testing.T) (*lateUser, *lateApp) {
	t.Helper()
	f := newAppFixture(t)
	l := newLateApp(t, f.pool, 7)
	now := time.Now()
	if err := db.EnsureAppEventPartitions(context.Background(), f.pool, now.AddDate(0, -1, 0), now.AddDate(0, 1, 0)); err != nil {
		t.Fatal(err)
	}
	return &lateUser{T: t, f: f, w: NewAppWorker(f.pool, f.store)}, l
}

// An event waits for the database, the erasure of its user ends, and then the database
// takes the event.
func TestAnEventThatOutlastsTheErasureOfItsUser(t *testing.T) {
	u, l := lateAppFixture(t)
	alice := appingest.Event{UserHash: appHashOf("alice"), InstallID: "device", Tags: map[string]string{"a": "b"}}
	named := alice
	named.UserHash, named.InstallID = nil, "alice" // someone's device that has the user's ID as its own
	alice.ID, named.ID = "waits", "waits-named"
	l.arrives(10*time.Minute, alice)
	l.arrives(10*time.Minute, named)
	bob := appingest.Event{ID: "waits-bob", UserHash: appHashOf("bob"), InstallID: "other"}
	l.arrives(10*time.Minute, bob)

	u.r = u.f.create(t, 7, "alice")
	u.pass(StatusPending)
	u.later(120)
	u.pass(StatusDone)
	l.notStored("waits")
	after := alice
	after.ID = "waits-after" // since the request, but late too
	l.arrives(90*time.Second, after)
	l.recovers()

	l.want("waits", `user false, install true, details 0, tags {"a": "b"}`)
	l.want("waits-named", `user false, install false, details 3, tags {"a": "b"}`)
	l.want("waits-bob", `user true, install true, details 3, tags {}`)
	l.want("waits-after", `user true, install true, details 3, tags {"a": "b"}`)
}

func TestAnEventThatOutlastsTheErasureOfItsInstall(t *testing.T) {
	u, l := lateAppFixture(t)
	l.arrives(10*time.Minute, appingest.Event{ID: "waits", UserHash: appHashOf("alice"), InstallID: "device"})
	l.arrives(10*time.Minute, appingest.Event{ID: "waits-other", InstallID: "other"})
	var r Request
	profiles := New(u.f.pool)
	if err := pgx.BeginFunc(context.Background(), u.f.pool, func(tx pgx.Tx) (err error) {
		r, _, err = EraseAppInstall(context.Background(), tx, profiles, 7, "device", appTestSecret, RequestedByUser(5))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	l.finish(profiles, r, nil)
	l.notStored("waits")
	l.recovers()
	l.want("waits", `user true, install false, details 0, tags {}`)
	l.want("waits-other", `user false, install true, details 3, tags {}`)
}

// finish runs both passes of a profile erasure.
func (l *lateApp) finish(profiles *Store, r Request, blobs replay.BlobStore) {
	l.Helper()
	w := NewWorker(l.pool, profiles, blobs, nil)
	for range 2 {
		l.exec(`update profile_erasure_requests set settle_after=now() where settle_after is not null`)
		if err := w.RunOnce(context.Background()); err != nil {
			l.Fatal(err)
		}
	}
	if got, err := profiles.Get(context.Background(), r.ID); err != nil || got.Status != StatusDone {
		l.Fatalf("request = %+v, %v", got, err)
	}
}

func TestAReportThatOutlastsTheErasureOfAWebsitesProfile(t *testing.T) {
	f := newLinkedFixture(t)
	if err := db.EnsureAppEventPartitions(context.Background(), f.pool, time.Now().AddDate(0, -1, 0), time.Now().AddDate(0, 1, 0)); err != nil {
		t.Fatal(err)
	}
	l := newLateApp(t, f.pool, f.app)
	for id, source := range map[string]int32{"waits": f.siteID, "waits-elsewhere": f.app} {
		e := report(t, id, "customer-1")
		e.SourceSiteID = source
		l.arrives(10*time.Minute, e)
	}
	other := report(t, "waits-other", "customer-2")
	other.SourceSiteID = f.siteID
	l.arrives(10*time.Minute, other)
	l.finish(f.store, f.request(t, f.siteID, f.profileID, "customer-1"), f.blobs)
	l.notStored("waits")
	l.recovers()
	l.want("waits", `user false, install false, details 3, tags {"process": "main", "category": "app_crash", "error_code": "E1"}`)
	// The intake itself hides the address in every tag.
	for _, id := range []string{"waits-elsewhere", "waits-other"} {
		l.want(id, `user false, install true, details 3, tags {"contact": "[email]", "process": "main", "category": "app_crash", "error_code": "E1"}`)
	}
}

// Without the comparison a late event is not stored, and nothing is lost.
func TestALateEventWaitsForTheComparison(t *testing.T) {
	u, l := lateAppFixture(t)
	l.exec(`alter table app_erasure_requests rename to away`)
	l.arrives(0, appingest.Event{ID: "new", UserHash: appHashOf("alice")})
	l.want("new", `user true, install false, details 3, tags {}`)
	l.arrives(10*time.Minute, appingest.Event{ID: "late", UserHash: appHashOf("alice")})
	time.Sleep(time.Second)
	l.notStored("late")
	if l.intake.Settled() {
		t.Fatal("the event was given up")
	}
	l.exec(`alter table away rename to app_erasure_requests`)
	u.r = u.f.create(t, 7, "alice") // it arrives while the event waits
	l.want("late", `user false, install false, details 0, tags {}`)
}

// The pass of an erasure waits for a writer that has compared its rows before the
// request and has not committed yet.
func TestAnErasureWaitsForRowsThatAreBeingStored(t *testing.T) {
	u, l := lateAppFixture(t)
	ctx := context.Background()
	tx, err := l.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	if _, err := tx.Exec(ctx, `select `+lateerase.LockSQL); err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `insert into app_events(site_id,ts,received_at,event_id,kind,user_hash) values (7,now(),now()-interval '10 minutes','slow','error',$1)`, appHashOf("alice")); err != nil {
		t.Fatal(err)
	}
	u.r = u.f.create(t, 7, "alice")
	done := make(chan error, 1)
	go func() { done <- u.w.RunOnce(ctx) }()
	select {
	case err := <-done:
		t.Fatalf("the pass did not wait: %v", err)
	case <-time.After(500 * time.Millisecond):
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	l.want("slow", `user false, install false, details 0, tags {}`)
}
