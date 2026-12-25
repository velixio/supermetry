package platformhttp_test

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
)

// Every resource whose URL has only its number answers a refusal alike, whether or not
// something has the number. A new resource of this kind belongs in this table.
func TestAnswersDoNotTellWhichNumbersExist(t *testing.T) {
	f := newProfileFixture(t)
	const unknown = 999_999
	for _, resource := range []struct {
		path, insert string
		readable     bool // there is a GET for members who can read reports
		public       bool // keys can use it, too
		ownersOnly   bool
	}{
		{path: "goals", insert: `insert into goals(site_id,kind,match,value,name) values ($1,'page','exact','/a','Goal') returning id`, public: true},
		{path: "funnels", insert: `insert into funnels(site_id,name,steps) values ($1,'Funnel','[{"type":"page","match":"exact","value":"/a"},{"type":"page","match":"exact","value":"/b"}]') returning id`, public: true},
		{path: "segments", insert: `insert into segments(site_id,name,filters) values ($1,'Segment','[]') returning id`, public: true},
		{path: "annotations", insert: `insert into annotations(site_id,day,text) values ($1,'2026-10-09','Note') returning id`, public: true},
		{path: "cohorts", insert: `insert into cohorts(site_id,name,definition) values ($1,'Cohort','{}') returning id`},
		{path: "links", insert: `insert into links(site_id,slug,name,destination) values ($1,'link-'||$1::integer::text,'Link','https://example.test/') returning id`, readable: true},
		{path: "tracking-pixels", insert: `insert into tracking_pixels(site_id,name,tag) values ($1,'Pixel','pixel') returning id`, readable: true},
		{path: "imports", insert: `insert into imports(site_id,source,file_name) values ($1,'plausible','export.zip') returning id`, ownersOnly: true},
	} {
		add := func(siteID int32) (id int64) {
			if err := f.pool.QueryRow(context.Background(), resource.insert, siteID).Scan(&id); err != nil {
				t.Fatalf("%s: %v", resource.path, err)
			}
			return id
		}
		own, foreign := add(f.siteID), add(f.foreignSite)
		check := func(actor, method, prefix string, number int64, want int) {
			t.Helper()
			answer := func(number string) string {
				response := f.request(t, actor, method, "/api/"+prefix+"/"+resource.path+"/"+number)
				if response.Code != want {
					t.Errorf("%s %s %s %s: status %d, want %d", actor, method, resource.path, number, response.Code, want)
				}
				return response.Body.String()
			}
			got := answer(fmt.Sprint(number))
			if want == http.StatusNotFound && !strings.Contains(got, `"code":"`) {
				t.Errorf("%s has no code: add its text to internal/problemcode/codes.json", got)
			}
			for _, other := range []string{fmt.Sprint(unknown), "abc"} {
				if want := answer(other); got != want {
					t.Errorf("%s %s %s: %s for a number in use and %s for %s", actor, method, resource.path, got, want, other)
				}
			}
		}
		otherSite := http.StatusNotFound
		if resource.ownersOnly {
			otherSite = http.StatusForbidden
		}
		check("owner", http.MethodDelete, "private", foreign, http.StatusNotFound)
		check("other-editor", http.MethodDelete, "private", own, otherSite)
		check("billing-only", http.MethodDelete, "private", own, http.StatusNotFound)
		check("viewer", http.MethodDelete, "private", own, http.StatusForbidden)
		check("viewer", http.MethodDelete, "private", foreign, http.StatusForbidden)
		if resource.readable {
			check("viewer", http.MethodGet, "private", foreign, http.StatusNotFound)
			check("restricted", http.MethodGet, "private", own, http.StatusNotFound)
		}
		if resource.public {
			check("write-key", http.MethodDelete, "public/v1", foreign, http.StatusNotFound)
			check("stats-key", http.MethodDelete, "public/v1", own, http.StatusForbidden)
			check("stats-key", http.MethodDelete, "public/v1", foreign, http.StatusForbidden)
			check("share", http.MethodDelete, "public/v1", own, http.StatusForbidden)
		}
		// Whoever has the right reaches it, so the refusals above were about a real one.
		if response := f.request(t, "admin", http.MethodDelete, fmt.Sprintf("/api/private/%s/%d", resource.path, own)); response.Code != http.StatusNoContent {
			t.Errorf("admin DELETE %s: status %d body %s", resource.path, response.Code, response.Body.String())
		}
	}
}
