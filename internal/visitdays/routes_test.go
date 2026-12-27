package visitdays_test

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"math"
	"net/http"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"supermetry/internal/apiroutes"
	"supermetry/internal/approllup"
	"supermetry/internal/closer"
	"supermetry/internal/testapi"
)

// The first two of twelve days lose their single visits, so a report has them from the third.
const (
	firstDay  = "2026-10-01"
	available = "2026-10-03"
)

// keptDays asks for days that keep their visits, with a cohort whose window reaches back to
// days that do not.
const keptDays = "?site_id={web}&period=custom&date_from=2026-10-06&date_to=2026-10-12&filter=cohort:is:"

// asks are the requests of a route: what follows its path, or the body of a POST. A GET route
// without one is asked for the whole range. {web} and {app} are the projects.
var asks = map[string][]string{
	"GET /stats/summary":      {"?site_id={web}&period=30d", "?site_id={web}&period=30d&filter=event:is:Signup", "?site_id={web}&period=custom&date_from=2026-10-01&date_to=2026-10-12&filter=country:is:US", keptDays + "{busy}", keptDays + "{others}", keptDays + "{busy}&format=csv", keptDays + "{busy}&format=csv&limit=all"},
	"GET /stats/timeseries":   {"?site_id={web}&period=30d", "?site_id={web}&period=custom&date_from=2026-10-01&date_to=2026-10-12&metrics=events", keptDays + "{busy}", keptDays + "{busy}&interval=week&metrics=visit_duration"},
	"GET /stats/breakdown":    {"?site_id={web}&period=30d&dimension=page", "?site_id={web}&period=30d&dimension=channel", "?site_id={web}&period=30d&dimension=goal", "?site_id={web}&period=30d&dimension=event&metrics=events", "?site_id={web}&period=30d&dimension=weekday", keptDays + "{busy}&dimension=country"},
	"GET /sessions/{session}": {"?site_id={web}"},
	"POST /query": {
		`{"site_id":{web},"date_range":{"from":"2026-10-01","to":"2026-10-12"},"metrics":["visitors","visits","bounce_rate"]}`,
		`{"site_id":{web},"date_range":{"from":"2026-10-01","to":"2026-10-12"},"metrics":["events"],"dimensions":["event"]}`,
		`{"site_id":{web},"date_range":{"from":"2026-10-01","to":"2026-10-12"},"metrics":["total_revenue"],"dimensions":["source"]}`,
		`{"site_id":{web},"date_range":{"from":"2026-10-01","to":"2026-10-12"},"metrics":["visitors"],"dimensions":["page","country"]}`,
		`{"site_id":{web},"date_range":{"from":"2026-10-01","to":"2026-10-12"},"metrics":["visitors"],"dimensions":["hour_of_day"]}`,
		`{"site_id":{web},"date_range":{"from":"2026-10-06","to":"2026-10-12"},"metrics":["visits"],"filters":[{"dimension":"cohort","operator":"is","values":["{busy}"]}]}`,
		`{"site_id":{web},"date_range":{"from":"2026-10-06","to":"2026-10-12"},"metrics":["visits"],"filters":[{"dimension":"cohort","operator":"is","values":["{others}"]}]}`,
	},
	"GET /sites/{site}/sessions": {"?from=2026-10-01&to=2026-10-12", "?from=2026-10-06&to=2026-10-12&filter=cohort:is:{busy}", "?from=2026-10-06&to=2026-10-12&filter=cohort:is:{others}"},
	"POST /heatmaps/query":       {`{"site_id":{web},"date_range":{"from":"2026-10-01","to":"2026-10-12"},"path":"/pricing","device":"desktop"}`},
	"POST /vitals/query":         {`{"site_id":{web},"date_range":{"from":"2026-10-01","to":"2026-10-12"}}`},
	"POST /funnels/query": {
		`{"site_id":{web},"date_range":{"from":"2026-10-01","to":"2026-10-12"},"steps":[{"type":"page","match":"exact","value":"/"},{"type":"page","match":"exact","value":"/pricing"}]}`,
		`{"site_id":{web},"date_range":{"from":"2026-10-01","to":"2026-10-12"},"count_by":"visitors","steps":[{"type":"page","match":"exact","value":"/"},{"type":"page","match":"exact","value":"/pricing"}]}`,
	},
	"POST /journeys/query":  {`{"site_id":{web},"date_range":{"from":"2026-10-01","to":"2026-10-12"},"steps":3,"limit":5}`},
	"POST /retention/query": {`{"site_id":{web},"date_range":{"from":"2026-10-01","to":"2026-10-12"},"interval":"day"}`},
	"POST /share/{slug}/query": {
		`{"section":"chart"}`, `{"section":"pages"}`, `{"section":"goals"}`, `{"section":"weekly_rhythm"}`,
	},
	"GET /share/{slug}/stats/summary": {""},
	"POST /sites/{site}/cohorts/evaluate": {
		`{"definition":{"match":"all","window_days":30,"conditions":[{"type":"activity","metric":"events","min_count":1}]},"sample_limit":50}`,
		`{"definition":{"match":"all","window_days":5,"conditions":[{"type":"activity","metric":"events","min_count":1}]},"sample_limit":50}`,
	},
	"POST /sites/{site}/obs/metrics/query": {`{"name":"none","agg":"avg","interval":"1h","from":"2026-10-01T00:00:00Z","to":"2026-10-12T00:00:00Z"}`},
	"GET /sites/{site}/revenue/report": {
		"?breakdown=source&from=2026-10-01&to=2026-10-12", "?breakdown=source&attribution=first_click&from=2026-10-01&to=2026-10-12",
	},
	"GET /sites/overview":                           {"?period=30d", "?period=7d", "?period=24h"},
	"GET /sites/{site}/suggestions":                 {"?dimension=page&q=a&from=2026-10-01&to=2026-10-12"},
	"GET /sites/{site}/app/product/adoption":        {"?by=country&from=2026-10-01&to=2026-10-12"},
	"GET /sites/{site}/app/releases/compare":        {"?a=1.0&b=1.1&from=2026-10-01&to=2026-10-12"},
	"GET /sites/{site}/app/performance/regressions": {"?base=1.0&target=1.1&from=2026-10-01&to=2026-10-12"},
	"GET /sites/{site}/app/transactions/detail":     {"?name=none&from=2026-10-01&to=2026-10-12"},
	"GET /sites/{site}/app/traces/{trace_id}":       {""},
	"GET /sites/{site}/obs/traces/{trace_id}/logs":  {""},
	"GET /sites/{site}/obs/logs":                    {"?from=2026-10-01T00:00:00Z&to=2026-10-12T00:00:00Z"},
	"GET /sites/{site}/pixel/stats":                 {"?campaign=none&from=2026-10-01&to=2026-10-12"},
	"GET /sites/{site}/replays":                     {"?from=2026-10-01&to=2026-10-12", "?from=2026-10-01&to=2026-10-12&q=pricing"},
}

var visitTables = regexp.MustCompile(visitTable)

// sqlWatch notes whether a statement reads single visits or events.
type sqlWatch struct {
	mu    sync.Mutex
	reads bool
}

func (w *sqlWatch) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if visitTables.MatchString(strings.ToLower(data.SQL)) {
		w.mu.Lock()
		w.reads = true
		w.mu.Unlock()
	}
	return ctx
}

func (w *sqlWatch) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (w *sqlWatch) take() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	reads := w.reads
	w.reads = false
	return reads
}

func civil(value string) time.Time {
	day, _ := time.Parse(time.DateOnly, value)
	return day
}

type sweep struct {
	env      *testapi.Env
	watch    *sqlWatch
	org      testapi.Org
	web, app testapi.Site
	values   map[string]string
	key      string
	uses     int
}

func newSweep(t *testing.T) *sweep {
	t.Helper()
	watch := &sqlWatch{}
	env := testapi.NewWithTracer(t, watch)
	org := env.Org(t)
	s := &sweep{env: env, watch: watch, org: org, web: env.DemoSite(t, org, 12), app: env.AppSite(t, org)}
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := env.Pool.Exec(t.Context(), sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	// The app has the same visits.
	for _, table := range []string{"sessions", "events"} {
		exec(`insert into `+table+` select (jsonb_populate_record(r, jsonb_build_object('site_id', $1::int))).* from `+table+` r where site_id=$2`, s.app.ID, s.web.ID)
	}
	exec(`update sites set retention_class=(select retention_class from sites where id=$2) where id=$1`, s.app.ID, s.web.ID)
	exec(`insert into site_last_event(site_id,last_event_at) select site_id,max(ts) from events group by site_id on conflict (site_id) do update set last_event_at=excluded.last_event_at`)
	env.RefreshSites(t)
	env.ReloadDictionary(t)
	for day := civil(firstDay); day.Before(civil("2026-10-12")); day = day.AddDate(0, 0, 1) {
		if _, err := closer.CloseDay(t.Context(), env.Pool, []int32{s.app.ID}, day); err != nil {
			t.Fatal(err)
		}
		if err := approllup.RecomputeDay(t.Context(), env.Pool, s.app.ID, day); err != nil {
			t.Fatal(err)
		}
	}
	id := func(sql string, args ...any) string {
		t.Helper()
		var value string
		if err := env.Pool.QueryRow(t.Context(), sql, args...).Scan(&value); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
		return value
	}
	share := env.Do(t, testapi.Req{
		Name: t.Name(), Method: http.MethodPost, Path: "/api/private/sites/" + s.web.String() + "/shares", Headers: testapi.SessionHeaders(env.Session(t, org.Owner)),
		Body: `{"config":{"sections":["kpis","chart","pages","goals","weekly_rhythm"],"date":{"mode":"fixed","from":"2026-10-01","to":"2026-10-12","max_days":31},"theme":"system","embed":{"enabled":false}}}`,
	})
	slug, _ := share.JSON.(map[string]any)["slug"].(string)
	if slug == "" {
		t.Fatalf("create share: %d %s", share.Status, share.Body)
	}
	// The visits of the second day are by a person who comes again after the removed days, and who
	// is in the cohort {busy} only with the events of that day; {others} are all but such people.
	const secondDay = "2026-10-02"
	person := id(`select e.profile_id::text from events e where site_id=$1 and profile_id is not null and local_day>='2026-10-06' group by 1 order by count(*) desc, 1 limit 1`, s.web.ID)
	for table, day := range map[string]string{"events": "local_day", "sessions_closed": "day"} {
		exec(`update `+table+` set profile_id=$2::text::int8 where site_id=$1 and `+day+`=$3::text::date`, s.web.ID, person, secondDay)
	}
	exec(`update profiles set first_seen_at=least(first_seen_at,$2::text::date::timestamptz) where id=$1::text::int8`, person, secondDay)
	enough := id(`select (count(*) filter (where local_day>$3::text::date)+1)::text from events where site_id=$1 and profile_id=$2::text::int8 and kind in (0,1)`, s.web.ID, person, secondDay)
	cohort := func(name, negate string) string {
		return id(`insert into cohorts(site_id,name,definition) values ($1,$2,$3::text::jsonb) returning id::text`, s.web.ID, name,
			`{"match":"all","window_days":30,"conditions":[{"type":"activity","metric":"events","min_count":`+enough+negate+`}]}`)
	}
	s.values = map[string]string{
		"{org}": fmt.Sprint(org.ID), "{user}": fmt.Sprint(org.Owner.ID), "{key}": "plan", "{slug}": slug,
		"{web}": s.web.String(), "{app}": s.app.String(), "{trace_id}": strings.Repeat("a", 32), "{release}": "1.0",
		"{busy}": cohort("Busy", ``), "{others}": cohort("Others", `,"negate":true`),
		"{funnel}":  id(`select min(id)::text from funnels where site_id=$1`, s.web.ID),
		"{id}":      id(`insert into app_feature_sets(site_id,name,event_names) values ($1,'Orders','{Signup,Purchase}') returning id::text`, s.app.ID),
		"{session}": id(`select min(session_id)::text from sessions_closed where site_id=$1 and day=$2`, s.web.ID, firstDay),
		"{profile}": id(`select profile_id::text from events where site_id=$1 and profile_id is not null group by 1 order by count(*) desc, 1 limit 1`, s.web.ID),
	}
	return s
}

func (s *sweep) expand(text string) string {
	for name, value := range s.values {
		text = strings.ReplaceAll(text, name, value)
	}
	return text
}

func (s *sweep) ask(t *testing.T, route apiroutes.Route, ask string) testapi.Resp {
	t.Helper()
	site := s.web
	if strings.Contains(route.Pattern, "/app/") || strings.Contains(route.Pattern, "/obs/") {
		site = s.app
	}
	path := s.expand(strings.ReplaceAll(route.Pattern, "{site}", site.String()))
	path = regexp.MustCompile(`\{[^}]*\}`).ReplaceAllString(path, "1")
	req := testapi.Req{Name: t.Name(), Method: route.Method, Path: path}
	if route.Method == http.MethodPost {
		req.Body = s.expand(ask)
	} else {
		req.Path += s.expand(ask)
	}
	switch {
	case strings.HasPrefix(path, "/api/public/"):
		req.APIKey = s.apiKey(t)
	case route.Method == http.MethodPost:
		req.Headers = testapi.SessionHeaders(s.env.Session(t, s.org.Owner))
	default:
		req.Cookie = s.env.Session(t, s.org.Owner)
	}
	return s.env.Do(t, req)
}

// apiKey is a new key before the limit of requests of the last one.
func (s *sweep) apiKey(t *testing.T) string {
	if s.uses%20 == 0 {
		s.key = s.env.APIKey(t, s.org, "stats:read", "profiles:read", "data:export", "replay:read")
	}
	s.uses++
	return s.key
}

// writes are the POST routes that change something and answer with that.
const writes = `
/admin/email/test /admin/organizations/{org}/erase /admin/organizations/{org}/restore /admin/update/apply /admin/update/check /admin/users
/admin/users/{user}/impersonate /admin/users/{user}/password-reset /admin/users/{user}/sessions/revoke
/api/github/webhook/{public_id} /api/embed/error-page/ /api/replay/chunk /api/replay/start /api-keys /api-keys/{key}/roll /app-events /attribution /events
/auth/email-change/confirm /auth/login /auth/logout /auth/oidc/begin /auth/oidc/code /auth/oidc/connected /auth/oidc/invite /auth/password-reset
/auth/password-reset/confirm /auth/reauth /auth/signup /setup /cohorts/{cohort}/duplicate /erasures/{erasure}/retry
/integrations/stripe/webhook/{endpoint} /invitations/{token}/accept
/me/demo-prompt/dismiss /me/email /me/identity /instance/replay-storage/left /instance/replay-storage/left/{id}/confirm /instance/replay-storage/left/{id}/files-gone /me/orgs/{org}/restore /me/password /me/totp /me/totp/recovery-codes
/orgs /orgs/{org}/api-keys /orgs/{org}/api-keys/{key}/roll /orgs/{org}/channels /orgs/{org}/channels/{channel}/test /orgs/{org}/demo
/orgs/{org}/export-schedules /orgs/{org}/export-schedules/{schedule}/run /orgs/{org}/export-schedules/{schedule}/test
/orgs/{org}/github-stars/annotations /orgs/{org}/github-stars/repos /orgs/{org}/github-stars/repos/{id}/alerts/test
/orgs/{org}/github-stars/repos/{id}/rotate-secret /orgs/{org}/github-stars/repos/{id}/sync /orgs/{org}/invitations
/orgs/{org}/notification-templates/{kind}/preview /orgs/{org}/settings-import /share/{slug}/open
/sites /sites/{site}/alerts /sites/{site}/alert-silences /sites/{site}/annotations /sites/{site}/app/dsn-keys /sites/{site}/app/issues/bulk
/sites/{site}/app/issues/{issue}/comments /sites/{site}/app/issues/{issue}/merge /sites/{site}/app/issues/{issue}/unmerge
/sites/{site}/app/product/features /sites/{site}/app/users/erase /sites/{site}/app/views /sites/{site}/cohorts /sites/{site}/dashboards
/sites/{site}/dashboards/{dashboard}/default /sites/{site}/dashboards/{dashboard}/duplicate /sites/{site}/demo/heartbeat /sites/{site}/funnels
/sites/{site}/goals /sites/{site}/icon/refetch /sites/{site}/imports /sites/{site}/imports/ga4/connect /sites/{site}/imports/preview
/sites/{site}/imports/pull /sites/{site}/imports/pull/preview /sites/{site}/ingest-keys /sites/{site}/integrations/{provider}/backfill
/sites/{site}/integrations/{provider}/connect /sites/{site}/integrations/stripe /sites/{site}/links
/sites/{site}/notification-history/{delivery}/retry /sites/{site}/pixels /sites/{site}/purge-requests /sites/{site}/reports /sites/{site}/restore
/sites/{site}/segments /sites/{site}/shares /sites/{site}/tracking-pixels`

// silent are the GET routes that this test gets no numbers from, by the reason. None of them
// may read single visits or events; add a new one only after looking at its queries.
var silent = map[string]string{
	"needs an instance administrator, and shows sizes, settings and accounts": `
/admin/audit /admin/email /admin/organizations /admin/organizations/{org} /admin/organizations/{org}/github-star-repo-limit
/admin/organizations/{org}/replay-retention-cap /admin/security/2fa-policy /admin/settings /admin/sites /admin/system /admin/update /admin/users
/admin/users/{user} /admin/users/{user}/password-reset/{reset} /instance/replay-storage/left /metrics`,
	"signs in or connects another service": `
/api-keys /auth/email-change/confirm /auth/oidc/callback /auth/oidc/start /imports/ga4/callback /imports/ga4/connections
/imports/ga4/connections/{connection}/properties /integrations/{provider}/callback /invitations/{token} /sites/{site}/integrations`,
	"shows one stored object or a list of them": `
/erasures/{erasure} /imports/{import} /links/{link} /tracking-pixels/{id} /orgs/{org}/channels /orgs/{org}/export-schedules
/orgs/{org}/export-schedules/{schedule}/runs /orgs/{org}/notification-templates /orgs/{org}/settings-export /sites/{site}/alerts
/sites/{site}/alerts/{alert}/incidents /sites/{site}/alert-silences /sites/{site}/app/users/erasures/{erasure} /sites/{site}/app-settings
/sites/{site}/dashboards/{dashboard} /sites/{site}/detail-removal /sites/{site}/erasures /sites/{site}/imports/capabilities /sites/{site}/ingest-keys
/sites/{site}/notification-history /sites/{site}/pixels /sites/{site}/snippet`,
	"counts something else than visits": `
/api/github/stars/{owner}/{name} /c/{rest...} /px/{file} /links/{link}/stats /sites/{site}/pixels/stats /sites/{site}/search-console/top
/orgs/{org}/github-stars/annotations /orgs/{org}/github-stars/events /orgs/{org}/github-stars/repos /orgs/{org}/github-stars/repos/{id}/alerts
/orgs/{org}/github-stars/repos/{id}/trending /orgs/{org}/github-stars/series /orgs/{org}/github-stars/summary`,
	"reads the errors, traces and releases of an app": `
/sites/{site}/app/events/{event_id} /sites/{site}/app/events/{event_id}/attachments/{idx} /sites/{site}/app/issues/{issue}
/sites/{site}/app/issues/{issue}/activity /sites/{site}/app/issues/{issue}/breakdowns /sites/{site}/app/issues/{issue}/comments /sites/{site}/app/issues/{issue}/events
/sites/{site}/app/issues/{issue}/feedback /sites/{site}/app/issues/{issue}/merged /sites/{site}/app/monitors/{monitor}/checkins
/sites/{site}/app/releases/compare /sites/{site}/app/releases/{release} /sites/{site}/app/traces/{trace_id} /sites/{site}/app/transactions/detail`,
	"serves a file or a redirect":            `/api/embed/error-page/ /js/ /l/{slug} /replay.js /sites/{site}/replays/{replay_path...}`,
	"stays open, and shows the last minutes": `/realtime/stream`,
}

// changing are routes whose answer the test itself changes.
var changing = map[string]string{
	"GET /me/sessions":         "the test signs in for each request",
	"GET /orgs/{org}/api-keys": "the test makes keys",
	"GET /orgs/{org}/audit":    "keys and exports leave an entry",
}

const cohortDate = `"cohort_available_from":"2026-10-03"`

// dated are the routes that go on with smaller numbers, and the text that says since when they
// are complete.
var dated = map[string]string{
	"GET /stats/summary":                                   cohortDate,
	"GET /stats/timeseries":                                cohortDate,
	"GET /stats/breakdown":                                 cohortDate,
	"POST /query":                                          cohortDate,
	"GET /sites/{site}/sessions":                           cohortDate,
	"POST /heatmaps/query":                                 `"scroll_available_from":"2026-10-03"`,
	"POST /sites/{site}/cohorts/evaluate":                  `"data_available_from":"2026-10-03"`,
	"GET /sites/{site}/profiles":                           `"data_available_from":"2026-10-03"`,
	"POST /mcp":                                            `\"data_available_from\":\"2026-10-03\"`,
	"GET /sites/{site}/app/product/engagement":             `"data_available_from":"2026-10-03"`,
	"GET /sites/{site}/app/product/features/{id}/adoption": `"data_available_from":"2026-10-03"`,
	"GET /profiles/{profile}":                              `"data_available_from":"2026-10-03"`,
	"GET /sites/{site}/revenue/report":                     `"visits_available_from":"2026-10-03"`,
	"GET /sites/{site}/export":                             `"details_available_from": "2026-10-03"`,
}

// projects are the routes that show projects. Of these only the date of the first details changes.
var projects = []string{"GET /me", "GET /sites", "GET /sites/{site}", "POST /mcp"}

var projectDate = regexp.MustCompile(`,\\?"detail_available_from\\?":\\?"2026-10-03\\?"`)

// readers are the routes that read single visits or events for some request.
const readers = `
GET /profiles/{profile}
GET /sessions/{session}
GET /share/{slug}/stats/summary
GET /sites/{site}/app/product/active-users
GET /sites/{site}/app/product/adoption
GET /sites/{site}/app/product/engagement
GET /sites/{site}/app/product/features/{id}/adoption
GET /sites/{site}/events
GET /sites/{site}/export
GET /sites/{site}/imports/compare
GET /sites/{site}/power-users
GET /sites/{site}/profiles
GET /sites/{site}/properties
GET /sites/{site}/properties/{key}/values
GET /sites/{site}/replays
GET /sites/{site}/revenue/customers
GET /sites/{site}/revenue/report
GET /sites/{site}/sessions
GET /sites/overview
GET /sites/{site}/suggestions
GET /stats/breakdown
GET /stats/summary
GET /stats/timeseries
POST /funnels/query
POST /heatmaps/query
POST /journeys/query
POST /mcp
POST /query
POST /retention/query
POST /share/{slug}/query
POST /sites/{site}/cohorts/evaluate
POST /vitals/query`

// toolArguments are those of the MCP tools besides site and period.
var toolArguments = map[string][]string{
	"get_summary":             {``, `,"filters":[{"dimension":"event","operator":"is","values":["Signup"]}]`},
	"get_timeseries":          {`,"interval":"day","metrics":["visitors","events"]`},
	"get_breakdown":           {`,"dimension":"page","metrics":["visitors"]`, `,"dimension":"channel","metrics":["visitors"]`, `,"dimension":"weekday","metrics":["visitors"]`},
	"run_funnel":              {`,"funnel_id":{funnel}`},
	"get_funnel":              {`,"steps":[{"type":"event","value":"Signup"},{"type":"event","value":"Purchase"}]`},
	"get_event_breakdown":     {`,"by":"event"`},
	"get_user_journey":        {`,"from_screen":"/"`},
	"get_app_issue":           {`,"issue_id":1`},
	"get_issue_timeline":      {`,"issue":1`},
	"get_issue_impact":        {`,"issue":1`},
	"search_app_events":       {`,"query":"is:unresolved"`},
	"get_release_health":      {`,"release":"1.0"`},
	"compare_releases":        {`,"a":"1.0","b":"1.1"`},
	"get_transaction":         {`,"name":"none"`},
	"get_trace":               {`,"trace_id":"{trace_id}"`},
	"get_trace_logs":          {`,"trace_id":"{trace_id}"`},
	"search_logs":             {``},
	"list_goals":              {``},
	"get_realtime":            {``},
	"find_regression_release": {``},
}

type question struct {
	route apiroutes.Route
	ask   string
}

func (q question) name() string { return shortName(q.route) + " " + q.ask }

func shortName(route apiroutes.Route) string {
	return route.Method + " " + strings.TrimPrefix(strings.TrimPrefix(route.Pattern, "/api/private"), "/api/public/v1")
}

func (s *sweep) questions(t *testing.T) (list []question) {
	t.Helper()
	routes, unknown, err := apiroutes.Collect("../api", "../platform/http")
	if err != nil || len(routes) < 400 {
		t.Fatalf("found %d routes, %v, %v", len(routes), unknown, err)
	}
	for _, route := range routes {
		name := shortName(route)
		requests, listed := asks[name]
		switch {
		case name == "POST /mcp":
			requests = s.tools(t)
		case listed:
		case route.Method == http.MethodGet:
			requests = []string{"?site_id={web}&from=2026-10-01&to=2026-10-12"}
		case route.Method == http.MethodPost:
			if !slices.Contains(strings.Fields(writes), strings.TrimPrefix(name, "POST ")) {
				t.Errorf("%s: add a request to asks, or the route to writes if it changes something", name)
			}
		}
		if name == "GET /realtime/stream" {
			continue
		}
		for _, ask := range requests {
			list = append(list, question{route, ask})
			if late := strings.ReplaceAll(ask, firstDay, available); late != ask {
				list = append(list, question{route, late})
			}
		}
	}
	return list
}

// tools asks each MCP tool. One that is new is asked with a project and a period, and has to
// answer.
func (s *sweep) tools(t *testing.T) (list []string) {
	t.Helper()
	response := s.env.Do(t, testapi.Req{Name: t.Name(), Method: http.MethodPost, Path: "/api/public/v1/mcp", APIKey: s.apiKey(t), Body: `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`})
	var tools struct {
		Result struct {
			Tools []struct{ Name, Description string }
		}
	}
	if err := json.Unmarshal(response.Body, &tools); err != nil || len(tools.Result.Tools) < 25 {
		t.Fatalf("tools: %v, %s", err, response.Body)
	}
	for _, tool := range tools.Result.Tools {
		site := "{web}"
		if strings.HasPrefix(tool.Description, "App projects only.") {
			site = "{app}"
		}
		more, listed := toolArguments[tool.Name]
		if !listed {
			more = []string{""}
		}
		for _, arguments := range more {
			arguments = `{"site":` + site + `,"period":"30d"` + arguments + `}`
			switch tool.Name {
			case "list_sites":
				arguments = `{}`
			case "list_goals", "get_realtime", "get_issue_timeline", "get_issue_impact", "get_trace", "get_trace_logs", "search_logs":
				arguments = strings.Replace(arguments, `,"period":"30d"`, ``, 1)
			}
			list = append(list, `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"`+tool.Name+`","arguments":`+arguments+`}}`)
		}
	}
	return list
}

var sources = regexp.MustCompile(`"sources_used":\[[^]]*\]|\\"sources_used\\":\[[^]]*\]`)

// body is what a caller reads as the answer: not where the numbers are from, and the manifest
// of an export, since each archive has the time of its making. A CSV file has the date of a
// cohort in a header.
func body(t *testing.T, response testapi.Resp) string {
	t.Helper()
	if response.Headers.Get("Content-Type") != "application/zip" {
		text := sources.ReplaceAllString(string(response.Body), "")
		if day := response.Headers.Get("X-Supermetry-Cohort-Available-From"); day != "" {
			text += `"cohort_available_from":"` + day + `"`
		}
		return text
	}
	archive, err := zip.NewReader(bytes.NewReader(response.Body), int64(len(response.Body)))
	if err != nil {
		t.Fatal(err)
	}
	var all strings.Builder
	for _, file := range archive.File {
		reader, err := file.Open()
		if err != nil {
			t.Fatal(err)
		}
		content, err := io.ReadAll(reader)
		reader.Close()
		if err != nil {
			t.Fatal(err)
		}
		all.WriteString(file.Name + "\n" + regexp.MustCompile(`"generated_at": "[^"]*"`).ReplaceAllString(string(content), ""))
	}
	return all.String()
}

func refusal(response testapi.Resp) bool {
	if response.Status >= 400 && response.Status < 500 {
		return bytes.Contains(response.Body, []byte(`"available_from":"`+available+`"`))
	}
	return toolError(response) && bytes.Contains(response.Body, []byte("date range must start on "+available+" or later"))
}

func toolError(response testapi.Resp) bool {
	return bytes.Contains(response.Body, []byte(`"error":{"code"`)) || bytes.Contains(response.Body, []byte(`"isError":true`))
}

// onlyGrouped is true when the later report says that it grouped rare names, and nothing else
// is different: each name has at most what it had, "Other" has exactly the rest.
func onlyGrouped(t *testing.T, before, after []byte) bool {
	t.Helper()
	type report struct {
		Columns []string
		Rows    []map[string]any
		rest    map[string]any
	}
	read := func(body []byte) (r report, grouped bool) {
		var all map[string]any
		if json.Unmarshal(body, &all) != nil {
			return r, false
		}
		if result, ok := all["result"].(map[string]any); ok { // a tool: its report is JSON in a text
			content, _ := result["content"].([]any)
			if len(content) != 1 {
				return r, false
			}
			text, _ := content[0].(map[string]any)["text"].(string)
			all = nil
			if json.Unmarshal([]byte(text), &all) != nil {
				return r, false
			}
			body = []byte(text)
		}
		if json.Unmarshal(body, &r) != nil || len(r.Columns) != 2 {
			return r, false
		}
		from := all
		if meta, ok := all["meta"].(map[string]any); ok {
			from = meta
			delete(meta, "sources_used")
		}
		grouped, _ = from["names_grouped"].(bool)
		delete(from, "names_grouped")
		delete(all, "rows")
		r.rest = all
		return r, grouped
	}
	was, groupedBefore := read(before)
	now, grouped := read(after)
	if groupedBefore || !grouped || !reflect.DeepEqual(was.rest, now.rest) {
		return false
	}
	name, number := was.Columns[0], was.Columns[1]
	left := map[string]float64{}
	for _, row := range was.Rows {
		value, ok := row[number].(float64)
		label, isText := row[name].(string)
		if !ok || !isText {
			return false
		}
		left[label] += value
	}
	other := 0.0
	for _, row := range now.Rows {
		value, ok := row[number].(float64)
		label, isText := row[name].(string)
		if !ok || !isText {
			return false
		}
		if label == "Other" {
			other += value
			continue
		}
		if value > left[label] {
			return false
		}
		left[label] -= value
	}
	for _, value := range left {
		other -= value
	}
	return math.Abs(other) < 0.005
}

// compare asks again after the first days have only totals, and returns how each route answered.
// With rowsLeft their rows are still there: the visitors of a cohort can then be complete, although
// the answer has the date.
func (s *sweep) compare(t *testing.T, questions []question, before map[string]testapi.Resp, rowsLeft bool) map[string][]string {
	t.Helper()
	outcome := map[string][]string{}
	for _, q := range questions {
		name, response := shortName(q.route), s.ask(t, q.route, q.ask)
		if changing[name] != "" {
			continue
		}
		was := before[q.route.Pattern+q.name()]
		old, now := body(t, was), body(t, response)
		switch {
		case was.Status == response.Status && old == now:
			outcome[name] = append(outcome[name], "same")
		case refusal(response) && strings.Contains(q.ask, available):
			t.Errorf("%s: refused, although it starts on the first day that it names", q.name())
		case refusal(response):
			outcome[name] = append(outcome[name], "refused")
		case slices.Contains(projects, name) && response.Status == http.StatusOK && projectDate.MatchString(now) && projectDate.ReplaceAllString(now, "") == old:
			outcome[name] = append(outcome[name], "project dated")
		case dated[name] != "" && response.Status == http.StatusOK && strings.Contains(now, dated[name]):
			outcome[name] = append(outcome[name], "dated")
			for _, text := range []string{cohortDate + ",", "," + cohortDate, cohortDate} {
				now = strings.Replace(now, text, "", 1)
			}
			if (strings.Contains(q.ask, "{busy}") || strings.Contains(q.ask, "{others}")) && old == now && !rowsLeft {
				t.Errorf("%s: the cohort is the same without the removed days, so this shows nothing", q.name())
			}
		case was.Status == http.StatusOK && response.Status == http.StatusOK && onlyGrouped(t, was.Body, response.Body):
			outcome[name] = append(outcome[name], "grouped")
		default:
			t.Errorf("%s: a different answer that does not say so\n before %d %.600s\n after  %d %.600s", q.name(), was.Status, old, response.Status, now)
		}
	}
	return outcome
}

// Every route of the API is asked before and after the first days lose their single visits.
// It answers the same, or says from when on it can. A route that is not known here fails.
func TestEveryRouteSaysWhenVisitsAreMissing(t *testing.T) {
	s := newSweep(t)
	questions := s.questions(t)
	reasons := map[string]bool{}
	for _, patterns := range silent {
		for _, pattern := range strings.Fields(patterns) {
			reasons["GET "+pattern] = true
		}
	}
	reads, answered, before := map[string]bool{}, map[string]bool{}, map[string]testapi.Resp{}
	for _, q := range questions {
		s.watch.take()
		response := s.ask(t, q.route, q.ask)
		before[q.route.Pattern+q.name()] = response
		name := shortName(q.route)
		if s.watch.take() {
			reads[name] = true
		}
		if response.Status == http.StatusOK {
			answered[name] = true
		} else if _, listed := asks[name]; !reasons[name] && response.Status != http.StatusSeeOther || listed && !reasons[name] {
			t.Errorf("%s: %d %.200s; add a request that it answers to asks, or the reason to silent", q.name(), response.Status, response.Body)
		}
		if name == "POST /mcp" && toolError(response) && !bytes.Contains(response.Body, []byte("not found")) {
			t.Errorf("%s: %.300s; add its arguments to toolArguments", q.name(), response.Body)
		}
	}
	delete(reads, "GET /me") // the sign-ins
	want := map[string]bool{}
	for _, name := range strings.Split(strings.TrimSpace(readers), "\n") {
		want[name] = true
	}
	for name := range want {
		if !reads[name] {
			t.Errorf("%s reads no visits here; the request does not test it", name)
		}
	}
	for name := range reads {
		if !want[name] {
			t.Errorf("%s reads visits or events: add it to readers, with requests that show it", name)
		}
	}

	gone := []time.Time{civil(firstDay), civil(firstDay).AddDate(0, 0, 1)}
	s.env.RemoveDetails(t, s.web, gone...)
	s.env.RemoveDetails(t, s.app, gone...)

	outcome := s.compare(t, questions, before, false)
	for name := range dated {
		if !slices.Contains(outcome[name], "dated") {
			t.Errorf("%s has no date of its own: %v", name, outcome[name])
		}
	}
	for _, name := range projects {
		if !slices.Contains(outcome[name], "project dated") {
			t.Errorf("%s does not say from when a project has details: %v", name, outcome[name])
		}
	}
	for _, name := range slices.Sorted(maps.Keys(want)) {
		t.Logf("%-60s %s", name, strings.Join(outcome[name], " "))
	}
	t.Logf("%d requests to %d routes that answer", len(questions), len(answered))
}
