package platformhttp_test

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"supermetry/internal/platform/authz"
	platformhttp "supermetry/internal/platform/http"
	"supermetry/internal/privacy"
)

func (f issuesFixture) list(t *testing.T, actor, query string) (int, map[string]any) {
	t.Helper()
	res := f.request(t, actor, http.MethodGet, fmt.Sprintf("/api/private/sites/%d/app/issues?query=%s", f.siteID, url.QueryEscape(query)), ``)
	return res.Code, f.decode(res.Body.Bytes())
}

func (f issuesFixture) decode(b []byte) map[string]any {
	var out map[string]any
	_ = json.Unmarshal(b, &out)
	return out
}

func issueIDs(body map[string]any) []int64 {
	var ids []int64
	rows, _ := body["issues"].([]any)
	for _, r := range rows {
		ids = append(ids, int64(r.(map[string]any)["id"].(float64)))
	}
	return ids
}

func TestAppIssueListSearch(t *testing.T) {
	f := newAppIssuesFixture(t)
	for query, want := range map[string][]int64{
		"level:fatal": {f.crashIssue}, "level:error": {f.errorIssue}, "kind:error": {f.errorIssue},
		"!kind:error": {f.crashIssue}, "segfault": {f.crashIssue}, "release:1.0.0 is:unresolved": nil,
	} {
		code, body := f.list(t, "viewer", query)
		if code != http.StatusOK {
			t.Errorf("%q = %d", query, code)
			continue
		}
		got := issueIDs(body)
		if query == "release:1.0.0 is:unresolved" {
			if len(got) != 2 {
				t.Errorf("%q = %v, want both issues", query, got)
			}
			continue
		}
		if fmt.Sprint(got) != fmt.Sprint(want) {
			t.Errorf("%q = %v, want %v", query, got, want)
		}
	}
	// Assigned to a member by email: members may look it up, viewers may not.
	f.json(t, "editor", http.MethodPatch, f.path(""), fmt.Sprintf(`{"assignee":%d}`, f.otherUser), http.StatusOK)
	if _, body := f.list(t, "owner", "assigned:second@example.test"); fmt.Sprint(issueIDs(body)) != fmt.Sprint([]int64{f.crashIssue}) {
		t.Errorf("assigned by email = %v", issueIDs(body))
	}
	if _, body := f.list(t, "viewer", "assigned:second@example.test"); len(issueIDs(body)) != 0 {
		t.Errorf("a viewer's email search must not reveal members: %v", issueIDs(body))
	}
	if _, body := f.list(t, "editor2", "assigned:me"); fmt.Sprint(issueIDs(body)) != fmt.Sprint([]int64{f.crashIssue}) {
		t.Errorf("assigned:me = %v", issueIDs(body))
	}
	// The old parameters keep working and are ANDed.
	res := f.request(t, "viewer", http.MethodGet, fmt.Sprintf("/api/private/sites/%d/app/issues?kind=crash&query=%s", f.siteID, url.QueryEscape("level:error")), ``)
	if got := issueIDs(f.decode(res.Body.Bytes())); len(got) != 0 {
		t.Errorf("kind=crash AND level:error = %v", got)
	}
}

// Review focus: SQL metacharacters, unicode and over-long input are literals or
// a 400, never a 500.
func TestAppIssueListSearchHostileInput(t *testing.T) {
	f := newAppIssuesFixture(t)
	for name, c := range map[string]struct {
		query string
		code  int
	}{
		"sql":            {"'; drop table app_issues; --", http.StatusOK},
		"quote":          {`"'); select pg_sleep(5); --"`, http.StatusOK},
		"unicode":        {"日本語 é‮", http.StatusOK},
		"percent":        {"%_\\", http.StatusOK},
		"quoted value":   {`release:"1.0.0' or '1'='1"`, http.StatusOK},
		"unknown key":    {"bogus:1", http.StatusBadRequest},
		"nul":            {"a\x00b", http.StatusBadRequest},
		"invalid utf8":   {"a\xffb", http.StatusBadRequest},
		"too long":       {strings.Repeat("a", 201), http.StatusBadRequest},
		"too many terms": {strings.TrimSpace(strings.Repeat("a ", 21)), http.StatusBadRequest},
		"unterminated":   {`release:"x`, http.StatusBadRequest},
	} {
		code, body := f.list(t, "viewer", c.query)
		if code != c.code {
			t.Errorf("%s = %d %v, want %d", name, code, body, c.code)
		}
		if code == http.StatusBadRequest && body["position"] == nil {
			t.Errorf("%s: 400 without a position: %v", name, body)
		}
	}
	if _, body := f.list(t, "viewer", "bogus:1"); body["position"] != 0.0 || !strings.Contains(fmt.Sprint(body["detail"]), `"bogus"`) {
		t.Errorf("unknown key problem = %v", body)
	}
	// The legacy q parameter cannot smuggle a NUL byte into SQL either.
	if res := f.request(t, "viewer", http.MethodGet, fmt.Sprintf("/api/private/sites/%d/app/issues?q=a%%00b", f.siteID), ``); res.Code != http.StatusBadRequest {
		t.Errorf("q with NUL = %d", res.Code)
	}
	var left int
	if err := f.pool.QueryRow(context.Background(), `select count(*) from app_issues`).Scan(&left); err != nil || left < 2 {
		t.Fatalf("issues table damaged: %d %v", left, err)
	}
}

func (f issuesFixture) bulkPath() string {
	return fmt.Sprintf("/api/private/sites/%d/app/issues/bulk", f.siteID)
}

// Review focus: a bulk action over 1,000 ids, some of them another site's of the
// same org, changes only the path site's issues and reports the rest.
func TestAppIssueBulkOnlyChangesThePathSite(t *testing.T) {
	f := newAppIssuesFixture(t)
	ctx := context.Background()
	// 995 more issues on this site and 5 on another site of the same org.
	if _, err := f.pool.Exec(ctx, `insert into app_issues(site_id,fingerprint,kind,first_seen,last_seen)
select $1, 'bulk-' || g, 'error', now(), now() from generate_series(1, 995) g`, f.siteID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(ctx, `insert into app_issues(site_id,fingerprint,kind,first_seen,last_seen)
select $1, 'other-' || g, 'error', now(), now() from generate_series(1, 5) g`, f.otherSite); err != nil {
		t.Fatal(err)
	}
	rows, err := f.pool.Query(ctx, `select id, site_id from app_issues where site_id in ($1,$2) and fingerprint like 'bulk-%' or fingerprint like 'other-%' order by id`, f.siteID, f.otherSite)
	if err != nil {
		t.Fatal(err)
	}
	var ids, foreign []string
	for rows.Next() {
		var id int64
		var site int32
		if err := rows.Scan(&id, &site); err != nil {
			t.Fatal(err)
		}
		ids = append(ids, fmt.Sprint(id))
		if site != f.siteID {
			foreign = append(foreign, fmt.Sprint(id))
		}
	}
	rows.Close()
	if len(ids) != 1000 || len(foreign) != 5 {
		t.Fatalf("fixture: %d ids, %d foreign", len(ids), len(foreign))
	}
	out := f.json(t, "editor", http.MethodPost, f.bulkPath(), `{"ids":[`+strings.Join(ids, ",")+`],"change":{"priority":"high"}}`, http.StatusOK)
	if u, s := out["updated"].([]any), out["skipped"].([]any); len(u) != 995 || len(s) != 5 {
		t.Fatalf("updated %d skipped %d, want 995 and 5", len(u), len(s))
	}
	for _, id := range out["skipped"].([]any) {
		if !strings.Contains(strings.Join(foreign, ","), fmt.Sprint(int64(id.(float64)))) {
			t.Errorf("skipped %v is not one of the other site's issues", id)
		}
	}
	var changedElsewhere, changedHere int
	if err := f.pool.QueryRow(ctx, `select count(*) filter (where site_id <> $1), count(*) filter (where site_id = $1) from app_issues where priority = 'high'`, f.siteID).Scan(&changedElsewhere, &changedHere); err != nil {
		t.Fatal(err)
	}
	if changedElsewhere != 0 || changedHere != 995 {
		t.Fatalf("high priority: %d elsewhere, %d here", changedElsewhere, changedHere)
	}
	var activity int
	if err := f.pool.QueryRow(ctx, `select count(*) from app_issue_activity where kind = 'priority'`).Scan(&activity); err != nil || activity != 995 {
		t.Fatalf("priority activity rows = %d %v, want one per changed issue", activity, err)
	}
	var audits int
	if err := f.pool.QueryRow(ctx, `select count(*) from audit_log where action = 'app.issues_bulk_updated'`).Scan(&audits); err != nil || audits != 1 {
		t.Fatalf("bulk audit rows = %d %v", audits, err)
	}
	// 1,001 ids is refused outright.
	many := strings.Repeat("1,", 1000) + "1"
	if res := f.request(t, "editor", http.MethodPost, f.bulkPath(), `{"ids":[`+many+`],"change":{"priority":"low"}}`); res.Code != http.StatusBadRequest {
		t.Errorf("1001 ids = %d", res.Code)
	}
}

func TestAppIssueBulkByQuery(t *testing.T) {
	f := newAppIssuesFixture(t)
	ctx := context.Background()
	out := f.json(t, "editor", http.MethodPost, f.bulkPath(), `{"query":"level:fatal","change":{"priority":"high"}}`, http.StatusOK)
	if fmt.Sprint(out["updated"]) != fmt.Sprint([]any{float64(f.crashIssue)}) || len(out["skipped"].([]any)) != 0 {
		t.Fatalf("by query = %v", out)
	}
	var high int
	if err := f.pool.QueryRow(ctx, `select count(*) from app_issues where priority='high' and id=$1`, f.crashIssue).Scan(&high); err != nil || high != 1 {
		t.Fatalf("crash issue not changed: %d %v", high, err)
	}
	if err := f.pool.QueryRow(ctx, `select count(*) from app_issues where priority='high' and id=$1`, f.errorIssue).Scan(&high); err != nil || high != 0 {
		t.Fatalf("the non-matching issue changed: %d %v", high, err)
	}
	// Nothing matches: 200 with empty lists. The status filter ANDs in.
	if out := f.json(t, "editor", http.MethodPost, f.bulkPath(), `{"query":"segfault","change":{"priority":"low"}}`, http.StatusOK); len(out["updated"].([]any)) != 1 {
		t.Fatalf("segfault = %v", out)
	}
	if out := f.json(t, "editor", http.MethodPost, f.bulkPath(), `{"query":"nomatchatall","change":{"priority":"low"}}`, http.StatusOK); len(out["updated"].([]any)) != 0 {
		t.Fatalf("no match = %v", out)
	}
	for name, body := range map[string]string{
		"both":         `{"ids":[1],"query":"x","change":{"priority":"low"}}`,
		"neither":      `{"change":{"priority":"low"}}`,
		"empty ids":    `{"ids":[],"change":{"priority":"low"}}`,
		"bad id":       `{"ids":[0],"change":{"priority":"low"}}`,
		"empty change": `{"query":"level:fatal","change":{}}`,
		"bad query":    `{"query":"bogus:1","change":{"priority":"low"}}`,
		"bad change":   `{"query":"level:fatal","change":{"priority":"urgent"}}`,
	} {
		if res := f.request(t, "editor", http.MethodPost, f.bulkPath(), body); res.Code != http.StatusBadRequest {
			t.Errorf("%s = %d %s, want 400", name, res.Code, res.Body)
		}
	}
}

func TestAppSearchWriteEndpointsGuardRoleAndTenant(t *testing.T) {
	f := newAppIssuesFixture(t)
	view := f.json(t, "editor", http.MethodPost, fmt.Sprintf("/api/private/sites/%d/app/views", f.siteID), `{"name":"Seed","query":"is:unresolved","shared":true}`, http.StatusCreated)
	viewPath := fmt.Sprintf("/api/private/sites/%d/app/views/%v", f.siteID, view["id"])
	for _, w := range []struct{ method, path, body string }{
		{http.MethodPost, f.bulkPath(), fmt.Sprintf(`{"ids":[%d],"change":{"priority":"low"}}`, f.crashIssue)},
		{http.MethodPost, f.bulkPath(), `{"query":"level:fatal","change":{"priority":"low"}}`},
		{http.MethodPost, fmt.Sprintf("/api/private/sites/%d/app/views", f.siteID), `{"name":"x","query":""}`},
		{http.MethodPatch, viewPath, `{"name":"y"}`},
		{http.MethodDelete, viewPath, ``},
	} {
		if res := f.request(t, "viewer", w.method, w.path, w.body); res.Code != http.StatusForbidden {
			t.Errorf("viewer %s %s = %d, want 403", w.method, w.path, res.Code)
		}
		if res := f.request(t, "foreign-owner", w.method, w.path, w.body); res.Code != http.StatusNotFound {
			t.Errorf("foreign %s %s = %d, want 404", w.method, w.path, res.Code)
		}
		if res := f.request(t, "key", w.method, w.path, w.body); res.Code != http.StatusForbidden {
			t.Errorf("api key %s %s = %d, want 403", w.method, w.path, res.Code)
		}
	}
	if res := f.request(t, "foreign-owner", http.MethodGet, fmt.Sprintf("/api/private/sites/%d/app/views", f.siteID), ``); res.Code != http.StatusNotFound {
		t.Errorf("foreign GET views = %d", res.Code)
	}
	var prio string
	if err := f.pool.QueryRow(context.Background(), `select priority from app_issues where id=$1`, f.crashIssue).Scan(&prio); err != nil || prio != "medium" {
		t.Fatalf("a refused bulk change was applied: %q %v", prio, err)
	}
}

func TestAppSavedViewsOverHTTP(t *testing.T) {
	f := newAppIssuesFixture(t)
	base := fmt.Sprintf("/api/private/sites/%d/app/views", f.siteID)
	private := f.json(t, "editor2", http.MethodPost, base, `{"name":"Mine","query":"assigned:me is:unresolved"}`, http.StatusCreated)
	shared := f.json(t, "editor2", http.MethodPost, base, `{"name":"Fatal","query":"level:fatal","shared":true}`, http.StatusCreated)
	if private["mine"] != true || private["shared"] != false || shared["shared"] != true {
		t.Fatalf("created = %v %v", private, shared)
	}
	names := func(actor string) string {
		var out []string
		for _, v := range f.json(t, actor, http.MethodGet, base, ``, http.StatusOK)["views"].([]any) {
			out = append(out, v.(map[string]any)["name"].(string))
		}
		return strings.Join(out, ",")
	}
	if got := names("editor2"); got != "Fatal,Mine" {
		t.Errorf("owner sees %q", got)
	}
	for _, actor := range []string{"viewer", "owner"} {
		if got := names(actor); got != "Fatal" {
			t.Errorf("%s sees %q, want only the shared view", actor, got)
		}
	}
	if res := f.request(t, "editor", http.MethodPost, base, `{"name":"Mine","query":""}`); res.Code != http.StatusCreated {
		t.Errorf("same name for another owner = %d", res.Code)
	}
	if res := f.request(t, "editor2", http.MethodPost, base, `{"name":"Mine","query":""}`); res.Code != http.StatusConflict {
		t.Errorf("duplicate = %d", res.Code)
	}
	for name, body := range map[string]string{"empty": `{"name":"","query":""}`, "bad query": `{"name":"n","query":"bogus:1"}`, "long": `{"name":"n","query":"` + strings.Repeat("a", 201) + `"}`} {
		if res := f.request(t, "editor2", http.MethodPost, base, body); res.Code != http.StatusBadRequest {
			t.Errorf("%s = %d", name, res.Code)
		}
	}
	// Another editor cannot see or touch the private view; the owner (admin) can change the shared one.
	privatePath := fmt.Sprintf("%s/%v", base, private["id"])
	if res := f.request(t, "editor", http.MethodDelete, privatePath, ``); res.Code != http.StatusNotFound {
		t.Errorf("delete of another's private view = %d", res.Code)
	}
	sharedPath := fmt.Sprintf("%s/%v", base, shared["id"])
	if res := f.request(t, "editor", http.MethodPatch, sharedPath, `{"name":"x"}`); res.Code != http.StatusForbidden {
		t.Errorf("non-admin edit of another's shared view = %d", res.Code)
	}
	if out := f.json(t, "owner", http.MethodPatch, sharedPath, `{"name":"Fatal2"}`, http.StatusOK); out["name"] != "Fatal2" {
		t.Errorf("admin edit = %v", out)
	}
	if res := f.request(t, "editor2", http.MethodDelete, privatePath, ``); res.Code != http.StatusNoContent {
		t.Errorf("owner delete = %d", res.Code)
	}
	if res := f.request(t, "editor2", http.MethodDelete, base+"/abc", ``); res.Code != http.StatusNotFound {
		t.Errorf("bad id = %d", res.Code)
	}
}

// tag: and user: searches answer for the caller's project only, never echo the
// user id or its hash, and a saved view cannot hold a user id.
func TestAppIssueSearchByTagAndUserOverHTTP(t *testing.T) {
	f := newAppIssuesFixture(t)
	ctx := context.Background()
	secret := []byte("0123456789abcdef0123456789abcdef")
	mac := hmac.New(sha256.New, secret)
	mac.Write([]byte("customer-4821"))
	hash := mac.Sum(nil)
	if _, err := f.pool.Exec(ctx, `insert into app_hash_secrets(site_id, secret) values ($1, $2) on conflict (site_id) do update set secret = excluded.secret`, f.siteID, secret); err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Exec(ctx, `update app_events set tags = '{"plan":"enterprise"}', user_hash = $1 where event_id = 'c1'`, hash); err != nil {
		t.Fatal(err)
	}
	for _, query := range []string{"tag:plan:enterprise", "user:customer-4821", "user.id:customer-4821"} {
		res := f.request(t, "owner", http.MethodGet, fmt.Sprintf("/api/private/sites/%d/app/issues?query=%s", f.siteID, url.QueryEscape(query)), ``)
		if got := issueIDs(f.decode(res.Body.Bytes())); res.Code != http.StatusOK || fmt.Sprint(got) != fmt.Sprint([]int64{f.crashIssue}) {
			t.Errorf("%q = %d %v", query, res.Code, got)
		}
		for _, secretText := range []string{"customer-4821", hex.EncodeToString(hash), base64.StdEncoding.EncodeToString(hash)} {
			if strings.Contains(res.Body.String(), secretText) {
				t.Errorf("%q: the response holds the user id or its hash", query)
			}
		}
		if res := f.request(t, "foreign-owner", http.MethodGet, fmt.Sprintf("/api/private/sites/%d/app/issues?query=%s", f.siteID, url.QueryEscape(query)), ``); res.Code != http.StatusNotFound {
			t.Errorf("foreign organisation, %q = %d, want 404", query, res.Code)
		}
	}
	if code, body := f.list(t, "viewer", "user.email:ann@example.test"); code != http.StatusBadRequest || !strings.Contains(fmt.Sprint(body["detail"]), "not stored") {
		t.Errorf("user.email = %d %v", code, body)
	}

	views := fmt.Sprintf("/api/private/sites/%d/app/views", f.siteID)
	f.json(t, "owner", http.MethodPost, views, `{"name":"Enterprise","query":"tag:plan:enterprise","shared":false}`, http.StatusCreated)
	v := f.json(t, "owner", http.MethodPost, views, `{"name":"Triage","query":"is:unresolved","shared":false}`, http.StatusCreated)
	f.json(t, "owner", http.MethodPost, views, `{"name":"One user","query":"is:unresolved !user:customer-4821","shared":false}`, http.StatusBadRequest)
	f.json(t, "owner", http.MethodPatch, fmt.Sprintf("%s/%v", views, v["id"]), `{"query":"user:customer-4821"}`, http.StatusBadRequest)
	var stored int
	if err := f.pool.QueryRow(ctx, `select count(*) from app_saved_views where query like '%4821%'`).Scan(&stored); err != nil || stored != 0 {
		t.Errorf("%d saved views hold the user id (%v)", stored, err)
	}

	// A bulk change by user search changes the issue and leaves no id in the audit log.
	f.json(t, "owner", http.MethodPost, f.bulkPath(), `{"query":"user:customer-4821","change":{"priority":"high"}}`, http.StatusOK)
	var audited, leaked int
	if err := f.pool.QueryRow(ctx, `select count(*), count(*) filter (where a::text like '%4821%') from audit_log a where action = 'app.issues_bulk_updated'`).Scan(&audited, &leaked); err != nil || audited != 1 || leaked != 0 {
		t.Errorf("audit rows %d, with the user id %d (%v)", audited, leaked, err)
	}
}

// Searching by user takes the permission to read profiles, for the list and the
// bulk action alike; without it the answer is a 403 with a code, never an empty
// list. Other searches stay open to everyone.
func TestAppIssueUserSearchNeedsProfileAccess(t *testing.T) {
	f := newAppIssuesFixture(t)
	grant := []string{string(authz.ActionProfilesRead)}
	for name, base := range map[string]string{"viewer+profiles": "viewer", "editor+profiles": "editor"} {
		p := f.authenticator[base]
		p.Capabilities = grant
		f.authenticator[name] = p
	}
	refusal := func(what string, res *httptest.ResponseRecorder, code string) {
		t.Helper()
		body := f.decode(res.Body.Bytes())
		if res.Code != http.StatusForbidden || body["code"] != code || body["issues"] != nil {
			t.Errorf("%s = %d %s, want 403 %s", what, res.Code, res.Body, code)
		}
		if strings.Contains(res.Body.String(), "4821") {
			t.Errorf("%s: the refusal repeats the user id", what)
		}
	}
	list := func(actor, query string) *httptest.ResponseRecorder {
		return f.request(t, actor, http.MethodGet, fmt.Sprintf("/api/private/sites/%d/app/issues?query=%s", f.siteID, url.QueryEscape(query)), ``)
	}
	bulk := func(actor, query string) *httptest.ResponseRecorder {
		body, _ := json.Marshal(map[string]any{"query": query, "change": map[string]string{"priority": "high"}})
		return f.request(t, actor, http.MethodPost, f.bulkPath(), string(body))
	}
	queries := []string{"user:4821", "!user:4821", "user.id:4821", "!user.id:4821", `is:unresolved USER:"4821"`}
	for _, q := range queries {
		for _, actor := range []string{"viewer", "editor"} {
			refusal(actor+" lists "+q, list(actor, q), "user_search_forbidden")
		}
		refusal("editor changes "+q, bulk("editor", q), "user_search_forbidden")
		refusal("editor changes with "+q+" in the address", f.request(t, "editor", http.MethodPost, f.bulkPath()+"?query="+url.QueryEscape(q), `{"query":"level:fatal","change":{"priority":"high"}}`), "user_search_forbidden")
		for _, actor := range []string{"owner", "admin", "viewer+profiles", "editor+profiles"} {
			if res := list(actor, q); res.Code != http.StatusOK {
				t.Errorf("%s lists %s = %d %s", actor, q, res.Code, res.Body)
			}
		}
	}
	var changed int
	if err := f.pool.QueryRow(context.Background(), `select count(*) from app_issues where priority = 'high'`).Scan(&changed); err != nil || changed != 0 {
		t.Errorf("a refused bulk change touched %d issues (%v)", changed, err)
	}
	if res := bulk("editor+profiles", "!user:4821"); res.Code != http.StatusOK {
		t.Errorf("bulk with the grant = %d %s", res.Code, res.Body)
	}
	for _, actor := range []string{"viewer", "editor"} {
		if res := list(actor, "tag:plan:free users:>=0"); res.Code != http.StatusOK {
			t.Errorf("%s without user: = %d %s", actor, res.Code, res.Body)
		}
	}

	// In anonymous tracking mode nobody searches by user, the owner included.
	f.handler = platformhttp.New(platformhttp.Deps{
		Authenticator: f.authenticator, Sites: f.registry, Store: f.data, TrackingMode: privacy.Anonymous,
		BaseURL: "https://sm.example.test", Now: func() time.Time { return f.now },
	})
	for _, q := range queries {
		refusal("anonymous mode, list "+q, list("owner", q), "user_search_anonymous")
		refusal("anonymous mode, bulk "+q, bulk("owner", q), "user_search_anonymous")
	}
	if res := list("owner", "tag:plan:free"); res.Code != http.StatusOK {
		t.Errorf("anonymous mode, tag search = %d %s", res.Code, res.Body)
	}
}
