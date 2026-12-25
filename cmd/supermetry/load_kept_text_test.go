package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"testing"

	"supermetry/internal/db"
	"supermetry/internal/privacy"
	"supermetry/internal/sites"
	"supermetry/internal/testpg"
)

func TestLoadStoresOnlyTextsAVisitMayKeep(t *testing.T) {
	for _, tc := range []struct {
		name     string
		mode     privacy.Mode
		profiles bool
		path     bool
		origin   bool
	}{
		{"anonymous", privacy.Anonymous, true, false, false},
		{"profiles off", privacy.Identified, false, true, false},
		{"profiles on", privacy.Identified, true, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool, _ := testpg.New(t)
			ctx := context.Background()
			if err := db.Migrate(ctx, pool); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(t.TempDir(), "sites.json")
			if err := os.WriteFile(path, fmt.Appendf(nil, `[{"id":1,"public_id":"site1.test","timezone":"UTC","retention_days":365,"allowed_hosts":["site1.test"],"profiles_enabled":%t}]`, tc.profiles), 0o600); err != nil {
				t.Fatal(err)
			}
			registry, err := sites.LoadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			var input bytes.Buffer
			for _, name := range []string{"pageview", "Signup"} {
				fmt.Fprintf(&input, `{"ts":"2026-09-01T00:00:00Z","site":1,"host":"site1.test","path":"/zzpath","ref":"https://zzuser:zzpassword@zzreferrer.example/?zzquery=1#zzfragment","name":%q,"props":{"zzpropkey":"zzpropvalue"},"ip":"192.0.2.1","ua":"fixture-browser","country":"US","browser":"Fixture","os":"FixtureOS","device":"desktop","utm_source":"zzutmsource","utm_medium":"zzutmmedium","utm_campaign":"zzcampaign"}`+"\n", name)
			}
			stats, err := loadEvents(ctx, pool, registry, &input, tc.mode)
			if err != nil {
				t.Fatal(err)
			}
			if stats.Events != 2 {
				t.Fatalf("events=%d", stats.Events)
			}
			for text, want := range map[string]bool{
				"zzpath": tc.path, "zzreferrer": tc.origin, "zzutmsource": tc.origin, "zzutmmedium": tc.origin,
				"zzcampaign": tc.origin, "zzpropkey": tc.origin, "zzpropvalue": tc.origin, "(direct)": false, "zzuser": false, "zzpassword": false, "zzquery": false, "zzfragment": false, "Signup": true, "Fixture": true,
			} {
				if tables := testpg.TablesWithText(t, pool, text); (len(tables) != 0) != want {
					t.Errorf("%s is stored in %v, want stored: %v", text, tables, want)
				}
			}
		})
	}
}
