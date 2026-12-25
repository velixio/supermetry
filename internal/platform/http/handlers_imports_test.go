package platformhttp

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"mime/multipart"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"supermetry/internal/db"
	"supermetry/internal/imports"
	"supermetry/internal/platform/authz"
	platformstore "supermetry/internal/platform/store"
	"supermetry/internal/privacy"
	coresites "supermetry/internal/sites"
	"supermetry/internal/testpg"
)

func TestCopyUploadEnforcesFileSizeWithoutBuffering(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name    string
		input   string
		limit   int64
		want    string
		wantErr error
	}{
		{name: "below limit", input: "1234", limit: 5, want: "1234"},
		{name: "exact limit", input: "12345", limit: 5, want: "12345"},
		{name: "over limit", input: "123456", limit: 5, want: "12345", wantErr: errImportTooLarge},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			var output bytes.Buffer
			err := copyUpload(&output, strings.NewReader(tt.input), tt.limit)
			if !errors.Is(err, tt.wantErr) {
				t.Fatalf("copyUpload error = %v, want %v", err, tt.wantErr)
			}
			if output.String() != tt.want {
				t.Fatalf("output = %q, want %q", output.String(), tt.want)
			}
		})
	}
}

type importTestAuth struct{ principal authz.Principal }

func (a importTestAuth) Authenticate(*http.Request) (authz.Principal, bool, error) {
	return a.principal, a.principal.OrgID != 0, nil
}

type importTestSites map[int32]coresites.Site

func (s importTestSites) ByPublicID(string) (coresites.Site, bool) { return coresites.Site{}, false }
func (s importTestSites) Site(id int32) (coresites.Site, bool)     { site, ok := s[id]; return site, ok }
func (s importTestSites) All() []coresites.Site                    { return nil }

type importTestStore struct {
	item  imports.Import
	err   error
	input imports.CreateInput
}

func (s *importTestStore) Create(_ context.Context, input imports.CreateInput) (imports.Import, error) {
	s.input = input
	if s.err != nil {
		return imports.Import{}, s.err
	}
	s.item = imports.Import{ID: 9, SiteID: input.SiteID, Source: input.Source, Status: imports.StatusPending, FileName: input.FileName, CreatedAt: time.Now()}
	return s.item, nil
}
func (s *importTestStore) Get(context.Context, int64) (imports.Import, error) { return s.item, nil }
func (s *importTestStore) List(context.Context, int32) ([]imports.Import, error) {
	return []imports.Import{s.item}, nil
}
func (s *importTestStore) Delete(context.Context, int64) (bool, error) { return true, nil }
func (s *importTestStore) SetFailed(context.Context, int64, error) error {
	return nil
}

type importTestQueue struct{ queued bool }

func (q *importTestQueue) Queue(job imports.Job) error {
	q.queued = true
	return os.Remove(job.Path)
}

type importTestExporter struct{}

func (importTestExporter) Begin(context.Context, time.Duration) (func(), error) {
	return func() {}, nil
}

func (importTestExporter) Write(_ context.Context, output io.Writer, _ int32, _, _ time.Time) error {
	_, err := output.Write([]byte("PK\x03\x04"))
	return err
}

type deadlineRecorder struct {
	*httptest.ResponseRecorder
	writeDeadlineCleared bool
}

func (r *deadlineRecorder) SetWriteDeadline(deadline time.Time) error {
	r.writeDeadlineCleared = deadline.IsZero()
	return nil
}

func TestImportAndExportRoutesRequireOwnerOrAdmin(t *testing.T) {
	t.Parallel()
	roles := []struct {
		name string
		role authz.Role
		want int
	}{
		{name: "owner", role: authz.RoleOwner, want: http.StatusAccepted},
		{name: "admin", role: authz.RoleAdmin, want: http.StatusAccepted},
		{name: "editor", role: authz.RoleEditor, want: http.StatusForbidden},
		{name: "viewer", role: authz.RoleViewer, want: http.StatusForbidden},
	}
	for _, tt := range roles {
		t.Run(tt.name, func(t *testing.T) {
			data := &importTestStore{}
			queue := &importTestQueue{}
			handler := New(Deps{StepUp: freshStepUp{}, TrackingMode: privacy.Identified,
				Authenticator: importTestAuth{principal: authz.Principal{UserID: 1, OrgID: 4, Role: tt.role}},
				Sites:         importTestSites{7: {ID: 7, OrgID: 4, TZ: time.UTC}}, Imports: data, ImportQueue: queue,
				Exporter: importTestExporter{},
			})
			var body bytes.Buffer
			multipartWriter := multipart.NewWriter(&body)
			if err := multipartWriter.WriteField("source", "umami"); err != nil {
				t.Fatal(err)
			}
			file, err := multipartWriter.CreateFormFile("file", "events.csv")
			if err != nil {
				t.Fatal(err)
			}
			if _, err := file.Write([]byte("created_at,session_id\n")); err != nil {
				t.Fatal(err)
			}
			if err := multipartWriter.Close(); err != nil {
				t.Fatal(err)
			}
			request := httptest.NewRequest(http.MethodPost, "/api/private/sites/7/imports", &body)
			request.Header.Set("Content-Type", multipartWriter.FormDataContentType())
			request.Header.Set("X-CSRF-Token", "token")
			request.AddCookie(&http.Cookie{Name: "supermetry_csrf", Value: "token"})
			response := httptest.NewRecorder()
			handler.ServeHTTP(response, request)
			if response.Code != tt.want {
				t.Fatalf("status = %d body=%s, want %d", response.Code, response.Body.String(), tt.want)
			}
			if tt.want == http.StatusAccepted && !queue.queued {
				t.Fatal("accepted upload was not queued")
			}
		})
	}
}

func TestDuplicateImportReturnsConflictAndReplaceIsForwarded(t *testing.T) {
	importedAt := time.Date(2026, 10, 7, 9, 0, 0, 0, time.UTC)
	data := &importTestStore{err: &imports.AlreadyImportedError{ImportID: 3, ImportedAt: importedAt}}
	handler := New(Deps{StepUp: freshStepUp{}, TrackingMode: privacy.Identified,
		Authenticator: importTestAuth{principal: authz.Principal{UserID: 1, OrgID: 4, Role: authz.RoleOwner}},
		Sites:         importTestSites{7: {ID: 7, OrgID: 4, TZ: time.UTC}}, Imports: data, ImportQueue: &importTestQueue{},
	})
	request := importUploadRequest(t, "/api/private/sites/7/imports", "same bytes")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusConflict || response.Header().Get("Content-Type") != "application/problem+json" || !strings.Contains(response.Body.String(), "this file was already imported on 2026-10-07") {
		t.Fatalf("status=%d type=%q body=%s", response.Code, response.Header().Get("Content-Type"), response.Body.String())
	}

	data.err = nil
	replace := importUploadRequest(t, "/api/private/sites/7/imports?replace=true", "same bytes")
	replaced := httptest.NewRecorder()
	handler.ServeHTTP(replaced, replace)
	wantHash := sha256.Sum256([]byte("same bytes"))
	if replaced.Code != http.StatusAccepted || !data.input.Replace || data.input.FileHash != wantHash {
		t.Fatalf("status=%d replace=%t hash=%x", replaced.Code, data.input.Replace, data.input.FileHash)
	}
}

func importUploadRequest(t *testing.T, target, contents string) *http.Request {
	t.Helper()
	var body bytes.Buffer
	w := multipart.NewWriter(&body)
	if err := w.WriteField("source", "umami"); err != nil {
		t.Fatal(err)
	}
	file, err := w.CreateFormFile("file", "events.csv")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.Write([]byte(contents)); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPost, target, &body)
	request.Header.Set("Content-Type", w.FormDataContentType())
	withCSRF(request)
	return request
}

func TestExportRouteStreamsZIP(t *testing.T) {
	handler := New(Deps{StepUp: freshStepUp{}, TrackingMode: privacy.Identified,
		Authenticator: importTestAuth{principal: authz.Principal{UserID: 1, OrgID: 4, Role: authz.RoleOwner}},
		Sites:         importTestSites{7: {ID: 7, OrgID: 4, TZ: time.UTC}},
		Exporter:      importTestExporter{},
	})
	request := httptest.NewRequest(http.MethodGet, "/api/private/sites/7/export?from=2026-10-01&to=2026-10-02", nil)
	response := &deadlineRecorder{ResponseRecorder: httptest.NewRecorder()}
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK || response.Header().Get("Content-Type") != "application/zip" || response.Body.String() != "PK\x03\x04" {
		t.Fatalf("status=%d headers=%v body=%q", response.Code, response.Header(), response.Body.String())
	}
	if !response.writeDeadlineCleared {
		t.Fatal("streaming export did not clear the server write deadline")
	}
}

func TestImportAndExportMutationsWriteAuditEntries(t *testing.T) {
	pool, _ := testpg.New(t)
	ctx := context.Background()
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `
		insert into orgs(id,name,slug) overriding system value values (4,'Org','imports-audit');
		insert into users(id,email,name,password_hash) overriding system value values (11,'audit@example.test','Owner','hash');
		insert into memberships(org_id,user_id,role) values (4,11,'owner');
		insert into sites(id,org_id,public_id,name,timezone,retention_class) overriding system value
		values (7,4,'importaudit1','Site','UTC',30)
	`); err != nil {
		t.Fatal(err)
	}
	importStore := imports.NewStore(pool)
	handler := New(Deps{StepUp: freshStepUp{}, TrackingMode: privacy.Identified,
		Authenticator: importTestAuth{principal: authz.Principal{UserID: 11, OrgID: 4, Role: authz.RoleOwner}},
		Sites:         importTestSites{7: {ID: 7, OrgID: 4, TZ: time.UTC}},
		Store:         &platformstore.Store{Pool: pool},
		Imports:       importStore,
		ImportQueue:   &importTestQueue{},
		Exporter:      importTestExporter{},
	})

	var body bytes.Buffer
	multipartWriter := multipart.NewWriter(&body)
	if err := multipartWriter.WriteField("source", "umami"); err != nil {
		t.Fatal(err)
	}
	file, err := multipartWriter.CreateFormFile("file", "events.csv")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.Write([]byte("created_at,session_id\n")); err != nil {
		t.Fatal(err)
	}
	if err := multipartWriter.Close(); err != nil {
		t.Fatal(err)
	}
	upload := httptest.NewRequest(http.MethodPost, "/api/private/sites/7/imports", &body)
	upload.Header.Set("Content-Type", multipartWriter.FormDataContentType())
	withCSRF(upload)
	uploadResponse := httptest.NewRecorder()
	handler.ServeHTTP(uploadResponse, upload)
	if uploadResponse.Code != http.StatusAccepted {
		t.Fatalf("upload status=%d body=%s", uploadResponse.Code, uploadResponse.Body.String())
	}

	items, err := importStore.List(ctx, 7)
	if err != nil || len(items) != 1 {
		t.Fatalf("imports=%v err=%v", items, err)
	}
	remove := httptest.NewRequest(http.MethodDelete, "/api/private/imports/"+fmt.Sprint(items[0].ID), nil)
	withCSRF(remove)
	removeResponse := httptest.NewRecorder()
	handler.ServeHTTP(removeResponse, remove)
	if removeResponse.Code != http.StatusNoContent {
		t.Fatalf("delete status=%d body=%s", removeResponse.Code, removeResponse.Body.String())
	}
	export := httptest.NewRequest(http.MethodGet, "/api/private/sites/7/export?from=2026-10-01&to=2026-10-02", nil)
	exportResponse := httptest.NewRecorder()
	handler.ServeHTTP(exportResponse, export)
	if exportResponse.Code != http.StatusOK {
		t.Fatalf("export status=%d", exportResponse.Code)
	}

	rows, err := pool.Query(ctx, `select action from audit_log order by id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var actions []string
	for rows.Next() {
		var action string
		if err := rows.Scan(&action); err != nil {
			t.Fatal(err)
		}
		actions = append(actions, action)
	}
	want := []string{"import.created", "import.deleted", "site.exported"}
	if !slices.Equal(actions, want) {
		t.Fatalf("audit actions=%v, want %v", actions, want)
	}
}

func withCSRF(request *http.Request) {
	request.Header.Set("X-CSRF-Token", "token")
	request.AddCookie(&http.Cookie{Name: "supermetry_csrf", Value: "token"})
}

func TestUploadErrorTexts(t *testing.T) {
	var log bytes.Buffer
	previous := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&log, nil)))
	t.Cleanup(func() { slog.SetDefault(previous) })
	connection := &net.OpError{Op: "read", Net: "tcp", Err: errors.New("reset by 192.0.2.7")}
	for _, tt := range []struct {
		err          error
		status       int
		detail, code string
		logged       string
	}{
		{uploadProblem("import file is required"), 400, "import file is required", "", ""},
		{errImportTooLarge, 413, "import file exceeds size limit", "import_too_large", ""},
		{fmt.Errorf("read multipart upload: %w", &http.MaxBytesError{Limit: 1}), 413, "import file exceeds size limit", "import_too_large", ""},
		{fmt.Errorf("create import temp file: %w", &fs.PathError{Op: "open", Path: "/srv/tmp/x", Err: errors.New("no space left")}), 500, "the request could not be completed", "internal_error", "/srv/tmp/x"},
		{fmt.Errorf("read multipart upload: %w", connection), 400, "the upload could not be read; try again", "import_upload_incomplete", "192.0.2.7"},
	} {
		log.Reset()
		response := httptest.NewRecorder()
		writeUploadError(response, tt.err)
		var got struct{ Detail, Code string }
		if err := json.Unmarshal(response.Body.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		if response.Code != tt.status || got.Detail != tt.detail || got.Code != tt.code {
			t.Errorf("%v: status=%d body=%s", tt.err, response.Code, response.Body)
		}
		if tt.logged == "" && log.Len() != 0 || !strings.Contains(log.String(), tt.logged) {
			t.Errorf("%v: log %q, want %q in it", tt.err, log.String(), tt.logged)
		}
	}
}

func TestSaveImportMultipartStreamsFileAndAcceptsSourceAfterIt(t *testing.T) {
	var body bytes.Buffer
	w := multipart.NewWriter(&body)
	file, err := w.CreateFormFile("file", "../umami.csv")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := file.Write([]byte("created_at,session_id\n")); err != nil {
		t.Fatal(err)
	}
	if err := w.WriteField("source", "umami"); err != nil {
		t.Fatal(err)
	}
	if err := w.Close(); err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest("POST", "/", &body)
	request.Header.Set("Content-Type", w.FormDataContentType())

	upload, err := saveImportMultipart(request, t.TempDir(), 1024)
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(upload.Path)
	if upload.Source != "umami" || upload.FileName != "umami.csv" || filepath.Dir(upload.Path) == "." {
		t.Fatalf("upload = %+v", upload)
	}
	contents, err := os.ReadFile(upload.Path)
	if err != nil {
		t.Fatal(err)
	}
	if string(contents) != "created_at,session_id\n" {
		t.Fatalf("contents = %q", contents)
	}
}
