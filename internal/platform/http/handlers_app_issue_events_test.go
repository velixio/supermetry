package platformhttp_test

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"testing"
)

func TestAppIssueEventsPageOverHTTP(t *testing.T) {
	f := newAppIssuesFixture(t)
	if _, err := f.pool.Exec(context.Background(), `
insert into app_events(site_id,ts,received_at,event_id,issue_id,kind,release,platform,occurrences,install_hash,user_hash)
select $1, timestamptz '2026-10-12 08:00+00' + g * interval '1 second', now(), 'n' || g, $2, 'crash', '1.0.0', 'linux', 1, sha256('A'), sha256('A')
from generate_series(1, 4) g`, f.siteID, f.crashIssue); err != nil {
		t.Fatal(err)
	}
	ids := func(page map[string]any) string {
		var out []string
		for _, e := range page["events"].([]any) {
			out = append(out, e.(map[string]any)["event_id"].(string))
		}
		return strings.Join(out, " ")
	}
	first := f.json(t, "viewer", http.MethodGet, f.path("/events?limit=3"), ``, http.StatusOK)
	if got := ids(first); got != "c1 n4 n3" {
		t.Fatalf("first page = %s", got)
	}
	cursor, _ := first["next_cursor"].(string)
	last := f.json(t, "viewer", http.MethodGet, f.path("/events?limit=3&cursor="+url.QueryEscape(cursor)), ``, http.StatusOK)
	if got := ids(last); got != "n2 n1" || last["next_cursor"] != nil {
		t.Fatalf("last page = %s, next %v", got, last["next_cursor"])
	}
	if got := ids(f.json(t, "viewer", http.MethodGet, f.path("/events?limit=1&order=oldest"), ``, http.StatusOK)); got != "n1" {
		t.Fatalf("oldest = %s", got)
	}
	for _, key := range []string{"install_hash", "user_hash", "session_hash"} {
		if _, ok := first["events"].([]any)[0].(map[string]any)[key]; ok {
			t.Errorf("the page exposes %s", key)
		}
	}

	for _, query := range []string{"limit=0", "limit=51", "limit=x", "order=random", "cursor=%2A", "from=nope&to=nope"} {
		if res := f.request(t, "viewer", http.MethodGet, f.path("/events?"+query), ``); res.Code != http.StatusBadRequest {
			t.Errorf("%s = %d, want 400", query, res.Code)
		}
	}
	// Another organisation, and an issue of another site through this site's path.
	if res := f.request(t, "foreign-owner", http.MethodGet, f.path("/events"), ``); res.Code != http.StatusNotFound {
		t.Errorf("foreign organisation = %d, want 404", res.Code)
	}
	var foreign int64
	if err := f.pool.QueryRow(context.Background(), `insert into app_issues(site_id,fingerprint,kind,first_seen,last_seen) values($1,'zz','crash',now(),now()) returning id`, f.otherSite).Scan(&foreign); err != nil {
		t.Fatal(err)
	}
	if res := f.request(t, "owner", http.MethodGet, fmt.Sprintf("/api/private/sites/%d/app/issues/%d/events", f.siteID, foreign), ``); res.Code != http.StatusNotFound {
		t.Errorf("other site's issue = %d, want 404", res.Code)
	}
}
