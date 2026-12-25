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

	"supermetry/internal/api"
	"supermetry/internal/ingest"
)

func TestOpenErasuresOfAProject(t *testing.T) {
	f := newProfileFixture(t)
	ctx := context.Background()
	path := fmt.Sprintf("/api/private/sites/%d/erasures", f.siteID)
	list := func(query string) api.OpenProfileErasureList {
		t.Helper()
		response := f.request(t, "admin", http.MethodGet, path+query)
		if response.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
		}
		var result api.OpenProfileErasureList
		if err := json.Unmarshal(response.Body.Bytes(), &result); err != nil {
			t.Fatal(err)
		}
		return result
	}
	if empty := f.request(t, "owner", http.MethodGet, path); strings.TrimSpace(empty.Body.String()) != `{"data":[],"next_cursor":null}` {
		t.Fatalf("without a deletion: %d %s", empty.Code, empty.Body.String())
	}

	deleted := f.request(t, "owner", http.MethodDelete, fmt.Sprintf("/api/private/profiles/%d", f.profileID))
	if deleted.Code != http.StatusAccepted {
		t.Fatal(deleted.Code, deleted.Body.String())
	}
	fresh := list("").Data
	if len(fresh) != 1 || fresh[0].Status != "pending" || fresh[0].LastAttemptAt != nil || fresh[0].NextAttemptAt != nil || !fresh[0].Left.ProfileAndVisits || fresh[0].Left.LinkedApp != nil {
		t.Fatalf("a new deletion: %+v", fresh)
	}

	var app int32
	if err := f.pool.QueryRow(ctx, `insert into sites(org_id,public_id,name,timezone,retention_class,kind) select org_id,'profiles0009','App','UTC',30,'app' from sites where id=$1 returning id`, f.siteID).Scan(&app); err != nil {
		t.Fatal(err)
	}
	add := func(siteID int32, number int, status, lastError string, linked any) (id int64) {
		t.Helper()
		if err := f.pool.QueryRow(ctx, `
			insert into profile_erasure_requests(site_id,profile_id,external_hash,requested_by,status,attempts,last_error,settle_after,completed_at,linked_app_id,linked_app_hash,linked_app_events_anonymized)
			values ($1,7654321,sha256($2::text::bytea),'user:1',$3,case when $4='' then 0 else 3 end,nullif($4,''),
				case when $3 in ('pending','settling') then now()+interval '1 hour' end,case when $3='done' then now() end,
				$5::integer,case when $5::integer is not null then sha256('secret-person') end,case when $3='failed' then 0 end) returning id`,
			siteID, strconv.Itoa(number), status, lastError, linked).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	const (
		oldStorage = `the old storage of the recordings was not cleaned: input/output error (if that storage is gone for good, choose "Stop using the old storage" in the replay storage settings)`
		// What an older server stores that runs beside this one.
		ofOlderServer = `delete replay blob "replay/1/2026-10-09/987654.gz": remove /var/lib/supermetry/replays/replay/1/2026-10-09/987654.gz: permission denied`
		generic       = "an internal error; the server log has the details"
	)
	waiting := add(f.siteID, 1, "pending", oldStorage, app)
	add(f.siteID, 2, "done", "", nil)
	failed := add(f.siteID, 3, "failed", ofOlderServer, app)
	settling := add(f.siteID, 4, "settling", "", nil)
	running := add(f.siteID, 5, "running", "", nil)
	foreign := add(f.foreignSite, 6, "failed", "of someone else", nil)
	other := add(f.disabledID, 7, "failed", "of another project", nil)
	if _, err := f.pool.Exec(ctx, `insert into profile_erasure_blobs(request_id,blob_key,deletions,deleted_at) values
		($1,'replay/1/2026-10-09/987654.gz',0,null),($1,'replay/1/2026-10-09/987655.gz',0,null),($1,'replay/1/2026-10-09/987656.gz',1,null),($1,'replay/1/2026-10-09/987657.gz',4,now())`, waiting); err != nil {
		t.Fatal(err)
	}

	all := list("").Data
	if len(all) != 5 {
		t.Fatalf("%d deletions, want 5: %+v", len(all), all)
	}
	byID := map[int64]api.OpenProfileErasure{}
	for _, item := range all {
		byID[item.Id] = item
	}
	if got := byID[waiting]; got.Status != "pending" || got.LastError == nil || *got.LastError != oldStorage || got.LastAttemptAt == nil || got.NextAttemptAt == nil ||
		got.Left.ProfileAndVisits || got.Left.Recordings != 2 || got.Left.LinkedApp == nil || *got.Left.LinkedApp != "not_started" {
		t.Errorf("a waiting deletion: %+v", got)
	}
	if got := byID[failed]; got.Status != "failed" || got.NextAttemptAt != nil || got.LastError == nil || *got.LastError != generic || got.Left.LinkedApp == nil || *got.Left.LinkedApp != "started" {
		t.Errorf("a failed deletion: %+v", got)
	}
	if got := byID[settling]; got.Status != "settling" || got.NextAttemptAt == nil || got.LastAttemptAt == nil || got.Left.Recordings != 0 {
		t.Errorf("a deletion before its last check: %+v", got)
	}
	if got := byID[running]; got.Status != "running" || got.NextAttemptAt != nil {
		t.Errorf("a running deletion: %+v", got)
	}

	// Nothing leads to the person.
	body := f.request(t, "owner", http.MethodGet, path).Body.String()
	for _, secret := range []string{"user-123", "person@example.test", "7654321", "profile_id", "hash", "98765", "replay/", "/var/lib", "requested_by"} {
		if strings.Contains(body, secret) {
			t.Errorf("%q is in the answer: %s", secret, body)
		}
	}

	one := f.request(t, "owner", http.MethodGet, fmt.Sprintf("/api/private/erasures/%d", failed)).Body.String()
	if !strings.Contains(one, generic) || strings.Contains(one, "98765") || strings.Contains(one, "/var/lib") {
		t.Errorf("the status of the failed deletion: %s", one)
	}

	var paged []int64
	for cursor := ""; ; {
		page := list("?limit=2" + cursor)
		for _, item := range page.Data {
			paged = append(paged, item.Id)
		}
		if page.NextCursor == nil {
			break
		}
		cursor = "&cursor=" + *page.NextCursor
	}
	if want := fmt.Sprint([]int64{fresh[0].Id, waiting, failed, settling, running}); fmt.Sprint(paged) != want {
		t.Errorf("pages have %v, want %s", paged, want)
	}

	if got := f.request(t, "owner", http.MethodPost, fmt.Sprintf("/api/private/erasures/%d/retry", failed)); got.Code != http.StatusOK {
		t.Fatalf("retry: %d %s", got.Code, got.Body.String())
	}
	for _, item := range list("").Data {
		if item.Id == failed && (item.Status != "pending" || item.LastError != nil || item.LastAttemptAt != nil || item.NextAttemptAt != nil) {
			t.Errorf("after the retry: %+v", item)
		}
	}

	// The server has a list of its own of the routes that it passes on.
	router := api.NewRouter(api.Deps{Platform: f.handler, RateLimiter: ingest.NewTokenBuckets(0, 1000), PrivateAuth: anyPrivateAuth{}})
	request := httptest.NewRequest(http.MethodGet, path, nil)
	request.Header.Set("X-Test-Actor", "owner")
	response := httptest.NewRecorder()
	if router.ServeHTTP(response, request); response.Code != http.StatusOK || !strings.Contains(response.Body.String(), fmt.Sprintf(`"id":%d,`, waiting)) {
		t.Errorf("through the router: %d %s", response.Code, response.Body.String())
	}

	for _, test := range []struct {
		actor, path string
		want        int
	}{
		{"owner", path, http.StatusOK},
		{"editor", path, http.StatusForbidden},
		{"viewer", path, http.StatusForbidden},
		{"", path, http.StatusUnauthorized},
		{"billing-only", path, http.StatusNotFound},
		{"restricted", path, http.StatusNotFound},
		{"owner", fmt.Sprintf("/api/private/sites/%d/erasures", f.foreignSite), http.StatusNotFound},
		{"owner", "/api/private/sites/999999/erasures", http.StatusNotFound},
		{"owner", path + "?limit=101", http.StatusBadRequest},
		{"owner", path + "?limit=0", http.StatusBadRequest},
		{"owner", path + "?cursor=x", http.StatusBadRequest},
	} {
		response := f.request(t, test.actor, http.MethodGet, test.path)
		if response.Code != test.want {
			t.Errorf("%s %s: status %d, want %d", test.actor, test.path, response.Code, test.want)
		}
		if strings.Contains(response.Body.String(), "someone else") || strings.Contains(response.Body.String(), "another project") {
			t.Errorf("%s %s shows a deletion of another project (%d, %d): %s", test.actor, test.path, foreign, other, response.Body.String())
		}
	}
}
