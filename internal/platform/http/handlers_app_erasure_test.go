package platformhttp_test

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"supermetry/internal/appproduct"
	"supermetry/internal/db"
	"supermetry/internal/profileerasure"
	"supermetry/internal/shownerror"
)

func TestEraseAppUserWithInstallDeletesActiveDays(t *testing.T) {
	f := newAppKeyFixture(t)
	ctx := context.Background()
	secret := []byte("0123456789abcdef0123456789abcdef")
	if _, err := f.pool.Exec(ctx, `insert into app_hash_secrets(site_id,secret) values ($1,$2)`, f.siteID, secret); err != nil {
		t.Fatal(err)
	}
	if err := db.EnsureAppActiveDayPartitions(ctx, f.pool, time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC), time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)); err != nil {
		t.Fatal(err)
	}
	for _, install := range []string{"mine", "theirs"} {
		for _, day := range []string{"2026-10-10", "2026-10-11"} {
			if _, err := f.pool.Exec(ctx, `insert into app_active_day(site_id,day,visitor_id,events,screens,sessions,engagement_ms) values($1,$2,$3,0,1,1,0)`,
				f.siteID, day, appproduct.VisitorID(secret, install)); err != nil {
				t.Fatal(err)
			}
		}
	}
	path := fmt.Sprintf("/api/private/sites/%d/app/users/erase", f.siteID)
	res := f.request(t, "owner", http.MethodPost, path, `{"user_id":"alice","install_id":"mine"}`)
	if res.Code != http.StatusAccepted || !strings.Contains(res.Body.String(), `"install_active_days_deleted":2`) {
		t.Fatalf("erase = %d %s", res.Code, res.Body)
	}
	var left int
	if err := f.pool.QueryRow(ctx, `select count(*) from app_active_day where visitor_id = $1`, appproduct.VisitorID(secret, "theirs")).Scan(&left); err != nil || left != 2 {
		t.Fatalf("other install rows = %d %v", left, err)
	}
	if err := f.pool.QueryRow(ctx, `select count(*) from app_active_day where visitor_id = $1`, appproduct.VisitorID(secret, "mine")).Scan(&left); err != nil || left != 0 {
		t.Fatalf("erased install rows = %d %v", left, err)
	}
	if res := f.request(t, "viewer", http.MethodPost, path, `{"user_id":"alice","install_id":"theirs"}`); res.Code != http.StatusForbidden {
		t.Fatalf("viewer = %d", res.Code)
	}
}

func TestEraseAppUser(t *testing.T) {
	f := newAppKeyFixture(t)
	ctx := context.Background()
	if err := db.EnsureAppEventPartitions(ctx, f.pool, time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC), time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)); err != nil {
		t.Fatal(err)
	}
	secret := []byte("0123456789abcdef0123456789abcdef")
	if _, err := f.pool.Exec(ctx, `insert into app_hash_secrets(site_id,secret) values ($1,$2)`, f.siteID, secret); err != nil {
		t.Fatal(err)
	}
	hashOf := func(id string) []byte {
		h := hmac.New(sha256.New, secret)
		h.Write([]byte(id))
		return h.Sum(nil)
	}
	for _, e := range []struct{ id, user string }{{"a", "alice"}, {"b", "alice"}, {"c", "bob"}} {
		if _, err := f.pool.Exec(ctx, `insert into app_events(site_id,ts,received_at,event_id,kind,release,user_hash)
values ($1,'2026-10-12T10:00:00Z','2026-10-12T10:00:00Z',$2,'error','1.0',$3)`, f.siteID, e.id, hashOf(e.user)); err != nil {
			t.Fatal(err)
		}
		if _, err := f.pool.Exec(ctx, `insert into app_event_bodies(site_id,ts,event_id,body,size) values ($1,'2026-10-12T10:00:00Z',$2,'{}',2)`, f.siteID, e.id); err != nil {
			t.Fatal(err)
		}
	}
	path := fmt.Sprintf("/api/private/sites/%d/app/users/erase", f.siteID)
	body := `{"user_id":"alice"}`

	for _, actor := range []string{"viewer", "editor"} {
		if res := f.request(t, actor, http.MethodPost, path, body); res.Code != http.StatusForbidden {
			t.Fatalf("%s = %d", actor, res.Code)
		}
	}
	if res := f.request(t, "foreign-owner", http.MethodPost, path, body); res.Code != http.StatusNotFound {
		t.Fatalf("foreign owner = %d", res.Code)
	}
	for _, bad := range []string{`{}`, `{"user_id":" "}`, `{"user_id":"a","x":1}`, `nope`, `{"user_id":"\u0000"}`, `{"user_id":"alice","install_id":"\u0000"}`,
		`{"user_id":"","install_id":"i"}`, `{"user_id":" ","install_id":"i"}`, `{"install_id":""}`, `{"install_id":" "}`, `{"install_id":"\u0000"}`,
		`{"install_id":"` + strings.Repeat("a", 513) + `"}`} {
		if res := f.request(t, "owner", http.MethodPost, path, bad); res.Code != http.StatusBadRequest {
			t.Fatalf("body %q = %d", bad, res.Code)
		}
	}
	var untouched int
	if err := f.pool.QueryRow(ctx, `select count(*) from app_event_bodies`).Scan(&untouched); err != nil || untouched != 3 {
		t.Fatalf("rejected calls changed data: bodies=%d err=%v", untouched, err)
	}

	res := f.request(t, "owner", http.MethodPost, path, body)
	if res.Code != http.StatusAccepted {
		t.Fatalf("erase = %d %s", res.Code, res.Body)
	}
	var accepted struct {
		ID        int64  `json:"id"`
		Status    string `json:"status"`
		StatusURL string `json:"status_url"`
	}
	if err := json.Unmarshal(res.Body.Bytes(), &accepted); err != nil {
		t.Fatal(err)
	}
	wantURL := fmt.Sprintf("/api/private/sites/%d/app/users/erasures/%d", f.siteID, accepted.ID)
	if accepted.ID == 0 || accepted.Status != "pending" || accepted.StatusURL != wantURL || res.Header().Get("Location") != wantURL {
		t.Fatalf("accepted = %+v location=%q", accepted, res.Header().Get("Location"))
	}
	if again := f.request(t, "owner", http.MethodPost, path, body); again.Code != http.StatusAccepted || !strings.Contains(again.Body.String(), fmt.Sprintf(`"id":%d`, accepted.ID)) {
		t.Fatalf("repeat = %d %s, want the same request", again.Code, again.Body)
	}
	if err := f.pool.QueryRow(ctx, `select (select count(*) from app_event_bodies), (select count(*) from app_events where user_hash is not null)`).Scan(&untouched, new(int)); err != nil || untouched != 3 {
		t.Fatalf("request alone must not touch data: bodies=%d err=%v", untouched, err)
	}
	var stored string
	if err := f.pool.QueryRow(ctx, `select r::text from app_erasure_requests r where id=$1`, accepted.ID).Scan(&stored); err != nil || strings.Contains(stored, "alice") {
		t.Fatalf("stored row = %q err=%v", stored, err)
	}

	// Status: owner sees it, other roles and other orgs do not.
	if got := f.request(t, "owner", http.MethodGet, wantURL, ""); got.Code != http.StatusOK || !strings.Contains(got.Body.String(), `"status":"pending"`) {
		t.Fatalf("status = %d %s", got.Code, got.Body)
	}
	if got := f.request(t, "viewer", http.MethodGet, wantURL, ""); got.Code != http.StatusForbidden {
		t.Fatalf("viewer status = %d", got.Code)
	}
	if got := f.request(t, "foreign-owner", http.MethodGet, wantURL, ""); got.Code != http.StatusNotFound {
		t.Fatalf("foreign status = %d", got.Code)
	}
	otherSitePath := fmt.Sprintf("/api/private/sites/%d/app/users/erasures/%d", f.otherSite, accepted.ID)
	if got := f.request(t, "owner", http.MethodGet, otherSitePath, ""); got.Code != http.StatusNotFound {
		t.Fatalf("request id under another site = %d", got.Code)
	}
	if got := f.request(t, "owner", http.MethodGet, fmt.Sprintf("/api/private/sites/%d/app/users/erasures/abc", f.siteID), ""); got.Code != http.StatusNotFound {
		t.Fatalf("bad id = %d", got.Code)
	}

	// The worker finishes it: bodies gone, hash cleared, counts on the status, audit without the id.
	if _, err := f.pool.Exec(ctx, `update app_erasure_requests set created_at=created_at-interval '2 minutes'`); err != nil { // the last pass comes two minutes after the request
		t.Fatal(err)
	}
	if err := profileerasure.NewAppWorker(f.pool, profileerasure.NewAppStore(f.pool)).RunOnce(ctx); err != nil {
		t.Fatal(err)
	}
	got := f.request(t, "owner", http.MethodGet, wantURL, "")
	if got.Code != http.StatusOK || !strings.Contains(got.Body.String(), `"bodies_deleted":2`) {
		t.Fatalf("done status = %d %s", got.Code, got.Body)
	}
	if !strings.Contains(got.Body.String(), `"events_anonymized":2`) || !strings.Contains(got.Body.String(), `"status":"done"`) {
		t.Fatalf("done status = %s", got.Body)
	}
	var bodies, hashed int
	if err := f.pool.QueryRow(ctx, `select (select count(*) from app_event_bodies), (select count(*) from app_events where user_hash is not null)`).Scan(&bodies, &hashed); err != nil {
		t.Fatal(err)
	}
	if bodies != 1 || hashed != 1 {
		t.Fatalf("bodies=%d hashed=%d, want only bob's left", bodies, hashed)
	}
	var audits int
	var leaked bool
	if err := f.pool.QueryRow(ctx, `select count(*), coalesce(bool_or(metadata::text like '%alice%'),false) from audit_log where action='app.user_erased'`).Scan(&audits, &leaked); err != nil || audits != 1 || leaked {
		t.Fatalf("audits=%d leaked=%v err=%v", audits, leaked, err)
	}
}

func TestEraseAppInstallAlone(t *testing.T) {
	f := newAppKeyFixture(t)
	ctx := context.Background()
	path := fmt.Sprintf("/api/private/sites/%d/app/users/erase", f.siteID)
	type accepted struct {
		ID        int64  `json:"id"`
		Status    string `json:"status"`
		StatusURL string `json:"status_url"`
		Rows      *int64 `json:"install_active_days_deleted"`
	}
	erase := func() accepted {
		t.Helper()
		res := f.request(t, "owner", http.MethodPost, path, `{"install_id":"mine"}`)
		var got accepted
		if err := json.Unmarshal(res.Body.Bytes(), &got); err != nil || res.Code != http.StatusAccepted || got.ID == 0 || got.Rows == nil || res.Header().Get("Location") != got.StatusURL {
			t.Fatalf("erase = %d %s (Location %q)", res.Code, res.Body, res.Header().Get("Location"))
		}
		if status := f.request(t, "owner", http.MethodGet, got.StatusURL, ""); status.Code != http.StatusOK || !strings.Contains(status.Body.String(), `"status":"`+got.Status+`"`) {
			t.Fatalf("status = %d %s, want %s", status.Code, status.Body, got.Status)
		}
		return got
	}
	requests := func() (users, installs int) {
		t.Helper()
		if err := f.pool.QueryRow(ctx, `select (select count(*) from app_erasure_requests),(select count(*) from profile_erasure_requests)`).Scan(&users, &installs); err != nil {
			t.Fatal(err)
		}
		return
	}

	// The project has no secret yet. An event of the install can still be on its way.
	var secrets int
	if err := f.pool.QueryRow(ctx, `select count(*) from app_hash_secrets where site_id=$1`, f.siteID).Scan(&secrets); err != nil || secrets != 0 {
		t.Fatalf("%d secrets, %v; want none", secrets, err)
	}
	first := erase()
	if first.Status != "pending" || first.StatusURL != fmt.Sprintf("/api/private/erasures/%d", first.ID) {
		t.Fatalf("accepted = %+v", first)
	}
	if again := erase(); again.ID != first.ID {
		t.Fatalf("repeat = %+v, want request %d", again, first.ID)
	}
	if users, installs := requests(); users != 0 || installs != 1 {
		t.Fatalf("%d user and %d install erasures, want one of the install", users, installs)
	}
	// The answer has the fields of a user's erasure, also in the second pass.
	// The answer shows an error that it does not know in general words.
	if _, err := f.pool.Exec(ctx, `update profile_erasure_requests set status='settling',
		last_error='delete replay blob "replay/1/2026-10-09/987654.gz": remove /var/lib/supermetry/replays: permission denied'`); err != nil {
		t.Fatal(err)
	}
	var fields map[string]any
	if err := json.Unmarshal(f.request(t, "owner", http.MethodPost, path, `{"install_id":"mine"}`).Body.Bytes(), &fields); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"created_at", "completed_at", "last_error"} {
		if _, ok := fields[name]; !ok {
			t.Errorf("install alone: no %s in %v", name, fields)
		}
	}
	for name, want := range map[string]any{"status": "running", "bodies_deleted": 0.0, "events_anonymized": 0.0, "attempts": 0.0, "last_error": shownerror.Text,
		"status_url": first.StatusURL, "install_status_url": first.StatusURL} {
		if fields[name] != want {
			t.Errorf("install alone: %s = %v, want %v", name, fields[name], want)
		}
	}
	// With both IDs, the answer is the user's erasure and names the install's too.
	both := f.request(t, "owner", http.MethodPost, path, `{"user_id":"alice","install_id":"mine"}`)
	if body := both.Body.String(); both.Code != http.StatusAccepted || !strings.Contains(body, `"install_status_url":"`+first.StatusURL+`"`) || !strings.Contains(body, `/app/users/erasures/`) || !strings.Contains(body, `"bodies_deleted":0`) {
		t.Fatalf("both = %d %s", both.Code, body)
	}
	if user := f.request(t, "owner", http.MethodPost, path, `{"user_id":"alice"}`); strings.Contains(user.Body.String(), "install_") {
		t.Fatalf("user alone = %s", user.Body)
	}
	// The erasure of an install with the same ID, still under way, is part of it.
	if user := f.request(t, "owner", http.MethodPost, path, `{"user_id":"mine"}`); !strings.Contains(user.Body.String(), `"install_status_url":"`+first.StatusURL+`"`) || !strings.Contains(user.Body.String(), `"status_url":"/api/private/sites/`) {
		t.Fatalf("user with the ID of the install = %s", user.Body)
	}
	if _, err := f.pool.Exec(ctx, `update profile_erasure_requests set status='done',completed_at=now()`); err != nil {
		t.Fatal(err)
	}
	if user := f.request(t, "owner", http.MethodPost, path, `{"user_id":"mine"}`); strings.Contains(user.Body.String(), "install_") {
		t.Fatalf("user after the install's erasure = %s", user.Body)
	}
	for actor, code := range map[string]int{"viewer": http.StatusForbidden, "editor": http.StatusForbidden, "foreign-owner": http.StatusNotFound} {
		if res := f.request(t, actor, http.MethodPost, path, `{"install_id":"mine"}`); res.Code != code {
			t.Errorf("%s = %d, want %d", actor, res.Code, code)
		}
	}
}
