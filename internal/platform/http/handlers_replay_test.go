package platformhttp_test

import (
	"bytes"
	"compress/gzip"
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"supermetry/internal/config"
	"supermetry/internal/db"
	"supermetry/internal/dict"
	"supermetry/internal/platform/auth"
	"supermetry/internal/platform/authz"
	platformhttp "supermetry/internal/platform/http"
	"supermetry/internal/platform/store"
	"supermetry/internal/privacy"
	"supermetry/internal/replay"
	"supermetry/internal/testpg"
)

type replayFixture struct {
	handler     http.Handler
	deps        platformhttp.Deps
	pool        *store.Store
	blobs       replay.BlobStore
	siteID      int32
	foreignSite int32
}

func newReplayFixture(t *testing.T, replayEnv config.ReplayEnv, modes ...privacy.Mode) replayFixture {
	mode := privacy.Identified
	if len(modes) > 0 {
		mode = modes[0]
	}
	t.Helper()
	pool, _ := testpg.New(t)
	ctx := context.Background()
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `create table replay_sessions_202610 partition of replay_sessions for values from ('2026-10-01') to ('2026-11-01')`); err != nil {
		t.Fatal(err)
	}
	var ownerID, secondID, foreignID, orgID, foreignOrgID int64
	for _, statement := range []struct {
		sql  string
		args []any
		dest any
	}{
		{`insert into users(email,name,password_hash) values ('replay-owner@example.test','Owner','hash') returning id`, nil, &ownerID},
		{`insert into users(email,name,password_hash) values ('replay-second@example.test','Second','hash') returning id`, nil, &secondID},
		{`insert into users(email,name,password_hash) values ('replay-foreign@example.test','Foreign','hash') returning id`, nil, &foreignID},
		{`insert into orgs(name,slug) values ('Replay','replay') returning id`, nil, &orgID},
		{`insert into orgs(name,slug) values ('Replay Foreign','replay-foreign') returning id`, nil, &foreignOrgID},
	} {
		if err := pool.QueryRow(ctx, statement.sql, statement.args...).Scan(statement.dest); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := pool.Exec(ctx, `insert into memberships(org_id,user_id,role) values ($1,$2,'owner'),($1,$3,'viewer'),($4,$5,'owner')`, orgID, ownerID, secondID, foreignOrgID, foreignID); err != nil {
		t.Fatal(err)
	}
	var siteID, foreignSite int32
	if err := pool.QueryRow(ctx, `insert into sites(org_id,public_id,name,timezone,retention_class) values ($1,'replaytest01','Replay','UTC',30) returning id`, orgID).Scan(&siteID); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `insert into sites(org_id,public_id,name,timezone,retention_class) values ($1,'replaytest02','Foreign','UTC',30) returning id`, foreignOrgID).Scan(&foreignSite); err != nil {
		t.Fatal(err)
	}
	blobs, err := replay.NewDiskStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	registry := siteRegistry{
		siteID:      {ID: siteID, OrgID: orgID, PublicID: "replaytest01", TZ: time.UTC, Retention: db.Ret30},
		foreignSite: {ID: foreignSite, OrgID: foreignOrgID, PublicID: "replaytest02", TZ: time.UTC, Retention: db.Ret30},
	}
	data := &store.Store{Pool: pool}
	deps := platformhttp.Deps{TrackingMode: mode, StepUp: freshSession{},
		Authenticator: actorAuthenticator{
			"owner":        {UserID: ownerID, OrgID: orgID, Role: authz.RoleOwner},
			"foreign":      {UserID: foreignID, OrgID: foreignOrgID, Role: authz.RoleOwner},
			"viewer":       {UserID: ownerID, OrgID: orgID, Role: authz.RoleViewer},
			"admin":        {UserID: ownerID, OrgID: orgID, Role: authz.RoleAdmin},
			"editor":       {UserID: ownerID, OrgID: orgID, Role: authz.RoleEditor},
			"replay-only":  {UserID: ownerID, OrgID: orgID, Role: authz.RoleViewer, Capabilities: []string{"replay.read"}},
			"second":       {UserID: secondID, OrgID: orgID, Role: authz.RoleViewer, Capabilities: []string{"replay.read"}},
			"combined":     {UserID: ownerID, OrgID: orgID, Role: authz.RoleViewer, Capabilities: []string{"replay.read", "profiles.read"}},
			"billing-only": {UserID: ownerID, OrgID: orgID, Role: authz.RoleViewer, SiteIDs: []int32{}, BillingAdmin: true},
		},
		Sites: registry, Store: data, ReplayStore: blobs, ReplayEnv: replayEnv,
		DataDir: t.TempDir(), SecretKey: bytes.Repeat([]byte{7}, 32), AdminAPIKey: "instance-admin-key",
	}
	return replayFixture{handler: platformhttp.New(deps), deps: deps, pool: data, blobs: blobs, siteID: siteID, foreignSite: foreignSite}
}

func (f replayFixture) request(t *testing.T, actor, method, path, body string) *httptest.ResponseRecorder {
	t.Helper()
	request := httptest.NewRequest(method, path, strings.NewReader(body))
	request.Header.Set("X-Test-Actor", actor)
	if method != http.MethodGet && method != http.MethodHead {
		request.Header.Set("X-CSRF-Token", "csrf")
		request.AddCookie(&http.Cookie{Name: "supermetry_csrf", Value: "csrf"})
	}
	response := httptest.NewRecorder()
	f.handler.ServeHTTP(response, request)
	return response
}

func TestReplaySettingsLockedFieldRejected(t *testing.T) {
	mask := true
	f := newReplayFixture(t, config.ReplayEnv{Enabled: true, Mask: &mask})
	response := f.request(t, "owner", http.MethodPut, fmt.Sprintf("/api/private/sites/%d/replay-settings", f.siteID), `{"mask":false}`)
	if response.Code != http.StatusConflict {
		t.Fatalf("status=%d body=%s, want 409", response.Code, response.Body.String())
	}
}

func TestReplaySettingsUpdateRequiresOwnerOrAdmin(t *testing.T) {
	f := newReplayFixture(t, config.ReplayEnv{Enabled: true})
	path := fmt.Sprintf("/api/private/sites/%d/replay-settings", f.siteID)
	for _, actor := range []string{"viewer", "editor"} {
		if response := f.request(t, actor, http.MethodPut, path, `{"enabled":true}`); response.Code != http.StatusForbidden {
			t.Fatalf("%s PUT status=%d body=%s, want 403", actor, response.Code, response.Body.String())
		}
		if response := f.request(t, actor, http.MethodGet, path, ""); response.Code != http.StatusOK {
			t.Fatalf("%s GET status=%d body=%s, want 200", actor, response.Code, response.Body.String())
		}
	}
	if response := f.request(t, "owner", http.MethodPut, path, `{"enabled":true}`); response.Code != http.StatusOK {
		t.Fatalf("owner PUT status=%d body=%s, want 200", response.Code, response.Body.String())
	}
}

func TestReplaySettingsUpdatePreservesOtherSiteSettings(t *testing.T) {
	f := newReplayFixture(t, config.ReplayEnv{Enabled: true})
	if _, err := f.pool.Pool.Exec(context.Background(), `update sites set settings='{"profiles_enabled":true}'::jsonb where id=$1`, f.siteID); err != nil {
		t.Fatal(err)
	}
	response := f.request(t, "owner", http.MethodPut, fmt.Sprintf("/api/private/sites/%d/replay-settings", f.siteID), `{"enabled":true,"sample_rate":25}`)
	if response.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
	}
	var profilesEnabled bool
	if err := f.pool.Pool.QueryRow(context.Background(), `select settings->'profiles_enabled'='true'::jsonb from sites where id=$1`, f.siteID).Scan(&profilesEnabled); err != nil {
		t.Fatal(err)
	}
	if !profilesEnabled {
		t.Fatal("replay settings update removed profiles_enabled")
	}
}

func TestReplayListPaginates(t *testing.T) {
	f := newReplayFixture(t, config.ReplayEnv{Enabled: true})
	ctx := context.Background()
	for index := 0; index < 3; index++ {
		started := time.Date(2026, 10, 8, 10, 0, 0, 0, time.UTC)
		_, err := f.pool.Pool.Exec(ctx, `insert into replay_sessions(site_id,session_id,started_at,last_seen_at,day,bytes,pages,blob_key) values ($1,$2,$3,$3,'2026-10-08',100,2,$4)`,
			f.siteID, 100+index, started, replay.SessionKey(f.siteID, started, int64(100+index)))
		if err != nil {
			t.Fatal(err)
		}
	}
	if _, err := f.pool.Pool.Exec(ctx, `insert into replay_sessions(site_id,session_id,started_at,last_seen_at,day,bytes,pages,blob_key)
values ($1,999,'2026-10-10 10:00Z','2026-10-10 10:00Z','2026-10-10',100,2,'outside-range')`, f.siteID); err != nil {
		t.Fatal(err)
	}
	first := f.request(t, "owner", http.MethodGet, fmt.Sprintf("/api/private/sites/%d/replays?from=2026-10-01&to=2026-10-09&limit=2", f.siteID), "")
	if first.Code != http.StatusOK {
		t.Fatalf("first status=%d body=%s", first.Code, first.Body.String())
	}
	var page struct {
		Data []struct {
			SessionID int64 `json:"session_id,string"`
		} `json:"data"`
		NextCursor  *string `json:"next_cursor"`
		Total       int     `json:"total"`
		TotalCapped bool    `json:"total_capped"`
	}
	if err := json.NewDecoder(first.Body).Decode(&page); err != nil {
		t.Fatal(err)
	}
	if len(page.Data) != 2 || page.Data[0].SessionID != 102 || page.NextCursor == nil || page.Total != 3 || page.TotalCapped {
		t.Fatalf("first page=%+v", page)
	}
	second := f.request(t, "owner", http.MethodGet, fmt.Sprintf("/api/private/sites/%d/replays?from=2026-10-01&to=2026-10-09&limit=2&cursor=%s", f.siteID, *page.NextCursor), "")
	if second.Code != http.StatusOK || !strings.Contains(second.Body.String(), `"session_id":"100"`) {
		t.Fatalf("second status=%d body=%s", second.Code, second.Body.String())
	}
	page = struct {
		Data []struct {
			SessionID int64 `json:"session_id,string"`
		} `json:"data"`
		NextCursor  *string `json:"next_cursor"`
		Total       int     `json:"total"`
		TotalCapped bool    `json:"total_capped"`
	}{}
	if err := json.NewDecoder(second.Body).Decode(&page); err != nil {
		t.Fatal(err)
	}
	if page.Total != 3 || page.TotalCapped {
		t.Fatalf("second page total=%d capped=%t, want 3/false", page.Total, page.TotalCapped)
	}
}

func TestReplayListFiltersHandComputedFixtures(t *testing.T) {
	f := newReplayFixture(t, config.ReplayEnv{Enabled: true})
	ctx := context.Background()
	if err := db.EnsurePartitions(ctx, f.pool.Pool, time.Date(2026, 10, 8, 0, 0, 0, 0, time.UTC), time.Date(2026, 10, 9, 0, 0, 0, 0, time.UTC)); err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Pool.Exec(ctx, `insert into dict(kind,id,value) values
  ($1,101,'/pricing'),($1,102,'/thank-you'),($1,103,'/home'),($1,104,'/contact'),
  ($2,201,'Firefox'),($2,202,'Chrome'),($3,301,'Checkout completed')`,
		dict.Path, dict.Browser, dict.EventName); err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Pool.Exec(ctx, `insert into sessions
  (site_id,retention_class,session_id,visitor_id,start,last,local_day,entry_path,exit_path,country,browser_id,pageviews,events)
values
  ($1,30,301,1,'2026-10-08 10:00Z','2026-10-08 10:00:30Z','2026-10-08',101,102,'US',201,2,1),
  ($1,30,302,2,'2026-10-08 10:00Z','2026-10-08 10:01:00Z','2026-10-08',103,104,'DE',202,1,0)`, f.siteID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Pool.Exec(ctx, `insert into events
  (site_id,retention_class,local_day,ts,visitor_id,session_id,kind,name_id)
values ($1,30,'2026-10-08','2026-10-08 10:00:20Z',1,301,1,301)`, f.siteID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Pool.Exec(ctx, `insert into replay_sessions
  (site_id,session_id,started_at,last_seen_at,day,bytes,pages,trigger,blob_key)
values
  ($1,301,'2026-10-08 10:00Z','2026-10-08 10:00:30Z','2026-10-08',100,2,'manual','one'),
  ($1,302,'2026-10-08 10:00Z','2026-10-08 10:01:00Z','2026-10-08',100,1,'pageview','two')`, f.siteID); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name  string
		query string
		want  []string
	}{
		{name: "duration bounds are inclusive", query: "min_duration=30&max_duration=60", want: []string{"302", "301"}},
		{name: "entry path", query: "q=pricing", want: []string{"301"}},
		{name: "exit path", query: "q=thank-you", want: []string{"301"}},
		{name: "country ignores case", query: "q=us", want: []string{"301"}},
		{name: "browser ignores case", query: "q=firefox", want: []string{"301"}},
		{name: "event name ignores case", query: "q=checkout", want: []string{"301"}},
		{name: "has events", query: "has_events=true", want: []string{"301"}},
		{name: "has no events", query: "has_events=false", want: []string{"302"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			path := fmt.Sprintf("/api/private/sites/%d/replays?from=2026-10-08&to=2026-10-08&%s", f.siteID, tt.query)
			response := f.request(t, "replay-only", http.MethodGet, path, "")
			if response.Code != http.StatusOK {
				t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
			}
			var page struct {
				Data []struct {
					SessionID string `json:"session_id"`
				} `json:"data"`
			}
			if err := json.NewDecoder(response.Body).Decode(&page); err != nil {
				t.Fatal(err)
			}
			got := make([]string, 0, len(page.Data))
			for _, item := range page.Data {
				got = append(got, item.SessionID)
			}
			if fmt.Sprint(got) != fmt.Sprint(tt.want) {
				t.Fatalf("sessions=%v, want %v", got, tt.want)
			}
		})
	}
}

func TestReplaySavedMarkerIsIdempotentAuditedAndUserScoped(t *testing.T) {
	f := newReplayFixture(t, config.ReplayEnv{Enabled: true})
	ctx := context.Background()
	started := time.Date(2026, 10, 8, 10, 0, 0, 0, time.UTC)
	if _, err := f.pool.Pool.Exec(ctx, `insert into replay_sessions(site_id,session_id,started_at,last_seen_at,day,blob_key) values ($1,401,$2,$2,'2026-10-08','saved')`, f.siteID, started); err != nil {
		t.Fatal(err)
	}
	path := fmt.Sprintf("/api/private/sites/%d/replays/401/saved", f.siteID)
	for range 2 {
		response := f.request(t, "replay-only", http.MethodPut, path, "")
		if response.Code != http.StatusNoContent {
			t.Fatalf("save status=%d body=%s", response.Code, response.Body.String())
		}
	}

	listPath := fmt.Sprintf("/api/private/sites/%d/replays?from=2026-10-08&to=2026-10-08&saved=true", f.siteID)
	if response := f.request(t, "replay-only", http.MethodGet, listPath, ""); response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"session_id":"401"`) || !strings.Contains(response.Body.String(), `"saved":true`) {
		t.Fatalf("owner saved list status=%d body=%s", response.Code, response.Body.String())
	}
	if response := f.request(t, "second", http.MethodGet, listPath, ""); response.Code != http.StatusOK || strings.Contains(response.Body.String(), `"session_id":"401"`) {
		t.Fatalf("second user's saved list status=%d body=%s", response.Code, response.Body.String())
	}

	var rows, audits int
	if err := f.pool.Pool.QueryRow(ctx, `select count(*) from replay_saved where site_id=$1 and session_id=401`, f.siteID).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if err := f.pool.Pool.QueryRow(ctx, `select count(*) from audit_log where action='replay.saved' and target_id=401`).Scan(&audits); err != nil {
		t.Fatal(err)
	}
	if rows != 1 || audits != 1 {
		t.Fatalf("saved rows=%d audits=%d, want 1/1", rows, audits)
	}

	for range 2 {
		response := f.request(t, "replay-only", http.MethodDelete, path, "")
		if response.Code != http.StatusNoContent {
			t.Fatalf("unsave status=%d body=%s", response.Code, response.Body.String())
		}
	}
	if err := f.pool.Pool.QueryRow(ctx, `select count(*) from audit_log where action='replay.unsaved' and target_id=401`).Scan(&audits); err != nil {
		t.Fatal(err)
	}
	if audits != 1 {
		t.Fatalf("unsave audits=%d, want 1", audits)
	}
}

func TestReplayTriageAuthorizationAndValidation(t *testing.T) {
	f := newReplayFixture(t, config.ReplayEnv{Enabled: true})
	base := fmt.Sprintf("/api/private/sites/%d/replays", f.siteID)
	for _, request := range []struct {
		name, actor, method, path string
		want                      int
	}{
		{name: "viewer list", actor: "viewer", method: http.MethodGet, path: base + "?from=2026-10-08&to=2026-10-08", want: http.StatusForbidden},
		{name: "viewer save", actor: "viewer", method: http.MethodPut, path: base + "/401/saved", want: http.StatusForbidden},
		{name: "viewer unsave", actor: "viewer", method: http.MethodDelete, path: base + "/401/saved", want: http.StatusForbidden},
		{name: "negative duration", actor: "replay-only", method: http.MethodGet, path: base + "?from=2026-10-08&to=2026-10-08&min_duration=-1", want: http.StatusBadRequest},
		{name: "reversed duration", actor: "replay-only", method: http.MethodGet, path: base + "?from=2026-10-08&to=2026-10-08&min_duration=61&max_duration=60", want: http.StatusBadRequest},
		{name: "invalid events", actor: "replay-only", method: http.MethodGet, path: base + "?from=2026-10-08&to=2026-10-08&has_events=yes", want: http.StatusBadRequest},
		{name: "long search", actor: "replay-only", method: http.MethodGet, path: base + "?from=2026-10-08&to=2026-10-08&q=" + strings.Repeat("x", 201), want: http.StatusBadRequest},
	} {
		t.Run(request.name, func(t *testing.T) {
			response := f.request(t, request.actor, request.method, request.path, "")
			if response.Code != request.want {
				t.Fatalf("status=%d body=%s, want %d", response.Code, response.Body.String(), request.want)
			}
		})
	}
}

func TestReplayListTotalRespectsDateRangeAndCaps(t *testing.T) {
	f := newReplayFixture(t, config.ReplayEnv{Enabled: true})
	ctx := context.Background()
	if _, err := f.pool.Pool.Exec(ctx, `insert into replay_sessions
  (site_id,session_id,started_at,last_seen_at,day,bytes,pages,blob_key)
select $1,g,'2026-10-08 10:00Z','2026-10-08 10:00Z','2026-10-08',1,1,'cap/'||g
from generate_series(1,10001) g`, f.siteID); err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Pool.Exec(ctx, `insert into replay_sessions(site_id,session_id,started_at,last_seen_at,day,bytes,pages,blob_key)
values ($1,20000,'2026-10-01 10:00Z','2026-10-01 10:00Z','2026-10-01',1,1,'outside')`, f.siteID); err != nil {
		t.Fatal(err)
	}
	response := f.request(t, "owner", http.MethodGet, fmt.Sprintf("/api/private/sites/%d/replays?from=2026-10-08&to=2026-10-08&limit=1", f.siteID), "")
	if response.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
	}
	var page struct {
		Total       int  `json:"total"`
		TotalCapped bool `json:"total_capped"`
	}
	if err := json.NewDecoder(response.Body).Decode(&page); err != nil {
		t.Fatal(err)
	}
	if page.Total != 10000 || !page.TotalCapped {
		t.Fatalf("total=%d capped=%t, want 10000/true", page.Total, page.TotalCapped)
	}
}

func TestReplayListIncludesHotClosedAndMissingSessionDetails(t *testing.T) {
	f := newReplayFixture(t, config.ReplayEnv{Enabled: true})
	ctx := context.Background()
	if err := db.EnsurePartitions(ctx, f.pool.Pool, time.Date(2026, 10, 7, 0, 0, 0, 0, time.UTC), time.Date(2026, 10, 10, 0, 0, 0, 0, time.UTC)); err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Pool.Exec(ctx, `insert into dict(kind,id,value) values
  (9,91,'Firefox'),(9,92,'Safari'),(10,101,'Linux'),(10,102,'iOS'),(12,121,'Berlin'),(12,122,'Pune')`); err != nil {
		t.Fatal(err)
	}
	statements := []string{
		`insert into day_close(site_id,day,status) values ($1,'2026-10-07','done')`,
		`insert into sessions
  (site_id,retention_class,session_id,visitor_id,start,last,local_day,country,browser_id,os_id,device,city_id,pageviews,events)
values ($1,30,201,1,'2026-10-08 10:00Z','2026-10-08 10:05Z','2026-10-08','DE',91,101,0,121,2,3)`,
		`insert into sessions_closed
  (site_id,day,visitor_id,session_id,country,browser_id,os_id,device,city_id,pageviews,custom,duration_ms,engagement_ms,vd_n,flags,seq,seq_engage,seq_scroll,started_at)
values ($1,'2026-10-07',2,202,'IN',92,102,1,122,4,6,60000,1000,1,0,array[]::integer[],array[]::integer[],array[]::smallint[],'2026-10-07 09:00Z')`,
		`insert into replay_sessions(site_id,session_id,started_at,last_seen_at,day,bytes,pages,blob_key) values
  ($1,201,'2026-10-08 10:00Z','2026-10-08 10:05Z','2026-10-08',100,2,'hot'),
  ($1,202,'2026-10-07 09:00Z','2026-10-07 09:01Z','2026-10-07',100,4,'closed'),
  ($1,203,'2026-10-06 08:00Z','2026-10-06 08:01Z','2026-10-06',100,1,'missing')`,
	}
	for _, statement := range statements {
		if _, err := f.pool.Pool.Exec(ctx, statement, f.siteID); err != nil {
			t.Fatal(err)
		}
	}

	response := f.request(t, "owner", http.MethodGet, fmt.Sprintf("/api/private/sites/%d/replays?from=2026-10-01&to=2026-10-09", f.siteID), "")
	if response.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
	}
	var page struct {
		Data []struct {
			SessionID int64  `json:"session_id,string"`
			Browser   string `json:"browser"`
			OS        string `json:"os"`
			Device    string `json:"device"`
			Country   string `json:"country"`
			City      string `json:"city"`
			Actions   int32  `json:"actions"`
		} `json:"data"`
	}
	if err := json.NewDecoder(response.Body).Decode(&page); err != nil {
		t.Fatal(err)
	}
	if len(page.Data) != 3 {
		t.Fatalf("data=%+v", page.Data)
	}
	want := map[int64]struct {
		browser, os, device, country, city string
		actions                            int32
	}{
		201: {"Firefox", "Linux", "desktop", "DE", "Berlin", 5},
		202: {"Safari", "iOS", "mobile", "IN", "Pune", 10},
		203: {"", "", "", "", "", 0},
	}
	for _, item := range page.Data {
		expected := want[item.SessionID]
		if item.Browser != expected.browser || item.OS != expected.os || item.Device != expected.device || item.Country != expected.country || item.City != expected.city || item.Actions != expected.actions {
			t.Errorf("session %d details=%+v, want=%+v", item.SessionID, item, expected)
		}
	}
}

// The site keeps its data 30 days now. Visits of the open days from before the
// change, from a longer and from a shorter setting, keep their details.
func TestReplayListShowsVisitsFromBeforeAChangeOfRetention(t *testing.T) {
	f := newReplayFixture(t, config.ReplayEnv{Enabled: true})
	ctx := context.Background()
	if err := db.EnsurePartitions(ctx, f.pool.Pool, time.Date(2026, 10, 8, 0, 0, 0, 0, time.UTC), time.Date(2026, 10, 10, 0, 0, 0, 0, time.UTC)); err != nil {
		t.Fatal(err)
	}
	for _, statement := range []string{
		`insert into sessions(site_id,retention_class,session_id,visitor_id,start,last,local_day,country,pageviews,events)
select $1,class,200+class,class,'2026-10-08 10:00Z','2026-10-08 10:05Z','2026-10-08','DE',2,3 from unnest(array[7,30,365]) class`,
		`insert into replay_sessions(site_id,session_id,started_at,last_seen_at,day,bytes,pages,blob_key)
select $1,200+class,'2026-10-08 10:00Z','2026-10-08 10:05Z','2026-10-08',100,2,'visit'||class from unnest(array[7,30,365]) class`,
	} {
		if _, err := f.pool.Pool.Exec(ctx, statement, f.siteID); err != nil {
			t.Fatal(err)
		}
	}
	response := f.request(t, "owner", http.MethodGet, fmt.Sprintf("/api/private/sites/%d/replays?from=2026-10-01&to=2026-10-09", f.siteID), "")
	if response.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
	}
	if got := strings.Count(response.Body.String(), `"country":"DE"`); got != 3 {
		t.Errorf("%d of 3 recordings have the details of their visit: %s", got, response.Body.String())
	}
}

func TestReplayDataServesGzip(t *testing.T) {
	f := newReplayFixture(t, config.ReplayEnv{Enabled: true})
	ctx := context.Background()
	started := time.Date(2026, 10, 8, 10, 0, 0, 0, time.UTC)
	key := replay.SessionKey(f.siteID, started, 123)
	var compressed bytes.Buffer
	zw := gzip.NewWriter(&compressed)
	_, _ = zw.Write([]byte("{\"event\":1}\n"))
	_ = zw.Close()
	if _, err := f.blobs.Append(ctx, key, bytes.NewReader(compressed.Bytes())); err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Pool.Exec(ctx, `insert into replay_sessions(site_id,session_id,started_at,last_seen_at,day,bytes,pages,blob_key) values ($1,123,$2,$2,'2026-10-08',$3,1,$4)`, f.siteID, started, compressed.Len(), key); err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodGet, fmt.Sprintf("/api/private/sites/%d/replays/123/data", f.siteID), nil)
	request.Header.Set("X-Test-Actor", "owner")
	response := &replayDeadlineRecorder{ResponseRecorder: httptest.NewRecorder()}
	f.handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK || response.Header().Get("Content-Encoding") != "gzip" || response.Header().Get("Content-Type") != "application/x-ndjson" {
		t.Fatalf("status=%d headers=%v body=%s", response.Code, response.Header(), response.Body.String())
	}
	zr, err := gzip.NewReader(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	plain, err := io.ReadAll(zr)
	if err != nil {
		t.Fatal(err)
	}
	if string(plain) != "{\"event\":1}\n" {
		t.Fatalf("data=%q", plain)
	}
	if !response.writeDeadlineCleared {
		t.Fatal("replay download did not clear the server write deadline")
	}
}

type replayDeadlineRecorder struct {
	*httptest.ResponseRecorder
	writeDeadlineCleared bool
}

func (r *replayDeadlineRecorder) SetWriteDeadline(deadline time.Time) error {
	r.writeDeadlineCleared = deadline.IsZero()
	return nil
}

func TestInstanceStorageNeverReturnsSecret(t *testing.T) {
	f := newReplayFixture(t, config.ReplayEnv{Enabled: true})
	stored, err := replay.SealStoredStorage(bytes.Repeat([]byte{7}, 32), replay.StoredStorage{Backend: "s3", S3: replay.S3Settings{
		Endpoint: "https://s3.example", Bucket: "replays", Region: "test", AccessKey: "access", SecretKey: "super-secret",
	}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Pool.Exec(context.Background(), `update instance_settings set settings=jsonb_set(settings,'{replay_storage}',$1::jsonb)`, stored); err != nil {
		t.Fatal(err)
	}
	response := f.request(t, "owner", http.MethodGet, "/api/private/instance/replay-storage", "")
	if response.Code != http.StatusOK || strings.Contains(response.Body.String(), "super-secret") || !strings.Contains(response.Body.String(), `"secret_key_set":true`) {
		t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
	}
}

func TestInstanceStorageMigrationRecordsSealedEndpoints(t *testing.T) {
	f := newReplayFixture(t, config.ReplayEnv{Enabled: true})
	stored, err := replay.SealStoredStorage(bytes.Repeat([]byte{7}, 32), replay.StoredStorage{Backend: "s3", S3: replay.S3Settings{
		Endpoint: "https://s3.example", Bucket: "replays", Region: "test", AccessKey: "access", SecretKey: "super-secret",
	}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Pool.Exec(context.Background(), `update instance_settings set settings=jsonb_set(settings,'{replay_storage}',$1::jsonb)`, stored); err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPut, "/api/private/instance/replay-storage", strings.NewReader(`{"backend":"disk","dir":"/var/lib/supermetry/replay-new","migrate":true}`))
	request.Header.Set("Authorization", "Bearer instance-admin-key")
	response := httptest.NewRecorder()
	f.handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
	}
	var migration []byte
	if err := f.pool.Pool.QueryRow(context.Background(), `select settings->'replay_migration' from instance_settings where id=true`).Scan(&migration); err != nil {
		t.Fatal(err)
	}
	var decoded struct {
		From        replay.StoredStorage `json:"from"`
		To          replay.StoredStorage `json:"to"`
		RequestedAt time.Time            `json:"requested_at"`
	}
	if err := json.Unmarshal(migration, &decoded); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(migration), "super-secret") || decoded.From.Backend != "s3" || decoded.To.Backend != "disk" || decoded.RequestedAt.IsZero() {
		t.Fatalf("migration=%s", migration)
	}
}

// Each save that changes something has one audit entry, and none of them has a key.
func TestASavedStorageIsInTheAuditLog(t *testing.T) {
	f := newReplayFixture(t, config.ReplayEnv{Enabled: true})
	ctx := context.Background()
	const path = "/api/private/instance/replay-storage"
	dir, second := t.TempDir(), t.TempDir()
	put := func(body string, status int) {
		t.Helper()
		if response := f.request(t, "owner", http.MethodPut, path, body); response.Code != status {
			t.Fatalf("status=%d body=%s, want %d", response.Code, response.Body.String(), status)
		}
	}
	last := func(count int) (text string) {
		t.Helper()
		var got int
		if err := f.pool.Pool.QueryRow(ctx, `
			select count(*), coalesce((array_agg(concat_ws(' ', actor_user_id is not null, metadata->>'backend_before', metadata->>'place_before', metadata->>'backend', metadata->>'place',
				metadata->>'keys_changed', metadata->>'other_settings_changed', metadata->>'files_move') order by id desc))[1], '')
			from audit_log where org_id is null and action='instance.replay_storage.updated'`).Scan(&got, &text); err != nil {
			t.Fatal(err)
		}
		if got != count {
			t.Fatalf("%d audit entries, want %d; the last one is %q", got, count, text)
		}
		return text
	}
	s3 := func(access, secret, region string) string {
		return fmt.Sprintf(`{"backend":"s3","s3":{"endpoint":"https://user:pass-word@s3.example/","bucket":"replays","region":%q,"access_key":%q,"secret_key":%q,"prefix":"a"}}`, region, access, secret)
	}
	const place = "https://s3.example/replays/a"
	entry := 0
	for _, step := range []struct{ name, body, want string }{
		{"another folder", fmt.Sprintf(`{"backend":"disk","dir":%q}`, dir), "disk " + dir + " false false false"},
		{"the same again", fmt.Sprintf(`{"backend":"disk","dir":%q}`, dir), ""},
		{"S3", s3("access-one", "secret-one", "r1"), "disk " + dir + " s3 " + place + " true false false"},
		{"the same again, with the key", s3("access-one", "secret-one", "r1"), ""},
		{"the same again, without the key", s3("access-one", "", "r1"), ""},
		{"another secret", s3("access-one", "secret-two", "r1"), "s3 " + place + " s3 " + place + " true false false"},
		{"another access key", s3("access-two", "", "r1"), "s3 " + place + " s3 " + place + " true false false"},
		{"another region", s3("access-two", "", "r2"), "s3 " + place + " s3 " + place + " false true false"},
		{"back, with a move", fmt.Sprintf(`{"backend":"disk","dir":%q,"migrate":true}`, second), "s3 " + place + " disk " + second + " false false true"},
	} {
		put(step.body, http.StatusOK)
		if step.want != "" {
			entry++
		}
		if got := last(entry); step.want != "" && !strings.HasPrefix(got, "t ") || !strings.HasSuffix(got, step.want) {
			t.Errorf("%s: %q, want %q", step.name, got, step.want)
		}
	}
	put(fmt.Sprintf(`{"backend":"disk","dir":%q,"migrate":true}`, second+"/inside"), http.StatusConflict)
	last(entry)
	var all string
	if err := f.pool.Pool.QueryRow(ctx, `select string_agg(metadata::text, ' ') from audit_log`).Scan(&all); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"access-one", "access-two", "secret-", "pass-word"} {
		if strings.Contains(all, key) {
			t.Errorf("the audit log has %q: %s", key, all)
		}
	}
}

func TestInstanceStorageRefusesAMoveToTheSamePlace(t *testing.T) {
	f := newReplayFixture(t, config.ReplayEnv{Enabled: true})
	dir := t.TempDir()
	put := func(body string) *httptest.ResponseRecorder {
		request := httptest.NewRequest(http.MethodPut, "/api/private/instance/replay-storage", strings.NewReader(body))
		request.Header.Set("Authorization", "Bearer instance-admin-key")
		response := httptest.NewRecorder()
		f.handler.ServeHTTP(response, request)
		return response
	}
	if response := put(fmt.Sprintf(`{"backend":"disk","dir":%q}`, dir)); response.Code != http.StatusOK {
		t.Fatalf("save without a move: status=%d body=%s", response.Code, response.Body.String())
	}
	nowhere := t.TempDir() + "/link"
	if err := os.Symlink(nowhere+"-missing", nowhere); err != nil {
		t.Fatal(err)
	}
	for _, next := range []string{dir, dir + "/", dir + "/inside", nowhere} {
		response := put(fmt.Sprintf(`{"backend":"disk","dir":%q,"migrate":true}`, next))
		if response.Code != http.StatusBadRequest || !strings.Contains(response.Body.String(), "the recordings cannot be moved") {
			t.Errorf("move to %s: status=%d body=%s", next, response.Code, response.Body.String())
		}
	}
	var saved string
	var waiting bool
	if err := f.pool.Pool.QueryRow(context.Background(), `
		select settings->'replay_storage'->>'dir', settings->'replay_migration' is not null from instance_settings where id`).Scan(&saved, &waiting); err != nil {
		t.Fatal(err)
	}
	if saved != dir || waiting {
		t.Fatalf("saved folder %q, waiting move %v; want %q and none", saved, waiting, dir)
	}
}

// What a save does to the request of a move; the whole table is in internal/replay.
func TestInstanceStorageSavesAndTheMove(t *testing.T) {
	f := newReplayFixture(t, config.ReplayEnv{Enabled: true})
	ctx := context.Background()
	a, b, c := t.TempDir(), t.TempDir(), t.TempDir()
	running := replay.ResolveStorage(config.ReplayEnv{}, "", replay.StoredStorage{Backend: "disk", Dir: a})
	f.deps.ReplayRunning = &running
	put := func(dir string, move bool, status int, want string) {
		t.Helper()
		request := httptest.NewRequest(http.MethodPut, "/api/private/instance/replay-storage", strings.NewReader(fmt.Sprintf(`{"backend":"disk","dir":%q,"migrate":%v}`, dir, move)))
		request.Header.Set("Authorization", "Bearer instance-admin-key")
		response := httptest.NewRecorder()
		platformhttp.New(f.deps).ServeHTTP(response, request)
		if response.Code != status {
			t.Fatalf("status=%d body=%s, want %d", response.Code, response.Body.String(), status)
		}
		if status == http.StatusConflict && !strings.Contains(response.Body.String(), `"replay_move_running"`) {
			t.Errorf("the answer has no code: %s", response.Body.String())
		}
		var got string
		if err := f.pool.Pool.QueryRow(ctx, `
			select concat_ws(' ', settings->'replay_storage'->>'dir', settings->'replay_migration'->'from'->>'dir', settings->'replay_migration'->'to'->>'dir')
			from instance_settings where id`).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Errorf("stored %q, want %q", got, want)
		}
	}
	put(a, false, http.StatusOK, a)
	put(b, true, http.StatusOK, b+" "+a+" "+b)
	put(c, true, http.StatusOK, c+" "+a+" "+c)
	put(c, false, http.StatusOK, c+" "+a+" "+c)
	put(b, false, http.StatusOK, b)
	put(c, true, http.StatusOK, c+" "+a+" "+c)

	running.Dir.V = c // the restart
	put(b, true, http.StatusConflict, c+" "+a+" "+c)
	put(a, false, http.StatusOK, a)
}

func TestReplayEndpointsForbiddenAcrossOrgs(t *testing.T) {
	f := newReplayFixture(t, config.ReplayEnv{Enabled: true})
	response := f.request(t, "foreign", http.MethodGet, fmt.Sprintf("/api/private/sites/%d/replays?from=2026-10-01&to=2026-10-09", f.siteID), "")
	if response.Code != http.StatusNotFound {
		t.Fatalf("status=%d body=%s, want 404", response.Code, response.Body.String())
	}
}

func TestReplayRequiresBothInstanceAndProjectPermission(t *testing.T) {
	for _, instance := range []bool{true, false} {
		t.Run(fmt.Sprint(instance), func(t *testing.T) {
			f := newReplayFixture(t, config.ReplayEnv{Enabled: instance})
			path := fmt.Sprintf("/api/private/sites/%d/replay-settings", f.siteID)
			response := f.request(t, "owner", http.MethodGet, path, "")
			if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"enabled":false`) {
				t.Fatalf("fresh settings: %d %s", response.Code, response.Body.String())
			}
			response = f.request(t, "owner", http.MethodPut, path, `{"enabled":true}`)
			want := http.StatusConflict
			if instance {
				want = http.StatusOK
			}
			if response.Code != want {
				t.Fatalf("enable: %d %s", response.Code, response.Body.String())
			}
			response = f.request(t, "owner", http.MethodPut, path, `{"enabled":false}`)
			if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"enabled":false`) {
				t.Fatalf("disable: %d %s", response.Code, response.Body.String())
			}
		})
	}
}

func TestAnonymousReplayReadsBlocked(t *testing.T) {
	f := newReplayFixture(t, config.ReplayEnv{Enabled: true}, privacy.Anonymous)
	for _, suffix := range []string{"", "/100/data", "/css/" + strings.Repeat("a", 64)} {
		response := f.request(t, "owner", http.MethodGet, fmt.Sprintf("/api/private/sites/%d/replays%s", f.siteID, suffix), "")
		if response.Code != http.StatusForbidden {
			t.Fatalf("%s: %d %s", suffix, response.Code, response.Body.String())
		}
	}
}

// Session IDs use all 64 bits; JavaScript numbers round anything above 2^53,
// so the API must send them as decimal strings like the sessions API does.
func TestReplayListSendsLargeSessionIDsAsStrings(t *testing.T) {
	f := newReplayFixture(t, config.ReplayEnv{Enabled: true})
	const sessionID int64 = 1683029196918025731
	started := time.Date(2026, 10, 8, 10, 0, 0, 0, time.UTC)
	if _, err := f.pool.Pool.Exec(context.Background(), `insert into replay_sessions(site_id,session_id,started_at,last_seen_at,day,bytes,pages,blob_key) values ($1,$2,$3,$3,'2026-10-08',100,1,$4)`,
		f.siteID, sessionID, started, replay.SessionKey(f.siteID, started, sessionID)); err != nil {
		t.Fatal(err)
	}
	response := f.request(t, "owner", http.MethodGet, fmt.Sprintf("/api/private/sites/%d/replays?from=2026-10-01&to=2026-10-09", f.siteID), "")
	if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), `"session_id":"1683029196918025731"`) {
		t.Fatalf("status=%d body=%s, want session_id as a string", response.Code, response.Body.String())
	}
}

func TestReplaySettingsAllowStricterProjectCaps(t *testing.T) {
	mask, rate, retention, quota := true, 20, 30, int64(1000)
	f := newReplayFixture(t, config.ReplayEnv{Enabled: true, Mask: &mask, SampleRate: &rate, Retention: &retention, QuotaBytes: &quota})
	path := fmt.Sprintf("/api/private/sites/%d/replay-settings", f.siteID)
	for _, body := range []string{`{"sample_rate":21}`, `{"retention_days":31}`, `{"quota_bytes":1001}`, `{"mask":false}`} {
		response := f.request(t, "owner", http.MethodPut, path, body)
		if response.Code != http.StatusConflict {
			t.Fatalf("body=%s status=%d response=%s", body, response.Code, response.Body.String())
		}
	}
	response := f.request(t, "owner", http.MethodPut, path, `{"enabled":true,"mask":true,"sample_rate":10,"retention_days":7,"quota_bytes":500}`)
	if response.Code != http.StatusOK {
		t.Fatalf("tightening: %d %s", response.Code, response.Body.String())
	}
	var settings replay.SiteSettings
	if err := json.Unmarshal(response.Body.Bytes(), &settings); err != nil {
		t.Fatal(err)
	}
	if !settings.Enabled || !settings.Mask.V || settings.SampleRate.V != 10 || settings.RetentionDays.V != 7 || settings.QuotaBytes.V != 500 {
		t.Fatalf("settings=%+v", settings)
	}
}

// The values that a project has chosen are still there when the rule that limits them is gone,
// also when its settings were saved in between. The dashboard leaves out what a rule limits.
func TestReplaySettingsKeepWhatARuleLimits(t *testing.T) {
	const chosen = `{"enabled":true,"mask":true,"sample_rate":80,"retention_days":90,"quota_bytes":5000}`
	mask, rate, retention, quota, organization := true, 20, 30, int64(1000), 7
	for name, rule := range map[string]struct {
		env          config.ReplayEnv
		organization *int
	}{
		"instance":     {env: config.ReplayEnv{Enabled: true, Mask: &mask, SampleRate: &rate, Retention: &retention, QuotaBytes: &quota}},
		"organization": {env: config.ReplayEnv{Enabled: true}, organization: &organization},
		"none":         {env: config.ReplayEnv{Enabled: true}},
	} {
		t.Run(name, func(t *testing.T) {
			f := newReplayFixture(t, config.ReplayEnv{Enabled: true})
			path := fmt.Sprintf("/api/private/sites/%d/replay-settings", f.siteID)
			under := func(env config.ReplayEnv, organization *int) {
				t.Helper()
				if _, err := f.pool.Pool.Exec(context.Background(), `update orgs set replay_retention_cap_days=$2 where id=(select org_id from sites where id=$1)`, f.siteID, organization); err != nil {
					t.Fatal(err)
				}
				f.deps.ReplayEnv = env
				f.handler = platformhttp.New(f.deps)
			}
			ask := func(method, body string) (got replay.SiteSettings) {
				t.Helper()
				response := f.request(t, "owner", method, path, body)
				if response.Code != http.StatusOK {
					t.Fatalf("%s %s: status=%d body=%s", method, body, response.Code, response.Body.String())
				}
				if err := json.Unmarshal(response.Body.Bytes(), &got); err != nil {
					t.Fatal(err)
				}
				return got
			}
			ask(http.MethodPut, chosen)

			under(rule.env, rule.organization)
			limited := ask(http.MethodGet, "")
			if saved := ask(http.MethodPut, `{"enabled":true,"consent":"always"}`); saved.Consent != "always" ||
				!reflect.DeepEqual(saved.Mask, limited.Mask) || !reflect.DeepEqual(saved.SampleRate, limited.SampleRate) ||
				!reflect.DeepEqual(saved.RetentionDays, limited.RetentionDays) || !reflect.DeepEqual(saved.QuotaBytes, limited.QuotaBytes) {
				t.Errorf("saved %+v, before %+v", saved, limited)
			}

			under(config.ReplayEnv{Enabled: true}, nil)
			got := ask(http.MethodGet, "")
			if !got.Mask.V || got.SampleRate.V != 80 || got.RetentionDays.V != 90 || got.QuotaBytes.V != 5000 || got.Consent != "always" {
				t.Errorf("without the rule: masking %t, rate %d, retention %d, quota %d, consent %s", got.Mask.V, got.SampleRate.V, got.RetentionDays.V, got.QuotaBytes.V, got.Consent)
			}
			// What is sent counts, also when it is the lower value.
			if got := ask(http.MethodPut, `{"enabled":true,"mask":false,"sample_rate":0}`); got.Mask.V || got.SampleRate.V != 0 || got.RetentionDays.V != 90 || got.Consent != "auto" {
				t.Errorf("after a change: %+v", got)
			}
		})
	}
}

// While the recordings move to another storage, one that is still in the old one plays.
func TestReplayDataFromTheOldStorage(t *testing.T) {
	f := newReplayFixture(t, config.ReplayEnv{Enabled: true})
	ctx := context.Background()
	old, err := replay.NewDiskStore(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	key := replay.SessionKey(f.siteID, time.Date(2026, 10, 8, 0, 0, 0, 0, time.UTC), 123)
	var recording bytes.Buffer
	zw := gzip.NewWriter(&recording)
	_, _ = zw.Write([]byte("recording"))
	_ = zw.Close()
	if _, err := old.Append(ctx, key, &recording); err != nil {
		t.Fatal(err)
	}
	if _, err := f.pool.Pool.Exec(ctx, `insert into replay_sessions(site_id,session_id,started_at,last_seen_at,day,bytes,pages,blob_key) values ($1,123,'2026-10-08 10:00Z','2026-10-08 10:01Z','2026-10-08',9,1,$2)`, f.siteID, key); err != nil {
		t.Fatal(err)
	}
	f.deps.ReplayStore = replay.NewMovingStore(f.pool.Pool, &replay.MoveRequest{}, f.blobs, func() (replay.BlobStore, error) { return old, nil })
	f.handler = platformhttp.New(f.deps)
	response := f.request(t, "owner", http.MethodGet, fmt.Sprintf("/api/private/sites/%d/replays/123/data", f.siteID), "")
	if response.Code != http.StatusOK {
		t.Fatalf("status=%d body=%q", response.Code, response.Body.String())
	}
	zr, err := gzip.NewReader(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	if plain, err := io.ReadAll(zr); err != nil || string(plain) != "recording" {
		t.Fatalf("data=%q, %v", plain, err)
	}
}

func TestStopUsingTheOldStorage(t *testing.T) {
	f := newReplayFixture(t, config.ReplayEnv{Enabled: true})
	ctx := context.Background()
	from, to := t.TempDir(), t.TempDir()
	running := replay.ResolveStorage(config.ReplayEnv{}, "", replay.StoredStorage{Backend: "disk", Dir: from})
	f.deps.ReplayRunning = &running
	f.handler = platformhttp.New(f.deps)
	const path = "/api/private/instance/replay-storage"
	stop := func(actor, place string) *httptest.ResponseRecorder {
		return f.request(t, actor, http.MethodDelete, path+"/old?place="+url.QueryEscape(place), "")
	}
	old := func() *replay.OldStorage {
		t.Helper()
		response := f.request(t, "owner", http.MethodGet, path, "")
		var got struct {
			OldStorage *replay.OldStorage `json:"old_storage"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &got); err != nil || response.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s, %v", response.Code, response.Body.String(), err)
		}
		return got.OldStorage
	}
	setMove := func(values string) {
		t.Helper()
		if _, err := f.pool.Pool.Exec(ctx, `update instance_settings set settings=jsonb_set(settings,'{replay_migration}',settings->'replay_migration' || $1::jsonb)`, values); err != nil {
			t.Fatal(err)
		}
	}

	for _, body := range []string{fmt.Sprintf(`{"backend":"disk","dir":%q}`, from), fmt.Sprintf(`{"backend":"disk","dir":%q,"migrate":true}`, to)} {
		if response := f.request(t, "owner", http.MethodPut, path, body); response.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
		}
	}
	if got := old(); got != nil {
		t.Errorf("before the restart: %+v, want none", got)
	}
	if response := stop("owner", from); response.Code != http.StatusConflict {
		t.Errorf("before the restart: status=%d body=%s", response.Code, response.Body.String())
	}
	running.Dir.V = to // the restart
	if got := old(); got == nil || !reflect.DeepEqual(*got, replay.OldStorage{Backend: "disk", Place: from, State: replay.OldNotBegun, FailedNames: []string{}, OtherNames: []string{}}) {
		t.Errorf("during the move: %+v", got)
	}
	if response := stop("owner", from); response.Code != http.StatusConflict || !strings.Contains(response.Body.String(), `"replay_move_running"`) {
		t.Errorf("before the move begins: status=%d body=%s", response.Code, response.Body.String())
	}
	setMove(fmt.Sprintf(`{"complete":true,"version":%d}`, replay.MoveVersion))
	if got := old(); got != nil {
		t.Errorf("after a move that left nothing: %+v, want none", got)
	}
	setMove(`{"left":2}`)
	left := int64(2)
	raw, err := store.InstanceReplayMove(ctx, f.pool)
	if err != nil {
		t.Fatal(err)
	}
	move, err := replay.OpenMoveRequest(f.deps.SecretKey, raw)
	if err != nil {
		t.Fatal(err)
	}
	f.deps.ReplayStore = replay.NewMovingStore(f.pool.Pool, move, f.blobs, func() (replay.BlobStore, error) { return nil, errors.New("no answer") })
	f.handler = platformhttp.New(f.deps)
	if got := old(); got == nil || !reflect.DeepEqual(*got, replay.OldStorage{Backend: "disk", Place: from, State: replay.OldUnreachable, Files: 2, NotCopied: &left, FailedNames: []string{}, OtherNames: []string{}}) {
		t.Errorf("after a move that left files: %+v", got)
	}

	if _, err := f.pool.Pool.Exec(ctx, `
		insert into profile_erasure_requests(site_id, profile_id, external_hash, requested_by, status, attempts, last_error)
		values ($1, 1, sha256('1'), 'user:1', 'failed', 5, 'delete replay: ' || $2 || ': no answer'),
		       ($1, 2, sha256('2'), 'user:1', 'failed', 5, 'another error')`, f.siteID, replay.OldStorageFailure); err != nil {
		t.Fatal(err)
	}
	// One waits for its recordings, the other only for the end of its waiting time.
	if _, err := f.pool.Pool.Exec(ctx, `
		insert into sites(org_id, public_id, name, timezone, retention_class, deleted_at, erasure_started_at, settings)
		select org_id, 'old-stor0001', 'Waits', 'UTC', 30, now() - interval '8 days', now(), '{"rows_erased":"1"}'::jsonb from sites where id = $1
		union all
		select org_id, 'old-stor0002', 'Deleted', 'UTC', 30, now(), null, '{}' from sites where id = $1`, f.siteID); err != nil {
		t.Fatal(err)
	}
	for _, actor := range []string{"viewer", "editor", "foreign"} {
		if response := stop(actor, from); response.Code != http.StatusForbidden {
			t.Errorf("%s: status=%d body=%s", actor, response.Code, response.Body.String())
		}
	}
	request := httptest.NewRequest(http.MethodDelete, path+"/old?place="+url.QueryEscape(from), nil)
	request.Header.Set("X-Test-Actor", "owner")
	response := httptest.NewRecorder()
	f.handler.ServeHTTP(response, request)
	if response.Code != http.StatusForbidden {
		t.Errorf("without a CSRF token: status=%d body=%s", response.Code, response.Body.String())
	}
	if response := stop("owner", to); response.Code != http.StatusConflict || !strings.Contains(response.Body.String(), `"replay_old_storage_changed"`) {
		t.Errorf("another place: status=%d body=%s", response.Code, response.Body.String())
	}
	if old() == nil {
		t.Fatal("a refused request has stopped the use")
	}

	// The server cannot compare the files of this storage now, so the number counts that was seen.
	for _, seen := range []string{"", "&not_copied=1", "&not_copied=unknown"} {
		if response := f.request(t, "owner", http.MethodDelete, path+"/old?place="+url.QueryEscape(from)+seen, ""); response.Code != http.StatusConflict || !strings.Contains(response.Body.String(), `"replay_old_files_changed"`) {
			t.Errorf("seen %q: status=%d body=%s", seen, response.Code, response.Body.String())
		}
	}
	stop = func(actor, place string) *httptest.ResponseRecorder {
		return f.request(t, actor, http.MethodDelete, path+"/old?not_copied=2&place="+url.QueryEscape(place), "")
	}
	if _, err := f.pool.Pool.Exec(ctx, `
		insert into old_storage_kinds(storage, kind) select settings->'replay_migration'->>'id', 'replay' from instance_settings where id
		union all select 'of-no-storage', 'replay'`); err != nil {
		t.Fatal(err)
	}
	if response := stop("owner", from); response.Code != http.StatusOK || strings.Contains(response.Body.String(), "old_storage") {
		t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
	}
	var kinds string
	if err := f.pool.Pool.QueryRow(ctx, `
		select coalesce(string_agg(coalesce(l->>'reason', 'none'), ', '), '') from old_storage_kinds
		left join instance_settings on id left join jsonb_array_elements(settings->'replay_left_storages') l on l->>'marker' = storage`).Scan(&kinds); err != nil || kinds != "stopped" {
		t.Errorf("the kinds of files are kept for %q, %v; want those of the storage", kinds, err)
	}
	var stored bool
	var dir, erasures, audit string
	if err := f.pool.Pool.QueryRow(ctx, `
		select settings ? 'replay_migration', settings->'replay_storage'->>'dir',
		       (select string_agg(concat_ws(' ', status, attempts, last_error), ', ' order by profile_id) from profile_erasure_requests),
		       (select string_agg(concat_ws(' ', actor_user_id is not null, metadata->>'place', metadata->>'files', metadata->>'erasures_started_again', metadata->>'open_erasures', metadata->>'open_erasure_ids' = (select jsonb_agg(id order by id)::text from profile_erasure_requests), metadata->>'projects_waiting_for_recordings'), ', ')
		        from audit_log where org_id is null and action = 'instance.replay_storage.old_stopped')
		from instance_settings where id`).Scan(&stored, &dir, &erasures, &audit); err != nil {
		t.Fatal(err)
	}
	if stored || dir != to {
		t.Errorf("request stored: %v, folder %q", stored, dir)
	}
	if want := "pending 0, failed 5 another error"; erasures != want {
		t.Errorf("erasures %q, want %q", erasures, want)
	}
	if want := "t " + from + " 2 1 2 t 1"; audit != want {
		t.Errorf("audit %q, want %q", audit, want)
	}
	if got, want := f.leftStorages(t), from+" stopped"; got != want {
		t.Errorf("list %q, want %q", got, want)
	}
	if response := stop("owner", from); response.Code != http.StatusConflict {
		t.Errorf("again: status=%d body=%s", response.Code, response.Body.String())
	}
}

// "Leave in place" ends the use of the old storage like the action.
func TestLeaveInPlaceEndsTheOldStorage(t *testing.T) {
	f := newReplayFixture(t, config.ReplayEnv{Enabled: true})
	ctx := context.Background()
	const path = "/api/private/instance/replay-storage"
	from, to := t.TempDir(), t.TempDir()
	running := replay.ResolveStorage(config.ReplayEnv{}, "", replay.StoredStorage{Backend: "disk", Dir: from})
	f.deps.ReplayRunning = &running
	f.handler = platformhttp.New(f.deps)
	put := func(dir string, move bool) {
		t.Helper()
		if response := f.request(t, "owner", http.MethodPut, path, fmt.Sprintf(`{"backend":"disk","dir":%q,"migrate":%v}`, dir, move)); response.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
		}
	}
	entries := func() (got string) {
		t.Helper()
		if err := f.pool.Pool.QueryRow(ctx, `
			select coalesce(string_agg(concat_ws(' ', actor_user_id is not null, metadata->>'place', metadata->>'left_in_place', metadata->>'open_erasures', metadata->>'erasures_started_again'), ', '), '')
			from audit_log where action = 'instance.replay_storage.old_stopped'`).Scan(&got); err != nil {
			t.Fatal(err)
		}
		return got
	}
	put(from, false)
	put(to, true)
	put(t.TempDir(), false) // before the restart, nothing was in use
	put(to, true)
	running.Dir.V = to
	if _, err := f.pool.Pool.Exec(ctx, `
		insert into profile_erasure_requests(site_id, profile_id, external_hash, requested_by, status, attempts, last_error, completed_at)
		values ($1, 1, sha256('1'), 'user:1', 'failed', 20, $2, null), ($1, 2, sha256('2'), 'user:1', 'done', 0, null, now()), ($1, 3, sha256('3'), 'user:1', 'pending', 0, null, null)`, f.siteID, replay.OldStorageFailure); err != nil {
		t.Fatal(err)
	}
	put(to, false) // new credentials
	if got := entries(); got != "" {
		t.Fatalf("audit entries %q, want none", got)
	}
	put(t.TempDir(), false)
	if got, want := entries(), "t "+from+" true 2 1"; got != want {
		t.Errorf("audit entries %q, want %q", got, want)
	}
	if got, want := f.leftStorages(t), to+" left_in_place, "+from+" left_in_place"; got != want { // the second move has taken from off the list
		t.Errorf("list %q, want %q", got, want)
	}
	var states string
	if err := f.pool.Pool.QueryRow(ctx, `select string_agg(status, ' ' order by profile_id) from profile_erasure_requests`).Scan(&states); err != nil || states != "pending done pending" {
		t.Errorf("requests %q, %v", states, err)
	}
}

// leftStorages returns the folders and reasons of the list of the storages that were left.
func (f replayFixture) leftStorages(t *testing.T) string {
	t.Helper()
	var raw []byte
	if err := f.pool.Pool.QueryRow(context.Background(), `select settings->'replay_left_storages' from instance_settings where id`).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	list, err := replay.DecodeLeft(raw)
	if err != nil {
		t.Fatal(err)
	}
	var texts []string
	for _, entry := range list {
		_, place := entry.Describe(f.deps.SecretKey)
		texts = append(texts, place+" "+entry.Reason)
	}
	return strings.Join(texts, ", ")
}

func TestAStorageThatIsLeftIsKeptOnTheList(t *testing.T) {
	f := newReplayFixture(t, config.ReplayEnv{Enabled: true})
	ctx := context.Background()
	const path = "/api/private/instance/replay-storage"
	from, to := t.TempDir(), t.TempDir()
	running := replay.ResolveStorage(config.ReplayEnv{}, "", replay.StoredStorage{Backend: "disk", Dir: from})
	f.deps.ReplayRunning = &running
	blobs, err := replay.NewDiskStore(from)
	if err != nil {
		t.Fatal(err)
	}
	f.deps.ReplayStore = blobs
	f.handler = platformhttp.New(f.deps)
	put := func(dir string) string {
		t.Helper()
		response := f.request(t, "owner", http.MethodPut, path, fmt.Sprintf(`{"backend":"disk","dir":%q}`, dir))
		if response.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
		}
		return response.Body.String()
	}
	put(from)
	if got := f.leftStorages(t); got != "" {
		t.Errorf("list %q before anything is left", got)
	}
	put(to)
	put(to)
	if got, want := f.leftStorages(t), from+" left_in_place"; got != want {
		t.Errorf("list %q, want %q", got, want)
	}
	// Without the marker, a disk that is not mounted later would look like one without files.
	var marker, audit string
	if err := f.pool.Pool.QueryRow(ctx, `
		select settings->'replay_left_storages'->0->>'marker',
		       (select string_agg(concat_ws(' ', actor_user_id is not null, metadata->>'backend', metadata->>'place', metadata->>'reason'), ', ')
		        from audit_log where org_id is null and action='instance.replay_storage.left')
		from instance_settings where id`).Scan(&marker, &audit); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(from + "/storage-move/" + marker); marker == "" || err != nil {
		t.Errorf("marker %q: %v", marker, err)
	}
	if want := "t disk " + from + " left_in_place"; audit != want {
		t.Errorf("audit %q, want %q", audit, want)
	}
}

type oldSession struct{}

func (oldSession) RequireRecentAuth(context.Context, string) error { return auth.ErrReauthRequired }

func TestReplayStorageNeedsAConfirmation(t *testing.T) {
	f := newReplayFixture(t, config.ReplayEnv{Enabled: true})
	f.deps.StepUp = oldSession{}
	f.handler = platformhttp.New(f.deps)
	const path = "/api/private/instance/replay-storage"
	body := fmt.Sprintf(`{"backend":"disk","dir":%q,"migrate":true}`, t.TempDir())
	for _, response := range []*httptest.ResponseRecorder{
		f.request(t, "owner", http.MethodPut, path, body),
		f.request(t, "owner", http.MethodDelete, path+"/old?place=x", ""),
	} {
		if response.Code != http.StatusForbidden || !strings.Contains(response.Body.String(), `"reauth_required"`) {
			t.Errorf("status=%d body=%s", response.Code, response.Body.String())
		}
	}
	if response := f.request(t, "owner", http.MethodGet, path, ""); response.Code != http.StatusOK {
		t.Errorf("read: status=%d", response.Code)
	}
	request := httptest.NewRequest(http.MethodPut, path, strings.NewReader(body))
	request.Header.Set("Authorization", "Bearer instance-admin-key")
	response := httptest.NewRecorder()
	f.handler.ServeHTTP(response, request)
	if response.Code != http.StatusOK {
		t.Errorf("with the API key: status=%d body=%s", response.Code, response.Body.String())
	}
}

// failingReplayStore gives the first bytes of a recording, and then the result of rest.
type failingReplayStore struct {
	replay.BlobStore
	open  func(context.Context) error // if set, the file cannot be opened
	first []byte
	rest  func(context.Context) error
}

func (s failingReplayStore) Open(ctx context.Context, _ string) (io.ReadCloser, error) {
	if s.open != nil {
		return nil, s.open(ctx)
	}
	return io.NopCloser(io.MultiReader(bytes.NewReader(s.first), readerFunc(func([]byte) (int, error) { return 0, s.rest(ctx) }))), nil
}

type readerFunc func([]byte) (int, error)

func (f readerFunc) Read(p []byte) (int, error) { return f(p) }

// A recording that the storage gives only in part must not look complete.
// A part that a killed server left incomplete: its whole events and all later parts are
// played, and the log says that something is missing.
func TestReplayDataWithAPartThatIsNotComplete(t *testing.T) {
	f := newReplayFixture(t, config.ReplayEnv{Enabled: true})
	key := replay.SessionKey(f.siteID, time.Date(2026, 10, 8, 0, 0, 0, 0, time.UTC), 987654321)
	if _, err := f.pool.Pool.Exec(context.Background(), `insert into replay_sessions(site_id,session_id,started_at,last_seen_at,day,bytes,pages,blob_key) values ($1,987654321,'2026-10-08 10:00Z','2026-10-08 10:01Z','2026-10-08',9,1,$2)`, f.siteID, key); err != nil {
		t.Fatal(err)
	}
	pack := func(text string) []byte {
		var packed bytes.Buffer
		zw := gzip.NewWriter(&packed)
		_, _ = io.WriteString(zw, text)
		_ = zw.Close()
		return packed.Bytes()
	}
	first, second := "{\"n\":1}\n", "{\"n\":2}\n"
	torn := pack(first)
	torn = torn[:len(torn)-8] // the end of a gzip file
	if _, err := f.blobs.Append(context.Background(), key, bytes.NewReader(append(torn, pack(second)...))); err != nil {
		t.Fatal(err)
	}
	var logged bytes.Buffer
	before := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logged, nil)))
	t.Cleanup(func() { slog.SetDefault(before) })
	response := f.request(t, "owner", http.MethodGet, fmt.Sprintf("/api/private/sites/%d/replays/987654321/data", f.siteID), "")
	zr, err := gzip.NewReader(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	if got, err := io.ReadAll(zr); err != nil || string(got) != first+second {
		t.Errorf("played %q, %v", got, err)
	}
	if got := logged.String(); !strings.Contains(got, fmt.Sprintf("incomplete_parts=1 their_bytes=%d their_events_shown=1", len(torn))) || strings.Contains(got, "987654321") {
		t.Errorf("log = %q, want what is missing, without the visit", got)
	}
}

func TestReplayDataWhenTheStorageFails(t *testing.T) {
	f := newReplayFixture(t, config.ReplayEnv{Enabled: true})
	key := replay.SessionKey(f.siteID, time.Date(2026, 10, 8, 0, 0, 0, 0, time.UTC), 123)
	if _, err := f.pool.Pool.Exec(context.Background(), `insert into replay_sessions(site_id,session_id,started_at,last_seen_at,day,bytes,pages,blob_key) values ($1,123,'2026-10-08 10:00Z','2026-10-08 10:01Z','2026-10-08',9,1,$2)`, f.siteID, key); err != nil {
		t.Fatal(err)
	}
	pack := func(size int) []byte {
		plain := make([]byte, size) // random, so that it does not become smaller
		_, _ = rand.Read(plain)
		var packed bytes.Buffer
		zw := gzip.NewWriter(&packed)
		_, _ = zw.Write(plain)
		_ = zw.Close()
		return packed.Bytes()
	}
	away := func(context.Context) error { return errors.New("no answer from storage.example") }
	small, large := pack(100), bytes.Repeat(pack(100<<10), 10) // more than the buffers on the way
	var logged bytes.Buffer                                    // a log handler writes one line at a time; it is read after the server has ended
	before := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&logged, nil)))
	t.Cleanup(func() { slog.SetDefault(before) })

	leaveNow, path := func() {}, "123/data"
	// get returns the answer and its body; leave ends the request after the first bytes.
	get := func(t *testing.T, store failingReplayStore, leave bool) (*http.Response, []byte, error) {
		t.Helper()
		logged.Reset()
		store.BlobStore = f.blobs
		deps := f.deps
		deps.ReplayStore = store
		server := httptest.NewServer(platformhttp.New(deps))
		defer server.Close() // waits for the handler
		ctx, cancel := context.WithCancel(context.Background())
		defer cancel()
		leaveNow = cancel
		request, err := http.NewRequestWithContext(ctx, http.MethodGet, fmt.Sprintf("%s/api/private/sites/%d/replays/%s", server.URL, f.siteID, path), nil)
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("X-Test-Actor", "owner")
		request.Header.Set("Accept-Encoding", "gzip")
		response, err := http.DefaultTransport.RoundTrip(request)
		if err != nil {
			return nil, nil, err
		}
		defer response.Body.Close()
		if leave {
			_, err := io.ReadFull(response.Body, make([]byte, 10))
			cancel()
			return response, nil, err
		}
		body, err := io.ReadAll(response.Body)
		return response, body, err
	}

	for name, first := range map[string][]byte{
		"between two parts, little sent": small, "between two parts, much sent": large,
		"in a part, much sent": append(bytes.Clone(large), small[:50]...),
	} {
		t.Run(name, func(t *testing.T) {
			if response, body, err := get(t, failingReplayStore{first: first, rest: away}, false); err == nil {
				t.Errorf("status %d with %d bytes looks complete", response.StatusCode, len(body))
			}
			if got := logged.String(); strings.Count(got, "\n") != 1 || !strings.Contains(got, "replay download stopped early") || strings.Contains(got, "storage.example") {
				t.Errorf("log = %q, want one line without the text of the storage", got)
			}
		})
	}
	silent := func(ctx context.Context) error {
		<-ctx.Done()
		return ctx.Err()
	}
	gone := func(context.Context) error { return fmt.Errorf("open: %w", fs.ErrNotExist) }
	for name, test := range map[string]struct {
		store failingReplayStore
		wait  time.Duration
		code  string
		cause string // in the log
	}{
		"away":                           {store: failingReplayStore{open: away}, code: "replay_storage_unavailable", cause: "unknown error"},
		"silent":                         {store: failingReplayStore{open: silent}, wait: 50 * time.Millisecond, code: "replay_storage_unavailable", cause: "did not answer in time"},
		"silent after the opening":       {store: failingReplayStore{rest: silent}, wait: 50 * time.Millisecond, code: "replay_storage_unavailable", cause: "did not answer in time"},
		"nothing read":                   {store: failingReplayStore{rest: away}, code: "replay_storage_unavailable", cause: "unknown error"},
		"a piece of the first part read": {store: failingReplayStore{first: small[:50], rest: away}, code: "replay_storage_unavailable", cause: "unknown error"},
		"the recording is gone":          {store: failingReplayStore{open: gone}, code: "recording_not_found"},
	} {
		t.Run(name, func(t *testing.T) {
			f.deps.ReplayOpenWait = test.wait
			defer func() { f.deps.ReplayOpenWait = 0 }()
			for _, file := range []string{"123/data", "css/" + strings.Repeat("a", 64)} {
				path = file
				status := http.StatusServiceUnavailable
				if test.cause == "" {
					status = http.StatusNotFound
				}
				response, body, err := get(t, test.store, false)
				if strings.HasPrefix(file, "css/") && test.store.first != nil {
					continue // a stylesheet is sent as it is stored
				}
				if err != nil || response.StatusCode != status || response.Header.Get("Content-Encoding") != "" ||
					response.Header.Get("Content-Type") != "application/problem+json" || !strings.Contains(string(body), `"code":"`+test.code+`"`) {
					t.Errorf("%s: answer %+v %q, %v; want a problem with status %d and code %s", file, response, body, err, status, test.code)
				}
				got := logged.String()
				if strings.Contains(string(body)+got, "storage.example") || !strings.Contains(got, test.cause) || (test.cause == "") != (got == "") {
					t.Errorf("%s: log = %q, want the cause %q without the text of the storage", file, got, test.cause)
				}
			}
			path = "123/data"
		})
	}
	t.Run("an empty recording", func(t *testing.T) {
		response, _, err := get(t, failingReplayStore{rest: func(context.Context) error { return io.EOF }}, false)
		if err != nil || response.StatusCode != http.StatusOK || logged.String() != "" {
			t.Errorf("answer %+v, %v; log %q", response, err, logged.String())
		}
	})
	t.Run("the viewer leaves before the first byte", func(t *testing.T) {
		_, _, err := get(t, failingReplayStore{rest: func(ctx context.Context) error {
			leaveNow()
			<-ctx.Done()
			return errors.New("connection closed")
		}}, false)
		if !errors.Is(err, context.Canceled) || logged.String() != "" {
			t.Errorf("error = %v, log = %q, want nothing logged", err, logged.String())
		}
	})
	leaves := map[string]failingReplayStore{
		"while the storage is read": {first: large, rest: func(ctx context.Context) error {
			<-ctx.Done()
			return errors.New("connection closed")
		}},
		"while much is sent": {first: bytes.Repeat(large, 40), rest: func(context.Context) error { return io.EOF }},
	}
	for name, store := range leaves {
		t.Run("the viewer leaves "+name, func(t *testing.T) {
			if _, _, err := get(t, store, true); err != nil {
				t.Fatal(err)
			}
			if got := logged.String(); got != "" {
				t.Errorf("log = %q, want nothing", got)
			}
		})
	}
}

// The server breaks off an answer that takes longer than its write timeout, so a storage that
// gives no answer must be reported before that.
func TestASilentStorageIsReportedWithinAShortWriteTimeout(t *testing.T) {
	for write, want := range map[time.Duration]time.Duration{time.Minute: 30 * time.Second, 40 * time.Second: 30 * time.Second, 20 * time.Second: 15 * time.Second} {
		if got := platformhttp.ReplayOpenWait(write); got != want {
			t.Errorf("with a write timeout of %s the storage has %s, want %s", write, got, want)
		}
	}
	const write = 2 * time.Second
	f := newReplayFixture(t, config.ReplayEnv{Enabled: true})
	deps := f.deps
	deps.ReplayOpenWait = platformhttp.ReplayOpenWait(write)
	deps.ReplayStore = failingReplayStore{BlobStore: f.blobs, open: func(ctx context.Context) error {
		<-ctx.Done()
		return ctx.Err()
	}}
	server := httptest.NewUnstartedServer(platformhttp.New(deps))
	server.Config.WriteTimeout = write
	server.Start()
	defer server.Close()
	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, fmt.Sprintf("%s/api/private/sites/%d/replays/css/%s", server.URL, f.siteID, strings.Repeat("a", 64)), nil)
	if err != nil {
		t.Fatal(err)
	}
	request.Header.Set("X-Test-Actor", "owner")
	response, err := http.DefaultTransport.RoundTrip(request)
	if err != nil {
		t.Fatalf("the connection broke: %v", err)
	}
	defer response.Body.Close()
	if body, err := io.ReadAll(response.Body); err != nil || response.StatusCode != http.StatusServiceUnavailable || !strings.Contains(string(body), "replay_storage_unavailable") {
		t.Errorf("status %d, %q, %v; want 503", response.StatusCode, body, err)
	}
}

// keepingStore refuses to delete the files of releases.
type keepingStore struct{ *replay.DiskStore }

func (s keepingStore) Delete(ctx context.Context, key string) (int64, error) {
	if strings.HasPrefix(key, "difs/") {
		return 0, errors.New("access denied")
	}
	return s.DiskStore.Delete(ctx, key)
}

// The server itself refuses the stop while the new storage does not have every file.
func TestTheStopIsRefusedWhileFilesAreNotCopied(t *testing.T) {
	f := newReplayFixture(t, config.ReplayEnv{Enabled: true})
	ctx := context.Background()
	from, to := t.TempDir(), t.TempDir()
	const path = "/api/private/instance/replay-storage"
	running := replay.ResolveStorage(config.ReplayEnv{}, "", replay.StoredStorage{Backend: "disk", Dir: from})
	f.deps.ReplayRunning = &running
	f.handler = platformhttp.New(f.deps)
	for _, body := range []string{fmt.Sprintf(`{"backend":"disk","dir":%q}`, from), fmt.Sprintf(`{"backend":"disk","dir":%q,"migrate":true}`, to)} {
		if response := f.request(t, "owner", http.MethodPut, path, body); response.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s", response.Code, response.Body.String())
		}
	}
	running.Dir.V = to // the restart
	raw, err := store.InstanceReplayMove(ctx, f.pool)
	if err != nil {
		t.Fatal(err)
	}
	move, err := replay.OpenMoveRequest(f.deps.SecretKey, raw)
	if err != nil {
		t.Fatal(err)
	}
	oldDisk, err := replay.NewDiskStore(from)
	if err != nil {
		t.Fatal(err)
	}
	newDisk, err := replay.NewDiskStore(to)
	if err != nil {
		t.Fatal(err)
	}
	put := func(key string) {
		t.Helper()
		if _, err := oldDisk.PutIfAbsent(ctx, key, strings.NewReader("text")); err != nil {
			t.Fatal(err)
		}
	}
	put("difs/1/abc")
	moving := replay.NewMovingStore(f.pool.Pool, move, newDisk, func() (replay.BlobStore, error) { return keepingStore{oldDisk}, nil })
	f.deps.ReplayStore = moving
	f.handler = platformhttp.New(f.deps)
	stop := func(want int, code string) {
		t.Helper()
		response := f.request(t, "owner", http.MethodDelete, path+"/old?place="+url.QueryEscape(from), "")
		if response.Code != want || !strings.Contains(response.Body.String(), code) {
			t.Errorf("status=%d body=%s, want %d %s", response.Code, response.Body.String(), want, code)
		}
	}
	shown := func(texts ...string) {
		t.Helper()
		response := f.request(t, "owner", http.MethodGet, path, "")
		for _, text := range texts {
			if !strings.Contains(response.Body.String(), text) {
				t.Errorf("body=%s, want %s", response.Body.String(), text)
			}
		}
	}
	shown(`"state":"not_begun"`, `"not_copied":null`, `"failed_files":0`, `"failed_names":[]`)
	if err := moving.Move(ctx); err == nil {
		t.Fatal("no error")
	}
	shown(`"state":"refuses_deletions"`, `"not_copied":0`)
	put("difs/1/later")
	stop(http.StatusConflict, `"replay_move_running"`)
	shown(`"state":"moving"`, `"not_copied":null`)
	if err := moving.Move(ctx); err == nil {
		t.Fatal("no error")
	}
	shown(`"state":"refuses_deletions"`, `"not_copied":0`)
	stop(http.StatusOK, `"backend"`)
	if got, err := store.InstanceReplayMove(ctx, f.pool); err != nil || got != nil {
		t.Errorf("the request is still there: %s, %v", got, err)
	}
}

// A disk that does not answer must not hold the lock on the settings.
func TestASaveWithADiskThatHangs(t *testing.T) {
	f := newReplayFixture(t, config.ReplayEnv{Enabled: true})
	const path = "/api/private/instance/replay-storage"
	from, hanging, other := t.TempDir(), t.TempDir(), t.TempDir()
	running := replay.ResolveStorage(config.ReplayEnv{}, "", replay.StoredStorage{Backend: "disk", Dir: from})
	f.deps.ReplayRunning = &running
	f.handler = platformhttp.New(f.deps)
	settingsAreFree := func(when string) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if _, err := f.pool.Pool.Exec(ctx, `select 1 from instance_settings for update nowait`); err != nil {
			t.Errorf("%s: %v", when, err)
		}
	}
	var asked atomic.Int32
	t.Cleanup(replay.HangPaths(300*time.Millisecond, func(absolute string) bool {
		if absolute != hanging {
			return false
		}
		asked.Add(1)
		settingsAreFree("while the disk is asked")
		return true
	}))
	for _, step := range []struct {
		dir    string
		move   bool
		status int
	}{
		{hanging, true, http.StatusBadRequest}, // it is not known whether it is another place
		{hanging, false, http.StatusOK},
		{other, false, http.StatusOK}, // the one that hangs is stored, but not in use
		{from, false, http.StatusOK},
	} {
		began := time.Now()
		response := f.request(t, "owner", http.MethodPut, path, fmt.Sprintf(`{"backend":"disk","dir":%q,"migrate":%v}`, step.dir, step.move))
		if response.Code != step.status {
			t.Errorf("%+v: status=%d body=%s", step, response.Code, response.Body.String())
		}
		if took := time.Since(began); took > 10*time.Second {
			t.Errorf("%+v took %s", step, took)
		}
		settingsAreFree("after the save")
	}
	if asked.Load() == 0 {
		t.Error("the disk was not asked, so the test shows nothing")
	}
}

// The organization says whether the storage of recordings is worth showing: for the settings of
// every project, not only the first, and as long as there are recordings.
func TestOrganizationSaysWhetherReplayIsInUse(t *testing.T) {
	f := newReplayFixture(t, config.ReplayEnv{Enabled: true})
	ctx := context.Background()
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := f.pool.Pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	var orgID int64
	if err := f.pool.Pool.QueryRow(ctx, `select org_id from sites where id=$1`, f.siteID).Scan(&orgID); err != nil {
		t.Fatal(err)
	}
	want := func(when string, inUse bool) {
		t.Helper()
		response := f.request(t, "owner", http.MethodGet, fmt.Sprintf("/api/private/orgs/%d", orgID), "")
		if response.Code != http.StatusOK || !strings.Contains(response.Body.String(), fmt.Sprintf(`"replay_in_use":%t`, inUse)) {
			t.Errorf("%s: status=%d body=%s, want %t", when, response.Code, response.Body.String(), inUse)
		}
	}
	want("nothing is on", false)
	exec(`update sites set settings='{"replay":{"enabled":true}}' where org_id<>$1`, orgID)
	want("another organization has it on", false)
	exec(`insert into sites(org_id,public_id,name,timezone,retention_class,settings) values ($1,'replaytest03','Later','UTC',30,'{"replay":{"enabled":true,"consent":"never"}}')`, orgID)
	want("a later project has it on", true)
	f.deps.ReplayEnv = config.ReplayEnv{}
	f.handler = platformhttp.New(f.deps)
	want("the instance does not permit it", false)
	exec(`insert into replay_sessions(site_id,session_id,started_at,last_seen_at,day,bytes,pages,blob_key) values ($1,1,'2026-10-08 10:00Z','2026-10-08 10:01Z','2026-10-08',9,1,'x')`, f.siteID)
	want("there are recordings", true)
	exec(`update sites set deleted_at=now() where org_id=$1`, orgID)
	want("the projects are deleted", false)
}
