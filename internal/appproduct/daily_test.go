package appproduct_test

import (
	"context"
	"fmt"
	"testing"
	"time"

	"supermetry/internal/appproduct"
	"supermetry/internal/dropstats"
	"supermetry/internal/privacy"
)

// An app project adds as many different names a day as a web project: 10,000 screens and
// 200 OS versions. After that a hit is stored with "Other", whatever its own time is.
func TestDailyLimitOfNames(t *testing.T) {
	pool := setupDB(t)
	r := newRig(t, pool, privacy.Identified, 1000)
	send := func(screen, name, version string, ts time.Time) {
		t.Helper()
		if out := r.adapter.Accept(context.Background(), r.site, appproduct.Hit{
			SiteID: siteID, TS: ts, InstallID: "install", Screen: screen, Name: name, Platform: "ios", OSName: "iOS", OSVersion: version,
		}); !out.Accepted() {
			t.Fatalf("%s%s: %+v", screen, name, out)
		}
	}
	for i := range 200 {
		send("home", "", fmt.Sprint("17.", i), now)
	}
	if n := r.drops.count(dropstats.DimensionOverflow); n != 0 {
		t.Fatalf("%d names counted within the limit", n)
	}
	send("home", "", "18.0", now)
	send("home", "", "18.1", now.AddDate(0, 0, -5)) // sent later, for example after a flight
	send("home", "", "17.3", now)
	send("", "purchase", "17.4", now)
	if n := r.drops.count(dropstats.DimensionOverflow); n != 2 {
		t.Errorf("%d names counted over the limit, want 2", n)
	}
	r.stop()
	var stored, versions, other, wrong int
	if err := pool.QueryRow(context.Background(), `
		select count(*), count(distinct s.os_ver_id), count(distinct s.os_ver_id) filter (where v.value='Other'),
		       count(*) filter (where p.value not in ('/home') and e.kind=0)
		from events e join sessions s using (site_id, session_id) left join dict v on v.id=s.os_ver_id left join dict p on p.id=e.path_id`).Scan(&stored, &versions, &other, &wrong); err != nil {
		t.Fatal(err)
	}
	if stored != 204 || wrong != 0 {
		t.Errorf("%d events, %d with another screen, want all 204 with their own", stored, wrong)
	}
	var names int
	if err := pool.QueryRow(context.Background(), `select count(*) from dict where value in ('18.0','18.1')`).Scan(&names); err != nil || names != 0 {
		t.Errorf("%d names over the limit in the database, %v", names, err)
	}
}

// The next day starts again.
func TestDailyLimitOfNamesStartsAgain(t *testing.T) {
	pool := setupDB(t)
	r, clock := newRigAt(t, pool)
	accept := func(version string) {
		t.Helper()
		if out := r.adapter.Accept(context.Background(), r.site, appproduct.Hit{
			SiteID: siteID, InstallID: "install", Screen: "home", Platform: "ios", OSVersion: version,
		}); !out.Accepted() {
			t.Fatalf("%+v", out)
		}
	}
	for i := range 201 {
		accept(fmt.Sprint("17.", i))
	}
	if n := r.drops.count(dropstats.DimensionOverflow); n != 1 {
		t.Fatalf("%d names counted, want 1", n)
	}
	*clock = clock.AddDate(0, 0, 1)
	accept("17.200")
	if n := r.drops.count(dropstats.DimensionOverflow); n != 1 {
		t.Errorf("%d names counted, want the new day to admit the name", n)
	}
	var stored int
	if err := pool.QueryRow(context.Background(), `select count(*) from dict where value='17.200'`).Scan(&stored); err != nil || stored != 1 {
		t.Errorf("the name is stored %d times, %v", stored, err)
	}
}
