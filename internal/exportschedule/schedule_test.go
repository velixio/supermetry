package exportschedule

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/db"
	"supermetry/internal/platform/crypto"
	"supermetry/internal/platform/mail"
	"supermetry/internal/privacy"
	"supermetry/internal/siteexport"
	"supermetry/internal/testpg"
)

type call struct {
	site     int32
	from, to string
}

type recordingExporter struct {
	mu    sync.Mutex
	calls []call
	err   error

	onWrite func()
}

func (*recordingExporter) Begin(context.Context, time.Duration) (func(), error) {
	return func() {}, nil
}

func (e *recordingExporter) Write(_ context.Context, w io.Writer, siteID int32, from, to time.Time) error {
	e.mu.Lock()
	e.calls = append(e.calls, call{siteID, from.Format(time.DateOnly), to.Format(time.DateOnly)})
	e.mu.Unlock()
	if e.onWrite != nil {
		e.onWrite()
	}
	if e.err != nil {
		return e.err
	}
	_, err := fmt.Fprintf(w, "zip:%d:%s:%s", siteID, from.Format(time.DateOnly), to.Format(time.DateOnly))
	return err
}

type fakeMail struct {
	mu     sync.Mutex
	sent   []mail.Message
	err    error
	onSend func()
}

func (m *fakeMail) Send(ctx context.Context, msg mail.Message) error {
	if m.onSend != nil {
		m.onSend()
	}
	if err := errors.Join(ctx.Err(), m.err); err != nil {
		return err
	}
	m.mu.Lock()
	m.sent = append(m.sent, msg)
	m.mu.Unlock()
	return nil
}
func (m *fakeMail) Enabled() bool { return true }

type rig struct {
	pool *pgxpool.Pool
	svc  *Service
	exp  *recordingExporter
	s3   *fakeS3
	mail *fakeMail
	now  time.Time
	ctx  context.Context
}

func newRig(t *testing.T, exporter func(*pgxpool.Pool) Exporter) *rig {
	t.Helper()
	pool, _ := testpg.New(t)
	ctx := context.Background()
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `
		insert into orgs(id,name,slug) overriding system value values (1,'Org','org'),(2,'Other','other');
		insert into users(id,email,name,password_hash) overriding system value values (11,'owner@example.test','Owner','hash'),(12,'viewer@example.test','Viewer','hash');
		insert into memberships(org_id,user_id,role) values (1,11,'owner'),(1,12,'viewer');
		insert into sites(id,org_id,public_id,name,timezone,retention_class,created_at) overriding system value values
		 (7,1,'exportsch001','One','UTC',30,'2026-10-01T08:00:00Z'),
		 (8,1,'exportsch002','Two','UTC',30,'2026-10-05T08:00:00Z'),
		 (9,2,'exportsch003','Foreign','UTC',30,'2026-10-01T08:00:00Z')`); err != nil {
		t.Fatal(err)
	}
	box, err := crypto.NewSecretBox(bytes.Repeat([]byte("k"), 32), "test/exports")
	if err != nil {
		t.Fatal(err)
	}
	r := &rig{pool: pool, exp: &recordingExporter{}, s3: newFakeS3(t), mail: &fakeMail{}, now: time.Date(2026, 10, 10, 12, 0, 0, 0, time.UTC), ctx: ctx}
	r.exec(t, `insert into day_close(site_id,day,status)
		select id, date '2026-10-01'+n,'done' from sites cross join generate_series(0,10) n
		where date '2026-10-01'+n >= (created_at at time zone timezone)::date`)
	var e Exporter = r.exp
	if exporter != nil {
		e = exporter(pool)
	}
	r.svc = New(pool, box, e, Options{Mailer: r.mail, AllowPrivate: true, Now: func() time.Time { return r.now },
		S3: S3Options{TLSConfig: r.s3.tlsConfig(), PartSize: 5 << 20}})
	return r
}

func (r *rig) input(site *int32) Input {
	return Input{Name: "Nightly", SiteID: site, Frequency: Daily, Incremental: true, Endpoint: r.s3.Server.URL, Region: "us-east-1",
		Bucket: "bucket", Prefix: "/backups/", AccessKeyID: "AKIA", Secret: "super-secret", PathStyle: true}
}

func (r *rig) runNow(t *testing.T, id int64) {
	t.Helper()
	if err := r.svc.RunNow(r.ctx, 1, id); err != nil {
		t.Fatal(err)
	}
	if err := r.svc.RunDue(r.ctx); err != nil {
		t.Fatal(err)
	}
}

func i32(v int32) *int32 { return &v }

func TestNextRun(t *testing.T) {
	at := func(s string) time.Time { v, _ := time.Parse(time.RFC3339, s); return v }
	for _, c := range []struct{ freq, from, want string }{
		{Daily, "2026-10-10T12:00:00Z", "2026-10-11T03:00:00Z"},
		{Daily, "2026-10-10T01:00:00Z", "2026-10-10T03:00:00Z"},
		{Weekly, "2026-10-10T12:00:00Z", "2026-10-12T03:00:00Z"}, // Saturday -> Monday
		{Weekly, "2026-10-12T04:00:00Z", "2026-10-19T03:00:00Z"},
		{Weekly, "2026-10-12T01:00:00Z", "2026-10-12T03:00:00Z"},
		{Monthly, "2026-10-10T12:00:00Z", "2026-11-01T03:00:00Z"},
		{Monthly, "2026-12-31T23:00:00Z", "2027-01-01T03:00:00Z"},
	} {
		if got := NextRun(c.freq, at(c.from)); !got.Equal(at(c.want)) {
			t.Errorf("NextRun(%s, %s) = %s, want %s", c.freq, c.from, got.Format(time.RFC3339), c.want)
		}
	}
}

func TestCreateValidatesAndEncryptsSecret(t *testing.T) {
	r := newRig(t, nil)
	s, err := r.svc.Create(r.ctx, 1, 11, r.input(i32(7)))
	if err != nil {
		t.Fatal(err)
	}
	if !s.SecretSet || s.Prefix != "backups" || !s.NextRunAt.Equal(time.Date(2026, 10, 11, 3, 0, 0, 0, time.UTC)) {
		t.Fatalf("schedule = %+v", s)
	}
	if raw, _ := json.Marshal(s); bytes.Contains(raw, []byte("super-secret")) {
		t.Fatal("secret leaked in JSON")
	}
	var sealed []byte
	if err := r.pool.QueryRow(r.ctx, `select secret_enc from export_schedules where id=$1`, s.ID).Scan(&sealed); err != nil {
		t.Fatal(err)
	}
	if bytes.Contains(sealed, []byte("super-secret")) || len(sealed) < 12 {
		t.Fatal("secret is not encrypted at rest")
	}
	bad := r.input(i32(9)) // another organization's site
	if _, err := r.svc.Create(r.ctx, 1, 11, bad); !errors.Is(err, ErrInvalid) {
		t.Fatalf("foreign site error = %v", err)
	}
	bad = r.input(nil)
	bad.Frequency = "hourly"
	if _, err := r.svc.Create(r.ctx, 1, 11, bad); !errors.Is(err, ErrInvalid) {
		t.Fatalf("frequency error = %v", err)
	}
	if _, err := r.svc.Get(r.ctx, 2, s.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("cross-org Get = %v", err)
	}
	// Update keeps the secret unless a new one is given.
	name := "Renamed"
	if _, err := r.svc.Update(r.ctx, 1, s.ID, Patch{Name: &name}); err != nil {
		t.Fatal(err)
	}
	dest, _, err := r.svc.destination(r.ctx, s.ID)
	if err != nil || dest.Secret != "super-secret" {
		t.Fatalf("secret after update = %q, %v", dest.Secret, err)
	}
}

func TestCreateRejectsPrivateEndpointWithoutOptIn(t *testing.T) {
	r := newRig(t, nil)
	strict := New(r.pool, r.svc.box, r.exp, Options{Now: r.svc.now})
	if _, err := strict.Create(r.ctx, 1, 11, r.input(nil)); !errors.Is(err, ErrInvalid) {
		t.Fatalf("Create with a 127.0.0.1 endpoint = %v, want ErrInvalid", err)
	}
}

func TestIncrementalExportOnlyNewDays(t *testing.T) {
	r := newRig(t, nil)
	s, err := r.svc.Create(r.ctx, 1, 11, r.input(i32(7)))
	if err != nil {
		t.Fatal(err)
	}
	r.runNow(t, s.ID)
	r.now = time.Date(2026, 10, 12, 12, 0, 0, 0, time.UTC)
	r.runNow(t, s.ID)
	r.runNow(t, s.ID) // nothing new since the last run
	want := []call{{7, "2026-10-01", "2026-10-09"}, {7, "2026-10-10", "2026-10-11"}}
	if !slices.Equal(r.exp.calls, want) {
		t.Fatalf("export calls = %v, want %v", r.exp.calls, want)
	}
	if b, ok := r.s3.object("bucket/backups/site-7/supermetry-site-7-2026-10-10-2026-10-11.zip"); !ok || string(b) != "zip:7:2026-10-10:2026-10-11" {
		t.Fatalf("second object = %q, %v (have %v)", b, ok, r.s3.keysStored())
	}
	runs, err := r.svc.Runs(r.ctx, 1, s.ID, 10)
	if err != nil {
		t.Fatal(err)
	}
	var statuses []string
	for _, run := range runs {
		statuses = append(statuses, run.Status)
	}
	if !slices.Equal(statuses, []string{"skipped", "succeeded", "succeeded"}) || runs[1].Bytes == 0 {
		t.Fatalf("run history = %v %+v", statuses, runs)
	}
	got, _ := r.svc.Get(r.ctx, 1, s.ID)
	if got.LastStatus == nil || *got.LastStatus != "skipped" || !got.NextRunAt.Equal(time.Date(2026, 10, 13, 3, 0, 0, 0, time.UTC)) {
		t.Fatalf("schedule after runs = %+v", got)
	}
}

func TestFullModeAndOrgScope(t *testing.T) {
	r := newRig(t, nil)
	in := r.input(nil)
	in.Incremental = false
	s, _ := r.svc.Create(r.ctx, 1, 11, in)
	r.runNow(t, s.ID)
	r.now = time.Date(2026, 10, 12, 12, 0, 0, 0, time.UTC)
	r.runNow(t, s.ID)
	want := []call{{7, "2026-10-01", "2026-10-09"}, {8, "2026-10-05", "2026-10-09"}, {7, "2026-10-01", "2026-10-11"}, {8, "2026-10-05", "2026-10-11"}}
	if !slices.Equal(r.exp.calls, want) {
		t.Fatalf("calls = %v, want %v (site 9 belongs to another org)", r.exp.calls, want)
	}
}

func TestFailureIsRecordedRetriedAndNotifiedOnce(t *testing.T) {
	r := newRig(t, nil)
	s, _ := r.svc.Create(r.ctx, 1, 11, r.input(i32(7)))
	r.s3.FailPut = true
	r.runNow(t, s.ID)
	got, _ := r.svc.Get(r.ctx, 1, s.ID)
	if got.LastStatus == nil || *got.LastStatus != "failed" || got.LastError == "" || !got.NextRunAt.Equal(r.now.Add(retryAfterFailure)) {
		t.Fatalf("after failure: %+v", got)
	}
	if len(r.mail.sent) != 1 || r.mail.sent[0].To != "owner@example.test" || !strings.Contains(r.mail.sent[0].Text, "Check the destination settings") {
		t.Fatalf("notifications = %+v (only owners and admins are told)", r.mail.sent)
	}
	var progress int
	_ = r.pool.QueryRow(r.ctx, `select count(*) from export_schedule_progress`).Scan(&progress)
	if progress != 0 {
		t.Fatal("a failed run must not advance the incremental watermark")
	}
	r.now = r.now.Add(7 * time.Hour)
	r.runNow(t, s.ID)
	if len(r.mail.sent) != 1 {
		t.Fatalf("a repeated failure mailed again: %d", len(r.mail.sent))
	}
	r.s3.FailPut = false
	r.now = r.now.Add(7 * time.Hour)
	r.runNow(t, s.ID)
	got, _ = r.svc.Get(r.ctx, 1, s.ID)
	if *got.LastStatus != "succeeded" || got.LastError != "" {
		t.Fatalf("after recovery: %+v", got)
	}
}

func TestExporterFailureAbortsUploadAndRecordsError(t *testing.T) {
	r := newRig(t, nil)
	var log bytes.Buffer
	r.svc.log = slog.New(slog.NewTextHandler(&log, nil))
	r.exp.err = errors.New("anonymous history")
	s, _ := r.svc.Create(r.ctx, 1, 11, r.input(i32(7)))
	r.runNow(t, s.ID)
	got, _ := r.svc.Get(r.ctx, 1, s.ID)
	if *got.LastStatus != "failed" || got.LastError == "" || strings.Contains(got.LastError, "anonymous history") {
		t.Fatalf("schedule = %+v", got)
	}
	runs, err := r.svc.Runs(r.ctx, 1, s.ID, 10)
	if err != nil || len(runs) != 1 || runs[0].Error == "" || strings.Contains(runs[0].Error, "anonymous history") {
		t.Fatalf("runs = %+v, %v; want a text without the internal cause", runs, err)
	}
	if len(r.mail.sent) != 1 || strings.Contains(r.mail.sent[0].Text, "anonymous history") || strings.Contains(r.mail.sent[0].Text, "destination") {
		t.Fatalf("emails = %+v, want one without the internal cause and the destination", r.mail.sent)
	}
	if !strings.Contains(log.String(), "anonymous history") {
		t.Fatalf("log = %q, want the cause", log.String())
	}
	if len(r.s3.keysStored()) != 0 {
		t.Fatalf("objects stored after exporter failure: %v", r.s3.keysStored())
	}
}

func TestTestEndpoint(t *testing.T) {
	r := newRig(t, nil)
	s, _ := r.svc.Create(r.ctx, 1, 11, r.input(nil))
	if err := r.svc.Test(r.ctx, 1, s.ID); err != nil {
		t.Fatal(err)
	}
	r.s3.FailPut = true
	if err := r.svc.Test(r.ctx, 1, s.ID); err == nil {
		t.Fatal("want failure")
	}
}

// End to end with the real exporter: the uploaded object is a ZIP with a manifest.
func TestUploadsRealExportWithManifest(t *testing.T) {
	r := newRig(t, func(pool *pgxpool.Pool) Exporter {
		e := siteexport.New(pool)
		e.SetTrackingMode(privacy.Identified)
		return e
	})
	if _, err := r.pool.Exec(r.ctx, `
		create table rollup_day_sched_test partition of rollup_day for values from ('2026-10-01') to ('2026-10-20');
		insert into rollup_day(site_id,day,visitors,visits,pageviews,bounces,duration_ms,engagement_ms,scroll_sum,scroll_n)
		values (7,'2026-10-02',3,4,8,1,12000,0,0,0)`); err != nil {
		t.Fatal(err)
	}
	s, _ := r.svc.Create(r.ctx, 1, 11, r.input(i32(7)))
	r.runNow(t, s.ID)
	body, ok := r.s3.object("bucket/backups/site-7/supermetry-site-7-2026-10-01-2026-10-09.zip")
	if !ok {
		t.Fatalf("no export uploaded: %v", r.s3.keysStored())
	}
	zr, err := zip.NewReader(bytes.NewReader(body), int64(len(body)))
	if err != nil {
		t.Fatal(err)
	}
	if last := zr.File[len(zr.File)-1].Name; last != "manifest.json" {
		t.Fatalf("last entry %s", last)
	}
}

func newExporterRig(t *testing.T) (*rig, *siteexport.Exporter) {
	var e *siteexport.Exporter
	r := newRig(t, func(pool *pgxpool.Pool) Exporter {
		e = siteexport.New(pool)
		e.SetTrackingMode(privacy.Identified)
		return e
	})
	return r, e
}

// Downloads and scheduled exports share the places of the exporter.
func TestScheduledExportWaitsForAPlace(t *testing.T) {
	r, e := newExporterRig(t)
	s, _ := r.svc.Create(r.ctx, 1, 11, r.input(i32(7)))
	release, err := e.Begin(r.ctx, 0)
	if err != nil {
		t.Fatal(err)
	}
	if err := r.svc.RunNow(r.ctx, 1, s.ID); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- r.svc.RunDue(r.ctx) }()
	select {
	case err := <-done:
		t.Fatalf("the scheduled export did not wait: %v", err)
	case <-time.After(300 * time.Millisecond):
	}
	release()
	if err := <-done; err != nil || len(r.s3.keysStored()) != 1 {
		t.Fatalf("error %v, objects %v", err, r.s3.keysStored())
	}
	if release, err = e.Begin(r.ctx, 10*time.Second); err != nil {
		t.Fatalf("the scheduled export kept its place: %v", err)
	}
	release()
}

// twoPartExporter has the places of the real exporter and writes more than one part.
type twoPartExporter struct{ *siteexport.Exporter }

func (twoPartExporter) Write(_ context.Context, w io.Writer, _ int32, _, _ time.Time) error {
	_, err := w.Write(make([]byte, 6<<20))
	return err
}

func newTwoPartRig(t *testing.T) (*rig, twoPartExporter) {
	var e twoPartExporter
	r := newRig(t, func(pool *pgxpool.Pool) Exporter {
		e = twoPartExporter{siteexport.New(pool)}
		return e
	})
	return r, e
}

func (r *rig) wantNoOpenUpload(t *testing.T) {
	t.Helper()
	r.s3.mu.Lock()
	defer r.s3.mu.Unlock()
	if r.s3.Parts != 1 || r.s3.Aborted != 1 || len(r.s3.uploads) != 0 || len(r.s3.objects) != 0 {
		t.Fatalf("%d parts stored, %d uploads aborted, %d open, %d objects", r.s3.Parts, r.s3.Aborted, len(r.s3.uploads), len(r.s3.objects))
	}
}

func TestStalledUploadGivesThePlaceBack(t *testing.T) {
	r, e := newTwoPartRig(t)
	r.svc.uploadStall = 2 * time.Second
	r.s3.HangPart = 2
	s, _ := r.svc.Create(r.ctx, 1, 11, r.input(i32(7)))
	r.runNow(t, s.ID)
	runs, err := r.svc.Runs(r.ctx, 1, s.ID, 10)
	if err != nil || len(runs) != 1 || runs[0].Status != "failed" || runs[0].Error != errUploadStalled.Error() {
		t.Fatalf("runs %+v, error %v", runs, err)
	}
	r.wantNoOpenUpload(t)
	release, err := e.Begin(r.ctx, 10*time.Second)
	if err != nil {
		t.Fatalf("the stalled upload kept its place: %v", err)
	}
	release()
}

// A server stop is no failure of the export: it runs again after the start.
func TestServerStopLeavesTheScheduleDue(t *testing.T) {
	for _, waiting := range []bool{true, false} {
		t.Run(fmt.Sprintf("waiting=%t", waiting), func(t *testing.T) {
			r, e := newTwoPartRig(t)
			s, _ := r.svc.Create(r.ctx, 1, 11, r.input(nil)) // two sites
			if err := r.svc.RunNow(r.ctx, 1, s.ID); err != nil {
				t.Fatal(err)
			}
			before, _ := r.svc.Get(r.ctx, 1, s.ID)
			release := func() {}
			if waiting {
				release, _ = e.Begin(r.ctx, 0)
			} else {
				r.s3.HangPart = 2
			}
			ctx, stop := context.WithCancel(r.ctx)
			defer stop()
			done := make(chan error, 1)
			go func() { done <- r.svc.RunDue(ctx) }()
			if waiting {
				for n := 0; n == 0; time.Sleep(10 * time.Millisecond) {
					if err := r.pool.QueryRow(r.ctx, `select count(*) from export_runs where status='running'`).Scan(&n); err != nil {
						t.Fatal(err)
					}
				}
			} else {
				<-r.s3.Hanging
			}
			stop()
			<-done
			release()
			after, _ := r.svc.Get(r.ctx, 1, s.ID)
			runs, err := r.svc.Runs(r.ctx, 1, s.ID, 10)
			if err != nil || len(runs) != 0 || after.LastStatus != nil || !after.NextRunAt.Equal(before.NextRunAt) || len(r.mail.sent) != 0 {
				t.Fatalf("after the stop: %+v, runs %+v, %d emails, error %v", after, runs, len(r.mail.sent), err)
			}
			if !waiting {
				r.wantNoOpenUpload(t)
			}

			// After the start, a real failure is recorded and sends its email.
			r.s3.mu.Lock()
			r.s3.HangPart, r.s3.FailPut = 0, true
			r.s3.mu.Unlock()
			if err := r.svc.RunDue(r.ctx); err != nil {
				t.Fatal(err)
			}
			after, _ = r.svc.Get(r.ctx, 1, s.ID)
			if after.LastStatus == nil || *after.LastStatus != "failed" || len(r.mail.sent) != 1 {
				t.Fatalf("after the start: %+v, %d emails", after, len(r.mail.sent))
			}
		})
	}
}

// firstSiteFails has the places of the real exporter. The export of site 7
// fails, the one of site 8 has more than one part.
type firstSiteFails struct{ twoPartExporter }

func (e firstSiteFails) Write(ctx context.Context, w io.Writer, siteID int32, from, to time.Time) error {
	if siteID == 7 {
		return errors.New("site 7 cannot be read")
	}
	return e.twoPartExporter.Write(ctx, w, siteID, from, to)
}

// A failure before a server stop is recorded and sends its email, although the
// schedule stays due and the next stop may come before it is done again.
func TestServerStopKeepsAnEarlierFailure(t *testing.T) {
	r := newRig(t, func(pool *pgxpool.Pool) Exporter { return firstSiteFails{twoPartExporter{siteexport.New(pool)}} })
	var log bytes.Buffer
	r.svc.log = slog.New(slog.NewTextHandler(&log, nil))
	s, _ := r.svc.Create(r.ctx, 1, 11, r.input(nil)) // two sites
	if err := r.svc.RunNow(r.ctx, 1, s.ID); err != nil {
		t.Fatal(err)
	}
	r.s3.HangPart = 2
	r.mail.err = errors.New("connect SMTP: refused")
	for try, want := range []struct {
		status string
		emails int
	}{{"", 0}, {"failed", 1}, {"failed", 1}} {
		log.Reset()
		ctx, stop := context.WithCancel(r.ctx)
		go func() { <-r.s3.Hanging; stop() }()
		_ = r.svc.RunDue(ctx)
		stop()
		got, err := r.svc.Get(r.ctx, 1, s.ID)
		if err != nil {
			t.Fatal(err)
		}
		status := ""
		if got.LastStatus != nil {
			status = *got.LastStatus
		}
		if status != want.status || len(r.mail.sent) != want.emails || !got.NextRunAt.Equal(r.now) || (status == "failed") != strings.Contains(got.LastError, "site 7") {
			t.Fatalf("stop %d: %+v, %d emails", try, got, len(r.mail.sent))
		}
		if n := strings.Count(log.String(), fmt.Sprintf(`interrupted by a server stop; it runs again after the start" schedule_id=%d`, s.ID)); n != 1 {
			t.Fatalf("stop %d: %d warnings in %q", try, n, log.String())
		}
		r.mail.err = nil
	}
}

func TestServerStopDoesNotLoseTheFailureEmail(t *testing.T) {
	r := newRig(t, nil)
	s, _ := r.svc.Create(r.ctx, 1, 11, r.input(i32(7)))
	if err := r.svc.RunNow(r.ctx, 1, s.ID); err != nil {
		t.Fatal(err)
	}
	r.s3.FailPut = true
	ctx, stop := context.WithCancel(r.ctx)
	r.mail.onSend = stop
	_ = r.svc.RunDue(ctx)
	got, _ := r.svc.Get(r.ctx, 1, s.ID)
	if len(r.mail.sent) != 1 || got.LastStatus == nil || *got.LastStatus != "failed" || !got.NextRunAt.Equal(r.now.Add(retryAfterFailure)) {
		t.Fatalf("%d emails, %+v", len(r.mail.sent), got)
	}
}

// The dashboard shows a schedule as overdue by its next run.
func TestNextRunOfADueSchedule(t *testing.T) {
	r := newRig(t, nil)
	s, _ := r.svc.Create(r.ctx, 1, 11, r.input(i32(7)))
	due := s.NextRunAt
	next := func(step string, err error, want time.Time) {
		t.Helper()
		got, getErr := r.svc.Get(r.ctx, 1, s.ID)
		if err != nil || getErr != nil || !got.NextRunAt.Equal(want) {
			t.Fatalf("%s: next run %s, want %s (errors %v, %v)", step, got.NextRunAt, want, err, getErr)
		}
	}
	r.now = due.Add(5 * time.Hour)
	next("run now while due", r.svc.RunNow(r.ctx, 1, s.ID), due)
	on, off := true, false
	_, err := r.svc.Update(r.ctx, 1, s.ID, Patch{Enabled: &on})
	next("saved while due", err, due)
	_, err = r.svc.Update(r.ctx, 1, s.ID, Patch{Enabled: &off})
	next("paused", err, due)
	_, err = r.svc.Update(r.ctx, 1, s.ID, Patch{Enabled: &on})
	next("resumed", err, r.now)
}

// The edit form of the dashboard sends all its fields on every save.
func TestSavingTheFormKeepsADueRun(t *testing.T) {
	r := newRig(t, nil)
	s, _ := r.svc.Create(r.ctx, 1, 11, r.input(i32(7)))
	due := s.NextRunAt
	r.now = due.Add(45 * time.Hour)
	form := struct {
		name, frequency, key, secret string
		enabled                      bool
	}{s.Name, s.Frequency, s.AccessKeyID, "", true}
	for _, step := range []struct {
		name   string
		change func()
		want   time.Time
	}{
		{"rename", func() { form.name = "Renamed" }, due},
		{"corrected credentials", func() { form.key, form.secret = "AKIB", "other-secret" }, due},
		{"pause", func() { form.enabled, form.secret = false, "" }, due},
		{"switch on again", func() { form.enabled = true }, r.now},
		{"new frequency", func() { form.frequency = Weekly }, NextRun(Weekly, r.now)},
	} {
		step.change()
		p := Patch{Name: &form.name, Frequency: &form.frequency, Incremental: &s.Incremental, Endpoint: &s.Endpoint, Region: &s.Region,
			Bucket: &s.Bucket, Prefix: &s.Prefix, AccessKeyID: &form.key, PathStyle: &s.PathStyle, Enabled: &form.enabled}
		if form.secret != "" {
			p.Secret = &form.secret
		}
		got, err := r.svc.Update(r.ctx, 1, s.ID, p)
		if err != nil || !got.NextRunAt.Equal(step.want) || got.Frequency != form.frequency || got.Enabled != form.enabled || got.Name != form.name || got.AccessKeyID != form.key {
			t.Fatalf("%s: %+v, error %v, want next run %s", step.name, got, err, step.want)
		}
	}
}

func TestFailureThatCannotBeRecordedIsMailedOnce(t *testing.T) {
	r := newRig(t, nil)
	s, _ := r.svc.Create(r.ctx, 1, 11, r.input(i32(7)))
	r.s3.FailPut = true
	if err := r.svc.RunNow(r.ctx, 1, s.ID); err != nil {
		t.Fatal(err)
	}
	exec := func(sql string) {
		t.Helper()
		if _, err := r.pool.Exec(r.ctx, sql); err != nil {
			t.Fatal(err)
		}
	}
	exec(`create function refuse() returns trigger language plpgsql as $$ begin raise exception 'disk full'; end $$;
		create trigger refuse before update on export_schedules for each row execute function refuse()`)
	for range 3 {
		if err := r.svc.RunDue(r.ctx); err != nil {
			t.Fatal(err)
		}
	}
	exec(`drop trigger refuse on export_schedules`)
	if err := r.svc.RunDue(r.ctx); err != nil {
		t.Fatal(err)
	}
	got, _ := r.svc.Get(r.ctx, 1, s.ID)
	if len(r.mail.sent) != 1 || got.LastStatus == nil || *got.LastStatus != "failed" {
		t.Fatalf("%d emails, %+v", len(r.mail.sent), got)
	}
	// The next failing streak has its own email.
	exec(`insert into day_close(site_id,day,status)
		select 7,d::date,'done' from generate_series('2026-10-01'::date,'2026-10-31','1 day') d on conflict do nothing`)
	for _, fail := range []bool{false, true} {
		r.s3.FailPut = fail
		r.now = r.now.Add(48 * time.Hour)
		r.runNow(t, s.ID)
	}
	if len(r.mail.sent) != 2 {
		t.Fatalf("%d emails after a new streak", len(r.mail.sent))
	}
}

func TestIncrementalWaitsForMissingClose(t *testing.T) {
	r := newRig(t, nil)
	r.now = time.Date(2026, 10, 10, 3, 0, 0, 0, time.UTC)
	r.exec(t, `update sites set timezone='America/Sao_Paulo',retention_class=7 where id=7;
		delete from day_close where site_id=7 and day in ('2026-10-02','2026-10-09')`)
	s, err := r.svc.Create(r.ctx, 1, 11, r.input(i32(7)))
	if err != nil {
		t.Fatal(err)
	}
	r.runNow(t, s.ID)
	r.now = r.now.AddDate(0, 0, 1)
	r.runNow(t, s.ID) // October 10 closed before October 9.
	r.exec(t, `insert into day_close(site_id,day,status) values (7,'2026-10-09','done')`)
	r.runNow(t, s.ID)
	want := []call{{7, "2026-10-01", "2026-10-08"}, {7, "2026-10-09", "2026-10-10"}}
	if !slices.Equal(r.exp.calls, want) {
		t.Fatalf("calls = %v, want %v", r.exp.calls, want)
	}
}

func TestFullExportIncludesEarlierEventOnlyImport(t *testing.T) {
	r := newRig(t, nil)
	r.exec(t, `with i as (
		insert into imports(site_id,source,status,file_name) values (7,'ga4','completed','events.csv'),(7,'ga4','running','pending.csv') returning id,status)
		insert into imported_day_dim(site_id,import_id,day,dim,value,events)
		select 7,id,case when status='completed' then date '2025-01-01' else date '2024-01-01' end,1,chr(30)||':supermetry:event:v1:Signup',3 from i`)
	in := r.input(i32(7))
	in.Incremental = false
	s, err := r.svc.Create(r.ctx, 1, 11, in)
	if err != nil {
		t.Fatal(err)
	}
	r.runNow(t, s.ID)
	if want := []call{{7, "2025-01-01", "2026-10-09"}}; !slices.Equal(r.exp.calls, want) {
		t.Fatalf("calls = %v, want %v", r.exp.calls, want)
	}
}

func TestFullExportIncludesEarlierFinalTotals(t *testing.T) {
	r := newRig(t, nil)
	r.exec(t, `insert into day_close(site_id,day,status,detail_removed_at) values (7,'2025-12-31','done',now())`)
	in := r.input(i32(7))
	in.Incremental = false
	schedule, err := r.svc.Create(r.ctx, 1, 11, in)
	if err != nil {
		t.Fatal(err)
	}
	r.runNow(t, schedule.ID)
	if want := []call{{7, "2025-12-31", "2026-10-09"}}; !slices.Equal(r.exp.calls, want) {
		t.Fatalf("calls = %v, want %v", r.exp.calls, want)
	}
}

func TestQueuedScheduleChanges(t *testing.T) {
	for name, change := range map[string]string{
		"paused":      "update export_schedules set enabled=false where site_id=8",
		"deleted":     "delete from export_schedules where site_id=8",
		"rescheduled": "update export_schedules set next_run_at='2026-10-12' where site_id=8",
		"edited":      "update export_schedules set prefix='changed/' where site_id=8",
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, nil)
			for _, id := range []int32{7, 8} {
				if _, err := r.svc.Create(r.ctx, 1, 11, r.input(&id)); err != nil {
					t.Fatal(err)
				}
			}
			r.exec(t, "update export_schedules set next_run_at='2026-10-10'::date + site_id * interval '1 hour'")
			r.exp.onWrite = func() {
				r.exp.onWrite = nil
				if _, err := r.pool.Exec(r.ctx, change); err != nil {
					t.Errorf("change schedule: %v", err)
				}
			}
			if err := r.svc.RunDue(r.ctx); err != nil {
				t.Fatal(err)
			}
			if len(r.exp.calls) != 1 || r.exp.calls[0].site != 7 {
				t.Fatalf("exports %v", r.exp.calls)
			}
			var n int
			if err := r.pool.QueryRow(r.ctx, "select count(*) from export_runs where site_id=8").Scan(&n); err != nil || n != 0 {
				t.Fatalf("queued attempts %d, %v", n, err)
			}
		})
	}
}

func TestConcurrentScheduleRuns(t *testing.T) {
	r := newRig(t, nil)
	input := r.input(i32(7))
	input.Incremental = false
	sc, err := r.svc.Create(r.ctx, 1, 11, input)
	if err != nil {
		t.Fatal(err)
	}
	other := New(r.pool, r.svc.box, r.exp, Options{AllowPrivate: true, Now: r.svc.now, S3: S3Options{TLSConfig: r.s3.tlsConfig()}})
	r.exp.onWrite = func() {
		r.exp.onWrite = nil
		if err := other.RunDue(r.ctx); err != nil {
			t.Errorf("second server: %v", err)
		}
	}
	r.runNow(t, sc.ID)
	if len(r.exp.calls) != 1 {
		t.Fatalf("exports %v", r.exp.calls)
	}
}
