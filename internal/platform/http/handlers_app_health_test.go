package platformhttp_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"strings"
	"testing"
	"time"

	"supermetry/internal/approllup"
	"supermetry/internal/db"
	"supermetry/internal/debugfile"
	platformhttp "supermetry/internal/platform/http"
	"supermetry/internal/proguard"
	"supermetry/internal/replay"
	"supermetry/internal/sentryingest"
)

type healthFixture struct {
	linkFixture
	crashIssue, errorIssue int64
}

// newAppHealthFixture makes the link fixture's site an app project (retention
// 30 days, Asia/Kathmandu) with two installs, two sessions and two issues, all
// on local 2026-10-12.
func newAppHealthFixture(t *testing.T) healthFixture {
	t.Helper()
	f := newAppKeyFixture(t)
	ctx := context.Background()
	if err := db.EnsureAppEventPartitions(ctx, f.pool, time.Date(2026, 9, 1, 0, 0, 0, 0, time.UTC), time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)); err != nil {
		t.Fatal(err)
	}
	h := healthFixture{linkFixture: f}
	for _, i := range []struct {
		fp, kind, errType, title string
		out                      *int64
	}{
		{"fp-crash", "crash", "SegFault", "SegFault in a.go f", &h.crashIssue},
		{"fp-error", "error", "ValueError", "ValueError in a.go f", &h.errorIssue},
	} {
		if err := f.pool.QueryRow(ctx, `insert into app_issues(site_id,fingerprint,kind,error_type,title,first_seen,last_seen,first_release,last_release,event_count)
values($1,$2,$3,$4,$5,'2026-10-12 09:00+00','2026-10-12 11:00+00','1.0.0','1.0.0',2) returning id`, f.siteID, i.fp, i.kind, i.errType, i.title).Scan(i.out); err != nil {
			t.Fatal(err)
		}
	}
	for _, e := range []struct {
		id, kind, level, at, install, session string
		issue                                 int64
		occ                                   int
	}{
		{"p1", "session", "error", "2026-10-12 09:00+00", "A", "s1", 0, 1},
		{"c1", "crash", "fatal", "2026-10-12 10:00+00", "A", "s1", h.crashIssue, 2},
		{"p2", "session", "error", "2026-10-12 11:00+00", "B", "s2", 0, 1},
		{"e1", "error", "error", "2026-10-12 11:05+00", "B", "s2", h.errorIssue, 1},
	} {
		var issue any
		if e.issue != 0 {
			issue = e.issue
		}
		if _, err := f.pool.Exec(ctx, `insert into app_events(site_id,ts,received_at,event_id,issue_id,kind,level,release,platform,os_version,arch,device_class,occurrences,install_hash,session_hash,frames)
values($1,$2,$2,$3,$4,$5,$6,'1.0.0','linux','22.04','x64','cpu',$7,sha256($8::bytea),sha256($9::bytea),'a.go:1 f')`,
			f.siteID, e.at, e.id, issue, e.kind, e.level, e.occ, e.install, e.session); err != nil {
			t.Fatal(err)
		}
	}
	for _, day := range []string{"2026-10-12", "2026-10-13"} {
		d, _ := time.Parse(time.DateOnly, day)
		if err := approllup.RecomputeDay(ctx, f.pool, f.siteID, d); err != nil {
			t.Fatal(err)
		}
	}
	return h
}

func (h healthFixture) get(t *testing.T, actor, suffix string) (int, map[string]any, string) {
	t.Helper()
	res := h.request(t, actor, http.MethodGet, fmt.Sprintf("/api/private/sites/%d/app/%s", h.siteID, suffix), ``)
	var body map[string]any
	_ = json.Unmarshal(res.Body.Bytes(), &body)
	return res.Code, body, res.Body.String()
}

func TestAppHealthReadsAreOpenToEveryRole(t *testing.T) {
	h := newAppHealthFixture(t)
	for _, actor := range []string{"owner", "editor", "viewer"} {
		for suffix, key := range map[string]string{"overview": "series", "issues": "issues", "compatibility": "rows", "releases": "releases", fmt.Sprintf("issues/%d", h.crashIssue): "breakdowns"} {
			code, body, raw := h.get(t, actor, suffix)
			if code != http.StatusOK || body[key] == nil {
				t.Fatalf("%s %s = %d %s", actor, suffix, code, raw)
			}
		}
	}
}

func TestAppHealthOverviewShape(t *testing.T) {
	h := newAppHealthFixture(t)
	code, body, raw := h.get(t, "viewer", "overview")
	if code != http.StatusOK {
		t.Fatal(raw)
	}
	// 3 events (the crash counts twice), 2 crashes; installs A B with A crashed; sessions s1 s2 with s1 crashed.
	if body["events"] != 3.0 || body["crashes"] != 2.0 || body["new_issues"] != 2.0 || body["regressed_issues"] != 0.0 ||
		body["crash_free_users"] != 0.5 || body["crash_free_sessions"] != 0.5 {
		t.Fatalf("overview = %s", raw)
	}
	series := body["series"].([]any)
	if len(series) != 30 { // default range: the 30 days up to today (local 2026-10-13)
		t.Fatalf("series length = %d", len(series))
	}
	last := series[len(series)-2].(map[string]any)
	if last["day"] != "2026-10-12" || last["events"] != 3.0 || last["crashes"] != 2.0 || last["crash_free_users"] != 0.5 {
		t.Fatalf("2026-10-12 = %v", last)
	}
	if series[len(series)-1].(map[string]any)["crash_free_users"] != nil {
		t.Fatalf("a day without events has a null rate: %v", series[len(series)-1])
	}
}

// The project keeps 30 days: at 02:15 on 13 October in Kathmandu, since 02:15 on 13 September.
func TestAppReportsSayFromWhenTheyAreComplete(t *testing.T) {
	h := newAppHealthFixture(t)
	reports := map[string]string{
		"overview": "2026-09-14", "issues": "2026-09-14", fmt.Sprintf("issues/%d", h.crashIssue): "2026-09-14",
		"compatibility": "2026-09-14", "releases": "2026-09-14", "releases/1.0.0": "2026-09-14", "platforms": "2026-09-14",
		"performance": "2026-09-14", "transactions": "2026-09-14", "performance/network": "2026-09-14",
		"performance/regressions?base=1.0.0&target=1.1.0": "2026-09-14", "product/engagement": "2026-09-14",
		// These come from stored days, and all of 13 September is stored.
		"product/active-users": "2026-09-13", "product/adoption?by=release": "2026-09-13",
	}
	check := func(name, period string, set bool) {
		t.Helper()
		for path, want := range reports {
			sep := "?"
			if strings.Contains(path, "?") {
				sep = "&"
			}
			code, body, raw := h.get(t, "viewer", path+sep+period)
			got, found := body["data_available_from"]
			if code != http.StatusOK || found != set || set && got != want {
				t.Errorf("%s: %s = %d %s", name, path, code, raw)
			}
		}
	}
	if _, err := h.pool.Exec(context.Background(), `update sites set created_at='2026-01-01' where id=$1`, h.siteID); err != nil {
		t.Fatal(err)
	}
	check("long period", "from=2026-08-01&to=2026-10-13", true)
	check("kept period", "from=2026-09-14&to=2026-10-13", false)
	if _, err := h.pool.Exec(context.Background(), `update sites set created_at='2026-10-01' where id=$1`, h.siteID); err != nil {
		t.Fatal(err)
	}
	check("new project", "from=2026-08-01&to=2026-10-13", false)
}

func TestAppHealthRangeAndFilterValidation(t *testing.T) {
	h := newAppHealthFixture(t)
	for _, q := range []string{
		"overview?from=nope", "overview?to=2026-13-40", "overview?from=2026-10-12&to=2026-10-01",
		"overview?from=2025-01-01&to=2026-10-12", "issues?limit=101", "issues?sort=bogus", "issues?status=bogus",
		"issues?release=" + strings.Repeat("x", 201), "compatibility?platform=" + strings.Repeat("x", 33),
	} {
		if code, _, raw := h.get(t, "owner", q); code != http.StatusBadRequest {
			t.Errorf("%s = %d %s", q, code, raw)
		}
	}
	code, body, raw := h.get(t, "owner", "issues?release=2.0.0&from=2026-10-01&to=2026-10-12")
	if code != http.StatusOK || len(body["issues"].([]any)) != 0 {
		t.Fatalf("filtered issues = %d %s", code, raw)
	}
}

func TestAppHealthIssueDetailNeverReturnsHashes(t *testing.T) {
	h := newAppHealthFixture(t)
	code, body, raw := h.get(t, "viewer", fmt.Sprintf("issues/%d", h.crashIssue))
	if code != http.StatusOK || body["title"] != "SegFault in a.go f" {
		t.Fatalf("detail = %d %s", code, raw)
	}
	for _, banned := range []string{"hash", "install_", "session_"} {
		if strings.Contains(raw, banned) {
			t.Fatalf("detail mentions %q: %s", banned, raw)
		}
	}
	if len(body["latest_events"].([]any)) != 1 {
		t.Fatalf("latest = %s", raw)
	}
	if code, _, _ := h.get(t, "owner", "issues/999999"); code != http.StatusNotFound {
		t.Fatalf("unknown issue = %d", code)
	}
	if code, _, _ := h.get(t, "owner", "issues/abc"); code != http.StatusNotFound {
		t.Fatalf("non-numeric issue = %d", code)
	}
}

func TestAppHealthAuthorizationAndTenantBoundaries(t *testing.T) {
	h := newAppHealthFixture(t)
	if code, _, _ := h.get(t, "foreign-owner", "overview"); code != http.StatusNotFound {
		t.Fatalf("another org read = %d, want 404", code)
	}
	path := fmt.Sprintf("/api/private/sites/%d/app/issues/%d", h.siteID, h.crashIssue)
	if res := h.request(t, "foreign-owner", http.MethodPatch, path, `{"status":"ignored"}`); res.Code != http.StatusNotFound {
		t.Fatalf("another org patch = %d, want 404", res.Code)
	}
	if res := h.request(t, "viewer", http.MethodPatch, path, `{"status":"ignored"}`); res.Code != http.StatusForbidden {
		t.Fatalf("viewer patch = %d, want 403", res.Code)
	}
	if res := h.request(t, "", http.MethodGet, fmt.Sprintf("/api/private/sites/%d/app/overview", h.siteID), ``); res.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous = %d", res.Code)
	}
	var status string
	if err := h.pool.QueryRow(context.Background(), `select status from app_issues where id=$1`, h.crashIssue).Scan(&status); err != nil || status != "open" {
		t.Fatalf("a refused patch changed the issue: %q %v", status, err)
	}
	// An issue id of another site is not reachable through this site's path.
	var foreign int64
	if err := h.pool.QueryRow(context.Background(), `insert into app_issues(site_id,fingerprint,kind,first_seen,last_seen) values($1,'x','crash',now(),now()) returning id`, h.otherSite).Scan(&foreign); err != nil {
		t.Fatal(err)
	}
	if res := h.request(t, "owner", http.MethodPatch, fmt.Sprintf("/api/private/sites/%d/app/issues/%d", h.siteID, foreign), `{"status":"ignored"}`); res.Code != http.StatusNotFound {
		t.Fatalf("issue of another site = %d", res.Code)
	}
	// Web projects have no app health.
	if _, err := h.pool.Exec(context.Background(), `update sites set kind='web' where id=$1`, h.siteID); err != nil {
		t.Fatal(err)
	}
	if err := h.registry.Invalidate(); err != nil {
		t.Fatal(err)
	}
	if code, _, _ := h.get(t, "owner", "overview"); code != http.StatusNotFound {
		t.Fatalf("web project = %d", code)
	}
}

func TestAppHealthStatusChangeAuditsAndResolvesNext(t *testing.T) {
	h := newAppHealthFixture(t)
	path := fmt.Sprintf("/api/private/sites/%d/app/issues/%d", h.siteID, h.crashIssue)
	res := h.request(t, "editor", http.MethodPatch, path, `{"status":"resolved","resolved_in_release":"next"}`)
	if res.Code != http.StatusOK {
		t.Fatalf("patch = %d %s", res.Code, res.Body)
	}
	var out map[string]any
	if err := json.Unmarshal(res.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	if out["status"] != "resolved" || out["resolved_in_release"] != "1.0.0" || out["resolved_next"] != true {
		t.Fatalf("response = %s", res.Body)
	}
	var audits int
	var meta string
	if err := h.pool.QueryRow(context.Background(), `select count(*), coalesce(max(metadata::text),'') from audit_log where action='app.issue_status_changed' and target_id=$1`, h.crashIssue).Scan(&audits, &meta); err != nil || audits != 1 {
		t.Fatalf("audit rows = %d %v", audits, err)
	}
	for _, want := range []string{`"from": "open"`, `"to": "resolved"`, `"resolved_in_release": "1.0.0"`} {
		if !strings.Contains(strings.ReplaceAll(meta, `":"`, `": "`), want) {
			t.Fatalf("audit metadata %s lacks %s", meta, want)
		}
	}
	if code, body, _ := h.get(t, "viewer", fmt.Sprintf("issues/%d", h.crashIssue)); code != http.StatusOK || body["status"] != "resolved" || body["resolved_next"] != true {
		t.Fatalf("detail after patch = %v", body)
	}
	for _, body := range []string{`{"status":"regressed"}`, `{"status":"open","resolved_in_release":"1.0"}`, `{}`, `{"status":"open","extra":1}`, `not json`} {
		if res := h.request(t, "owner", http.MethodPatch, path, body); res.Code != http.StatusBadRequest {
			t.Errorf("%s = %d %s", body, res.Code, res.Body)
		}
	}
}

func TestAppHealthEventBodyMatrix(t *testing.T) {
	h := newAppHealthFixture(t)
	ctx := context.Background()
	if err := db.EnsureAppEventPartitions(ctx, h.pool, time.Now().AddDate(0, -1, 0), time.Now().AddDate(0, 1, 0)); err != nil {
		t.Fatal(err)
	}
	body := `{"message":"boom","exceptions":[{"type":"Error","value":"boom","frames":[{"filename":"a.js","in_app":true}]}]}`
	for _, row := range []struct {
		site int32
		id   string
	}{{h.siteID, "evt-own"}, {h.otherSite, "evt-foreign"}} {
		if _, err := h.pool.Exec(ctx, `insert into app_event_bodies(site_id,ts,event_id,body,size) values($1,now(),$2,$3::jsonb,10)`, row.site, row.id, body); err != nil {
			t.Fatal(err)
		}
	}
	for _, actor := range []string{"owner", "editor", "viewer"} {
		code, got, raw := h.get(t, actor, "events/evt-own")
		if code != http.StatusOK || got["event_id"] != "evt-own" || got["body"].(map[string]any)["message"] != "boom" {
			t.Fatalf("%s = %d %s", actor, code, raw)
		}
	}
	if code, _, _ := h.get(t, "foreign-owner", "events/evt-own"); code != http.StatusNotFound {
		t.Fatalf("another org = %d, want 404", code)
	}
	if res := h.request(t, "", http.MethodGet, fmt.Sprintf("/api/private/sites/%d/app/events/evt-own", h.siteID), ``); res.Code != http.StatusUnauthorized {
		t.Fatalf("anonymous = %d", res.Code)
	}
	// An event of another site is not reachable through this site's path, and unknown ids are 404.
	for _, id := range []string{"evt-foreign", "missing"} {
		if code, _, _ := h.get(t, "owner", "events/"+id); code != http.StatusNotFound {
			t.Fatalf("%s = %d, want 404", id, code)
		}
	}
	if _, err := h.pool.Exec(ctx, `update sites set kind='web' where id=$1`, h.siteID); err != nil {
		t.Fatal(err)
	}
	if err := h.registry.Invalidate(); err != nil {
		t.Fatal(err)
	}
	if code, _, _ := h.get(t, "owner", "events/evt-own"); code != http.StatusNotFound {
		t.Fatalf("web project = %d", code)
	}
}

func TestAppHealthProguardPreview(t *testing.T) {
	h := newAppHealthFixture(t)
	ctx := t.Context()
	blobs, err := replay.NewDiskStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	h.handler = platformhttp.New(platformhttp.Deps{
		Authenticator: h.authenticator, Sites: h.registry, Store: h.data, Now: func() time.Time { return h.now },
		AppPreview: sentryingest.NewPreviewer(sentryingest.NewPGArtifactStore(h.pool), blobs, debugfile.NewDiskCache(t.TempDir(), 1<<20)),
	})
	const id = "6a1b8c0e-3d5f-3e2a-9b47-0c1d2e3f4a5b"
	const body = `{"platform":"java","symbolication":"missing","missing_debug":[{"kind":"proguard","debug_id":"` + id + `"}],"exceptions":[{"type":"Error","frames":[{"module":"a","function":"b"}]}]}`
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := h.pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	exec(`insert into app_event_bodies(site_id,ts,event_id,body)
 select site_id,ts,event_id,$2::jsonb from app_events where site_id=$1 and event_id='c1'`, h.siteID, body)
	snapshot := func() string {
		var result string
		if err := h.pool.QueryRow(ctx, `select jsonb_build_array(
 (select jsonb_agg(e order by event_id) from app_events e where site_id=$1),
 (select jsonb_agg(b order by event_id) from app_event_bodies b where site_id=$1),
 (select jsonb_agg(i order by id) from app_issues i where site_id=$1),
 (select jsonb_agg(d order by issue_id,day) from app_issue_daily d where site_id=$1),
 (select jsonb_agg(r order by day,release,platform) from app_release_daily r where site_id=$1)
 )::text`, h.siteID).Scan(&result); err != nil {
			t.Fatal(err)
		}
		return result
	}
	before := snapshot()
	const path = "events/c1?resolve=proguard"
	code, ordinary, _ := h.get(t, "viewer", "events/c1")
	if code != 200 || ordinary["preview"] != nil {
		t.Fatal("unexpected ordinary read")
	}
	for _, actor := range []string{"foreign-owner", "other-editor"} {
		if code, _, _ := h.get(t, actor, path); code != 404 && code != 403 {
			t.Fatalf("%s: %d", actor, code)
		}
	}
	if code, _, _ := h.get(t, "viewer", "events/c1?resolve=javascript"); code != 400 {
		t.Fatalf("unsupported: %d", code)
	}
	check := func(outcome, module string) {
		t.Helper()
		code, got, _ := h.get(t, "viewer", path)
		preview, ok := got["preview"].(map[string]any)
		delete(got, "preview")
		if code != 200 || !ok || preview["outcome"] != outcome || !reflect.DeepEqual(got, ordinary) {
			t.Fatalf("preview: status %d, want %s", code, outcome)
		}
		if module != "" {
			ex := preview["exceptions"].([]any)[0].(map[string]any)
			frame := ex["frames"].([]any)[0].(map[string]any)
			if frame["module"] != module {
				t.Fatalf("want %s, got %v", module, frame["module"])
			}
		}
	}
	upload := func(site any, n int, name string) {
		t.Helper()
		key := "difcache/" + name
		var index bytes.Buffer
		if err := proguard.BuildIndex(strings.NewReader(name+" -> a:\n    void run() -> b\n"), &index); err != nil {
			t.Fatal(err)
		}
		if _, err := blobs.PutIfAbsent(ctx, key, &index); err != nil {
			t.Fatal(err)
		}
		exec(`with u as (insert into app_dif_uploads(org_id,site_ids,checksum,state)
 select org_id,array_remove(array[$2::integer],NULL),$3,'ok' from sites where id=$1 returning id,org_id)
 insert into app_debug_files(upload_id,org_id,site_id,debug_id,kind,cache_state,cache_key)
 select id,org_id,$2,$4,'proguard','ok',$5 from u`, h.siteID, site, fmt.Sprintf("%040d", n), id, key)
	}
	upload(h.otherSite, 1, "Sibling")
	check("missing", "")
	upload(nil, 2, "Shared")
	check("resolved", "Shared")
	upload(h.siteID, 3, "Corrected")
	check("resolved", "Corrected")
	exec(`delete from app_debug_files where debug_id=$1 and site_id=$2`, id, h.siteID)
	check("resolved", "Shared")
	exec(`delete from app_debug_files where debug_id=$1 and site_id is null`, id)
	check("missing", "")
	if snapshot() != before {
		t.Fatal("preview changed event, issue or rollups")
	}
	exec(`delete from app_event_bodies where site_id=$1`, h.siteID)
	if code, _, _ := h.get(t, "viewer", path); code != 404 {
		t.Fatalf("expired: %d", code)
	}
}
