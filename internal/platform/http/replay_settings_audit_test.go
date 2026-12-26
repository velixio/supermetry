package platformhttp_test

import (
	"context"
	"fmt"
	"net/http"
	"slices"
	"testing"

	"supermetry/internal/config"
	platformhttp "supermetry/internal/platform/http"
)

func TestReplaySettingsChangesAreAudited(t *testing.T) {
	limit := 50
	f := newReplayFixture(t, config.ReplayEnv{Enabled: true, SampleRate: &limit})
	ctx := context.Background()
	path := fmt.Sprintf("/api/private/sites/%d/replay-settings", f.siteID)
	put := func(actor, body string, want int) {
		t.Helper()
		if response := f.request(t, actor, http.MethodPut, path, body); response.Code != want {
			t.Fatalf("PUT %s = %d %s, want %d", body, response.Code, response.Body.String(), want)
		}
	}
	entries := func(want ...string) {
		t.Helper()
		rows, err := f.pool.Pool.Query(ctx, `
			select concat_ws(' ', u.email, a.target_type, a.target_id = $1, a.created_at > now() - interval '1 hour', a.metadata::text)
			from audit_log a join users u on u.id = a.actor_user_id join sites s on s.org_id = a.org_id and s.id = $1
			where a.action = 'site.replay_settings_changed' order by a.id`, f.siteID)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var got []string
		for rows.Next() {
			var entry string
			if err := rows.Scan(&entry); err != nil {
				t.Fatal(err)
			}
			got = append(got, entry)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		for i := range want {
			want[i] = `replay-owner@example.test site t t {"changes": [` + want[i] + `]}`
		}
		if !slices.Equal(got, want) {
			t.Fatalf("entries:\n%q\nwant:\n%q", got, want)
		}
	}

	// The defaults, whether they are written out or not, are no change.
	put("owner", `{"enabled":false,"mask":false,"consent":"auto","retention_days":30}`, http.StatusOK)
	entries()

	put("owner", `{"enabled":true,"mask":true,"sample_rate":25,"consent":"always","quota_bytes":1048576,"triggers":{"manual":false,"url_patterns":["/shop/*"]}}`, http.StatusOK)
	first := `{"new": true, "old": false, "setting": "enabled"}, {"new": "always", "old": "auto", "setting": "consent"}, ` +
		`{"new": true, "old": false, "setting": "mask"}, {"new": 25, "old": 15, "setting": "sample_rate"}, ` +
		`{"new": 1048576, "old": 5368709120, "setting": "quota_bytes"}, {"new": false, "old": true, "setting": "triggers.manual"}, ` +
		`{"new": ["/shop/*"], "old": [], "setting": "triggers.url_patterns"}`
	entries(first)

	// The same again, a refused value and a user without the right change nothing.
	same := `{"enabled":true,"mask":true,"sample_rate":25,"retention_days":30,"consent":"always","quota_bytes":1048576,"triggers":{"manual":false,"url_patterns":["/shop/*"]}}`
	put("owner", same, http.StatusOK)
	put("owner", `{"enabled":true,"sample_rate":80}`, http.StatusConflict)
	put("owner", `{"enabled":true,"sample_rate":101}`, http.StatusBadRequest)
	put("viewer", `{"enabled":false}`, http.StatusForbidden)
	entries(first)

	put("owner", `{"enabled":true,"mask":false,"sample_rate":25,"retention_days":7,"consent":"always","quota_bytes":1048576,"triggers":{"manual":false,"url_patterns":["/shop/*"]}}`, http.StatusOK)
	second := `{"new": false, "old": true, "setting": "mask"}, {"new": 7, "old": 30, "setting": "retention_days"}`
	entries(first, second)

	// Without its entry, a change is not saved.
	if _, err := f.pool.Pool.Exec(ctx, `alter table audit_log add constraint no_entry check (action <> 'site.replay_settings_changed') not valid`); err != nil {
		t.Fatal(err)
	}
	stored := func() (raw string) {
		t.Helper()
		if err := f.pool.Pool.QueryRow(ctx, `select settings->>'replay' from sites where id=$1`, f.siteID).Scan(&raw); err != nil {
			t.Fatal(err)
		}
		return raw
	}
	before := stored()
	put("owner", `{"enabled":false}`, http.StatusInternalServerError)
	if after := stored(); after != before {
		t.Fatalf("settings changed without an entry: %s, before %s", after, before)
	}
	entries(first, second)
}

// The dashboard leaves out what a rule limits. The project keeps these values, so the entry does
// not name them.
func TestAuditedReplaySettingsUnderARule(t *testing.T) {
	f := newReplayFixture(t, config.ReplayEnv{Enabled: true})
	ctx := context.Background()
	put := func(body string) {
		t.Helper()
		if response := f.request(t, "owner", http.MethodPut, fmt.Sprintf("/api/private/sites/%d/replay-settings", f.siteID), body); response.Code != http.StatusOK {
			t.Fatalf("PUT %s = %d %s", body, response.Code, response.Body.String())
		}
	}
	last := func() (entries int, changes string) {
		t.Helper()
		if err := f.pool.Pool.QueryRow(ctx, `
			select count(*), coalesce((array_agg(metadata->>'changes' order by id desc))[1], '')
			from audit_log where action='site.replay_settings_changed'`).Scan(&entries, &changes); err != nil {
			t.Fatal(err)
		}
		return entries, changes
	}
	put(`{"enabled":true,"mask":true,"sample_rate":80,"retention_days":90,"quota_bytes":5000}`)

	mask, rate, retention, quota := true, 20, 30, int64(1000)
	f.deps.ReplayEnv = config.ReplayEnv{Enabled: true, Mask: &mask, SampleRate: &rate, Retention: &retention, QuotaBytes: &quota}
	f.handler = platformhttp.New(f.deps)
	put(`{"enabled":true,"consent":"always"}`)
	if entries, changes := last(); entries != 2 || changes != `[{"new": "always", "old": "auto", "setting": "consent"}]` {
		t.Fatalf("%d entries, the last one: %s", entries, changes)
	}
	put(`{"enabled":true,"consent":"always"}`)
	if entries, changes := last(); entries != 2 {
		t.Fatalf("a save without a change wrote %s", changes)
	}
	// A value below the limit is a change of the project.
	put(`{"enabled":true,"consent":"always","sample_rate":10}`)
	if entries, changes := last(); entries != 3 || changes != `[{"new": 10, "old": 80, "setting": "sample_rate"}]` {
		t.Fatalf("%d entries, the last one: %s", entries, changes)
	}
}

func TestUnreadableReplaySettingsCanBeReplaced(t *testing.T) {
	f := newReplayFixture(t, config.ReplayEnv{Enabled: true})
	ctx := context.Background()
	if _, err := f.pool.Pool.Exec(ctx, `update sites set settings='{"replay":{"unknown":1}}' where id=$1`, f.siteID); err != nil {
		t.Fatal(err)
	}
	if response := f.request(t, "owner", http.MethodPut, fmt.Sprintf("/api/private/sites/%d/replay-settings", f.siteID), `{"enabled":true}`); response.Code != http.StatusOK {
		t.Fatalf("PUT = %d %s", response.Code, response.Body.String())
	}
	var settings, known int
	if err := f.pool.Pool.QueryRow(ctx, `
		select count(*), count(*) filter (where change->'old' <> 'null') from audit_log, jsonb_array_elements(metadata->'changes') change
		where action='site.replay_settings_changed'`).Scan(&settings, &known); err != nil {
		t.Fatal(err)
	}
	if settings != 11 || known != 0 {
		t.Fatalf("%d settings, %d with an old value; want 11 and 0", settings, known)
	}
}
