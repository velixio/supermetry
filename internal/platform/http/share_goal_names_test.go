package platformhttp_test

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
	"time"

	"supermetry/internal/api"
	"supermetry/internal/db"
	"supermetry/internal/platform/authz"
	platformhttp "supermetry/internal/platform/http"
	"supermetry/internal/platform/shares"
	"supermetry/internal/platform/store"
	coresites "supermetry/internal/sites"
	"supermetry/internal/testpg"
)

func TestSharedGoalNames(t *testing.T) {
	pool, _ := testpg.New(t)
	ctx := context.Background()
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	var userID, orgID, goalID, foreignID int64
	var siteID, otherID int32
	insert := func(into any, sql string, args ...any) {
		t.Helper()
		if err := pool.QueryRow(ctx, sql, args...).Scan(into); err != nil {
			t.Fatal(err)
		}
	}
	insert(&userID, `insert into users(email,name,password_hash) values ('goal-names@example.test','Owner','hash') returning id`)
	insert(&orgID, `insert into orgs(name,slug) values ('Goal names','goal-names') returning id`)
	insert(&siteID, `insert into sites(org_id,public_id,name,timezone,retention_class) values ($1,'goalnames001','One','UTC',30) returning id`, orgID)
	insert(&otherID, `insert into sites(org_id,public_id,name,timezone,retention_class) values ($1,'goalnames002','Two','UTC',30) returning id`, orgID)
	insert(&goalID, `insert into goals(site_id,kind,match,value,name,prop_key,prop_value) values ($1,'event','exact','private_signup','Sign-up','private_plan','private_gold') returning id`, siteID)
	insert(&foreignID, `insert into goals(site_id,kind,match,value,name) values ($1,'event','exact','x','Other project') returning id`, otherID)
	if _, err := pool.Exec(ctx, `insert into memberships(org_id,user_id,role) values ($1,$2,'owner')`, orgID, userID); err != nil {
		t.Fatal(err)
	}
	data := &store.Store{Pool: pool}
	service := shares.New(data, []byte("0123456789abcdef0123456789abcdef"))
	owner := authz.Principal{UserID: userID, OrgID: orgID, Role: authz.RoleOwner}
	viewer := authz.Principal{UserID: userID, OrgID: orgID, Role: authz.RoleViewer}
	// The answer is the same object each time, as an answer from a cache may be.
	answer := api.QueryResponse{Columns: []string{"goal", "conversions"}, Totals: map[string]float64{}, Meta: api.QueryMeta{SourcesUsed: []string{}}, Rows: []map[string]any{
		{"goal": fmt.Sprint(goalID), "conversions": 3.0},
		{"goal": fmt.Sprint(foreignID), "conversions": 2.0}, // no goal of this project
		{"goal": "999999", "conversions": 1.0},              // deleted
	}}
	handler := platformhttp.New(platformhttp.Deps{
		Authenticator: actorAuthenticator{"owner": owner, "viewer": viewer}, Store: data, Shares: service,
		Query: &recordingShareQuery{answer: func(api.QueryRequest) (api.QueryResponse, error) { return answer, nil }},
		Now:   func() time.Time { return time.Date(2026, 10, 12, 12, 0, 0, 0, time.UTC) },
		Sites: siteRegistry{
			siteID:  coresites.Site{ID: siteID, OrgID: orgID, PublicID: "goalnames001", TZ: time.UTC},
			otherID: coresites.Site{ID: otherID, OrgID: orgID, PublicID: "goalnames002", TZ: time.UTC},
		},
	})
	sharesPath := "/api/private/sites/" + stringID(siteID) + "/shares"
	section := func(slug, name string) (int, string) {
		t.Helper()
		got := httptest.NewRecorder()
		handler.ServeHTTP(got, httptest.NewRequest(http.MethodPost, "/api/private/share/"+slug+"/query", strings.NewReader(`{"section":"`+name+`"}`)))
		if !strings.Contains(got.Header().Get("Cache-Control"), "no-store") || strings.Contains(got.Body.String(), "private_") {
			t.Fatalf("shared section was cacheable or contained a goal definition")
		}
		return got.Code, got.Body.String()
	}
	type link struct {
		Slug  string `json:"slug"`
		Share struct {
			ID     int64           `json:"id"`
			Config json.RawMessage `json:"config"`
		} `json:"share"`
	}
	create := func(more string) link {
		t.Helper()
		got := requestAs(t, handler, "owner", http.MethodPost, sharesPath, `{"config":{"sections":["kpis","goals","pages"],"date":{"mode":"rolling","days":7,"max_days":7},"theme":"light","embed":{"enabled":false}`+more+`}}`)
		var out link
		if err := json.Unmarshal(got.Body.Bytes(), &out); err != nil || got.Code != http.StatusCreated {
			t.Fatalf("create status %d, decode error %v", got.Code, err)
		}
		return out
	}
	patch := func(actor string, id int64, body string, want int) {
		t.Helper()
		if got := requestAs(t, handler, actor, http.MethodPatch, sharesPath+"/"+stringID64(id), body); got.Code != want {
			t.Fatalf("patch %s as %s = %d %s, want %d", body, actor, got.Code, got.Body, want)
		}
	}
	audits := func(id int64, action string) []string {
		t.Helper()
		var out []string
		insert(&out, `select coalesce(array_agg(metadata::text order by id),'{}') from audit_log where action=$1 and target_type='shared_link' and target_id=$2`, action, id)
		return out
	}

	off := create("")
	code, plain := section(off.Slug, "goals")
	if code != http.StatusOK || strings.Contains(plain, "goal_name") || strings.Contains(plain, "Sign-up") || strings.Contains(string(off.Share.Config), "goal_name") {
		t.Fatalf("a new link: %d %s, config %s", code, plain, off.Share.Config)
	}

	patch("owner", off.Share.ID, `{"show_goal_names":true}`, http.StatusNoContent)
	code, named := section(off.Slug, "goals")
	var got api.QueryResponse
	if err := json.Unmarshal([]byte(named), &got); err != nil || code != http.StatusOK {
		t.Fatalf("goals = %d %s", code, named)
	}
	want := []map[string]any{
		{"goal": fmt.Sprint(goalID), "goal_name": "Sign-up", "conversions": 3.0},
		{"goal": fmt.Sprint(foreignID), "conversions": 2.0},
		{"goal": "999999", "conversions": 1.0},
	}
	if !reflect.DeepEqual(got.Rows, want) || fmt.Sprint(got.Columns) != "[goal goal_name conversions]" {
		t.Errorf("with names: columns %v, rows %v", got.Columns, got.Rows)
	}
	if _, pages := section(off.Slug, "pages"); strings.Contains(pages, "goal_name") {
		t.Errorf("another section has names: %s", pages)
	}
	if listed := requestAs(t, handler, "owner", http.MethodGet, sharesPath, "").Body.String(); !strings.Contains(listed, `"show_goal_names":true`) {
		t.Errorf("list = %s", listed)
	}

	// The same value again changes nothing. The expiry alone keeps the switch.
	patch("owner", off.Share.ID, `{"show_goal_names":true}`, http.StatusNoContent)
	patch("owner", off.Share.ID, `{"expires_in_days":30}`, http.StatusNoContent)
	if _, again := section(off.Slug, "goals"); again != named {
		t.Errorf("after a change of the expiry: %s", again)
	}
	patch("owner", off.Share.ID, `{"show_goal_names":false,"expires_in_days":null}`, http.StatusNoContent)
	if _, again := section(off.Slug, "goals"); again != plain {
		t.Errorf("switched off again: %s, before %s", again, plain)
	}
	site := fmt.Sprintf(`"site_id": %d`, siteID)
	if got := audits(off.Share.ID, "share.settings_changed"); len(got) != 2 ||
		got[0] != `{"changes": [{"new": true, "old": false, "setting": "show_goal_names"}], `+site+`}` ||
		got[1] != `{"changes": [{"new": false, "old": true, "setting": "show_goal_names"}], `+site+`}` {
		t.Errorf("audit entries %q", got)
	}
	if got := audits(off.Share.ID, "share.expiry_changed"); len(got) != 2 {
		t.Errorf("entries for the expiry %q", got)
	}

	patch("owner", off.Share.ID, `{}`, http.StatusBadRequest)
	patch("owner", off.Share.ID, `{"show_goal_names":"yes"}`, http.StatusBadRequest)
	patch("owner", off.Share.ID, `{"show_goal_names":true,"expires_in_days":3}`, http.StatusBadRequest)
	patch("viewer", off.Share.ID, `{"show_goal_names":true}`, http.StatusForbidden)
	if got := requestAs(t, handler, "owner", http.MethodPatch, "/api/private/sites/"+stringID(otherID)+"/shares/"+stringID64(off.Share.ID), `{"show_goal_names":true}`); got.Code != http.StatusNotFound {
		t.Errorf("by another project = %d", got.Code)
	}
	if _, again := section(off.Slug, "goals"); again != plain {
		t.Errorf("a refused change had an effect: %s", again)
	}

	// Links from before the switch, with the oldest form of the settings.
	if _, err := pool.Exec(ctx, `update shared_links set config='{}' where id=$1`, off.Share.ID); err != nil {
		t.Fatal(err)
	}
	patch("owner", off.Share.ID, `{"show_goal_names":true}`, http.StatusNoContent)
	info, err := service.ResolveShare(ctx, off.Slug, "")
	legacy := shares.LegacyConfig()
	legacy.ShowGoalNames = true
	if err != nil || !reflect.DeepEqual(info.Config, legacy) {
		t.Errorf("config = %+v %v, want %+v", info.Config, err, legacy)
	}
	if code, _ := section(off.Slug, "goals"); code != http.StatusForbidden {
		t.Errorf("the goals of a link without that section = %d", code)
	}

	on := create(`,"show_goal_names":true`)
	other := create("")
	patch("owner", other.Share.ID, `{"expires_in_days":90}`, http.StatusNoContent)
	if _, body := section(other.Slug, "goals"); body != plain {
		t.Errorf("a different link after an expiry-only change: %s", body)
	}
	if _, body := section(on.Slug, "goals"); body != named {
		t.Errorf("a link made with names: %s", body)
	}
	export := httptest.NewRecorder()
	handler.ServeHTTP(export, httptest.NewRequest(http.MethodPost, "/api/private/share/"+on.Slug+"/query?format=csv", strings.NewReader(`{"section":"goals"}`)))
	if export.Code != http.StatusForbidden || strings.Contains(export.Body.String(), "Sign-up") {
		t.Errorf("shared export = %d %s", export.Code, export.Body)
	}
	if got := audits(on.Share.ID, "share.created"); len(got) != 1 || !strings.Contains(got[0], `"show_goal_names": true`) {
		t.Errorf("entry %q", got)
	}
	if _, err := pool.Exec(ctx, `update goals set name='Registration' where id=$1`, goalID); err != nil {
		t.Fatal(err)
	}
	if _, body := section(on.Slug, "goals"); body != strings.Replace(named, "Sign-up", "Registration", 1) {
		t.Errorf("after rename: %s", body)
	}
	if _, err := pool.Exec(ctx, `delete from goals where id=$1`, goalID); err != nil {
		t.Fatal(err)
	}
	if code, body := section(on.Slug, "goals"); code != http.StatusOK || strings.Contains(body, `"goal_name":`) || !strings.Contains(body, fmt.Sprintf(`"goal":"%d"`, goalID)) {
		t.Errorf("after deletion: %d %s", code, body)
	}
	// A password and the end of a link count as before.
	if _, err := pool.Exec(ctx, `update shared_links set password_hash='x' where id=$1`, on.Share.ID); err != nil {
		t.Fatal(err)
	}
	if code, body := section(on.Slug, "goals"); code != http.StatusUnauthorized || strings.Contains(body, "Sign-up") {
		t.Errorf("without the password = %d %s", code, body)
	}
	if _, err := pool.Exec(ctx, `update shared_links set password_hash=null, expires_at=now()-interval '1 day' where id=$1`, on.Share.ID); err != nil {
		t.Fatal(err)
	}
	if code, body := section(on.Slug, "goals"); code != http.StatusNotFound || strings.Contains(body, "Sign-up") {
		t.Errorf("expired = %d %s", code, body)
	}
}
