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
				where datname=current_database() and pid<>pg_backend_pid() and state='active' and query like '%first_native%'`).Scan(&ended); err != nil || ended != 1 {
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

// A client that reads slowly without stopping must not hold the place for hours.
func TestSiteExportHasATotalTime(t *testing.T) {
	pool := siteExportPool(t)
	exporter := newSiteExporter(pool)
	log := captureLogs(t)
	defer func(d time.Duration) { exportTotal = d }(exportTotal)
	exportTotal = 2 * time.Second
	server := httptest.NewServer(New(siteExportDeps(exporter)))
	defer server.Close()
	response, err := server.Client().Get(server.URL + siteExportURL)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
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
