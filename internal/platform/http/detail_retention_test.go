package platformhttp_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	platformauth "supermetry/internal/platform/auth"
	"supermetry/internal/platform/authz"
	"supermetry/internal/platform/sitesvc"
)

type detailAnswer struct {
	Code            string     `json:"code"`
	DetailRetention string     `json:"detail_retention"`
	StartsAt        *time.Time `json:"detail_removal_starts_at"`
	AvailableFrom   *string    `json:"detail_available_from"`
	RetentionDays   int        `json:"retention_days"`
}

func answerOf(t *testing.T, response *httptest.ResponseRecorder, status int) detailAnswer {
	t.Helper()
	var answer detailAnswer
	if err := json.Unmarshal(response.Body.Bytes(), &answer); err != nil || response.Code != status {
		t.Fatalf("status %d, want %d: %s", response.Code, status, response.Body)
	}
	return answer
}

func (e *stepUpEnv) text(t *testing.T, sql string, args ...any) (value string) {
	t.Helper()
	if err := e.f.data.Pool.QueryRow(context.Background(), `select coalesce((`+sql+`)::text,'')`, args...).Scan(&value); err != nil {
		t.Fatal(err)
	}
	return value
}

// An existing project goes from all details to totals, to a shorter period, and back.
func TestDetailRetentionOfAnExistingProject(t *testing.T) {
	e := newStepUpEnv(t)
	id := e.f.createSite(t, "Old")
	path := "/api/private/sites/" + itoa32(id)
	if _, err := e.f.data.Pool.Exec(context.Background(), `update sites set detail_retention='keep', retention_class=90 where id=$1`, id); err != nil {
		t.Fatal(err)
	}
	stored := func() string {
		return e.text(t, `select concat_ws(' ',detail_retention,retention_class,detail_removal_since is not null) from sites where id=$1`, id)
	}
	refused := func(body, code string, status int, want string) {
		t.Helper()
		if got := answerOf(t, e.do(http.MethodPatch, path, body), status); got.Code != code {
			t.Errorf("%s: code %q, want %q", body, got.Code, code)
		}
		if got := stored(); got != want {
			t.Errorf("%s changed the project to %s, want %s", body, got, want)
		}
	}
	audits := func(want string) {
		t.Helper()
		if got := e.text(t, `select count(*) from audit_log where action='site.detail_retention_changed' and target_id=$1 and org_id=$2 and actor_user_id=$3`, id, e.f.orgID, e.f.ownerID); got != want {
			t.Errorf("%s audit entries, want %s", got, want)
		}
	}
	const confirm = "detail_removal_confirmation_required"
	refused(`{"detail_retention":"totals"}`, confirm, http.StatusConflict, "keep 90 f")
	// The change above was not through this server, as from another one. Whoever is asked reads it now.
	if got := answerOf(t, e.do(http.MethodGet, path, ""), http.StatusOK); got.DetailRetention != "keep" || got.RetentionDays != 90 {
		t.Errorf("after the refusal the server answers with an old state: %+v", got)
	}
	refused(`{"detail_retention":"totals","confirm_detail_removal":false}`, confirm, http.StatusConflict, "keep 90 f")
	refused(`{"detail_retention":"nothing","confirm_detail_removal":true}`, "", http.StatusBadRequest, "keep 90 f")
	refused(`{"detail_retention":"","confirm_detail_removal":true}`, "", http.StatusBadRequest, "keep 90 f")
	// Another period than the person saw, or none: somebody has changed it, so the person has to look again.
	for _, seen := range []string{"", `,"seen_retention_days":null`, `,"seen_retention_days":365`, `,"seen_retention_days":0`} {
		refused(`{"detail_retention":"totals","confirm_detail_removal":true`+seen+`}`, confirm, http.StatusConflict, "keep 90 f")
	}
	refused(`{"name":"New name","confirm_detail_removal":true,"seen_retention_days":30}`, confirm, http.StatusConflict, "keep 90 f")
	e.clock.now = e.clock.now.Add(platformauth.StepUpWindow + time.Second)
	refused(`{"name":"New name","detail_retention":"totals","confirm_detail_removal":true,"seen_retention_days":90}`, "reauth_required", http.StatusForbidden, "keep 90 f")
	if got := e.text(t, `select name from sites where id=$1`, id); got != "Old" {
		t.Errorf("a refused change has set the name to %q", got)
	}
	// What the project already has needs nothing, and a shorter period without totals neither.
	if got := answerOf(t, e.do(http.MethodPatch, path, `{"detail_retention":"keep","retention_days":30}`), http.StatusOK); got.DetailRetention != "keep" || got.StartsAt != nil || got.RetentionDays != 30 {
		t.Errorf("unchanged: %+v", got)
	}
	audits("0")

	reauth := func() {
		t.Helper()
		if got := e.do(http.MethodPost, "/api/private/auth/reauth", `{"password":"pw-123456789"}`); got.Code != http.StatusOK {
			t.Fatal(got.Body)
		}
	}
	reauth()
	soon := func(got detailAnswer) {
		t.Helper()
		if got.DetailRetention != "totals" || got.StartsAt == nil || time.Until(*got.StartsAt) < 167*time.Hour || time.Until(*got.StartsAt) > 169*time.Hour {
			t.Errorf("answer %+v, want totals from in 7 days on", got)
		}
	}
	soon(answerOf(t, e.do(http.MethodPatch, path, `{"detail_retention":"totals","confirm_detail_removal":true,"seen_retention_days":30}`), http.StatusOK))
	soon(answerOf(t, e.do(http.MethodGet, path, ""), http.StatusOK))
	audits("1")
	if got := e.text(t, `select metadata->>'from'||' '||(metadata->>'to')||' '||(metadata->>'retention_days')||' '||((metadata->>'starts_at')::timestamptz>now()) from audit_log where action='site.detail_retention_changed'`); got != "keep totals 30 true" {
		t.Errorf("audit entry: %s", got)
	}

	ago := func() {
		t.Helper()
		if _, err := e.f.data.Pool.Exec(context.Background(), `update sites set detail_removal_since=now()-interval '20 days' where id=$1`, id); err != nil {
			t.Fatal(err)
		}
	}
	since := func() string {
		return e.text(t, `select round(extract(epoch from now()-detail_removal_since)/86400) from sites where id=$1`, id)
	}
	ago()
	refused(`{"retention_days":7}`, confirm, http.StatusConflict, "totals 30 t")
	// The same values, another name and a longer period change nothing about the removal.
	for _, body := range []string{`{"detail_retention":"totals","retention_days":30}`, `{"name":"Old"}`, `{"retention_days":365}`, `{"retention_days":0}`} {
		answerOf(t, e.do(http.MethodPatch, path, body), http.StatusOK)
		if got := since(); got != "20" {
			t.Errorf("%s: waits since %s days ago, want 20", body, got)
		}
	}
	if got := answerOf(t, e.do(http.MethodGet, path, ""), http.StatusOK); got.StartsAt != nil {
		t.Errorf("a project that keeps everything for ever has a start: %v", got.StartsAt)
	}
	// From for ever to a year is shorter.
	refused(`{"retention_days":365}`, confirm, http.StatusConflict, "totals 0 t")
	refused(`{"retention_days":365,"confirm_detail_removal":true}`, confirm, http.StatusConflict, "totals 0 t")
	refused(`{"retention_days":7,"confirm_detail_removal":true,"seen_retention_days":30}`, confirm, http.StatusConflict, "totals 0 t")
	soon(answerOf(t, e.do(http.MethodPatch, path, `{"retention_days":365,"confirm_detail_removal":true,"seen_retention_days":0}`), http.StatusOK))
	audits("2")
	ago()
	soon(answerOf(t, e.do(http.MethodPatch, path, `{"retention_days":7,"confirm_detail_removal":true,"seen_retention_days":365}`), http.StatusOK))
	audits("3")

	// Back needs no confirmation, but a recent sign-in.
	e.clock.now = e.clock.now.Add(platformauth.StepUpWindow + time.Second)
	refused(`{"detail_retention":"keep"}`, "reauth_required", http.StatusForbidden, "totals 7 t")
	reauth()
	if got := answerOf(t, e.do(http.MethodPatch, path, `{"detail_retention":"keep"}`), http.StatusOK); got.DetailRetention != "keep" || got.StartsAt != nil {
		t.Errorf("back: %+v", got)
	}
	audits("4")
	// And again waits again.
	ago()
	soon(answerOf(t, e.do(http.MethodPatch, path, `{"detail_retention":"totals","confirm_detail_removal":true,"seen_retention_days":7}`), http.StatusOK))
	audits("5")
}

func TestDetailRetentionNeedsAnOwnerOrAdmin(t *testing.T) {
	e := newStepUpEnv(t)
	id := e.f.createSite(t, "Project") // new, so with totals
	ctx := context.Background()
	owner := authz.Principal{UserID: e.f.ownerID, OrgID: e.f.orgID, Role: authz.RoleOwner}
	secret, _, err := e.keys.Create(ctx, owner, "automation", []string{"sites:write", "stats:read"}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	call := func(method, body string) *httptest.ResponseRecorder {
		request := httptest.NewRequest(method, "/api/public/v1/sites/"+itoa32(id), strings.NewReader(body))
		request.Header.Set("Authorization", "Bearer "+secret)
		response := httptest.NewRecorder()
		e.handler.ServeHTTP(response, request)
		return response
	}
	if got := answerOf(t, call(http.MethodGet, ""), http.StatusOK); got.DetailRetention != "totals" {
		t.Errorf("a key reads %+v", got)
	}
	for _, body := range []string{`{"detail_retention":"keep"}`, `{"retention_days":7,"confirm_detail_removal":true}`} {
		if got := answerOf(t, call(http.MethodPatch, body), http.StatusForbidden); got.Code != "detail_retention_owner_only" {
			t.Errorf("a key with %s: %+v", body, got)
		}
	}
	answerOf(t, call(http.MethodPatch, `{"name":"By key","detail_retention":"totals","retention_days":90}`), http.StatusOK)

	keep, totals, days := "keep", "totals", 7
	editor := authz.Principal{UserID: e.f.viewerID, OrgID: e.f.orgID, Role: authz.RoleEditor}
	former := authz.Principal{UserID: e.f.viewerID, OrgID: e.f.orgID, Role: authz.RoleAdmin} // the database says viewer
	for name, principal := range map[string]authz.Principal{"an editor": editor, "a former admin": former} {
		for _, patch := range []sitesvc.SitePatch{{DetailRetention: &keep}, {RetentionDays: &days}} {
			patch.Confirmed.Removal, patch.RecentSignIn = true, true
			if _, err := e.f.sites.Update(ctx, principal, id, patch); !errors.Is(err, sitesvc.ErrDetailRetentionRole) {
				t.Errorf("%s may change it: %v", name, err)
			}
		}
	}
	if _, err := e.f.sites.Update(ctx, editor, id, sitesvc.SitePatch{DetailRetention: &totals}); err != nil {
		t.Errorf("an editor cannot send what is there: %v", err)
	}
}

// An administrator who is signed in as the owner can only go back to all details.
func TestDetailRetentionWhileImpersonating(t *testing.T) {
	e := newStepUpEnv(t)
	id := e.f.createSite(t, "Project")
	path := "/api/private/sites/" + itoa32(id)
	set := func(sql string, args ...any) {
		t.Helper()
		if _, err := e.f.data.Pool.Exec(context.Background(), sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	set(`update users set is_admin=true where id=$1`, e.f.viewerID)
	set(`update user_sessions set impersonated_by=$1, auth_method='impersonation', hard_expires_at=now()+interval '1 hour' where user_id=$2`, e.f.viewerID, e.f.ownerID)
	refused := func(before, body string) {
		t.Helper()
		set(`update sites set detail_retention=$1, retention_class=90 where id=$2`, before, id)
		if got := answerOf(t, e.do(http.MethodPatch, path, body), http.StatusForbidden); got.Code != "not_while_impersonating" {
			t.Errorf("%s: code %q", body, got.Code)
		}
		if got := e.text(t, `select detail_retention||retention_class from sites where id=$1`, id); got != before+"90" {
			t.Errorf("%s changed the project to %s", body, got)
		}
	}
	refused("keep", `{"detail_retention":"totals","confirm_detail_removal":true}`)
	refused("keep", `{"detail_retention":"totals"}`)
	refused("totals", `{"retention_days":30,"confirm_detail_removal":true}`)
	answerOf(t, e.do(http.MethodPatch, path, `{"name":"Another","detail_retention":"totals","retention_days":365}`), http.StatusOK)
	if got := answerOf(t, e.do(http.MethodPatch, path, `{"detail_retention":"keep"}`), http.StatusOK); got.DetailRetention != "keep" {
		t.Errorf("back: %+v", got)
	}
	if got := e.text(t, `select metadata->>'impersonated_by' from audit_log where action='site.detail_retention_changed'`); got != itoa64(e.f.viewerID) {
		t.Errorf("the audit entry names %q", got)
	}
}

func TestDetailRetentionOfNewProjects(t *testing.T) {
	e := newStepUpEnv(t)
	for body, want := range map[string]string{
		`{"name":"A","timezone":"UTC","hosts":["a.example.test"],"retention_days":30}`:                          "totals",
		`{"name":"B","timezone":"UTC","kind":"app","retention_days":30}`:                                        "totals",
		`{"name":"C","timezone":"UTC","kind":"app","retention_days":30,"detail_retention":"totals"}`:            "totals",
		`{"name":"D","timezone":"UTC","hosts":["d.example.test"],"retention_days":0,"detail_retention":"keep"}`: "keep",
	} {
		if got := answerOf(t, e.do(http.MethodPost, "/api/private/sites", body), http.StatusCreated); got.DetailRetention != want || got.StartsAt != nil || got.AvailableFrom != nil {
			t.Errorf("%s: %+v, want %s from the start", body, got, want)
		}
	}
	answerOf(t, e.do(http.MethodPost, "/api/private/sites", `{"name":"E","timezone":"UTC","hosts":["e.example.test"],"retention_days":30,"detail_retention":"none"}`), http.StatusBadRequest)

	// The first day with details is the one after the last marked day, in each answer.
	id := e.text(t, `select id from sites where name='A'`)
	if _, err := e.f.data.Pool.Exec(context.Background(), `insert into detail_removal_day(site_id,day,marked_at,marked_by,due_at,version,program,checksum,marked_with,own_day)
		select $1::int,day,now(),'job',now()+interval '8 days',1,'test','','{}',true from unnest(array['2026-10-01','2026-10-03']::date[]) day`, id); err != nil {
		t.Fatal(err)
	}
	if got := answerOf(t, e.do(http.MethodGet, "/api/private/sites/"+id, ""), http.StatusOK); got.AvailableFrom == nil || *got.AvailableFrom != "2026-10-04" {
		t.Errorf("one project: %+v", got)
	}
	for _, path := range []string{"/api/private/sites", "/api/private/me"} {
		if got := e.do(http.MethodGet, path, ""); !strings.Contains(got.Body.String(), `"detail_retention":"totals","detail_available_from":"2026-10-04"`) || !strings.Contains(got.Body.String(), `"detail_retention":"keep"`) {
			t.Errorf("%s: %d %s", path, got.Code, got.Body)
		}
	}
}

// A demo project keeps all its details, and an older server creates projects that do.
func TestDetailRetentionInTheDatabase(t *testing.T) {
	e := newStepUpEnv(t)
	ctx := context.Background()
	id := e.f.createSite(t, "Demo")
	totals, days := "totals", 30
	if _, err := e.f.data.Pool.Exec(ctx, `update sites set detail_retention='keep', retention_class=30, is_demo=true where id=$1`, id); err != nil {
		t.Fatal(err)
	}
	owner := authz.Principal{UserID: e.f.ownerID, OrgID: e.f.orgID, Role: authz.RoleOwner}
	if _, err := e.f.sites.Update(ctx, owner, id, sitesvc.SitePatch{DetailRetention: &totals, Confirmed: sitesvc.Confirmation{Removal: true, SeenDays: &days}, RecentSignIn: true}); !errors.Is(err, sitesvc.ErrInvalid) {
		t.Errorf("a demo project has totals: %v", err)
	}
	for _, sql := range []string{`update sites set detail_retention='totals' where is_demo`, `update sites set detail_retention='' where not is_demo or is_demo`, `update sites set detail_retention=null`} {
		if _, err := e.f.data.Pool.Exec(ctx, sql); err == nil {
			t.Errorf("the database allows %s", sql)
		}
	}
	if _, err := e.f.data.Pool.Exec(ctx, `insert into sites(org_id,public_id,name,timezone,retention_class) values ($1,'olderserver1','Older','UTC',30)`, e.f.orgID); err != nil {
		t.Fatal(err)
	}
	if got := e.text(t, `select detail_retention from sites where name='Older'`); got != "keep" {
		t.Errorf("a project of an older server has %q", got)
	}
}

func TestRetentionAcrossServerVersions(t *testing.T) {
	e := newStepUpEnv(t)
	if _, err := e.f.data.Pool.Exec(t.Context(), `update users set is_admin=true where id=$1`, e.f.ownerID); err != nil {
		t.Fatal(err)
	}
	for i, route := range []string{"sites", "admin/sites"} {
		id := e.f.createSite(t, "Project"+itoa32(int32(i)))
		path := "/api/private/" + route + "/" + itoa32(id)
		legacy := func(days int, want string) {
			t.Helper()
			var got string
			if err := e.f.data.Pool.QueryRow(t.Context(), `update sites set retention_class=$2 where id=$1 returning detail_retention`, id, days).Scan(&got); err != nil || got != want {
				t.Fatalf("%s: legacy change to %d days stored %s, want %s; %v", route, days, got, want, err)
			}
		}
		legacy(365, "totals")
		body := `{"retention_days":30,"confirm_detail_removal":true,"seen_retention_days":365}`
		if route == "admin/sites" {
			body = `{"retention_days":30,"confirm_detail_removal":true,"seen_retention_days":365,"seen_detail_retention":"totals"}`
		}
		if res := e.do(http.MethodPatch, path, body); res.Code != http.StatusOK {
			t.Fatalf("%s: %d %s", route, res.Code, res.Body)
		}
		if got := e.text(t, `select concat_ws(' ',s.detail_retention,s.retention_class,a.metadata->>'to',a.metadata->>'retention_days')
			from sites s join audit_log a on a.target_id=s.id where s.id=$1 and a.action='site.detail_retention_changed'`, id); got != "totals 30 totals 30" {
			t.Fatalf("%s: stored and audited %s", route, got)
		}
		if route == "admin/sites" {
			legacy(0, "totals")
		}
		legacy(7, "keep")
	}
}
