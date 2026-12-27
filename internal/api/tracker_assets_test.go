package api_test

import (
	"bytes"
	"encoding/json"
	"net/http/httptest"
	"os/exec"
	"testing"

	"supermetry/internal/api"
	"supermetry/internal/config"
	"supermetry/internal/sites"
)

func TestTrackerUpgradeCache(t *testing.T) {
	for _, path := range []string{"/js/script.js", "/custom/tracker.js"} {
		router := api.NewRouter(api.Deps{Config: config.Config{TrackerPath: path}})
		get := func(url, etag string) *httptest.ResponseRecorder {
			r := httptest.NewRequest("GET", url, nil)
			r.Header.Set("If-None-Match", etag)
			w := httptest.NewRecorder()
			router.ServeHTTP(w, r)
			return w
		}
		core := get(path, "")
		full := get(path[:len(path)-3]+".full.js", "")
		upgrade := get(path+"?cache=1&full=1", core.Header().Get("ETag"))
		if upgrade.Code != 200 || !bytes.Equal(upgrade.Body.Bytes(), full.Body.Bytes()) || upgrade.Header().Get("ETag") != full.Header().Get("ETag") {
			t.Errorf("%s cached core upgrade returned %d, want fresh full asset", path, upgrade.Code)
		}
		if get(path+"?full=1", full.Header().Get("ETag")).Code != 304 || !bytes.Equal(get(path+"?full=0", "").Body.Bytes(), core.Body.Bytes()) {
			t.Error("wrong variant on revalidation")
		}
	}
}

func TestTrackerServedOptions(t *testing.T) {
	if _, err := exec.LookPath("bun"); err != nil {
		t.Skip("bun required for SDK runtime")
	}
	off := false
	disabled := sites.TrackerSettingsInput{Outbound: &off, Downloads: &off, Forms: &off, Vitals: &off, NotFound: &off, Clicks: &off}
	enabled := disabled
	enabled.Outbound, enabled.Downloads, enabled.Forms = nil, nil, nil
	router := newTestRouterWithSites(routerScriptSites{
		"abc123def456": {PublicID: "abc123def456", Tracker: disabled},
		"abc123def457": {PublicID: "abc123def457", Tracker: enabled},
	})
	assets := map[string]string{}
	for _, path := range []string{"/js/script.js", "/js/script.full.js", "/js/abc123def456.js", "/js/abc123def457.js"} {
		for _, suffix := range []string{"", "?full=1&", "?cache=1", "?full=1&cache=1"} {
			w := httptest.NewRecorder()
			router.ServeHTTP(w, httptest.NewRequest("GET", path+suffix, nil))
			if w.Code != 200 {
				t.Fatalf("%s: %d", path+suffix, w.Code)
			}
			assets[path+suffix] = w.Body.String()
		}
	}
	data, err := json.Marshal(assets)
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command("bun", "tracker_assets.js")
	cmd.Stdin = bytes.NewReader(data)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}
