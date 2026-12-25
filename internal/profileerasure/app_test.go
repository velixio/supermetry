package profileerasure

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/appproduct"
	"supermetry/internal/approllup"
	"supermetry/internal/closer"
	"supermetry/internal/db"
	"supermetry/internal/dict"
	"supermetry/internal/feedbackcopy"
	"supermetry/internal/profiletombstone"
	"supermetry/internal/shownerror"
	"supermetry/internal/testpg"
)

var appTestSecret = []byte("0123456789abcdef0123456789abcdef")

func appHashOf(id string) []byte {
	h := hmac.New(sha256.New, appTestSecret)
	h.Write([]byte(id))
	return h.Sum(nil)
}

type appFixture struct {
	pool  *pgxpool.Pool
	store *AppStore
}

func newAppFixture(t *testing.T) appFixture {
	t.Helper()
	pool, _ := testpg.New(t)
	ctx := context.Background()
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `insert into orgs(name,slug) values('Org','org')`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `insert into users(id,email,name,password_hash) overriding system value values (5,'owner@example.test','Owner','x')`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `insert into sites(id,org_id,public_id,name,timezone,retention_class,kind) overriding system value
values(7,1,'appsite00001','App','UTC',30,'app'),(8,1,'appsite00002','Other','UTC',30,'app')`); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `insert into app_hash_secrets(site_id,secret) values (7,$1)`, appTestSecret); err != nil {
		t.Fatal(err)
	}
	day := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	if err := db.EnsureAppEventPartitions(ctx, pool, day, day.AddDate(0, 1, 0)); err != nil {
		t.Fatal(err)
	}
	for _, e := range []struct {
		site int
		id   string
		user string
	}{{7, "a", "alice"}, {7, "b", "alice"}, {7, "c", "bob"}, {7, "d", "alice"}, {8, "e", "alice"}} {
		if _, err := pool.Exec(ctx, `insert into app_events(site_id,ts,received_at,event_id,kind,release,user_hash)
values ($1,'2026-11-17T10:00:00Z','2026-11-17T10:00:00Z',$2,'error','1.0',$3)`, e.site, e.id, appHashOf(e.user)); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `insert into app_event_bodies(site_id,ts,event_id,body,size) values ($1,'2026-11-17T10:00:00Z',$2,'{}',2)`, e.site, e.id); err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(ctx, `insert into app_event_attachments(site_id,ts,event_id,idx,name,content_type,size,data) values ($1,'2026-11-17T10:00:00Z',$2,0,'log.txt','text/plain',2,'\x6869')`, e.site, e.id); err != nil {
			t.Fatal(err)
		}
	}
	return appFixture{pool: pool, store: NewAppStore(pool)}
}

// worker finishes a request in one pass.
func (f appFixture) worker() *AppWorker {
	w := NewAppWorker(f.pool, f.store)
	w.settle = 0
	return w
}

func (f appFixture) create(t *testing.T, site int32, user string) AppRequest {
	t.Helper()
	var r AppRequest
	err := pgx.BeginFunc(context.Background(), f.pool, func(tx pgx.Tx) error {
		var err error
		r, err = f.store.CreateOrGetTx(context.Background(), tx, site, user, RequestedByUser(5))
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// sentryRows stores what the Sentry intake makes of one person: an error event
// with their user ID in both hashes, a session ping and the session state with
// the device ID. The ID is empty when the SDK sent only a name or an email.
func (f appFixture) sentryRows(t *testing.T, site int32, key, userID, deviceID string) {
	t.Helper()
	hash := func(id string) []byte {
		if id == "" {
			return nil
		}
		return appHashOf(id)
	}
	for _, row := range []struct {
		sql  string
		args []any
	}{
		{`insert into app_events(site_id,ts,received_at,event_id,kind,sdk_name,user_hash,install_hash)
			values ($1,'2026-11-17T10:00:00Z','2026-11-17T10:00:00Z',$2,'error','sentry.javascript.browser',$3,$3)`, []any{site, "error-" + key, hash(userID)}},
		{`insert into app_events(site_id,ts,received_at,event_id,kind,session_hash,install_hash)
			values ($1,'2026-11-17T10:00:00Z','2026-11-17T10:00:00Z',$2,'session',$3,$4)`, []any{site, "ping-" + key, appHashOf("sid-" + key), hash(deviceID)}},
		{`insert into app_sessions(site_id,started,session_hash,install_hash,release,status,updated_at)
			values ($1,'2026-11-17T10:00:00Z',$2,$3,'1.0','ok',now())`, []any{site, appHashOf("sid-" + key), hash(deviceID)}},
	} {
		if _, err := f.pool.Exec(context.Background(), row.sql, row.args...); err != nil {
			t.Fatal(err)
		}
	}
}

// withContent gives every error event of these tests a body, an attachment and
// feedback.
func (f appFixture) withContent(t *testing.T) {
	t.Helper()
	for _, sql := range []string{
		`insert into app_event_bodies(site_id,ts,event_id,body,size) select site_id,ts,event_id,'{}',2 from app_events where kind<>'session' on conflict do nothing`,
		`insert into app_event_attachments(site_id,ts,event_id,idx,name,content_type,size,data) select site_id,ts,event_id,0,'log.txt','text/plain',2,'\x6869' from app_events where kind<>'session' on conflict do nothing`,
		`insert into app_feedback(site_id,event_id,at,message) select site_id,event_id,ts,'text' from app_events e where kind<>'session'
			and not exists(select 1 from app_feedback f where f.site_id=e.site_id and f.event_id=e.event_id)`,
	} {
		if _, err := f.pool.Exec(context.Background(), sql); err != nil {
			t.Fatal(err)
		}
	}
}

// contentOf lists the events of a project that still have all three, and fails if
// one has only some of them. The events of the fixture itself are left out.
func (f appFixture) contentOf(t *testing.T, site int32) string {
	t.Helper()
	var whole, partial string
	if err := f.pool.QueryRow(context.Background(), `with found as (
			select event_id,(select count(*) from app_event_bodies c where c.site_id=e.site_id and c.event_id=e.event_id)
				+(select count(*) from app_event_attachments c where c.site_id=e.site_id and c.event_id=e.event_id)
				+(select count(*) from app_feedback c where c.site_id=e.site_id and c.event_id=e.event_id) as n
			from app_events e where site_id=$1 and kind<>'session' and length(event_id)>1
		) select coalesce(string_agg(event_id,' ' order by event_id) filter (where n=3),''),
		         coalesce(string_agg(event_id,' ' order by event_id) filter (where n in (1,2)),'') from found`, site).Scan(&whole, &partial); err != nil {
		t.Fatal(err)
	}
	if partial != "" {
		t.Errorf("only part of the content is gone: %s", partial)
	}
	return whole
}

// nativeRow stores an error event of the app's own SDK, which has an install ID
// and no user.
func (f appFixture) nativeRow(t *testing.T, site int32, key, installID string) {
	t.Helper()
	if _, err := f.pool.Exec(context.Background(), `insert into app_events(site_id,ts,received_at,event_id,kind,install_hash)
		values ($1,'2026-11-17T10:00:00Z','2026-11-17T10:00:00Z',$2,'crash',$3)`, site, "native-"+key, appHashOf(installID)); err != nil {
		t.Fatal(err)
	}
}

// carrying lists the rows of a project that have the hash of an ID, as
// "<event>:<columns>" and "session".
func (f appFixture) carrying(t *testing.T, site int32, id string) string {
	t.Helper()
	var rows string
	if err := f.pool.QueryRow(context.Background(), `select coalesce(string_agg(row,' ' order by row),'') from (
			select event_id||':'||concat_ws('+',case when user_hash=$2 then 'user' end,case when install_hash=$2 then 'install' end) as row
			from app_events where site_id=$1 and $2 in (user_hash,install_hash)
			union all select 'session' from app_sessions where site_id=$1 and install_hash=$2) found`, site, appHashOf(id)).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	return rows
}

// With a user ID alone, the hash goes wherever it is: a session can carry the
// user's ID, email or username as device ID. Content goes only with an event
// that has the user's own hash.
func TestErasingAUserIDClearsTheHashEverywhere(t *testing.T) {
	f := newAppFixture(t)
	ctx := context.Background()
	f.sentryRows(t, 7, "theirs", "42", "42")
	f.sentryRows(t, 7, "other", "43", "43")
	f.sentryRows(t, 7, "named-42", "", "42") // no user ID, the username "42"
	f.nativeRow(t, 7, "42", "42")
	f.sentryRows(t, 8, "elsewhere", "42", "42")
	// The user's own event from an install with an ID of its own.
	if _, err := f.pool.Exec(ctx, `insert into app_events(site_id,ts,received_at,event_id,kind,user_hash,install_hash)
		values (7,'2026-11-17T10:00:00Z','2026-11-17T10:00:00Z','mixed','error',$1,$2)`, appHashOf("42"), appHashOf("device")); err != nil {
		t.Fatal(err)
	}
	f.withContent(t)
	others, elsewhere := f.carrying(t, 7, "43"), f.carrying(t, 8, "42")
	r := f.create(t, 7, "42")
	w := f.worker()
	w.batch = 1
	if err := w.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if got, err := f.store.GetForSite(ctx, r.ID, 7); err != nil || got.Status != StatusDone || got.EventsAnonymized != 3 || got.BodiesDeleted != 2 {
		t.Fatalf("request = %+v %v, want done with 3 events and 2 bodies", got, err)
	}
	if got := f.carrying(t, 7, "42"); got != "" {
		t.Errorf("rows with the hash: %s, want none", got)
	}
	if got, want := f.contentOf(t, 7), "error-named-42 error-other native-42"; got != want {
		t.Errorf("events with content: %s, want %s", got, want)
	}
	if got, want := f.carrying(t, 7, "device"), "mixed:install"; got != want {
		t.Errorf("rows of the device: %s, want %s", got, want)
	}
	if got := f.carrying(t, 7, "43"); got != others {
		t.Errorf("rows of another user: %s, want %s", got, others)
	}
	if got := f.carrying(t, 8, "42"); got != elsewhere {
		t.Errorf("rows in another project: %s, want %s", got, elsewhere)
	}
	if got := f.contentOf(t, 8); got != "error-elsewhere" {
		t.Errorf("content in another project: %s", got)
	}
}

func (f appFixture) eraseInstall(t *testing.T, site int32, id string) {
	t.Helper()
	if err := pgx.BeginFunc(context.Background(), f.pool, func(tx pgx.Tx) error {
		_, _, err := EraseAppInstall(context.Background(), tx, New(f.pool), site, id, appTestSecret, RequestedByUser(5))
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

// A named install loses its hash everywhere and the content of its error events,
// also in rows that are stored while the erasure runs. The hash of a user stays,
// whether it is the same ID or someone else on a shared device.
func TestErasingANamedInstallErasesItsReports(t *testing.T) {
	f := newAppFixture(t)
	ctx := context.Background()
	f.sentryRows(t, 7, "a", "42", "42")
	f.nativeRow(t, 7, "a", "42")
	f.sentryRows(t, 7, "b", "43", "43")
	f.nativeRow(t, 7, "b", "43")
	f.sentryRows(t, 8, "c", "42", "42")
	if _, err := f.pool.Exec(ctx, `insert into app_events(site_id,ts,received_at,event_id,kind,user_hash,install_hash)
		values (7,'2026-11-17T10:00:00Z','2026-11-17T10:00:00Z','shared','error',$1,$2)`, appHashOf("carol"), appHashOf("42")); err != nil {
		t.Fatal(err)
	}
	f.withContent(t)
	others, elsewhere := f.carrying(t, 7, "43"), f.carrying(t, 8, "42")
	var events int
	if err := f.pool.QueryRow(ctx, `select count(*) from app_events`).Scan(&events); err != nil {
		t.Fatal(err)
	}

	f.eraseInstall(t, 7, "42")
	w := NewWorker(f.pool, New(f.pool), nil, fakeWorkerClock{now: time.Now()})
	w.batchSize = 1
	check := func(pass string) {
		t.Helper()
		if err := w.RunOnce(ctx); err != nil {
			t.Fatal(err)
		}
		for id, want := range map[string]string{"42": "error-a:user", "carol": "shared:user", "43": others} {
			if got := f.carrying(t, 7, id); got != want {
				t.Errorf("%s pass, rows of %s: %s, want %s", pass, id, got, want)
			}
		}
		if got, want := f.contentOf(t, 7), "error-b native-b"; got != want {
			t.Errorf("%s pass, events with content: %s, want %s", pass, got, want)
		}
	}
	check("first")
	f.nativeRow(t, 7, "late", "42")
	f.sentryRows(t, 7, "x", "", "42")
	if _, err := f.pool.Exec(ctx, `delete from app_events where event_id='error-x'; update profile_erasure_requests set settle_after=now()-interval '1 second'`); err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(ctx, `insert into app_event_bodies(site_id,ts,event_id,body,size) values (7,'2026-11-17T10:00:00Z','native-late','{}',2)`); err != nil {
		t.Fatal(err)
	}
	check("second")
	if got := f.carrying(t, 8, "42"); got != elsewhere {
		t.Errorf("rows in another project: %s, want %s", got, elsewhere)
	}
	if got := f.contentOf(t, 8); got != "error-c" {
		t.Errorf("content in another project: %s", got)
	}
	var status Status
	var left int
	if err := f.pool.QueryRow(ctx, `select status,(select count(*) from app_events) from profile_erasure_requests`).Scan(&status, &left); err != nil || status != StatusDone || left != events+2 {
		t.Errorf("status %s, %d events, %v; want done and all %d", status, left, err, events+2)
	}
}

// If both IDs are the same text, the user's erasure clears the hash by which the
// install's finds its events. Whichever runs first, all content has to go.
func TestErasingUserAndInstallWithTheSameID(t *testing.T) {
	for _, userFirst := range []bool{true, false} {
		f := newAppFixture(t)
		ctx := context.Background()
		f.sentryRows(t, 7, "a", "42", "42")
		f.nativeRow(t, 7, "a", "42")
		f.nativeRow(t, 7, "b", "43")
		f.withContent(t)
		f.create(t, 7, "42")
		f.eraseInstall(t, 7, "42")
		runs := []func(context.Context) error{
			f.worker().RunOnce,
			NewWorker(f.pool, New(f.pool), nil, fakeWorkerClock{now: time.Now()}).RunOnce,
		}
		if !userFirst {
			runs[0], runs[1] = runs[1], runs[0]
		}
		for _, run := range runs {
			if err := run(ctx); err != nil {
				t.Fatal(err)
			}
		}
		if got := f.carrying(t, 7, "42"); got != "" {
			t.Errorf("user first %v: rows with the hash: %s", userFirst, got)
		}
		if got := f.contentOf(t, 7); got != "native-b" {
			t.Errorf("user first %v: events with content: %s, want native-b", userFirst, got)
		}
	}
}

// The install is named, or its erasure starts, while the other worker is already
// at work. Its content must not stay behind without the hash that leads to it.
func TestErasingUserAndInstallAtTheSameTime(t *testing.T) {
	setup := func(t *testing.T) (f appFixture, hold pgx.Tx) {
		f = newAppFixture(t)
		f.sentryRows(t, 7, "a", "42", "42")
		f.nativeRow(t, 7, "a", "42")
		f.nativeRow(t, 7, "b", "43")
		f.withContent(t)
		hold, err := f.pool.Begin(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = hold.Rollback(context.Background()) })
		return f, hold
	}
	lockBody := func(t *testing.T, hold pgx.Tx, event string) {
		t.Helper()
		if _, err := hold.Exec(context.Background(), `select 1 from app_event_bodies where site_id=7 and event_id=$1 for update`, event); err != nil {
			t.Fatal(err)
		}
	}
	installWorker := func(f appFixture) *Worker {
		w := NewWorker(f.pool, New(f.pool), nil, fakeWorkerClock{now: time.Now()})
		w.batchSize = 1
		return w
	}
	userWorker := func(f appFixture) *AppWorker {
		w := f.worker()
		w.batch = 1
		return w
	}
	nothingLeft := func(t *testing.T, f appFixture) {
		t.Helper()
		if got := f.carrying(t, 7, "42"); got != "" {
			t.Errorf("rows with the hash: %s", got)
		}
		if got := f.contentOf(t, 7); got != "native-b" {
			t.Errorf("events with content: %s, want native-b", got)
		}
	}

	t.Run("install named while the user's erasure runs", func(t *testing.T) {
		f, tx := setup(t)
		f.create(t, 7, "42")
		lockBody(t, tx, "error-a")
		runUnder(t, f.pool, tx, userWorker(f).RunOnce, func() { f.eraseInstall(t, 7, "42") })
		if got, want := f.carrying(t, 7, "42"), "error-a:install native-a:install"; got != want {
			t.Errorf("rows with the hash before the install's erasure: %s, want %s", got, want)
		}
		if err := installWorker(f).RunOnce(context.Background()); err != nil {
			t.Fatal(err)
		}
		nothingLeft(t, f)
	})
	t.Run("both workers from there on", func(t *testing.T) {
		f, tx := setup(t)
		f.create(t, 7, "42")
		lockBody(t, tx, "error-a")
		installDone := make(chan error, 1)
		runUnder(t, f.pool, tx, userWorker(f).RunOnce, func() {
			f.eraseInstall(t, 7, "42")
			go func() { installDone <- installWorker(f).RunOnce(context.Background()) }()
		})
		if err := <-installDone; err != nil {
			t.Fatal(err)
		}
		nothingLeft(t, f)
	})
	t.Run("user named while the install's erasure runs", func(t *testing.T) {
		f, tx := setup(t)
		f.eraseInstall(t, 7, "42")
		lockBody(t, tx, "native-a")
		runUnder(t, f.pool, tx, installWorker(f).RunOnce, func() {
			f.create(t, 7, "42")
			// Gives up at the locked body and tries again later.
			w := userWorker(f)
			w.lockTimeout = 50 * time.Millisecond
			if err := w.RunOnce(context.Background()); err != nil {
				t.Error(err)
			}
		})
		if _, err := f.pool.Exec(context.Background(), `update app_erasure_requests set retry_after=null`); err != nil {
			t.Fatal(err)
		}
		if err := userWorker(f).RunOnce(context.Background()); err != nil {
			t.Fatal(err)
		}
		nothingLeft(t, f)
	})
	t.Run("the install's erasure failed and is asked for again", func(t *testing.T) {
		f, tx := setup(t)
		ctx := context.Background()
		f.create(t, 7, "42")
		lockBody(t, tx, "error-a")
		runUnder(t, f.pool, tx, userWorker(f).RunOnce, func() { f.eraseInstall(t, 7, "42") })
		if _, err := f.pool.Exec(ctx, `update profile_erasure_requests set status='failed'`); err != nil {
			t.Fatal(err)
		}
		f.eraseInstall(t, 7, "42")
		if err := installWorker(f).RunOnce(ctx); err != nil {
			t.Fatal(err)
		}
		nothingLeft(t, f)
	})
	t.Run("the install's erasure has failed for good", func(t *testing.T) {
		f, _ := setup(t)
		ctx := context.Background()
		f.eraseInstall(t, 7, "42")
		if _, err := f.pool.Exec(ctx, `update profile_erasure_requests set status='failed'`); err != nil {
			t.Fatal(err)
		}
		f.create(t, 7, "42")
		if err := userWorker(f).RunOnce(ctx); err != nil {
			t.Fatal(err)
		}
		nothingLeft(t, f)
	})
}

func (f appFixture) counts(t *testing.T) (bodies, hashed int) {
	t.Helper()
	if err := f.pool.QueryRow(context.Background(), `select (select count(*) from app_event_bodies where site_id=7),
 (select count(*) from app_events where site_id=7 and user_hash is not null)`).Scan(&bodies, &hashed); err != nil {
		t.Fatal(err)
	}
	return
}

func TestEraseAppInstallRemovesExactlyThatInstall(t *testing.T) {
	f := newAppFixture(t)
	ctx := context.Background()
	if err := db.EnsureAppActiveDayPartitions(ctx, f.pool, time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC), time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)); err != nil {
		t.Fatal(err)
	}
	mine, other := appproduct.VisitorID(appTestSecret, "install-1"), appproduct.VisitorID(appTestSecret, "install-2")
	for _, row := range []struct {
		site    int
		day     string
		visitor int64
	}{{7, "2026-11-16", mine}, {7, "2026-11-17", mine}, {7, "2026-11-17", other}, {8, "2026-11-17", mine}} {
		if _, err := f.pool.Exec(ctx, `insert into app_active_day(site_id,day,visitor_id,events,screens,sessions,engagement_ms) values($1,$2,$3,0,1,1,0)`,
			row.site, row.day, row.visitor); err != nil {
			t.Fatal(err)
		}
	}
	external := appproduct.ProfileExternalID(appTestSecret, "install-1")
	if _, err := f.pool.Exec(ctx, `insert into profiles(site_id,external_id,first_seen_at,last_seen_at) values (7,$1,now(),now())`, external); err != nil {
		t.Fatal(err)
	}
	var rows int64
	err := pgx.BeginFunc(ctx, f.pool, func(tx pgx.Tx) error {
		var err error
		_, rows, err = EraseAppInstall(ctx, tx, New(f.pool), 7, "install-1", appTestSecret, RequestedByUser(5))
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if rows != 2 {
		t.Fatalf("rows deleted = %d, want 2", rows)
	}
	var left, requests int
	if err := f.pool.QueryRow(ctx, `select count(*), (select count(*) from profile_erasure_requests where site_id = 7) from app_active_day`).Scan(&left, &requests); err != nil {
		t.Fatal(err)
	}
	if left != 2 || requests != 1 {
		t.Fatalf("rows left = %d (want 2: other install, other site), profile erasures = %d (want 1)", left, requests)
	}
	// An install without a profile gets one, so that its events are found.
	err = pgx.BeginFunc(ctx, f.pool, func(tx pgx.Tx) error {
		_, _, err := EraseAppInstall(ctx, tx, New(f.pool), 7, "install-2", appTestSecret, RequestedByUser(5))
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := f.pool.QueryRow(ctx, `select count(*) from profile_erasure_requests`).Scan(&requests); err != nil || requests != 2 {
		t.Fatalf("profile erasures = %d %v, want 2", requests, err)
	}
}

// The 48 hours in which late events get no profile start again with each erasure
// of the install.
func TestRepeatedInstallErasureRenewsTheBlock(t *testing.T) {
	f := newAppFixture(t)
	ctx := context.Background()
	external := appproduct.ProfileExternalID(appTestSecret, "42")
	const ago = 47 * time.Hour
	first := time.Now().Add(-ago)
	clock := &movingClock{now: first}
	tombstones := profiletombstone.New(f.pool, clock)
	finish := func(at time.Time) {
		t.Helper()
		if _, err := f.pool.Exec(ctx, `update profile_erasure_requests set status='done',created_at=$1,completed_at=$1 where status<>'done'`, at); err != nil {
			t.Fatal(err)
		}
		if err := tombstones.Poll(ctx); err != nil {
			t.Fatal(err)
		}
	}
	f.eraseInstall(t, 7, "42")
	if _, err := f.pool.Exec(ctx, `update profile_tombstones set erased_at=$1`, first); err != nil {
		t.Fatal(err)
	}
	finish(first)
	clock.now = time.Now()
	f.eraseInstall(t, 7, "43") // from here on, only recent tombstones are read
	if err := tombstones.Poll(ctx); err != nil {
		t.Fatal(err)
	}
	f.eraseInstall(t, 7, "42")
	if err := tombstones.Poll(ctx); err != nil {
		t.Fatal(err)
	}
	clock.now = clock.now.Add(2 * time.Hour)
	if !tombstones.Contains(7, external) {
		t.Error("the block ended with that of the first erasure while the second is open")
	}
	clock.now = clock.now.Add(-2 * time.Hour)
	finish(clock.now)
	for after, want := range map[time.Duration]bool{2 * time.Hour: true, profiletombstone.Window - time.Minute: true, profiletombstone.Window + time.Minute: false} {
		restarted := profiletombstone.New(f.pool, &movingClock{now: clock.now.Add(after)})
		if err := restarted.Load(ctx); err != nil {
			t.Fatal(err)
		}
		if got := restarted.Contains(7, external); got != want {
			t.Errorf("%s after the second erasure, after a restart: blocked %v, want %v", after, got, want)
		}
	}
	renewed := clock.now
	clock.now = renewed.Add(2 * time.Hour) // 49 hours after the first
	if !tombstones.Contains(7, external) {
		t.Error("the block ended with that of the first erasure")
	}
	clock.now = renewed.Add(profiletombstone.Window + time.Minute)
	if tombstones.Contains(7, external) {
		t.Error("the block never ends")
	}
}

type movingClock struct{ now time.Time }

func (c *movingClock) Now() time.Time { return c.now }

func TestAppWorkerErasesBodiesAndHashAndAuditsCountsOnly(t *testing.T) {
	f := newAppFixture(t)
	ctx := context.Background()
	r := f.create(t, 7, "alice")
	if r.Status != StatusPending || !bytes.Equal(r.UserHash, appHashOf("alice")) {
		t.Fatalf("request = %+v", r)
	}
	w := f.worker()
	w.batch = 1 // exercise the batch loops
	if err := w.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	got, err := f.store.GetForSite(ctx, r.ID, 7)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != StatusDone || got.BodiesDeleted != 3 || got.EventsAnonymized != 3 || got.CompletedAt == nil {
		t.Fatalf("done request = %+v", got)
	}
	if bodies, hashed := f.counts(t); bodies != 1 || hashed != 1 {
		t.Fatalf("bodies=%d hashed=%d, want only bob's left", bodies, hashed)
	}
	var other, total, attachments int
	if err := f.pool.QueryRow(ctx, `select (select count(*) from app_event_bodies where site_id=8),(select count(*) from app_events),
 (select count(*) from app_event_attachments where site_id=7)`).Scan(&other, &total, &attachments); err != nil || other != 1 || total != 5 {
		t.Fatalf("other site bodies=%d events=%d err=%v", other, total, err)
	}
	if attachments != 1 {
		t.Fatalf("attachments left on site 7 = %d, want only bob's", attachments)
	}
	var n int
	var meta string
	if err := f.pool.QueryRow(ctx, `select count(*), coalesce(max(metadata::text),'') from audit_log where action='app.user_erased'`).Scan(&n, &meta); err != nil {
		t.Fatal(err)
	}
	if n != 1 || strings.Contains(meta, "alice") || !strings.Contains(strings.ReplaceAll(meta, " ", ""), `"bodies":3`) {
		t.Fatalf("audit n=%d meta=%s", n, meta)
	}
	// A second pass finds nothing to do and writes no second audit row.
	if err := w.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if err := f.pool.QueryRow(ctx, `select count(*) from audit_log where action='app.user_erased'`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("audits after rerun = %d %v", n, err)
	}
}

func TestAppRequestStoresOnlyTheKeyedHash(t *testing.T) {
	f := newAppFixture(t)
	r := f.create(t, 7, "alice-secret-id")
	var dump string
	if err := f.pool.QueryRow(context.Background(), `select r::text from app_erasure_requests r where id=$1`, r.ID).Scan(&dump); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(dump, "alice-secret-id") {
		t.Fatalf("raw user id stored: %s", dump)
	}
	var hash []byte
	if err := f.pool.QueryRow(context.Background(), `select user_hash from app_erasure_requests where id=$1`, r.ID).Scan(&hash); err != nil || !bytes.Equal(hash, appHashOf("alice-secret-id")) {
		t.Fatalf("hash = %x err=%v", hash, err)
	}
}

func TestAppRequestRepeatIsIdempotent(t *testing.T) {
	f := newAppFixture(t)
	first := f.create(t, 7, "alice")
	second := f.create(t, 7, "alice")
	if first.ID != second.ID {
		t.Fatalf("repeat created a new request: %d vs %d", first.ID, second.ID)
	}
	other := f.create(t, 7, "bob")
	if other.ID == first.ID {
		t.Fatal("different users share a request")
	}
	w := f.worker()
	if err := w.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	// After completion the same user can be erased again and reports zeros.
	again := f.create(t, 7, "alice")
	if again.ID == first.ID {
		t.Fatal("a finished request must not be reused")
	}
	if err := w.RunOnce(context.Background()); err != nil {
		t.Fatal(err)
	}
	got, err := f.store.GetForSite(context.Background(), again.ID, 7)
	if err != nil || got.Status != StatusDone || got.BodiesDeleted != 0 || got.EventsAnonymized != 0 {
		t.Fatalf("repeat = %+v err=%v", got, err)
	}
}

// The first event of the project can still be in a queue.
func TestAppRequestOfAProjectWithoutAHashSecretWaitsToo(t *testing.T) {
	f := newAppFixture(t)
	ctx := context.Background()
	r := f.create(t, 8, "carol") // site 8 never hashed a user
	hash, ok, err := AppUserHash(ctx, f.pool, 8, "carol")
	if err != nil || !ok || r.Status != StatusPending || !bytes.Equal(r.UserHash, hash) {
		t.Fatalf("request = %+v, secret %v, %v", r, ok, err)
	}
	if _, err := f.pool.Exec(ctx, `insert into app_events(site_id,ts,received_at,event_id,kind,release,user_hash) values (8,'2026-11-17T10:00:00Z',now(),'first','error','1.0',$1)`, hash); err != nil {
		t.Fatal(err)
	}
	if err := f.worker().RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if got, err := f.store.GetForSite(ctx, r.ID, 8); err != nil || got.Status != StatusDone || got.EventsAnonymized != 1 {
		t.Fatalf("request = %+v, %v; want one event without its user", got, err)
	}
}

func TestAppRequestIsScopedToItsSite(t *testing.T) {
	f := newAppFixture(t)
	r := f.create(t, 7, "alice")
	if _, err := f.store.GetForSite(context.Background(), r.ID, 8); err != ErrNotFound {
		t.Fatalf("other site err = %v, want ErrNotFound", err)
	}
}

func TestAppWorkerResumesAfterRestart(t *testing.T) {
	f := newAppFixture(t)
	ctx := context.Background()
	r := f.create(t, 7, "alice")
	// A first worker got through the bodies of two events (counts committed with
	// each batch) and the process died; its lease has lapsed.
	if _, err := f.pool.Exec(ctx, `delete from app_event_bodies where site_id=7 and event_id in ('a','b')`); err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(ctx, `update app_erasure_requests set status='running', bodies_deleted=2, updated_at=now()-interval '1 hour' where id=$1`, r.ID); err != nil {
		t.Fatal(err)
	}
	// A request still inside its lease must not be taken over.
	fresh := f.create(t, 7, "bob")
	if _, err := f.pool.Exec(ctx, `update app_erasure_requests set status='running' where id=$1`, fresh.ID); err != nil {
		t.Fatal(err)
	}
	if err := f.worker().RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	got, err := f.store.GetForSite(ctx, r.ID, 7)
	if err != nil {
		t.Fatal(err)
	}
	if got.Status != StatusDone || got.BodiesDeleted != 3 || got.EventsAnonymized != 3 || got.Attempts != 0 {
		t.Fatalf("resumed request = %+v", got)
	}
	if bodies, hashed := f.counts(t); bodies != 1 || hashed != 1 {
		t.Fatalf("bodies=%d hashed=%d, want only bob's left", bodies, hashed)
	}
	if f2, err := f.store.GetForSite(ctx, fresh.ID, 7); err != nil || f2.Status != StatusRunning {
		t.Fatalf("leased request was taken over: %+v %v", f2, err)
	}
}

func TestAppWorkerRetriesWithBackoffThenFails(t *testing.T) {
	f := newAppFixture(t)
	ctx := context.Background()
	r := f.create(t, 7, "alice")
	// Make the batch statement fail: the request row exists but the events table is gone.
	if _, err := f.pool.Exec(ctx, `alter table app_event_bodies rename to app_event_bodies_x`); err != nil {
		t.Fatal(err)
	}
	var log bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&log, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	w := f.worker()
	if err := w.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(log.String(), "app_event_bodies") {
		t.Fatalf("log = %q, want the cause", log.String())
	}
	got, _ := f.store.GetForSite(ctx, r.ID, 7)
	if got.Status != StatusPending || got.Attempts != 1 || errorText(got.LastError) != shownerror.Text {
		t.Fatalf("after failure = %+v", got)
	}
	// Backoff keeps it out of the queue; once due and at the limit it fails and is audited.
	if err := w.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if got, _ = f.store.GetForSite(ctx, r.ID, 7); got.Attempts != 1 {
		t.Fatalf("claimed during backoff: %+v", got)
	}
	if _, err := f.pool.Exec(ctx, `update app_erasure_requests set attempts=$2, retry_after=null where id=$1`, r.ID, appMaxAttempts-1); err != nil {
		t.Fatal(err)
	}
	if err := w.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if got, _ = f.store.GetForSite(ctx, r.ID, 7); got.Status != StatusFailed {
		t.Fatalf("want failed, got %+v", got)
	}
	var audits int
	var metadata string
	if err := f.pool.QueryRow(ctx, `select count(*),coalesce(max(metadata::text),'') from audit_log where action='app.user_erase_failed' and target_id=7`).Scan(&audits, &metadata); err != nil {
		t.Fatal(err)
	}
	if audits != 1 || strings.Contains(metadata, "alice") {
		t.Fatalf("%d audit entries for the failure (%s), want one without the user", audits, metadata)
	}
	// A repeat request revives the failed one rather than queueing a second.
	if again := f.create(t, 7, "alice"); again.ID != r.ID || again.Status != StatusPending || again.Attempts != 0 {
		t.Fatalf("revived = %+v", again)
	}
}

func TestAppWorkerDeletesFeedbackAboutTheUsersEvents(t *testing.T) {
	f := newAppFixture(t)
	ctx := context.Background()
	if _, err := f.pool.Exec(ctx, `
		update app_events set user_hash=null,install_hash=$1 where event_id='b' and site_id=7`, appHashOf("alice")); err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(ctx, `insert into app_feedback(site_id,event_id,at,message) values
		(7,'a','2026-11-17T10:01:00Z','alice 1'),(7,'a','2026-11-17T10:02:00Z','alice 2'),(7,'b','2026-11-17T10:02:00Z','an install named alice'),
		(7,'c','2026-11-17T10:01:00Z','bob'),(7,null,'2026-11-17T10:01:00Z','no event'),(7,'gone','2026-11-17T10:01:00Z','event unknown'),
		(8,'a','2026-11-17T10:01:00Z','other project')`); err != nil {
		t.Fatal(err)
	}
	// With the hash of its writer, feedback is found without its event.
	if _, err := f.pool.Exec(ctx, `insert into app_feedback(site_id,event_id,at,message,user_hash) values
		(7,null,'2026-11-17T10:01:00Z','alice 3',$1),(7,'gone','2026-11-17T10:01:00Z','alice 4',$1),(7,'c','2026-11-17T10:01:00Z','alice 5',$1),
		(7,null,'2026-11-17T10:01:00Z','bob 2',$2),(8,null,'2026-11-17T10:01:00Z','other project 2',$1)`, appHashOf("alice"), appHashOf("bob")); err != nil {
		t.Fatal(err)
	}
	r := f.create(t, 7, "alice")
	w := f.worker()
	w.batch = 1
	if err := w.RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if got, err := f.store.GetForSite(ctx, r.ID, 7); err != nil || got.Status != StatusDone {
		t.Fatalf("request = %+v %v, want done", got, err)
	}
	var left string
	if err := f.pool.QueryRow(ctx, `select string_agg(message,', ' order by message) from app_feedback`).Scan(&left); err != nil || left != "an install named alice, bob, bob 2, event unknown, no event, other project, other project 2" {
		t.Fatalf("feedback left: %q %v", left, err)
	}
}

// The first row is copied already, the others are not. The erasure finds both kinds, and
// the rest of the copy gives nothing back.
func TestAppWorkerDeletesFeedbackWhileItsUsersAreCopied(t *testing.T) {
	f := newAppFixture(t)
	ctx := context.Background()
	if _, err := f.pool.Exec(ctx, `insert into app_feedback(site_id,event_id,at,message) values
		(7,'a','2026-11-17T10:01:00Z','alice copied'),(7,'b','2026-11-17T10:02:00Z','alice not copied'),(7,'c','2026-11-17T10:01:00Z','bob'),(7,'d','2026-11-17T10:02:00Z','alice at the end')`); err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(ctx, `update instance_settings set settings='{"app_feedback_user_copy": {"after": 0}}'`); err != nil {
		t.Fatal(err)
	}
	if more, err := feedbackcopy.Batch(ctx, f.pool, 1); err != nil || !more {
		t.Fatalf("first batch: more %v, %v", more, err)
	}
	r := f.create(t, 7, "alice")
	if err := f.worker().RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if got, err := f.store.GetForSite(ctx, r.ID, 7); err != nil || got.Status != StatusDone {
		t.Fatalf("request = %+v %v, want done", got, err)
	}
	if err := feedbackcopy.Job(f.pool).Run(ctx); err != nil {
		t.Fatal(err)
	}
	var left string
	var named int
	if err := f.pool.QueryRow(ctx, `select string_agg(message,', '), count(*) filter (where user_hash=$1) from app_feedback`, appHashOf("bob")).Scan(&left, &named); err != nil || left != "bob" || named != 1 {
		t.Fatalf("feedback left: %q, %d with the hash of its user (%v)", left, named, err)
	}
}

// With profiles on, screens and custom events carry the install's profile,
// otherwise only its visitor ID.
func TestErasingANamedInstallDeletesItsProductEvents(t *testing.T) {
	for name, withProfile := range map[string]bool{"with profiles": true, "without profiles": false} {
		t.Run(name, func(t *testing.T) {
			f := newAppFixture(t)
			ctx := context.Background()
			day := time.Date(2026, 11, 17, 0, 0, 0, 0, time.UTC)
			if err := db.EnsurePartitions(ctx, f.pool, day, day.AddDate(0, 0, 2)); err != nil {
				t.Fatal(err)
			}
			visit := func(site int, install string, session int64, at time.Time) {
				t.Helper()
				var profile *int64
				if withProfile {
					if err := f.pool.QueryRow(ctx, `insert into profiles(site_id,external_id,first_seen_at,last_seen_at) values ($1,$2,$3,$3)
						on conflict (site_id,external_id) do update set last_seen_at=excluded.last_seen_at returning id`, site, appproduct.ProfileExternalID(appTestSecret, install), at).Scan(&profile); err != nil {
						t.Fatal(err)
					}
				}
				visitor := appproduct.VisitorID(appTestSecret, install)
				if _, err := f.pool.Exec(ctx, `insert into events(site_id,retention_class,local_day,ts,visitor_id,session_id,kind,path_id,name_id,profile_id)
					values ($1,30,$2::timestamptz::date,$2,$3,$4,0,1,0,$5),($1,30,$2::timestamptz::date,$2::timestamptz+interval '1 minute',$3,$4,1,0,7,$5)`, site, at, visitor, session, profile); err != nil {
					t.Fatal(err)
				}
				if _, err := f.pool.Exec(ctx, `insert into sessions(site_id,retention_class,session_id,visitor_id,start,last,local_day,entry_path,exit_path,pageviews,events)
					values ($1,30,$2,$3,$4,$4::timestamptz+interval '1 minute',$4::timestamptz::date,1,1,1,1)`, site, session, visitor, at); err != nil {
					t.Fatal(err)
				}
			}
			visit(7, "alice", 1, day.Add(8*time.Hour))
			visit(7, "alice", 2, day.Add(12*time.Hour))
			visit(7, "bob", 3, day.Add(9*time.Hour))
			visit(8, "alice", 4, day.Add(9*time.Hour))
			visit(7, "alice", 5, day.Add(33*time.Hour)) // on the open day
			for _, site := range []int32{7, 8} {
				if _, err := closer.CloseDay(ctx, f.pool, []int32{site}, day); err != nil {
					t.Fatal(err)
				}
				if err := approllup.RecomputeDay(ctx, f.pool, site, day); err != nil {
					t.Fatal(err)
				}
			}

			if err := pgx.BeginFunc(ctx, f.pool, func(tx pgx.Tx) error {
				_, _, err := EraseAppInstall(ctx, tx, New(f.pool), 7, "alice", appTestSecret, RequestedByUser(5))
				return err
			}); err != nil {
				t.Fatal(err)
			}
			// The rollup runs before the events are gone.
			if err := approllup.RecomputeDay(ctx, f.pool, 7, day); err != nil {
				t.Fatal(err)
			}
			profiles := New(f.pool)
			worker := NewWorker(f.pool, profiles, nil, fakeWorkerClock{now: time.Now()})
			if err := worker.RunOnce(ctx); err != nil {
				t.Fatal(err)
			}
			// A queued event is stored late, after the profile row is gone.
			withProfile = false
			visit(7, "alice", 6, day.Add(34*time.Hour))
			if _, err := f.pool.Exec(ctx, `update profile_erasure_requests set settle_after=now()-interval '1 second'`); err != nil {
				t.Fatal(err)
			}
			if err := worker.RunOnce(ctx); err != nil {
				t.Fatal(err)
			}
			var requests, done, tombstones int
			if err := f.pool.QueryRow(ctx, `select count(*),count(*) filter (where status='done'),(select count(*) from profile_tombstones) from profile_erasure_requests`).Scan(&requests, &done, &tombstones); err != nil || requests != 1 || done != 1 || tombstones != 1 {
				t.Fatalf("%d profile erasures, %d done, %d tombstones, %v; want 1 each", requests, done, tombstones, err)
			}
			for _, table := range []string{"events", "sessions", "sessions_closed", "custom_closed", "app_active_day"} {
				var alice, bob, elsewhere int
				if err := f.pool.QueryRow(ctx, `select count(*) filter (where site_id=7 and visitor_id=$1),count(*) filter (where site_id=7 and visitor_id=$2),count(*) filter (where site_id=8) from `+table,
					appproduct.VisitorID(appTestSecret, "alice"), appproduct.VisitorID(appTestSecret, "bob")).Scan(&alice, &bob, &elsewhere); err != nil {
					t.Fatal(err)
				}
				if alice != 0 || bob == 0 || elsewhere == 0 {
					t.Errorf("%s: %d rows of the user, %d of another, %d in another project; want only the last two", table, alice, bob, elsewhere)
				}
			}
			var visits int
			if err := f.pool.QueryRow(ctx, `select visits from rollup_day where site_id=7 and day=$1`, day).Scan(&visits); err != nil || visits != 1 {
				t.Errorf("%d visits in the closed day, %v; want 1", visits, err)
			}
		})
	}
}

// A run of the app rollups can have read the events of an install before they are
// deleted, and commit its rows after that.
func TestProfileErasureWaitsForTheAppRollups(t *testing.T) {
	f := newAppFixture(t)
	ctx := context.Background()
	day := time.Date(2026, 11, 17, 0, 0, 0, 0, time.UTC)
	if err := db.EnsurePartitions(ctx, f.pool, day, day.AddDate(0, 0, 2)); err != nil {
		t.Fatal(err)
	}
	visitor := appproduct.VisitorID(appTestSecret, "alice")
	if _, err := f.pool.Exec(ctx, `insert into events(site_id,retention_class,local_day,ts,visitor_id,session_id,kind,path_id)
		values (7,30,$1::timestamptz::date,$1,$2,1,0,1)`, day.Add(8*time.Hour), visitor); err != nil {
		t.Fatal(err)
	}
	if err := pgx.BeginFunc(ctx, f.pool, func(tx pgx.Tx) error {
		_, _, err := EraseAppInstall(ctx, tx, New(f.pool), 7, "alice", appTestSecret, RequestedByUser(5))
		return err
	}); err != nil {
		t.Fatal(err)
	}

	rollups, err := f.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = rollups.Rollback(ctx) }()
	if err := approllup.LockSite(ctx, rollups, 7); err != nil {
		t.Fatal(err)
	}
	if tag, err := rollups.Exec(ctx, `insert into app_active_day(site_id,day,visitor_id,events,screens,sessions,engagement_ms)
		select 7,local_day,visitor_id,0,1,1,0 from events where site_id=7 and visitor_id=$1`, visitor); err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("%d rows, %v; want 1", tag.RowsAffected(), err)
	}
	var pid int32
	if err := rollups.QueryRow(ctx, `select pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	erased := make(chan error, 1)
	go func() { erased <- NewWorker(f.pool, New(f.pool), nil, fakeWorkerClock{now: time.Now()}).RunOnce(ctx) }()
	deadline := time.After(30 * time.Second)
	for waiting := false; !waiting; {
		select {
		case err := <-erased:
			t.Fatalf("the erasure did not wait for the rollups: %v", err)
		case <-deadline:
			t.Fatal("the erasure neither waits nor ends")
		case <-time.After(20 * time.Millisecond):
		}
		if err := f.pool.QueryRow(ctx, `select exists(select 1 from pg_stat_activity where $1::int=any(pg_blocking_pids(pid)))`, pid).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
	}
	if err := rollups.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	if err := <-erased; err != nil {
		t.Fatal(err)
	}
	var status string
	var events, days int
	if err := f.pool.QueryRow(ctx, `select status,(select count(*) from events where site_id=7 and visitor_id=$1),(select count(*) from app_active_day where site_id=7 and visitor_id=$1)
		from profile_erasure_requests`, visitor).Scan(&status, &events, &days); err != nil {
		t.Fatal(err)
	}
	if status != string(StatusSettling) || events != 0 || days != 0 {
		t.Fatalf("after the first pass: %s, %d events, %d active days; want settling and none", status, events, days)
	}
}

// Erasing user "42" by the user ID alone. The product data under that ID stays
// whole, also app opens: the device ID of a Sentry session can be the username
// of someone else.
func TestErasingAUserIDKeepsAnInstallWithTheSameID(t *testing.T) {
	const opened, custom = 900, 7
	type event struct {
		session int64
		hour    int
		kind    int
		name    int
	}
	sentry := []event{{1, 8, 1, opened}, {2, 32, 1, opened}} // a closed and an open day
	for name, tc := range map[string]struct {
		events  []event
		expired bool // the raw data of the closed day
	}{
		"sentry sessions":                {events: sentry},
		"expired sentry sessions":        {events: sentry, expired: true},
		"custom event":                   {events: []event{{1, 8, 1, custom}}},
		"screen":                         {events: []event{{1, 8, 0, 0}}},
		"expired screen":                 {events: []event{{1, 8, 0, 0}}, expired: true},
		"expired custom event":           {events: []event{{1, 8, 1, custom}}, expired: true},
		"both in one session":            {events: []event{{1, 8, 1, opened}, {1, 8, 0, 0}}},
		"both, the screen has expired":   {events: append([]event{{3, 9, 0, 0}}, sentry...), expired: true},
		"both, the screen is of today":   {events: append([]event{{3, 33, 0, 0}}, sentry...)},
		"both, the custom event expired": {events: append([]event{{3, 9, 1, custom}}, sentry...), expired: true},
	} {
		t.Run(name, func(t *testing.T) {
			f := newAppFixture(t)
			ctx := context.Background()
			exec := func(sql string, args ...any) {
				t.Helper()
				if _, err := f.pool.Exec(ctx, sql, args...); err != nil {
					t.Fatal(err)
				}
			}
			day := time.Date(2026, 11, 17, 0, 0, 0, 0, time.UTC)
			if err := db.EnsurePartitions(ctx, f.pool, day, day.AddDate(0, 0, 2)); err != nil {
				t.Fatal(err)
			}
			exec(`insert into dict(id,kind,value) overriding system value values ($1,$2,$3)`, opened, int16(dict.EventName), appproduct.AppOpenEvent)
			visitor, bob := appproduct.VisitorID(appTestSecret, "42"), appproduct.VisitorID(appTestSecret, "bob")
			store := func(visitor int64, install string, events []event) {
				for _, e := range events {
					at := day.Add(time.Duration(e.hour) * time.Hour)
					session := e.session + visitor%1000*10
					exec(`with profile as (
							insert into profiles(site_id,external_id,first_seen_at,last_seen_at) values (7,$1,$2,$2)
							on conflict (site_id,external_id) do update set first_seen_at=least(profiles.first_seen_at,excluded.first_seen_at) returning id
						) insert into events(site_id,retention_class,local_day,ts,visitor_id,session_id,kind,name_id,path_id,profile_id)
						select 7,30,$2::timestamptz::date,$2,$3,$4,$5::int,$6,1-$5::int,id from profile`, appproduct.ProfileExternalID(appTestSecret, install), at, visitor, session, e.kind, e.name)
					exec(`insert into sessions(site_id,retention_class,session_id,visitor_id,start,last,local_day,entry_path,exit_path,pageviews,events)
						values (7,30,$1,$2,$3,$3,$3::timestamptz::date,1-$4::int,1-$4::int,1-$4::int,$4::int)
						on conflict (site_id,start,session_id,retention_class) do update set pageviews=sessions.pageviews+excluded.pageviews,events=sessions.events+excluded.events`, session, visitor, at, e.kind)
				}
			}
			store(visitor, "42", tc.events)
			store(bob, "bob", []event{{1, 10, 1, opened}, {2, 34, 0, 0}})
			if _, err := closer.CloseDay(ctx, f.pool, []int32{7}, day); err != nil {
				t.Fatal(err)
			}
			for back := range 2 {
				if err := approllup.RecomputeDay(ctx, f.pool, 7, day.AddDate(0, 0, back)); err != nil {
					t.Fatal(err)
				}
			}
			if tc.expired {
				exec(`delete from events where local_day=$1`, day)
				exec(`delete from sessions where local_day=$1`, day)
			}
			tables := map[string]string{"events": "visitor_id", "sessions": "visitor_id", "sessions_closed": "visitor_id", "custom_closed": "visitor_id", "app_active_day": "visitor_id", "profiles": "external_id"}
			rows := func(table, column string, visitor int64, install string) (n int) {
				t.Helper()
				var key any = visitor
				if column == "external_id" {
					key = appproduct.ProfileExternalID(appTestSecret, install)
				}
				if err := f.pool.QueryRow(ctx, `select count(*) from `+table+` where site_id=7 and `+column+`=$1`, key).Scan(&n); err != nil {
					t.Fatal(err)
				}
				return n
			}
			type counts struct{ theirs, bobs int }
			before := map[string]counts{}
			for table, column := range tables {
				before[table] = counts{rows(table, column, visitor, "42"), rows(table, column, bob, "bob")}
			}

			r := f.create(t, 7, "42")
			if err := f.worker().RunOnce(ctx); err != nil {
				t.Fatal(err)
			}
			if got, err := f.store.GetForSite(ctx, r.ID, 7); err != nil || got.Status != StatusDone {
				t.Fatalf("request = %+v %v, want done", got, err)
			}
			for table, column := range tables {
				if got := (counts{rows(table, column, visitor, "42"), rows(table, column, bob, "bob")}); got != before[table] {
					t.Errorf("%s: %+v, want %+v", table, got, before[table])
				}
			}
			var profileErasures, dirty int
			if err := f.pool.QueryRow(ctx, `select (select count(*) from profile_erasure_requests),(select count(*) from dirty_day where day=$1)`, day).Scan(&profileErasures, &dirty); err != nil {
				t.Fatal(err)
			}
			if profileErasures != 0 || dirty != 0 {
				t.Errorf("%d profile erasures, %d days to close again", profileErasures, dirty)
			}
		})
	}
}

// Without its audit entry a request that ran out of attempts still ends, so that
// it is counted and can be asked for again.
func TestAppRequestStaysFailedWithoutItsAuditEntry(t *testing.T) {
	for name, last := range map[string]string{
		"last attempt fails": `update app_erasure_requests set attempts=$1`,
		"lease expires":      `update app_erasure_requests set attempts=$1,status='running',updated_at=now()-interval '1 hour'`,
	} {
		t.Run(name, func(t *testing.T) {
			f := newAppFixture(t)
			ctx := context.Background()
			r := f.create(t, 7, "alice")
			if _, err := f.pool.Exec(ctx, last, appMaxAttempts-1); err != nil {
				t.Fatal(err)
			}
			// The first step fails: one that deletes something starts the count again.
			if _, err := f.pool.Exec(ctx, `alter table app_feedback rename to app_feedback_x; alter table audit_log rename to audit_log_x`); err != nil {
				t.Fatal(err)
			}
			w := f.worker()
			for range 2 {
				if err := w.RunOnce(ctx); err != nil {
					t.Fatal(err)
				}
				if got, err := f.store.GetForSite(ctx, r.ID, 7); err != nil || got.Status != StatusFailed || got.Attempts != appMaxAttempts || got.LastError == nil {
					t.Fatalf("request = %+v %v, want failed", got, err)
				}
			}
		})
	}
}

func TestAppStoreCountsALapsedLeaseAsAttempt(t *testing.T) {
	f := newAppFixture(t)
	ctx := context.Background()
	r := f.create(t, 7, "alice")
	for want := 1; want <= appMaxAttempts; want++ {
		if _, err := f.pool.Exec(ctx, `update app_erasure_requests set status='running',updated_at=now()-interval '1 hour' where id=$1`, r.ID); err != nil {
			t.Fatal(err)
		}
		status := StatusRunning
		if want == appMaxAttempts {
			status = StatusFailed
		}
		claimed, err := f.store.Claim(ctx, 1)
		if err != nil || len(claimed) != 1 || claimed[0].Attempts != want || claimed[0].Status != status {
			t.Fatalf("claim %d = %+v %v, want %s", want, claimed, err, status)
		}
	}
}

func TestAppWorkerCountsAttemptsFromTheLastProgress(t *testing.T) {
	f := newAppFixture(t)
	ctx := context.Background()
	r := f.create(t, 7, "alice")
	// The last step cannot run, the ones before it can.
	if _, err := f.pool.Exec(ctx, `alter table app_sessions rename to app_sessions_x`); err != nil {
		t.Fatal(err)
	}
	w := f.worker()
	for _, want := range []struct {
		status   Status
		attempts int
	}{{StatusPending, 1}, {StatusFailed, appMaxAttempts}} {
		if _, err := f.pool.Exec(ctx, `update app_erasure_requests set attempts=$2,retry_after=null where id=$1`, r.ID, appMaxAttempts-1); err != nil {
			t.Fatal(err)
		}
		if err := w.RunOnce(ctx); err != nil {
			t.Fatal(err)
		}
		if got, err := f.store.GetForSite(ctx, r.ID, 7); err != nil || got.Status != want.status || got.Attempts != want.attempts {
			t.Fatalf("request = %+v %v, want %+v", got, err, want)
		}
	}
}

func TestAppWorkerPrunesOldFinishedRequests(t *testing.T) {
	f := newAppFixture(t)
	ctx := context.Background()
	r := f.create(t, 8, "alice")
	if _, err := f.pool.Exec(ctx, `update app_erasure_requests set status='done', completed_at=now()-interval '31 days' where id=$1`, r.ID); err != nil {
		t.Fatal(err)
	}
	if err := f.worker().RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := f.store.GetForSite(ctx, r.ID, 8); err != ErrNotFound {
		t.Fatalf("old finished request kept: %v", err)
	}
}

// lateUser runs passes of a worker with its real waiting time for one user.
type lateUser struct {
	*testing.T
	f appFixture
	w *AppWorker
	r AppRequest
}

func newLateUser(t *testing.T) *lateUser {
	f := newAppFixture(t)
	return &lateUser{T: t, f: f, w: NewAppWorker(f.pool, f.store), r: f.create(t, 7, "alice")}
}

func (u *lateUser) exec(sql string, args ...any) {
	u.Helper()
	if _, err := u.f.pool.Exec(context.Background(), sql, args...); err != nil {
		u.Fatal(err)
	}
}

func (u *lateUser) event(id string) {
	u.Helper()
	u.exec(`insert into app_events(site_id,ts,received_at,event_id,kind,release,user_hash) values (7,'2026-11-17T10:00:00Z',now(),$1,'error','1.0',$2)`, id, appHashOf("alice"))
}

func (u *lateUser) body(id string) {
	u.Helper()
	u.exec(`insert into app_event_bodies(site_id,ts,event_id,body,size) values (7,'2026-11-17T10:00:00Z',$1,'{}',2)`, id)
}

// later lets time go by for the requests and for the events of this test.
func (u *lateUser) later(seconds int) {
	u.Helper()
	u.exec(`update app_erasure_requests set created_at=created_at-$1*interval '1 second', retry_after=retry_after-$1*interval '1 second', updated_at=updated_at-$1*interval '1 second'`, seconds)
	u.exec(`update app_events set received_at=received_at-$1*interval '1 second'`, seconds)
}

func (u *lateUser) pass(want Status) {
	u.Helper()
	if err := u.w.RunOnce(context.Background()); err != nil {
		u.Fatal(err)
	}
	if got, err := u.f.store.GetForSite(context.Background(), u.r.ID, 7); err != nil || got.Status != want || got.Attempts != 0 {
		u.Fatalf("request = %+v, %v; want status %s without a failed attempt", got, err, want)
	}
}

// left checks what is stored of the user; one body and one event are of another.
func (u *lateUser) left(bodies, events int) {
	u.Helper()
	if b, e := u.f.counts(u.T); b != bodies+1 || e != events+1 {
		u.Fatalf("%d bodies and %d events with a user are left, want %d and %d, and one each of another user", b, e, bodies, events)
	}
}

// An event of the user can be in a queue when the user is erased, and its body can
// come later than the event.
func TestAppWorkerErasesWhatWasOnItsWay(t *testing.T) {
	u := newLateUser(t)
	u.event("before")
	u.pass(StatusPending)
	u.body("before")
	u.event("late")
	u.body("late")
	u.pass(StatusPending) // not due yet
	u.later(120)
	u.pass(StatusDone)
	u.left(0, 0)
}

// The user goes on. The body of the newest event is not stored yet at the last pass, so
// that event keeps the hash, and the next request finds both.
func TestAppWorkerLeavesNoBodyThatCannotBeFound(t *testing.T) {
	u := newLateUser(t)
	u.pass(StatusPending)
	u.later(120)
	u.event("new")
	u.pass(StatusDone)
	u.body("new")
	u.left(1, 1)

	u.r = u.f.create(t, 7, "alice")
	u.pass(StatusPending)
	u.left(0, 1)
	u.later(120)
	u.pass(StatusDone)
	u.left(0, 0)
}

func TestARepeatedAppRequestGetsItsOwnWait(t *testing.T) {
	u := newLateUser(t)
	repeat := func() {
		t.Helper()
		if again := u.f.create(t, 7, "alice"); again.ID != u.r.ID {
			t.Fatalf("a second request %d instead of %d", again.ID, u.r.ID)
		}
	}
	u.event("first")
	u.pass(StatusPending)
	u.body("first")
	u.later(100)
	repeat()
	// Another repeat every 100 seconds: what the first request is about goes in time.
	u.later(20)
	u.pass(StatusPending)
	u.left(0, 0)
	u.later(80)
	repeat()
	u.event("second")
	u.later(20)
	u.pass(StatusPending)
	u.left(0, 1)
	u.body("second")
	u.later(100)
	// One more, while the last pass runs.
	u.w.beforeFinish = func() {
		u.w.beforeFinish = nil
		repeat()
		u.event("third")
	}
	u.pass(StatusPending)
	u.left(0, 1)
	u.body("third")
	u.later(120)
	u.pass(StatusDone)
	u.left(0, 0)
	var audits int
	if err := u.f.pool.QueryRow(context.Background(), `select count(*) from audit_log where action='app.user_erased'`).Scan(&audits); err != nil || audits != 1 {
		t.Errorf("%d entries in the audit log, %v; want 1", audits, err)
	}
}
