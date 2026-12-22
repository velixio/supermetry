package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"supermetry/internal/appingest"
	"supermetry/internal/config"
	"supermetry/internal/sentryingest"
	"supermetry/internal/sites"
)

const intakeTestKey = "0123456789abcdef0123456789abcdef"

type oneAppRegistry struct{ site sites.Site }

func (r oneAppRegistry) ByPublicID(string) (sites.Site, bool) { return sites.Site{}, false }
func (r oneAppRegistry) Site(id int32) (sites.Site, bool)     { return r.site, id == r.site.ID }
func (r oneAppRegistry) All() []sites.Site                    { return []sites.Site{r.site} }
func (r oneAppRegistry) ByDSNKey(key string) (sites.Site, sites.DSNKey, bool) {
	return r.site, r.site.App.DSNKeys[0], key == intakeTestKey
}

// intakeConfig loads the server settings with the given project limit ("" = default).
func intakeConfig(t *testing.T, limit string) config.Config {
	t.Helper()
	cfg, err := config.Load(func(name string) string {
		return map[string]string{
			"SUPERMETRY_DATABASE_URL":      "postgres://localhost/unused",
			"SUPERMETRY_BASE_URL":          "https://stats.example.com",
			"SUPERMETRY_SECRET_KEY":        intakeTestKey + intakeTestKey,
			"SUPERMETRY_APP_SPIKE_PER_MIN": limit,
		}[name]
	})
	if err != nil {
		t.Fatal(err)
	}
	return cfg
}

// One key can use the whole project limit, and no more than it, whatever the
// limit is. 800 events in two requests is the case that used to store 600.
func TestOneDSNKeyCanUseTheProjectLimitButNotExceedIt(t *testing.T) {
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	site := sites.Site{ID: 42, Kind: sites.KindApp, TZ: time.UTC, App: &sites.AppConfig{
		DSNKeys: []sites.DSNKey{{PublicKey: intakeTestKey}}, MaxReportAgeDays: 7, HashSecret: []byte(intakeTestKey),
	}}
	for _, tc := range []struct {
		name             string
		limit            string
		requests, events int
		codes            string
		stored           int
	}{
		{"raised limit", "5000", 2, 400, "[200 200]", 800},
		{"raised limit reached", "1000", 3, 400, "[200 200 429]", 800},
		{"default limit", "", 2, 400, "[200 429]", 400},
		{"default limit used up", "", 3, 300, "[200 200 429]", 600},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := intakeConfig(t, tc.limit)
			intake := appingest.NewIntake(appIntakeConfig(cfg, nil))
			h := sentryingest.NewHandler(oneAppRegistry{site}, intake, nil, nil, nil, func() time.Time { return now }).
				WithSpikeLimit(cfg.AppSpikePerMin)
			codes := []int{}
			for i := range tc.requests {
				var body strings.Builder
				body.WriteString("{}\n")
				for j := range tc.events {
					fmt.Fprintf(&body, "{\"type\":\"event\"}\n{\"event_id\":\"%032d\",\"message\":\"m\"}\n", i*tc.events+j+1)
				}
				r := httptest.NewRequest(http.MethodPost, "/api/42/envelope/?sentry_key="+intakeTestKey, strings.NewReader(body.String()))
				w := httptest.NewRecorder()
				h.ServeHTTP(w, r)
				codes = append(codes, w.Code)
			}
			if fmt.Sprint(codes) != tc.codes || len(intake.Queue()) != tc.stored {
				t.Fatalf("codes = %v, queued = %d; want %s and %d", codes, len(intake.Queue()), tc.codes, tc.stored)
			}
		})
	}
}

// The app-events endpoint, OTLP, session updates and website links have no
// project limit in front of them, so the key limit alone must hold there, also
// when the project limit is lower than the default.
func TestKeyBudgetFollowsTheProjectLimit(t *testing.T) {
	now := time.Date(2026, 12, 22, 12, 0, 0, 0, time.UTC)
	site := sites.Site{ID: 42, Kind: sites.KindApp, TZ: time.UTC, App: &sites.AppConfig{MaxReportAgeDays: 7}}
	for _, limit := range []int{100, intakeConfig(t, "").AppSpikePerMin, 5000} {
		cfg := intakeConfig(t, fmt.Sprint(limit))
		intake := appingest.NewIntake(appIntakeConfig(cfg, nil))
		accepted := 0
		for range limit + 50 {
			if intake.TakeBudget(site, "key", now).Reason == "" {
				accepted++
			}
		}
		if accepted != limit {
			t.Errorf("limit %d: one key got %d", limit, accepted)
		}
	}
}
