package platformhttp_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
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

// updateRequests returns a function that asks for an update as an admin, or with an
// empty body for the status.
func updateRequests(t *testing.T, starter platformhttp.UpdateStarter) (*pgxpool.Pool, func(body string) *httptest.ResponseRecorder) {
	t.Helper()
	pool, request := updateRequestsWithContext(t, starter)
	return pool, func(body string) *httptest.ResponseRecorder { return request(context.Background(), body) }
}

func updateRequestsWithContext(t *testing.T, starter platformhttp.UpdateStarter) (*pgxpool.Pool, func(ctx context.Context, body string) *httptest.ResponseRecorder) {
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
		UpdateMode:    updatehelper.DeploymentBinary, UpdateStarter: starter, UpdateChecker: &fakeUpdateChecker{},
		UpdateNonce: func() (string, error) { return "MDEyMzQ1Njc4OWFiY2RlZjAxMjM0NTY3ODlhYmNkZWY", nil },
	})

	return pool, func(ctx context.Context, body string) *httptest.ResponseRecorder {
		t.Helper()
		r := httptest.NewRequest(http.MethodPost, "/api/private/admin/update/apply", strings.NewReader(body))
		if body == "" {
			r = httptest.NewRequest(http.MethodGet, "/api/private/admin/update", nil)
		}
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("X-Test-Actor", "admin")
		r.Header.Set("X-CSRF-Token", "token")
		r.AddCookie(&http.Cookie{Name: "supermetry_csrf", Value: "token"})
		w := httptest.NewRecorder()
		handler.ServeHTTP(w, r.WithContext(ctx))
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

// fakeHelper knows jobs like the real helper, and can hold a start.
type fakeHelper struct {
	mu      sync.Mutex
	jobs    map[string]updatehelper.State
	started []string
	arrived chan string   // gets each number that a start asks for
	proceed chan struct{} // lets one start go on
}

func (f *fakeHelper) Start(_ context.Context, request updatehelper.Request) (updatehelper.Response, error) {
	f.arrived <- request.JobID
	<-f.proceed
	f.mu.Lock()
	defer f.mu.Unlock()
	if state, known := f.jobs[request.JobID]; known {
		return updatehelper.Response{JobID: request.JobID, State: state, ErrorCode: "job_conflict"}, fmt.Errorf("%w: job_conflict", updateclient.ErrRejected)
	}
	f.jobs[request.JobID] = updatehelper.StateDownload
	f.started = append(f.started, request.JobID)
	return updatehelper.Response{JobID: request.JobID, State: updatehelper.StateRequested}, nil
}

func (f *fakeHelper) Status(_ context.Context, jobID string) (updatehelper.Response, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if state, known := f.jobs[jobID]; known {
		return updatehelper.Response{JobID: jobID, State: state}, nil
	}
	return updatehelper.Response{JobID: jobID, State: updatehelper.StateFailed, ErrorCode: "job_not_found"}, nil
}

const updateBody = `{"target_version":"v1.3.0","idempotency_key":"update-2026-12-23","password":"pw-123456789"}`

func TestTwoEqualUpdateRequestsStartOneUpdate(t *testing.T) {
	helper := &fakeHelper{jobs: map[string]updatehelper.State{}, arrived: make(chan string, 10), proceed: make(chan struct{}, 10)}
	pool, request := updateRequests(t, helper)
	answers := make(chan *httptest.ResponseRecorder, 2)
	for range 2 {
		go func() { answers <- request(updateBody) }()
	}
	<-helper.arrived
	select { // the second must not get here, too
	case <-helper.arrived:
	case <-time.After(500 * time.Millisecond):
	}
	for range 10 {
		helper.proceed <- struct{}{}
	}
	for range 2 {
		if answer := <-answers; answer.Code != http.StatusAccepted {
			t.Errorf("status=%d body=%s", answer.Code, answer.Body.String())
		}
	}
	var id int64
	if err := pool.QueryRow(t.Context(), `select id from instance_update_jobs`).Scan(&id); err != nil || id != 1 || !slices.Equal(helper.started, []string{"1"}) {
		t.Fatalf("job %d in the database, started %v, err=%v", id, helper.started, err)
	}
}

// The number of an update that is being started can belong to an old one.
func TestStatusDuringAStartDoesNotTakeAnOldResult(t *testing.T) {
	helper := &fakeHelper{jobs: map[string]updatehelper.State{"1": updatehelper.StateComplete, "2": updatehelper.StateComplete}, arrived: make(chan string, 10), proceed: make(chan struct{}, 10)}
	pool, request := updateRequests(t, helper)
	answer := make(chan *httptest.ResponseRecorder, 1)
	go func() { answer <- request(updateBody) }()
	for number := 1; number <= 3; number++ {
		if got := <-helper.arrived; got != strconv.Itoa(number) {
			t.Fatalf("start of job %s, want %d", got, number)
		}
		// The start hangs. The page answers all the same.
		asked := time.Now()
		var status struct{ Job admin.UpdateJob }
		if got := request(""); got.Code != http.StatusOK || json.Unmarshal(got.Body.Bytes(), &status) != nil || status.Job.Status != "requested" || time.Since(asked) > 3*time.Second {
			t.Fatalf("status=%d body=%s after %s", got.Code, got.Body.String(), time.Since(asked))
		}
		helper.proceed <- struct{}{}
	}
	var job admin.UpdateJob
	if got := <-answer; got.Code != http.StatusAccepted || json.Unmarshal(got.Body.Bytes(), &job) != nil || job.ID != 3 {
		t.Fatalf("status=%d body=%s", got.Code, got.Body.String())
	}
	var previous int64
	if err := pool.QueryRow(t.Context(), `select (metadata->>'previous_job_id')::bigint from audit_log where action='instance.update.renumbered' and target_id='3'`).Scan(&previous); err != nil || previous != 1 {
		t.Fatalf("audit entry: previous number %d, err=%v", previous, err)
	}
}

// A client that leaves during the start must not leave the job with the number of
// an old one.
func TestAStartGoesOnWhenTheClientLeaves(t *testing.T) {
	helper := &fakeHelper{jobs: map[string]updatehelper.State{"1": updatehelper.StateComplete}, arrived: make(chan string, 10), proceed: make(chan struct{}, 10)}
	pool, request := updateRequestsWithContext(t, helper)
	ctx, leave := context.WithCancel(t.Context())
	done := make(chan struct{})
	go func() { defer close(done); request(ctx, updateBody) }()
	<-helper.arrived
	leave()
	helper.proceed <- struct{}{}
	helper.proceed <- struct{}{}
	<-done
	var id int64
	var audits int
	if err := pool.QueryRow(t.Context(), `select id,(select count(*) from audit_log where action='instance.update.renumbered') from instance_update_jobs`).Scan(&id, &audits); err != nil || id != 2 || audits != 1 || !slices.Equal(helper.started, []string{"2"}) {
		t.Fatalf("job %d with %d audit entries, started %v, err=%v", id, audits, helper.started, err)
	}
}

func TestAWaitingStartEndsWithItsClient(t *testing.T) {
	helper := &fakeHelper{jobs: map[string]updatehelper.State{}, arrived: make(chan string, 10), proceed: make(chan struct{}, 10)}
	_, request := updateRequestsWithContext(t, helper)
	first := make(chan struct{})
	go func() { defer close(first); request(t.Context(), updateBody) }()
	<-helper.arrived
	ctx, leave := context.WithTimeout(t.Context(), time.Second)
	defer leave()
	second := make(chan struct{})
	go func() { defer close(second); request(ctx, updateBody) }()
	select {
	case <-second:
	case <-time.After(10 * time.Second):
		t.Error("the second request still waits after its client has left")
	}
	helper.proceed <- struct{}{}
	<-first
	<-second
	if !slices.Equal(helper.started, []string{"1"}) {
		t.Errorf("started %v", helper.started)
	}
}

// lostAnswers is a helper whose first answer does not arrive.
type lostAnswers struct{ *fakeUpdateStarter }

func (l *lostAnswers) Start(ctx context.Context, request updatehelper.Request) (updatehelper.Response, error) {
	answer, err := l.fakeUpdateStarter.Start(ctx, request)
	if len(l.requests) == 1 {
		return updatehelper.Response{}, errors.New("read updater response: i/o timeout")
	}
	return answer, err
}

func TestALostAnswerIsAskedForAgain(t *testing.T) {
	for name, test := range map[string]struct{ known, want int64 }{
		"the update has started":   {0, 1},
		"the number is an old one": {1, 2},
	} {
		t.Run(name, func(t *testing.T) {
			helper := &lostAnswers{fakeUpdateStarter: &fakeUpdateStarter{known: test.known}}
			_, request := updateRequests(t, helper)
			var job admin.UpdateJob
			if got := request(updateBody); got.Code != http.StatusAccepted || json.Unmarshal(got.Body.Bytes(), &job) != nil || job.ID != test.want {
				t.Fatalf("status=%d body=%s, want job %d", got.Code, got.Body.String(), test.want)
			}
			if a, b := helper.requests[0], helper.requests[1]; a != b {
				t.Errorf("asked again with %+v after %+v", b, a)
			}
		})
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
