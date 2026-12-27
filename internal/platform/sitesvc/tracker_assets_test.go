package sitesvc

import (
	"bytes"
	"net/http/httptest"
	"testing"

	"supermetry/internal/api"
	"supermetry/internal/config"
	"supermetry/internal/sites"
)

func TestSavedTrackerSettingsSurviveFullUpgrade(t *testing.T) {
	service, registry, owner, _ := newSites(t)
	site, err := service.Create(t.Context(), owner, CreateInput{Name: "Blog", Hosts: []string{"blog.example"}, Timezone: "UTC", RetentionDays: 30, RevenueCurrency: "USD"})
	if err != nil {
		t.Fatal(err)
	}
	router := api.NewRouter(api.Deps{Config: config.Config{TrackerPath: "/js/script.js"}, Sites: registry})
	get := func(path string) []byte {
		w := httptest.NewRecorder()
		router.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		if w.Code != 200 {
			t.Fatalf("%s: %d", path, w.Code)
		}
		return w.Body.Bytes()
	}
	path := "/js/" + site.PublicID + ".js"
	before := get(path)
	off := false
	settings := sites.TrackerSettingsInput{Outbound: &off, Downloads: &off, Forms: &off, Vitals: &off, NotFound: &off, Clicks: &off}
	if _, err := service.Update(t.Context(), owner, site.ID, SitePatch{Tracker: &settings}); err != nil {
		t.Fatal(err)
	}
	core := get(path)
	full := get(path + "?full=1")
	if bytes.Equal(core, before) || !bytes.HasSuffix(core, get("/js/script.js")) || !bytes.HasSuffix(full, get("/js/script.js?full=1")) {
		t.Fatal("site did not switch to core and upgrade to the full tracker")
	}
	for _, name := range []string{"forms", "outbound", "downloads"} {
		if !bytes.Contains(full, []byte("d."+name+`="false"`)) {
			t.Errorf("%s restriction missing after upgrade", name)
		}
	}
}
