package platformhttp_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/db"
	"supermetry/internal/platform/admin"
	platformauth "supermetry/internal/platform/auth"
	platformcrypto "supermetry/internal/platform/crypto"
	platformhttp "supermetry/internal/platform/http"
	"supermetry/internal/platform/mail"
	"supermetry/internal/platform/store"
	"supermetry/internal/platform/users"
	"supermetry/internal/testpg"
	"supermetry/internal/updatecheck"
	"supermetry/internal/updateclient"
	"supermetry/internal/updatehelper"
)

func TestAdminUpdateStatus(t *testing.T) {
	pool, _ := testpg.New(t)
	ctx := context.Background()
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	var userID int64
	if err := pool.QueryRow(ctx, `insert into users(email,name,password_hash,is_admin) values ('update-admin@example.test','Admin','hash',true) returning id`).Scan(&userID); err != nil {
		t.Fatal(err)
	}
	checkedAt := time.Date(2026, 10, 14, 4, 5, 6, 0, time.UTC)
	latest := "v1.3.0"
	releaseURL := "https://github.com/velixio/supermetry/releases/tag/v1.3.0"
	checker := &fakeUpdateChecker{status: updatecheck.Status{
		CurrentVersion: "1.2.0", LatestVersion: &latest, UpdateAvailable: true,
		ReleaseURL: &releaseURL, CheckedAt: &checkedAt,
	}}
	data := &store.Store{Pool: pool}
	handler := platformhttp.New(platformhttp.Deps{
		Version: "1.2.0", Authenticator: actorAuthenticator{"admin": {UserID: userID, SiteIDs: []int32{}}},
		Store: data, Admin: admin.New(data), UpdateChecker: checker,
	})
	request := httptest.NewRequest(http.MethodGet, "/api/private/admin/update", nil)
	request.Header.Set("X-Test-Actor", "admin")
	response := httptest.NewRecorder()
	handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
	}
	var got updatecheck.Status
	if err := json.Unmarshal(response.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.CurrentVersion != "1.2.0" || got.LatestVersion == nil || *got.LatestVersion != latest || !got.UpdateAvailable || got.PublishedAt != nil || got.CheckError != nil {
		t.Fatalf("response=%+v", got)
	}
	if checker.calls != 1 {
		t.Fatalf("checker calls=%d, want 1", checker.calls)
	}
	var history struct {
		History []struct {
			TargetVersion string `json:"target_version"`
		} `json:"history"`
	}
	if err := json.Unmarshal(response.Body.Bytes(), &history); err != nil {
		t.Fatal(err)
	}
	if history.History == nil || len(history.History) != 0 {
		t.Fatalf("history = %#v, want an empty list in the JSON", history.History)
	}
}

func TestAdminCheckUpdateForcesRefresh(t *testing.T) {
	pool, _ := testpg.New(t)
	ctx := context.Background()
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	var userID int64
	if err := pool.QueryRow(ctx, `insert into users(email,name,password_hash,is_admin) values ('update-check@example.test','Admin','hash',true) returning id`).Scan(&userID); err != nil {
		t.Fatal(err)
	}
	latest := "v1.3.0"
	checker := &fakeUpdateChecker{status: updatecheck.Status{CurrentVersion: "1.2.0", LatestVersion: &latest, UpdateAvailable: true}}
	data := &store.Store{Pool: pool}
	handler := platformhttp.New(platformhttp.Deps{
		Version: "1.2.0", Authenticator: actorAuthenticator{"admin": {UserID: userID, SiteIDs: []int32{}}},
		Store: data, Admin: admin.New(data), UpdateChecker: checker,
	})
	r := httptest.NewRequest(http.MethodPost, "/api/private/admin/update/check", nil)
	r.Header.Set("X-Test-Actor", "admin")
	r.Header.Set("X-CSRF-Token", "token")
	r.AddCookie(&http.Cookie{Name: "supermetry_csrf", Value: "token"})
	w := httptest.NewRecorder()
	handler.ServeHTTP(w, r)
	if w.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	var got updatecheck.Status
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || got.LatestVersion == nil || *got.LatestVersion != latest || !got.UpdateAvailable {
		t.Fatalf("response=%+v err=%v", got, err)
	}
	if checker.refreshes != 1 || checker.calls != 0 {
		t.Fatalf("refreshes=%d calls=%d, want 1 and 0", checker.refreshes, checker.calls)
	}
}

// updateRequests returns a function that asks for an update as an admin.
func updateRequests(t *testing.T, starter *fakeUpdateStarter) (*pgxpool.Pool, func(body string) *httptest.ResponseRecorder) {
	t.Helper()
	pool, _ := testpg.New(t)
	ctx := context.Background()
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	data := &store.Store{Pool: pool}
	box, err := platformcrypto.NewSecretBox([]byte("0123456789abcdef0123456789abcdef"), "supermetry/totp/v1")
	if err != nil {
		t.Fatal(err)
	}
	authService := platformauth.New(data, &mail.Fake{}, box, "https://supermetry.example")
	userID, err := users.New(data).Create(ctx, "update-apply@example.test", "Admin", "pw-123456789")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `update users set is_admin=true where id=$1`, userID); err != nil {
		t.Fatal(err)
	}
	handler := platformhttp.New(platformhttp.Deps{
		Version: "v1.2.0", Auth: authService, Store: data, Admin: admin.New(data),
		Authenticator: actorAuthenticator{"admin": {UserID: userID}},
		UpdateMode:    updatehelper.DeploymentBinary, UpdateStarter: starter,
		UpdateNonce: func() (string, error) { return "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY", nil },
	})

	return pool, func(body string) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(http.MethodPost, "/api/private/admin/update/apply", strings.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-Test-Actor", "admin")
		r.Header.Set("X-CSRF-Token", "token")
		r.AddCookie(&http.Cookie{Name: "supermetry_csrf", Value: "token"})
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r)
		return w
	}
}

func TestAdminApplyUpdateRequiresReauthenticationAndDispatches(t *testing.T) {
	starter := &fakeUpdateStarter{}
	_, request := updateRequests(t, starter)
	wrong := request(`{"target_version":"v1.3.0","idempotency_key":"update-2026-10-14","password":"wrong"}`)
	if wrong.Code != http.StatusUnauthorized || len(starter.requests) != 0 {
		t.Fatalf("wrong password status=%d requests=%d body=%s", wrong.Code, len(starter.requests), wrong.Body.String())
	}
	got := request(`{"target_version":"v1.3.0","idempotency_key":"update-2026-10-14","password":"pw-123456789"}`)
	if got.Code != http.StatusAccepted || len(starter.requests) != 1 {
		t.Fatalf("status=%d requests=%d body=%s", got.Code, len(starter.requests), got.Body.String())
	}
	if starter.requests[0].TargetVersion != "v1.3.0" || starter.requests[0].JobID == "" {
		t.Fatalf("helper request=%+v", starter.requests[0])
	}
	var job admin.UpdateJob
	if err := json.Unmarshal(got.Body.Bytes(), &job); err != nil || job.Status != "requested" {
		t.Fatalf("job=%+v err=%v", job, err)
	}
	retry := request(`{"target_version":"v1.3.0","idempotency_key":"update-2026-10-14","password":"pw-123456789"}`)
	if retry.Code != http.StatusAccepted || len(starter.requests) != 1 {
		t.Fatalf("retry status=%d requests=%d body=%s", retry.Code, len(starter.requests), retry.Body.String())
	}
}

// After an older backup was restored, the helper knows numbers that the database
// gives out again.
func TestAdminApplyUpdateAfterARestoreTakesAFreeNumber(t *testing.T) {
	starter := &fakeUpdateStarter{known: 3}
	pool, request := updateRequests(t, starter)
	var job admin.UpdateJob
	restored := request(`{"target_version":"v1.3.0","idempotency_key":"update-after-restore","password":"pw-123456789"}`)
	if err := json.Unmarshal(restored.Body.Bytes(), &job); err != nil || restored.Code != http.StatusAccepted || job.ID != 4 || job.Status != "requested" {
		t.Fatalf("status=%d job=%+v err=%v body=%s", restored.Code, job, err, restored.Body.String())
	}
	if last := starter.requests[len(starter.requests)-1]; len(starter.requests) != 4 || last.JobID != strconv.FormatInt(job.ID, 10) {
		t.Fatalf("%d requests, the last for job %s", len(starter.requests), last.JobID)
	}
	var jobs int
	if err := pool.QueryRow(t.Context(), `select count(*) from instance_update_jobs`).Scan(&jobs); err != nil || jobs != 1 {
		t.Fatalf("%d jobs, %v; want 1", jobs, err)
	}
}

type fakeUpdateStarter struct {
	requests []updatehelper.Request
	known    int64 // the highest job number from before a restore
}

func (f *fakeUpdateStarter) Start(_ context.Context, request updatehelper.Request) (updatehelper.Response, error) {
	f.requests = append(f.requests, request)
	if number, _ := strconv.ParseInt(request.JobID, 10, 64); number <= f.known {
		return updatehelper.Response{Version: updatehelper.ProtocolVersion, JobID: request.JobID, State: updatehelper.StateRecoveryRequired, ErrorCode: "job_conflict"},
			fmt.Errorf("%w: job_conflict", updateclient.ErrRejected)
	}
	return updatehelper.Response{Version: updatehelper.ProtocolVersion, JobID: request.JobID, State: updatehelper.StateRequested}, nil
}

func (f *fakeUpdateStarter) Status(_ context.Context, jobID string) (updatehelper.Response, error) {
	return updatehelper.Response{Version: updatehelper.ProtocolVersion, JobID: jobID, State: updatehelper.StateRequested}, nil
}

type fakeUpdateChecker struct {
	status    updatecheck.Status
	calls     int
	refreshes int
}

func (f *fakeUpdateChecker) Refresh(context.Context) updatecheck.Status {
	f.refreshes++
	return f.status
}

func (f *fakeUpdateChecker) Check(context.Context) updatecheck.Status {
	f.calls++
	return f.status
}
