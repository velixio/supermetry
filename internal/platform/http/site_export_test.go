package platformhttp

import (
	"archive/zip"
	"bytes"
	"context"
	"errors"
	"io"
	stdlog "log"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/db"
	"supermetry/internal/platform/authz"
	platformstore "supermetry/internal/platform/store"
	"supermetry/internal/privacy"
	"supermetry/internal/siteexport"
	"supermetry/internal/testpg"
)

const siteExportURL = "/api/private/sites/7/export?from=2026-10-01&to=2026-10-02"

func siteExportDeps(exporter interface {
	Begin(context.Context, time.Duration) (func(), error)
	Write(context.Context, io.Writer, int32, time.Time, time.Time) error
}) Deps {
	return Deps{StepUp: freshStepUp{}, TrackingMode: privacy.Identified,
		Authenticator: importTestAuth{principal: authz.Principal{UserID: 11, OrgID: 4, Role: authz.RoleOwner}},
		Sites:         importTestSites{7: {ID: 7, OrgID: 4, TZ: time.UTC}},
		Exporter:      exporter,
	}
}

// siteExportPool has a site whose export is too large for the buffers between
// the server and a client that reads slowly.
func siteExportPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	pool, _ := testpg.New(t)
	ctx := context.Background()
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `
		insert into orgs(id,name,slug) overriding system value values (4,'Org','site-export');
		insert into users(id,email,name,password_hash) overriding system value values (11,'export@example.test','Owner','hash');
		insert into memberships(org_id,user_id,role) values (4,11,'owner');
		insert into sites(id,org_id,public_id,name,timezone,retention_class) overriding system value
		values (7,4,'siteexport07','Site','UTC',30);
		insert into imports(id,site_id,source,status,file_name,created_by) overriding system value
		values (1,7,'plausible','completed','plausible.zip',11);
		insert into imported_day_dim(site_id,import_id,day,dim,value,visitors)
		select 7,1,'2026-10-01',1,'/'||md5(n::text)||md5((-n)::text)||md5(n::text||'a')||md5(n::text||'b'),1 from generate_series(1,150000) n`); err != nil {
		t.Fatal(err)
	}
	return pool
}

func newSiteExporter(pool *pgxpool.Pool) *siteexport.Exporter {
	exporter := siteexport.New(pool)
	exporter.SetTrackingMode(privacy.Identified)
	return exporter
}

func wantFreePlace(t *testing.T, exporter *siteexport.Exporter, pool *pgxpool.Pool) {
	t.Helper()
	release, err := exporter.Begin(context.Background(), 10*time.Second)
	if err != nil {
		t.Fatalf("the export kept its place: %v", err)
	}
	release()
	// The pool drops a broken connection in the background.
	for end := time.Now().Add(10 * time.Second); pool.Stat().AcquiredConns() != 0; time.Sleep(10 * time.Millisecond) {
		if time.Now().After(end) {
			t.Fatalf("%d connections are still in use", pool.Stat().AcquiredConns())
		}
	}
}

func TestIncompleteSiteExportBreaksOff(t *testing.T) {
	pool := siteExportPool(t)
	exporter := newSiteExporter(pool)
	log := captureLogs(t)
	for _, tt := range []struct{ http2, leave bool }{{false, false}, {true, false}, {false, true}, {true, true}} {
		log.Reset()
		server := httptest.NewUnstartedServer(New(siteExportDeps(exporter)))
		serverLog := &bytes.Buffer{}
		server.Config.ErrorLog = stdlog.New(serverLog, "", 0)
		server.EnableHTTP2 = tt.http2
		server.StartTLS()
		response, err := server.Client().Get(server.URL + siteExportURL)
		if err != nil {
			t.Fatal(err)
		}
		body := make([]byte, 64<<10)
		if _, err := io.ReadFull(response.Body, body); err != nil {
			t.Fatal(err)
		}
		if tt.leave {
			response.Body.Close()
		} else {
			var ended int
			if err := pool.QueryRow(context.Background(), `select count(pg_terminate_backend(pid)) from pg_stat_activity
				where datname=current_database() and pid<>pg_backend_pid() and state='active' and query like '%covered_import_days%'`).Scan(&ended); err != nil || ended != 1 {
				t.Fatalf("ended %d connections, error %v", ended, err)
			}
			rest, err := io.ReadAll(response.Body)
			response.Body.Close()
			body = append(body, rest...)
			if response.StatusCode != http.StatusOK || (response.ProtoMajor == 2) != tt.http2 || err == nil {
				t.Errorf("HTTP/%d: status=%d read error=%v, want an error", response.ProtoMajor, response.StatusCode, err)
			}
			if _, err := zip.NewReader(bytes.NewReader(body), int64(len(body))); err == nil {
				t.Errorf("HTTP/%d: the incomplete export opens as a ZIP", response.ProtoMajor)
			}
		}
		wantFreePlace(t, exporter, pool)
		server.Close()
		if lines := strings.Count(log.String(), "\n"); (tt.leave && lines != 0) || (!tt.leave && (lines != 1 || !strings.Contains(log.String(), "site export stopped early"))) || serverLog.Len() != 0 {
			t.Errorf("%+v: log=%q server log=%q", tt, log, serverLog)
		}
	}
}

// failingExporter fails before the first byte.
type failingExporter struct{ begin, write error }

func (e failingExporter) Begin(context.Context, time.Duration) (func(), error) {
	return func() {}, e.begin
}

func (e failingExporter) Write(context.Context, io.Writer, int32, time.Time, time.Time) error {
	return e.write
}

func TestSiteExportWithoutAFirstByteHasAnErrorStatus(t *testing.T) {
	pool, _ := testpg.New(t)
	ctx := context.Background()
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `
		insert into orgs(id,name,slug) overriding system value values (4,'Org','site-export');
		insert into users(id,email,name,password_hash) overriding system value values (11,'export@example.test','Owner','hash')`); err != nil {
		t.Fatal(err)
	}
	log := captureLogs(t)
	audits := 0
	for _, tt := range []struct {
		exporter             failingExporter
		status, audits, logs int
		detail               string
	}{
		{failingExporter{begin: siteexport.ErrBusy}, http.StatusServiceUnavailable, 0, 0, "other exports are running"},
		{failingExporter{write: errors.New("connection reset")}, http.StatusInternalServerError, 1, 1, "could not be completed"},
	} {
		log.Reset()
		deps := siteExportDeps(tt.exporter)
		deps.Store = &platformstore.Store{Pool: pool}
		response := httptest.NewRecorder()
		New(deps).ServeHTTP(response, httptest.NewRequest(http.MethodGet, siteExportURL, nil))
		if response.Code != tt.status || response.Header().Get("Content-Type") != "application/problem+json" || response.Header().Get("Content-Disposition") != "" || !strings.Contains(response.Body.String(), tt.detail) {
			t.Errorf("status=%d headers=%v body=%s", response.Code, response.Header(), response.Body)
		}
		before := audits
		if err := pool.QueryRow(ctx, `select count(*) from audit_log where action='site.exported'`).Scan(&audits); err != nil {
			t.Fatal(err)
		}
		if audits-before != tt.audits || strings.Count(log.String(), "\n") != tt.logs {
			t.Errorf("%d new audit entries, want %d; log %q", audits-before, tt.audits, log)
		}
	}
}

type writeDeadlines struct {
	*httptest.ResponseRecorder
	deadlines []time.Time
}

func (w *writeDeadlines) SetWriteDeadline(deadline time.Time) error {
	w.deadlines = append(w.deadlines, deadline)
	return nil
}

// A client that stops reading must not hold the place for ever.
func TestSiteExportLimitsEachWrite(t *testing.T) {
	response := &writeDeadlines{ResponseRecorder: httptest.NewRecorder()}
	New(siteExportDeps(importTestExporter{})).ServeHTTP(response, httptest.NewRequest(http.MethodGet, siteExportURL, nil))
	if d := response.deadlines; len(d) != 3 || !d[0].IsZero() || time.Until(d[1]) > exportStall || time.Until(d[1]) < exportStall-time.Minute || !d[2].IsZero() {
		t.Fatalf("write deadlines %v", d)
	}
}

// endlessExporter is a real export between a first byte at once and a rest that
// goes on far beyond the total time of the test. So that time always ends a
// download that has begun and is not complete, however slow the machine or large
// the buffers of the connection.
type endlessExporter struct{ *siteexport.Exporter }

func (e endlessExporter) Write(ctx context.Context, w io.Writer, site int32, from, to time.Time) error {
	if _, err := w.Write([]byte{0}); err != nil {
		return err
	}
	err := e.Exporter.Write(ctx, w, site, from, to)
	rest := make([]byte, 64<<10)
	for end := time.Now().Add(20 * time.Second); err == nil && time.Now().Before(end); {
		_, err = w.Write(rest)
	}
	return err
}

// A client that reads slowly without stopping must not hold the place for hours.
func TestSiteExportHasATotalTime(t *testing.T) {
	pool := siteExportPool(t)
	exporter := newSiteExporter(pool)
	log := captureLogs(t)
	defer func(d time.Duration) { exportTotal = d }(exportTotal)
	exportTotal = 2 * time.Second
	server := httptest.NewServer(New(siteExportDeps(endlessExporter{exporter})))
	defer server.Close()
	response, err := server.Client().Get(server.URL + siteExportURL)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		t.Fatalf("status %d", response.StatusCode)
	}
	start := time.Now()
	for err == nil && time.Since(start) < 20*time.Second {
		_, err = io.CopyN(io.Discard, response.Body, 4<<10)
		time.Sleep(20 * time.Millisecond)
		if time.Since(start) > 3*time.Second { // the rest is what the buffers still hold
			_, err = io.Copy(io.Discard, response.Body)
			break
		}
	}
	if err == nil || errors.Is(err, io.EOF) {
		t.Fatalf("read error %v, want a broken connection", err)
	}
	wantFreePlace(t, exporter, pool)
	if strings.Count(log.String(), "\n") != 1 || !strings.Contains(log.String(), errExportTotal.Error()) {
		t.Errorf("log %q", log)
	}
}

// blockingExporter waits in Begin or in Write until it may go on.
type blockingExporter struct {
	inBegin     bool
	entered, on chan struct{}
}

func (e blockingExporter) wait(ctx context.Context) error {
	e.entered <- struct{}{}
	select {
	case <-e.on:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (e blockingExporter) Begin(ctx context.Context, _ time.Duration) (func(), error) {
	if e.inBegin {
		return func() {}, e.wait(ctx)
	}
	return func() {}, nil
}

func (e blockingExporter) Write(ctx context.Context, w io.Writer, _ int32, _, _ time.Time) error {
	if !e.inBegin {
		if err := e.wait(ctx); err != nil {
			return err
		}
	}
	_, err := io.WriteString(w, "zip")
	return err
}

// orgFromHeader signs in an owner of the organization the test names.
type orgFromHeader struct{}

func (orgFromHeader) Authenticate(r *http.Request) (authz.Principal, bool, error) {
	org, err := strconv.ParseInt(r.Header.Get("Test-Org"), 10, 64)
	return authz.Principal{UserID: 11, OrgID: org, Role: authz.RoleOwner}, err == nil, err
}

func TestOneExportDownloadPerOrganization(t *testing.T) {
	for _, inBegin := range []bool{true, false} {
		exporter := blockingExporter{inBegin: inBegin, entered: make(chan struct{}, 9), on: make(chan struct{})}
		deps := siteExportDeps(exporter)
		deps.Authenticator = orgFromHeader{}
		deps.Sites = importTestSites{7: {ID: 7, OrgID: 4, TZ: time.UTC}, 8: {ID: 8, OrgID: 4, TZ: time.UTC}, 9: {ID: 9, OrgID: 5, TZ: time.UTC}}
		handler := New(deps)
		start := func(ctx context.Context, site, org string) <-chan *httptest.ResponseRecorder {
			done := make(chan *httptest.ResponseRecorder, 1)
			request := httptest.NewRequest(http.MethodGet, strings.Replace(siteExportURL, "/7/", "/"+site+"/", 1), nil).WithContext(ctx)
			request.Header.Set("Test-Org", org)
			go func() {
				response := httptest.NewRecorder()
				handler.ServeHTTP(response, request)
				done <- response
			}()
			return done
		}
		ctx, leave := context.WithCancel(context.Background())
		first := start(ctx, "7", "4")
		<-exporter.entered
		select {
		case second := <-start(context.Background(), "8", "4"):
			if second.Code != http.StatusTooManyRequests || !strings.Contains(second.Body.String(), "another export download of this organization") {
				t.Fatalf("second download: %d %s", second.Code, second.Body)
			}
		case <-time.After(10 * time.Second):
			t.Fatal("the second download of the organization waits")
		}
		other := start(context.Background(), "9", "5")
		<-exporter.entered
		leave()
		<-first
		again := start(context.Background(), "8", "4")
		<-exporter.entered
		close(exporter.on)
		for _, response := range []*httptest.ResponseRecorder{<-other, <-again} {
			if response.Code != http.StatusOK || response.Body.String() != "zip" {
				t.Fatalf("download: %d %s", response.Code, response.Body)
			}
		}
	}
}
