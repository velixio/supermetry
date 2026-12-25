package ingest_test

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"testing"

	"supermetry/internal/dict"
	"supermetry/internal/privacy"
	"supermetry/internal/testpg"
)

// Every way to send something, with a different text in each field. A server
// posts the same body to the same address, with the visitor's browser name.
var keptTextBodies = map[string]string{
	"pageview":   `{"site":"abc123","name":"pageview",%s}`,
	"event":      `{"site":"abc123","name":"Signup",%s,"props":{"zzpropkey":"zzpropvalue"}}`,
	"engagement": `{"site":"abc123","name":"engagement",%s,"engagement_ms":4000,"scroll_pct":50}`,
	"purchase":   `{"site":"abc123","name":"Purchase",%s,"revenue":{"amount":"12.50","currency":"USD"},"props":{"zzpropkey":"zzpropvalue"}}`,
	"identify":   `{"site":"abc123","name":"identify",%s,"profile_id":"zzprofile","traits":{"zztrait":"zztraitvalue"}}`,
	"heatmap":    `{"site":"abc123","name":"heatmap",%s,"doc_h":2000,"vw":1000,"clicks":[[100,100]]}`,
}

const keptTextFields = `"url":"https://supermetry.com/zzpath?utm_source=zzutmsource&utm_medium=zzutmmedium&utm_campaign=zzcampaign&utm_content=zzcontent&utm_term=zzterm&zzquery=1#zzfragment","referrer":"https://zzreferrer.example/zzreferrerpath?zzreferrerquery=1"`

func TestTextsAVisitMayNotKeepAreStoredNowhere(t *testing.T) {
	campaign := []string{"zzutmsource", "zzutmmedium", "zzcampaign", "zzcontent", "zzterm"}
	visitor := []string{"zzreferrer", "zzpropkey", "zzpropvalue", "zzprofile", "zztrait"}
	never := []string{"zzquery", "zzfragment", "zzreferrerquery"}
	for _, mode := range []struct {
		name     string
		mode     privacy.Mode
		profiles bool
		absent   []string
		path     string
	}{
		{"anonymous", privacy.Anonymous, false, slices.Concat(campaign, visitor, never, []string{"zzpath"}), "/[redacted]"},
		{"anonymous, profiles on", privacy.Anonymous, true, slices.Concat(campaign, visitor, never, []string{"zzpath"}), "/[redacted]"},
		{"profiles off", privacy.Identified, false, slices.Concat(campaign, visitor, never), "/zzpath"},
	} {
		for kind, body := range keptTextBodies {
			t.Run(mode.name+"/"+kind, func(t *testing.T) {
				f := newHandlerFixture(t, 32, nil)
				seedProfileSite(t, f.pool)
				f.h.TrackingMode = mode.mode
				setHeatmapsEnabled(t, f, true)
				setProfilesEnabled(t, f, mode.profiles)
				// An engagement ping needs a visit it belongs to.
				for _, send := range []string{keptTextBodies["pageview"], body} {
					if rr := post(t, f.h, fmt.Sprintf(send, keptTextFields), testUA, "198.51.100.7:5555"); rr.Code != http.StatusAccepted {
						t.Fatalf("status = %d", rr.Code)
					}
				}
				f.stop(t)
				for _, text := range mode.absent {
					if tables := testpg.TablesWithText(t, f.pool, text); len(tables) != 0 {
						t.Errorf("%s is stored in %v", text, tables)
					}
				}
				var rows int
				if err := f.pool.QueryRow(context.Background(), `select count(*) from dict where kind=any($1)`,
					[]int16{int16(dict.Referrer), int16(dict.Source), int16(dict.Medium), int16(dict.Campaign), int16(dict.UTMContent), int16(dict.UTMTerm), int16(dict.PropKey)}).Scan(&rows); err != nil {
					t.Fatal(err)
				}
				if rows != 0 {
					t.Errorf("%d dictionary entries say where the visit came from", rows)
				}
				// What the reports need is still there.
				var entry string
				var events int
				if err := f.pool.QueryRow(context.Background(), `select (select value from dict where kind=$1 and id=s.entry_path),(select count(*) from events) from sessions s`, dict.Path).Scan(&entry, &events); err != nil {
					t.Fatal(err)
				}
				if entry != mode.path || events == 0 {
					t.Errorf("entry page %q, %d events", entry, events)
				}
				if kind == "event" || kind == "purchase" {
					var name string
					if err := f.pool.QueryRow(context.Background(), `select d.value from events e join dict d on d.kind=$1 and d.id=e.name_id where e.kind=1`, dict.EventName).Scan(&name); err != nil {
						t.Fatal(err)
					}
					if want := map[string]string{"event": "Signup", "purchase": "Purchase"}[kind]; name != want {
						t.Errorf("event name %q, want %q", name, want)
					}
				}
			})
		}
	}
}

func TestVisitWithProfilesOnKeepsWhereItCameFrom(t *testing.T) {
	f := newHandlerFixture(t, 32, nil)
	seedProfileSite(t, f.pool)
	f.h.TrackingMode = privacy.Identified
	setProfilesEnabled(t, f, true)
	if rr := post(t, f.h, fmt.Sprintf(keptTextBodies["event"], keptTextFields), testUA, "198.51.100.7:5555"); rr.Code != http.StatusAccepted {
		t.Fatalf("status = %d", rr.Code)
	}
	f.stop(t)
	for kind, want := range map[dict.Kind]string{
		dict.Source: "zzutmsource", dict.Medium: "zzutmmedium", dict.Campaign: "zzcampaign",
		dict.UTMContent: "zzcontent", dict.UTMTerm: "zzterm", dict.Path: "/zzpath",
	} {
		var found bool
		if err := f.pool.QueryRow(context.Background(), `select exists(select 1 from dict where kind=$1 and value=$2)`, kind, want).Scan(&found); err != nil {
			t.Fatal(err)
		}
		if !found {
			t.Errorf("kind %d has no entry %q", kind, want)
		}
	}
	var linked int
	if err := f.pool.QueryRow(context.Background(), `select count(*) from events e join sessions s on s.session_id=e.session_id
		where e.referrer_id<>0 and s.source_id<>0 and s.campaign_id<>0 and e.props is not null`).Scan(&linked); err != nil {
		t.Fatal(err)
	}
	if linked != 1 {
		t.Errorf("%d events keep where the visit came from, want 1", linked)
	}
}

// Also with everything on, a referrer is stored like a page path: without user,
// password, query and fragment. The source is still read from all of it.
func TestReferrerIsStoredWithoutItsQuery(t *testing.T) {
	for _, tt := range []struct{ referrer, stored, source string }{
		{"https://news.example/story?zzemail=zz@zz.example#zzfragment", "https://news.example/story", "news.example"},
		{"https://zzuser:zzpassword@news.example/story?", "https://news.example/story", "news.example"},
		{"https://www.google.com/search?q=zzterm", "https://www.google.com/search", "Google"},
		{"https://supermetry.com/reset?email=zz@zz.example", "https://supermetry.com/reset", ""},
		{"android-app://com.example.reader/?zzquery=1", "android-app://com.example.reader/", ""},
		{"mailto:zz@zz.example", "", ""},
		{"", "", ""},
	} {
		for kind, body := range map[string]string{
			"pageview": `{"site":"abc123","name":"pageview","url":"https://supermetry.com/","referrer":%q}`,
			"event":    `{"site":"abc123","name":"Signup","url":"https://supermetry.com/","referrer":%q}`,
		} {
			t.Run(kind+" "+tt.referrer, func(t *testing.T) {
				f := newHandlerFixture(t, 32, nil)
				f.h.TrackingMode = privacy.Identified
				setProfilesEnabled(t, f, true)
				if rr := post(t, f.h, fmt.Sprintf(body, tt.referrer), testUA, "198.51.100.7:5555"); rr.Code != http.StatusAccepted {
					t.Fatalf("status = %d", rr.Code)
				}
				f.stop(t)
				if tables := testpg.TablesWithText(t, f.pool, "zz"); len(tables) != 0 {
					t.Errorf("the rest of the address is stored in %v", tables)
				}
				var stored, source string
				if err := f.pool.QueryRow(context.Background(), `select coalesce(r.value,''),coalesce(s.value,'') from events e
					left join dict r on r.kind=$1 and r.id=e.referrer_id and e.referrer_id<>0
					left join dict s on s.kind=$2 and s.id=e.source_id and e.source_id<>0`, dict.Referrer, dict.Source).Scan(&stored, &source); err != nil {
					t.Fatal(err)
				}
				if stored != tt.stored || (tt.source != "" && source != tt.source) {
					t.Errorf("referrer %q, source %q; want %q, %q", stored, source, tt.stored, tt.source)
				}
			})
		}
	}
}

func TestReferrerFiltersWorkWithoutKeepingTheReferrer(t *testing.T) {
	for _, mode := range []privacy.Mode{privacy.Anonymous, privacy.Identified} {
		t.Run(mode.String(), func(t *testing.T) {
			f := newHandlerFixture(t, 32, nil)
			f.h.TrackingMode = mode
			setProfilesEnabled(t, f, false)
			setProtectionSettings(t, f, false, []string{"blocked.example"}, nil)
			for _, referrer := range []string{"https://www.blocked.example/a", "https://semalt.com/b", "https://welcome.example/c"} {
				body := fmt.Sprintf(`{"site":"abc123","name":"pageview","url":"https://supermetry.com/","referrer":%q}`, referrer)
				if rr := post(t, f.h, body, testUA, "198.51.100.7:5555"); rr.Code != http.StatusAccepted {
					t.Fatalf("status = %d", rr.Code)
				}
			}
			f.stop(t)
			var events int
			if err := f.pool.QueryRow(context.Background(), `select count(*) from events`).Scan(&events); err != nil {
				t.Fatal(err)
			}
			if events != 1 {
				t.Errorf("%d events stored, want only the one from welcome.example", events)
			}
			for _, host := range []string{"blocked.example", "semalt", "welcome.example"} {
				if tables := testpg.TablesWithText(t, f.pool, host); len(tables) != 0 {
					t.Errorf("%s is stored in %v", host, tables)
				}
			}
		})
	}
}
