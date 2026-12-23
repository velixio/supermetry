package appmonitors_test

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"supermetry/internal/appmonitors"
	"supermetry/internal/db"
	"supermetry/internal/sentryingest"
	"supermetry/internal/testpg"
)

// Settings of the wrong JSON type, from the payload to the database: an existing
// monitor stores the check-in, and a new one is created if only a margin, a maximum
// runtime or a threshold is wrong.
func TestSettingsOfTheWrongType(t *testing.T) {
	pool, _ := testpg.New(t)
	ctx := context.Background()
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `insert into orgs(name,slug) values('Org','org');
insert into sites(id,org_id,public_id,name,timezone,retention_class,kind) overriding system value
values(7,1,'appsite00001','App','UTC',30,'app')`); err != nil {
		t.Fatal(err)
	}
	at := time.Date(2026, 11, 20, 10, 0, 0, 0, time.UTC)
	store := appmonitors.NewStore(pool, func() time.Time { return at })
	send := func(slug, config string) error {
		t.Helper()
		ci, err := sentryingest.ParseCheckIn(fmt.Appendf(nil, `{"check_in_id":%q,"monitor_slug":%q,"status":"ok","monitor_config":%s}`, appmonitors.NewUUID(), slug, config))
		if err != nil {
			t.Fatalf("%s: the check-in is lost: %v", config, err)
		}
		at = at.Add(time.Second)
		ci.SiteID, ci.At = 7, at
		return store.Record(ctx, ci)
	}
	// state is what a monitor has and how many check-ins it stored; empty without one.
	state := func(slug string) (settings, refused string, checkins int) {
		t.Helper()
		if err := pool.QueryRow(ctx, `select coalesce(max(concat_ws(' ', schedule, tz, checkin_margin_minutes, max_runtime_minutes, failure_threshold, recovery_threshold)), ''),
  coalesce(max(refused_settings), ''), (select count(*) from app_checkins c join app_monitors m on m.id = c.monitor_id where m.slug = $1)
  from app_monitors where slug = $1`, slug).Scan(&settings, &refused, &checkins); err != nil {
			t.Fatal(err)
		}
		return settings, refused, checkins
	}

	const (
		good = `"schedule":{"type":"crontab","value":"0 2 * * *"}`
		zone = `"timezone":"Europe/Vienna"`
	)
	for i, c := range []struct{ config, refused, field string }{
		{`{` + good + `,"timezone":5}`, "timezone", "timezone"},
		{`{` + good + `,"timezone":{}}`, "timezone", "timezone"},
		{`{"schedule":5,"timezone":5}`, "timezone", "timezone"},
		{`{"schedule":5,"timezone":"Mars/Base"}`, "timezone", "schedule"},
		{`{"schedule":"0 2 * * *",` + zone + `}`, "schedule", "schedule"},
		{`{"schedule":[]}`, "schedule", "schedule"},
		{`{"schedule":5}`, "schedule", "schedule"},
		{`{"schedule":{"type":5,"value":"0 2 * * *"}}`, "schedule", "type"},
		{`{"schedule":{"type":"interval","value":1,"unit":5}}`, "schedule", "unit"},
		{`{"schedule":{"type":"crontab","value":""}}`, "schedule", "crontab"},
		{`{"schedule":{"type":"crontab","value":null}}`, "schedule", "crontab"},
		{`[]`, "schedule", "monitor_config"},
		{`"x"`, "schedule", "monitor_config"},
		{`{` + good + `,"checkin_margin":"5"}`, "", "checkin_margin"},
		{`{` + good + `,"checkin_margin":1e999}`, "", "checkin_margin"},
		{`{` + good + `,"max_runtime":[]}`, "", "max_runtime"},
		{`{` + good + `,"failure_issue_threshold":1.5}`, "", "failure_issue_threshold"},
		{`{` + good + `,"failure_issue_threshold":"1"}`, "", "failure_issue_threshold"},
		{`{` + good + `,"recovery_threshold":1.5}`, "", "recovery_threshold"},
		{`{` + good + `,"recovery_threshold":"1"}`, "", "recovery_threshold"},
	} {
		old, fresh := fmt.Sprintf("old-%d", i), fmt.Sprintf("new-%d", i)
		if err := send(old, `{"schedule":{"type":"crontab","value":"0 2 * * *"},"timezone":"Europe/Paris","checkin_margin":3,"max_runtime":4,"failure_issue_threshold":5,"recovery_threshold":6}`); err != nil {
			t.Fatal(err)
		}
		err := send(old, c.config)
		if !errors.Is(err, appmonitors.ErrSettingsRefused) || !strings.Contains(err.Error(), c.field) {
			t.Errorf("%s: error %v does not name %s", c.config, err, c.field)
		}
		if settings, refused, n := state(old); settings != "0 2 * * * Europe/Paris 3 4 5 6" || refused != c.refused || n != 2 {
			t.Errorf("%s: existing monitor has %q, refused %q, %d check-ins", c.config, settings, refused, n)
		}

		err = send(fresh, c.config)
		settings, refused, n := state(fresh)
		if c.refused != "" {
			if !errors.Is(err, appmonitors.ErrInvalidConfig) || settings != "" {
				t.Errorf("%s: new monitor %q, error %v", c.config, settings, err)
			}
		} else if !errors.Is(err, appmonitors.ErrSettingsRefused) || settings != "0 2 * * * UTC 1 30 1 1" || refused != "" || n != 1 {
			t.Errorf("%s: new monitor %q, refused %q, %d check-ins, error %v", c.config, settings, refused, n, err)
		}
	}

	// The other fields next to a wrong one count.
	if err := send("mixed", `{`+good+`,`+zone+`,"checkin_margin":"5","max_runtime":7,"recovery_threshold":2}`); !errors.Is(err, appmonitors.ErrSettingsRefused) {
		t.Error(err)
	}
	if settings, _, _ := state("mixed"); settings != "0 2 * * * Europe/Vienna 1 7 1 2" {
		t.Errorf("mixed: %q", settings)
	}
}
