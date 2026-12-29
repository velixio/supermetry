package api

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"embed"
	"encoding/hex"
	"encoding/json"
	"io"
	"log/slog"
	"math"
	"net/http"
	"net/netip"
	"path"
	"runtime/debug"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"go.yaml.in/yaml/v3"

	"supermetry/internal/appissues"
	"supermetry/internal/appquery"
	"supermetry/internal/clientip"
	"supermetry/internal/config"
	"supermetry/internal/dict"
	"supermetry/internal/dropstats"
	"supermetry/internal/ingest"
	"supermetry/internal/links"
	"supermetry/internal/obslogs"
	"supermetry/internal/opencounters"
	"supermetry/internal/privacy"
	"supermetry/internal/querylimit"
	"supermetry/internal/realtime"
	"supermetry/internal/routehits"
	"supermetry/internal/session"
	"supermetry/internal/sites"
	"supermetry/internal/tracker"
)

const (
	publicPrefix  = "/api/public/v1"
	privatePrefix = "/api/private"
)

//go:embed openapi.yaml
var contractFS embed.FS

type principalContextKey struct{}

type dictionaryResolver interface {
	Value(dict.Kind, int32) (string, bool)
}

// RollupBackfillProgressFunc loads cluster-wide progress from PostgreSQL.
type RollupBackfillProgressFunc func(context.Context) (running bool, daysDone, totalDays int, err error)

// FailedErasuresFunc reports durable erasure requests that exhausted their
// retries, or are unfinished after a day, and need an administrator's attention.
type FailedErasuresFunc func(context.Context) (int64, error)

type DropStatsReader interface {
	Read(context.Context, []dropstats.SiteDay) ([]dropstats.SiteSummary, error)
}

// Deps contains the services exposed by the analytics HTTP router.
type Deps struct {
	Config         config.Config
	Version        string
	SchemaVersion  int64
	Query          queryService
	SessionExplore sessionExploreService
	Revenue        revenueService
	Cohorts        cohortService
	Heatmaps       heatmapService
	Ingest         http.Handler
	AppIngest      http.Handler // app health reports; nil disables the endpoint
	// SentryAPI serves the Sentry-compatible upload and release API under /api/0/. Nil leaves the routes off.
	SentryAPI    http.Handler
	SentryIngest SentryIngest // Sentry-compatible /api/{id}/envelope|store|security; nil disables it
	OTLPIngest   SentryIngest // OTLP/HTTP traces at /api/{id}/otlp/v1/traces; nil disables it
	// Links serves the public short-link redirect and tracking pixel. Optional.
	Links  *links.Handler
	Pixels http.Handler
	// GitHubWebhook receives repository star webhooks, one URL per tracked repository. Nil leaves the route off.
	GitHubWebhook http.Handler
	// GitHubStarCount serves the public star count of a tracked repository. Nil leaves the route off.
	GitHubStarCount http.Handler
	// StripeWebhook receives signed Stripe deliveries, one URL per connected site. Nil leaves the route off.
	StripeWebhook http.Handler
	// StripeAttribution issues short-lived checkout attribution ids to the tracked page. Nil leaves the route off.
	StripeAttribution   http.Handler
	OpenCounters        *opencounters.Handler
	OpenCountersEnabled bool
	Replay              http.Handler
	ReplayCSS           http.Handler
	PublicAuth          Authenticator
	PrivateAuth         Authenticator
	AppQuery            *appquery.Querier  // App Health reads for the MCP tools; nil disables them
	AppIssues           *appissues.Service // issue timeline and impact for the MCP tools; nil disables them
	AppLogs             *obslogs.Reader    // log search for the MCP tools; nil disables them
	Sites               sites.Registry     // resolves site ownership for every site-scoped request
	UI                  http.Handler       // the embedded dashboard; serves every GET that no API route claims
	RateLimiter         ingest.RateLimiter
	Sessions            session.Store
	MinuteSource        realtime.MinuteSource
	RealtimeStream      *realtime.Hub // live updates over server-sent events; nil turns them off
	Dictionary          dictionaryResolver
	// Platform serves the application routes implemented under
	// internal/platform/http. Those handlers resolve the complete platform
	// principal required by authz.Can and transactional audit records.
	Platform               http.Handler
	Now                    func() time.Time
	RateLimitNow           func() time.Time
	Ready                  func() bool
	RollupBackfillProgress RollupBackfillProgressFunc
	FailedProfileErasures  FailedErasuresFunc
	FailedAppUserErasures  FailedErasuresFunc
	DropStats              DropStatsReader
}

// NewRouter mounts the public integration API, private dashboard API and
// operational endpoints on a standard-library ServeMux.
// SentryIngest serves the Sentry-compatible intake. Its paths (/api/{id}/...)
// cannot be registered on the mux next to the fixed /api/private/ subtree, so
// the router offers it each request first.
type SentryIngest interface {
	http.Handler
	Matches(*http.Request) bool
}

func NewRouter(deps Deps) http.Handler {
	if deps.PublicAuth == nil {
		deps.PublicAuth = StaticKey(deps.Config.AdminAPIKey)
	}
	if deps.RateLimiter == nil {
		deps.RateLimiter = ingest.NewTokenBuckets(2, 30)
	}
	now := deps.Now
	if now == nil {
		now = time.Now
	}
	rateLimitNow := deps.RateLimitNow
	if rateLimitNow == nil {
		// Security throttling uses wall time rather than the injectable analytics
		// clock, which may intentionally be fixed for historical queries.
		rateLimitNow = time.Now
	}
	apiLimiter := newAPITokenBuckets(2, 30, rateLimitNow)

	queries := deps.Query
	if deps.Config.Tracking.Mode != privacy.Identified && queries != nil {
		queries = anonymousQueries{queryService: queries, paths: deps.Config.TrackingPaths}
	}
	h := &handlers{query: queries, sessions: deps.SessionExplore, revenue: deps.Revenue, cohorts: deps.Cohorts, heatmaps: deps.Heatmaps, now: deps.Now}
	explore, hasExplore := deps.Query.(exploreService)
	mux := http.NewServeMux()

	public := http.NewServeMux()
	registerStats(public, publicPrefix, h)
	if hasExplore {
		registerExplore(public, publicPrefix, explore)
	}
	registerSessionExplore(public, publicPrefix, h)
	mcpDeps := MCPDeps{
		Query: queries, TrackingMode: deps.Config.Tracking.Mode, TrackingPaths: deps.Config.TrackingPaths, Resources: deps.Platform, Sessions: deps.Sessions, Now: deps.Now,
		Dictionary: deps.Dictionary, MinuteSource: deps.MinuteSource,
	}
	if deps.AppQuery != nil {
		mcpDeps.AppHealth = deps.AppQuery
		mcpDeps.AppProduct = deps.AppQuery
	}
	if deps.AppIssues != nil {
		mcpDeps.AppIssues = deps.AppIssues
	}
	if deps.AppLogs != nil {
		mcpDeps.AppLogs = deps.AppLogs
	}
	mcp := NewMCPHandler(mcpDeps)
	mux.Handle("POST "+publicPrefix+"/mcp", authenticateRateLimited(deps.PublicAuth, deps.Sites, deps.RateLimiter, apiLimiter, deps.Config.TrustedProxies, rateLimitNow, true, mcp))
	public.HandleFunc("POST "+publicPrefix+"/query", h.queryRequest)
	public.HandleFunc("POST "+publicPrefix+"/heatmaps/query", h.heatmapRequest)
	public.HandleFunc("POST "+publicPrefix+"/vitals/query", h.vitalsRequest)
	public.HandleFunc("POST "+publicPrefix+"/funnels/query", h.funnelRequest)
	public.HandleFunc("POST "+publicPrefix+"/journeys/query", h.journeyRequest)
	public.HandleFunc("POST "+publicPrefix+"/retention/query", h.retentionRequest)
	public.HandleFunc("GET "+publicPrefix+"/realtime", realtimeHandler(deps.Sessions, deps.MinuteSource, deps.Now, deps.Dictionary))
	public.HandleFunc("GET "+publicPrefix+"/realtime/summary", realtimeSummaryHandler(deps.Sessions, deps.Now))
	public.HandleFunc(publicPrefix+"/", func(w http.ResponseWriter, _ *http.Request) { writeProblem(w, notFound("API route not found")) })
	mux.Handle(publicPrefix+"/", authenticateRateLimited(deps.PublicAuth, deps.Sites, deps.RateLimiter, apiLimiter, deps.Config.TrustedProxies, rateLimitNow, false, trackingReads(deps.Config.Tracking.Mode, routehits.WrapFile(public, routehits.File(deps.Config.RouteHitsFile)))))

	private := http.NewServeMux()
	registerStats(private, privatePrefix, h)
	if hasExplore {
		registerExplore(private, privatePrefix, explore)
	}
	registerSessionExplore(private, privatePrefix, h)
	private.HandleFunc("GET "+privatePrefix+"/sites/{site}/revenue/report", h.revenueReport)
	private.HandleFunc("GET "+privatePrefix+"/sites/{site}/revenue/customers", h.revenueCustomers)
	private.HandleFunc("POST "+privatePrefix+"/sites/{site}/cohorts/evaluate", h.evaluateCohort)
	private.HandleFunc("GET "+privatePrefix+"/sites/{site}/power-users", h.listPowerUsers)
	private.HandleFunc("POST "+privatePrefix+"/query", h.queryRequest)
	private.HandleFunc("POST "+privatePrefix+"/heatmaps/query", h.heatmapRequest)
	private.HandleFunc("POST "+privatePrefix+"/vitals/query", h.vitalsRequest)
	private.HandleFunc("POST "+privatePrefix+"/funnels/query", h.funnelRequest)
	private.HandleFunc("POST "+privatePrefix+"/journeys/query", h.journeyRequest)
	private.HandleFunc("POST "+privatePrefix+"/retention/query", h.retentionRequest)
	private.HandleFunc("GET "+privatePrefix+"/realtime", realtimeHandler(deps.Sessions, deps.MinuteSource, deps.Now, deps.Dictionary))
	private.HandleFunc("GET "+privatePrefix+"/realtime/summary", realtimeSummaryHandler(deps.Sessions, deps.Now))
	private.HandleFunc("GET "+privatePrefix+"/health", dataHealthHandler(deps.RollupBackfillProgress, deps.FailedProfileErasures, deps.FailedAppUserErasures, deps.DropStats, deps.Sites, now))
	private.HandleFunc(privatePrefix+"/", func(w http.ResponseWriter, _ *http.Request) { writeProblem(w, notFound("API route not found")) })
	mux.Handle(privatePrefix+"/", authenticate(deps.PrivateAuth, deps.Sites, requireCSRF(trackingReads(deps.Config.Tracking.Mode, routehits.WrapFile(private, routehits.File(deps.Config.RouteHitsFile))))))
	mux.Handle("GET "+privatePrefix+"/realtime/stream", organizationFromQuery(authenticate(deps.PrivateAuth, deps.Sites, trackingReads(deps.Config.Tracking.Mode, realtimeStreamHandler(deps.RealtimeStream, deps.PrivateAuth)))))
	registerPlatformRoutes(mux, deps.Platform, deps.PublicAuth, deps.Sites, deps.RateLimiter, apiLimiter, deps.Config.TrustedProxies, rateLimitNow)

	neutral := neutralDeps{replay: deps.Replay, replayCSS: deps.ReplayCSS, recorder: recorderHandler(deps.Config.Replay.Enabled), replayEnabled: deps.Config.Replay.Enabled, eventPath: deps.Config.EventPath}
	if deps.Ingest != nil && deps.Config.EventPath != "" {
		ingest := trackerCORS(deps.Ingest)
		mux.Handle("POST "+deps.Config.EventPath, ingest)
		mux.Handle("OPTIONS "+deps.Config.EventPath, ingest)
		neutral.ingest = ingest
	}
	if deps.AppIngest != nil {
		mux.Handle("POST /api/public/v1/app-events", deps.AppIngest)
		mux.Handle("OPTIONS /api/public/v1/app-events", deps.AppIngest)
	}
	if deps.SentryIngest != nil {
		mux.Handle("GET /api/embed/error-page/", deps.SentryIngest)
		mux.Handle("POST /api/embed/error-page/", deps.SentryIngest)
		mux.Handle("OPTIONS /api/embed/error-page/", deps.SentryIngest)
	}
	if deps.SentryAPI != nil {
		// The Sentry intake matches only /api/{positive id}/..., so /api/0/ never collides with it.
		mux.Handle("/api/0/", deps.SentryAPI)
	}
	mux.Handle(neutralPrefix+"{site}", neutralHandler(neutral))
	mux.Handle(neutralPrefix+"{site}/{rest...}", neutralHandler(neutral))
	if deps.Links != nil {
		mux.HandleFunc("GET /l/{slug}", deps.Links.ServeRedirect)
		if deps.Pixels != nil {
			mux.Handle("GET /px/{file}", deps.Pixels)
		} else {
			mux.HandleFunc("GET /px/{file}", deps.Links.ServePixel)
		}
	}
	if deps.GitHubWebhook != nil {
		mux.Handle("POST /api/github/webhook/{public_id}", deps.GitHubWebhook)
	}
	if deps.StripeWebhook != nil {
		mux.Handle("POST "+publicPrefix+"/integrations/stripe/webhook/{endpoint}", deps.StripeWebhook)
	}
	if deps.StripeAttribution != nil {
		mux.Handle("POST "+publicPrefix+"/attribution", deps.StripeAttribution)
		mux.Handle("OPTIONS "+publicPrefix+"/attribution", deps.StripeAttribution)
	}
	if deps.GitHubStarCount != nil {
		mux.Handle("GET /api/github/stars/{owner}/{name}", deps.GitHubStarCount)
		mux.Handle("OPTIONS /api/github/stars/{owner}/{name}", deps.GitHubStarCount)
	}
	if deps.OpenCounters != nil && deps.OpenCountersEnabled {
		mux.Handle("GET /c/{rest...}", deps.OpenCounters)
	} else {
		mux.HandleFunc("GET /c/{rest...}", http.NotFound)
	}
	if deps.Config.Replay.Enabled && deps.Replay != nil {
		mux.Handle("POST /api/replay/start", deps.Replay)
		mux.Handle("OPTIONS /api/replay/start", deps.Replay)
		mux.Handle("POST /api/replay/chunk", deps.Replay)
		mux.Handle("OPTIONS /api/replay/chunk", deps.Replay)
	}
	if deps.Config.Replay.Enabled && deps.ReplayCSS != nil {
		mux.Handle("PUT /api/replay/css/{hash}", deps.ReplayCSS)
		mux.Handle("OPTIONS /api/replay/css/{hash}", deps.ReplayCSS)
	}
	var rootScripts http.Handler
	if deps.Config.TrackerPath != "" {
		mux.Handle("GET "+deps.Config.TrackerPath, tracker.Handler())
		mux.Handle("GET "+tracker.FullPath(deps.Config.TrackerPath), tracker.FullHandler())
		if deps.Sites != nil {
			tracker.SetEventPath(deps.Config.EventPath)
			if deps.Config.NeutralPaths {
				tracker.SetNeutralBase(deps.Config.BaseURL)
			} else {
				tracker.SetNeutralBase("")
			}
			dir := path.Dir(deps.Config.TrackerPath)
			tracker.SetScriptDir(dir)
			scripts := tracker.SiteHandlerWithPolicy(deps.Sites, deps.Config.Replay, deps.Config.Tracking.Mode)
			if dir == "/" {
				rootScripts = scripts
			} else {
				mux.Handle("GET "+dir+"/", scripts)
			}
		}
	}
	mux.Handle("GET /replay.js", neutral.recorder)
	mux.HandleFunc("GET /api/public/openapi.json", serveOpenAPI)
	if deps.UI != nil || rootScripts != nil {
		// Least specific pattern: API, intake, tracker and ops routes above take precedence.
		mux.Handle("/", http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.Method != http.MethodGet && r.Method != http.MethodHead {
				http.NotFound(w, r)
				return
			}
			if rootScripts != nil && tracker.IsRootSitePath(r.URL.Path) {
				rootScripts.ServeHTTP(w, r)
				return
			}
			if deps.UI == nil {
				http.NotFound(w, r)
				return
			}
			deps.UI.ServeHTTP(w, r)
		}))
	}
	healthResponse := func() HealthResponse {
		response := HealthResponse{Status: "ok"}
		if deps.Version != "" {
			response.Version = &deps.Version
			response.SchemaVersion = &deps.SchemaVersion
		}
		return response
	}
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, r, http.StatusOK, healthResponse())
	})
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, r *http.Request) {
		if deps.Ready != nil && !deps.Ready() {
			writeProblem(w, newProblem(http.StatusServiceUnavailable, "https://supermetry.com/problems/not-ready", "Service unavailable", "the service is not ready"))
			return
		}
		writeJSON(w, r, http.StatusOK, healthResponse())
	})
	mux.HandleFunc("GET /metrics", metricsHandler(deps.Config))

	reading := querylimit.PerRequest(mux, deps.Config.HTTPWriteTimeout)
	var root http.Handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if readsReports(r.URL.Path, deps.Config.EventPath) {
			reading.ServeHTTP(w, r)
			return
		}
		mux.ServeHTTP(w, r)
	})
	// Platform ingest paths (/api/{id}/...) cannot be registered on the mux next
	// to the fixed /api/private/ subtree, so each front door is offered the
	// request first.
	for _, front := range []SentryIngest{deps.SentryIngest, deps.OTLPIngest} {
		if front == nil {
			continue
		}
		front, next := front, root
		root = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if front.Matches(r) {
				front.ServeHTTP(w, r)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
	return requestID(recoverProblems(deps.Config.EventPath, routehits.WrapFile(root, routehits.File(deps.Config.RouteHitsFile))))
}

// readsReports leaves out the intake, which reads no reports and must stay cheap.
func readsReports(path, eventPath string) bool {
	return path != eventPath && path != publicPrefix+"/app-events" &&
		(strings.HasPrefix(path, privatePrefix+"/") || strings.HasPrefix(path, publicPrefix+"/"))
}

func trackerCORS(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Methods", "POST, OPTIONS")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type")
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func registerPlatformRoutes(mux *http.ServeMux, platform http.Handler, auth Authenticator, registry sites.Registry, keyedLimiter ingest.RateLimiter, anonymousLimiter *apiTokenBuckets, trustedProxies []netip.Prefix, now func() time.Time) {
	if platform == nil {
		return
	}
	mux.Handle("GET "+privatePrefix+"/setup/status", anonymousRateLimited(anonymousLimiter, trustedProxies, platform))
	public := authenticateRateLimited(auth, registry, keyedLimiter, anonymousLimiter, trustedProxies, now, false, platform)
	for _, pattern := range []string{
		"PUT " + privatePrefix + "/sites/{site}/replays/{session}/saved",
		"DELETE " + privatePrefix + "/sites/{site}/replays/{session}/saved",
	} {
		mux.Handle(pattern, anonymousRateLimited(anonymousLimiter, trustedProxies, platform))
	}
	for _, pattern := range []string{
		"GET " + publicPrefix + "/api-keys",
		"POST " + publicPrefix + "/api-keys",
		"DELETE " + publicPrefix + "/api-keys/{key}",
		"POST " + publicPrefix + "/api-keys/{key}/roll",
		"GET " + publicPrefix + "/sites",
		"POST " + publicPrefix + "/sites",
		"GET " + publicPrefix + "/sites/{site}",
		"PATCH " + publicPrefix + "/sites/{site}",
		"DELETE " + publicPrefix + "/sites/{site}",
		"GET " + publicPrefix + "/sites/{site}/goals",
		"GET " + publicPrefix + "/sites/{site}/app/product/active-users",
		"GET " + publicPrefix + "/sites/{site}/app/product/adoption",
		"GET " + publicPrefix + "/sites/{site}/app/product/engagement",
		"GET " + publicPrefix + "/sites/{site}/app/product/features",
		"GET " + publicPrefix + "/sites/{site}/app/product/features/{id}/adoption",
		"POST " + publicPrefix + "/sites/{site}/goals",
		"PATCH " + publicPrefix + "/goals/{goal}",
		"DELETE " + publicPrefix + "/goals/{goal}",
		"GET " + publicPrefix + "/sites/{site}/annotations",
		"POST " + publicPrefix + "/sites/{site}/annotations",
		"PATCH " + publicPrefix + "/annotations/{annotation}",
		"DELETE " + publicPrefix + "/annotations/{annotation}",
		"GET " + publicPrefix + "/sites/{site}/funnels",
		"POST " + publicPrefix + "/sites/{site}/funnels",
		"PATCH " + publicPrefix + "/funnels/{funnel}",
		"DELETE " + publicPrefix + "/funnels/{funnel}",
		"GET " + publicPrefix + "/sites/{site}/obs/metrics",
		"POST " + publicPrefix + "/sites/{site}/obs/metrics/query",
		"GET " + publicPrefix + "/sites/{site}/segments",
		"POST " + publicPrefix + "/sites/{site}/segments",
		"PATCH " + publicPrefix + "/segments/{segment}",
		"DELETE " + publicPrefix + "/segments/{segment}",
		"GET " + publicPrefix + "/sites/{site}/obs/logs",
		"GET " + publicPrefix + "/sites/{site}/profiles",
		"GET " + publicPrefix + "/profiles/{profile}",
		"GET " + publicPrefix + "/erasures/{erasure}",
	} {
		mux.Handle(pattern, public)
	}
	for _, pattern := range []string{
		"GET " + privatePrefix + "/admin/users",
		"POST " + privatePrefix + "/admin/users",
		"PATCH " + privatePrefix + "/admin/users/{user}",
		"DELETE " + privatePrefix + "/admin/users/{user}",
		"POST " + privatePrefix + "/admin/users/{user}/impersonate",
		"GET " + privatePrefix + "/admin/users/{user}",
		"POST " + privatePrefix + "/admin/users/{user}/sessions/revoke",
		"POST " + privatePrefix + "/admin/users/{user}/password-reset",
		"DELETE " + privatePrefix + "/admin/users/{user}/identity",
		"GET " + privatePrefix + "/admin/users/{user}/password-reset/{reset}",
		"GET " + privatePrefix + "/admin/system",
		"GET " + privatePrefix + "/admin/organizations",
		"GET " + privatePrefix + "/admin/organizations/{org}",
		"DELETE " + privatePrefix + "/admin/organizations/{org}",
		"GET " + privatePrefix + "/admin/organizations/{org}/github-star-repo-limit",
		"PUT " + privatePrefix + "/admin/organizations/{org}/github-star-repo-limit",
		"DELETE " + privatePrefix + "/admin/organizations/{org}/github-star-repo-limit",
		"GET " + privatePrefix + "/admin/organizations/{org}/replay-retention-cap",
		"PUT " + privatePrefix + "/admin/organizations/{org}/replay-retention-cap",
		"DELETE " + privatePrefix + "/admin/organizations/{org}/replay-retention-cap",
		"POST " + privatePrefix + "/admin/organizations/{org}/restore",
		"POST " + privatePrefix + "/admin/organizations/{org}/erase",
		"GET " + privatePrefix + "/admin/sites",
		"PATCH " + privatePrefix + "/admin/sites/{site_id}",
		"GET " + privatePrefix + "/admin/settings",
		"PATCH " + privatePrefix + "/admin/settings",
		"GET " + privatePrefix + "/admin/email",
		"PUT " + privatePrefix + "/admin/email",
		"DELETE " + privatePrefix + "/admin/email",
		"POST " + privatePrefix + "/admin/email/test",
		"GET " + privatePrefix + "/admin/security/2fa-policy",
		"PUT " + privatePrefix + "/admin/security/2fa-policy",
		"PUT " + privatePrefix + "/admin/security/2fa-exemptions/{user}",
		"DELETE " + privatePrefix + "/admin/security/2fa-exemptions/{user}",
		"GET " + privatePrefix + "/admin/audit",
		"GET " + privatePrefix + "/admin/update",
		"POST " + privatePrefix + "/admin/update/check",
		"POST " + privatePrefix + "/admin/update/apply",
		"GET " + privatePrefix + "/auth/config",
		"POST " + privatePrefix + "/auth/login",
		"POST " + privatePrefix + "/auth/signup",
		"POST " + privatePrefix + "/auth/logout",
		"POST " + privatePrefix + "/auth/reauth",
		"GET " + privatePrefix + "/auth/oidc/start",
		"GET " + privatePrefix + "/auth/oidc/callback",
		"POST " + privatePrefix + "/auth/oidc/begin",
		"POST " + privatePrefix + "/auth/oidc/invite",
		"POST " + privatePrefix + "/auth/oidc/code",
		"POST " + privatePrefix + "/auth/oidc/connected",
		"POST " + privatePrefix + "/me/identity",
		"DELETE " + privatePrefix + "/me/identity",
		"POST " + privatePrefix + "/auth/password-reset",
		"POST " + privatePrefix + "/auth/password-reset/confirm",
		"GET " + privatePrefix + "/auth/email-change/confirm",
		"POST " + privatePrefix + "/auth/email-change/confirm",
		"POST " + privatePrefix + "/setup",
		"GET " + privatePrefix + "/me",
		"PATCH " + privatePrefix + "/me",
		"DELETE " + privatePrefix + "/me",
		"GET " + privatePrefix + "/me/orgs/deleted",
		"POST " + privatePrefix + "/me/orgs/{org}/restore",
		"POST " + privatePrefix + "/me/email",
		"POST " + privatePrefix + "/me/password",
		"POST " + privatePrefix + "/me/demo-prompt/dismiss",
		"GET " + privatePrefix + "/me/ip",
		"GET " + privatePrefix + "/me/app-notifications",
		"PUT " + privatePrefix + "/me/app-notifications/{site}",
		"GET " + privatePrefix + "/me/sessions",
		"DELETE " + privatePrefix + "/me/sessions",
		"DELETE " + privatePrefix + "/me/sessions/{session}",
		"POST " + privatePrefix + "/me/totp",
		"PATCH " + privatePrefix + "/me/totp",
		"DELETE " + privatePrefix + "/me/totp",
		"POST " + privatePrefix + "/me/totp/recovery-codes",
		"GET " + privatePrefix + "/sites/{site}/purge-requests",
		"POST " + privatePrefix + "/sites/{site}/purge-requests",
		"GET " + privatePrefix + "/orgs",
		"POST " + privatePrefix + "/orgs",
		"POST " + privatePrefix + "/orgs/{org}/demo",
		"POST " + privatePrefix + "/sites/{site}/demo/heartbeat",
		"GET " + privatePrefix + "/orgs/{org}/export-schedules",
		"POST " + privatePrefix + "/orgs/{org}/export-schedules",
		"PATCH " + privatePrefix + "/orgs/{org}/export-schedules/{schedule}",
		"DELETE " + privatePrefix + "/orgs/{org}/export-schedules/{schedule}",
		"POST " + privatePrefix + "/orgs/{org}/export-schedules/{schedule}/run",
		"POST " + privatePrefix + "/orgs/{org}/export-schedules/{schedule}/test",
		"GET " + privatePrefix + "/orgs/{org}/export-schedules/{schedule}/runs",
		"GET " + privatePrefix + "/orgs/{org}/settings-export",
		"POST " + privatePrefix + "/orgs/{org}/settings-import",
		"GET " + privatePrefix + "/orgs/{org}/github-stars/repos",
		"POST " + privatePrefix + "/orgs/{org}/github-stars/repos",
		"PATCH " + privatePrefix + "/orgs/{org}/github-stars/repos/{id}",
		"DELETE " + privatePrefix + "/orgs/{org}/github-stars/repos/{id}",
		"POST " + privatePrefix + "/orgs/{org}/github-stars/repos/{id}/rotate-secret",
		"POST " + privatePrefix + "/orgs/{org}/github-stars/repos/{id}/sync",
		"GET " + privatePrefix + "/orgs/{org}/github-stars/repos/{id}/trending",
		"GET " + privatePrefix + "/orgs/{org}/github-stars/repos/{id}/alerts",
		"PUT " + privatePrefix + "/orgs/{org}/github-stars/repos/{id}/alerts",
		"POST " + privatePrefix + "/orgs/{org}/github-stars/repos/{id}/alerts/test",
		"GET " + privatePrefix + "/orgs/{org}/github-stars/summary",
		"GET " + privatePrefix + "/orgs/{org}/github-stars/series",
		"GET " + privatePrefix + "/orgs/{org}/github-stars/events",
		"GET " + privatePrefix + "/orgs/{org}/github-stars/annotations",
		"POST " + privatePrefix + "/orgs/{org}/github-stars/annotations",
		"DELETE " + privatePrefix + "/orgs/{org}/github-stars/annotations/{annotation}",
		"DELETE " + privatePrefix + "/orgs/{org}/github-stars/users/{login}",
		"GET " + privatePrefix + "/orgs/{org}",
		"PATCH " + privatePrefix + "/orgs/{org}",
		"GET " + privatePrefix + "/orgs/{org}/sites/deleted",
		"GET " + privatePrefix + "/orgs/{org}/members",
		"PATCH " + privatePrefix + "/orgs/{org}/members/{user}",
		"DELETE " + privatePrefix + "/orgs/{org}/members/{user}",
		"DELETE " + privatePrefix + "/orgs/{org}/membership",
		"POST " + privatePrefix + "/orgs/{org}/invitations",
		"GET " + privatePrefix + "/orgs/{org}/invitations",
		"DELETE " + privatePrefix + "/orgs/{org}/invitations/{invitation}",
		"GET " + privatePrefix + "/orgs/{org}/api-keys",
		"DELETE " + privatePrefix + "/orgs/{org}/api-keys/{key}",
		"POST " + privatePrefix + "/sites/{site}/shares",
		"GET " + privatePrefix + "/sites/{site}/shares",
		"PATCH " + privatePrefix + "/sites/{site}/shares/{share}",
		"DELETE " + privatePrefix + "/sites/{site}/shares/{share}",
		"POST " + privatePrefix + "/sites/{site}/reports",
		"GET " + privatePrefix + "/sites/{site}/reports",
		"DELETE " + privatePrefix + "/sites/{site}/reports/{report}",
		"GET " + privatePrefix + "/orgs/{org}/channels",
		"POST " + privatePrefix + "/orgs/{org}/channels",
		"PATCH " + privatePrefix + "/orgs/{org}/channels/{channel}",
		"DELETE " + privatePrefix + "/orgs/{org}/channels/{channel}",
		"POST " + privatePrefix + "/orgs/{org}/channels/{channel}/test",
		"GET " + privatePrefix + "/sites/{site}/alerts",
		"POST " + privatePrefix + "/sites/{site}/alerts",
		"PATCH " + privatePrefix + "/sites/{site}/alerts/{alert}",
		"DELETE " + privatePrefix + "/sites/{site}/alerts/{alert}",
		"GET " + privatePrefix + "/sites/{site}/alerts/{alert}/incidents",
		"GET " + privatePrefix + "/sites/{site}/alert-silences",
		"POST " + privatePrefix + "/sites/{site}/alert-silences",
		"DELETE " + privatePrefix + "/sites/{site}/alert-silences/{silence}",
		"GET " + privatePrefix + "/sites/{site}/notification-history",
		"POST " + privatePrefix + "/sites/{site}/notification-history/{delivery}/retry",
		"GET " + privatePrefix + "/orgs/{org}/notification-templates",
		"PUT " + privatePrefix + "/orgs/{org}/notification-templates/{kind}",
		"DELETE " + privatePrefix + "/orgs/{org}/notification-templates/{kind}",
		"POST " + privatePrefix + "/orgs/{org}/notification-templates/{kind}/preview",
		"PUT " + privatePrefix + "/orgs/{org}/notification-settings",
		"GET " + privatePrefix + "/sites/{site}/integrations",
		"POST " + privatePrefix + "/sites/{site}/integrations/{provider}/connect",
		"POST " + privatePrefix + "/sites/{site}/integrations/{provider}/backfill",
		"DELETE " + privatePrefix + "/sites/{site}/integrations/{provider}",
		"GET " + privatePrefix + "/integrations/{provider}/callback",
		"GET " + privatePrefix + "/sites/{site}/integrations/stripe",
		"POST " + privatePrefix + "/sites/{site}/integrations/stripe",
		"PATCH " + privatePrefix + "/sites/{site}/integrations/stripe",
		"DELETE " + privatePrefix + "/sites/{site}/integrations/stripe",
		"GET " + privatePrefix + "/sites/{site}/search-console/top",
		"GET " + privatePrefix + "/invitations/{token}",
		"POST " + privatePrefix + "/invitations/{token}/accept",
		"POST " + privatePrefix + "/share/{slug}/open",
		"GET " + privatePrefix + "/sites",
		"GET " + privatePrefix + "/sites/overview",
		"POST " + privatePrefix + "/sites",
		"GET " + privatePrefix + "/sites/{site}",
		"GET " + privatePrefix + "/sites/{site}/snippet",
		"GET " + privatePrefix + "/sites/{site}/refused-hosts",
		"GET " + privatePrefix + "/sites/{site}/detail-removal",
		"POST " + privatePrefix + "/sites/{site}/icon/refetch",
		"PATCH " + privatePrefix + "/sites/{site}",
		"DELETE " + privatePrefix + "/sites/{site}",
		"POST " + privatePrefix + "/sites/{site}/restore",
		"POST " + privatePrefix + "/orgs/{org}/api-keys",
		"POST " + privatePrefix + "/orgs/{org}/api-keys/{key}/roll",
		"GET " + privatePrefix + "/orgs/{org}/audit",
		"DELETE " + privatePrefix + "/orgs/{org}",
		"GET " + privatePrefix + "/share/{slug}/stats/summary",
		"POST " + privatePrefix + "/share/{slug}/query",
		"GET " + privatePrefix + "/sites/{site}/goals",
		"POST " + privatePrefix + "/sites/{site}/goals",
		"PATCH " + privatePrefix + "/goals/{goal}",
		"DELETE " + privatePrefix + "/goals/{goal}",
		"GET " + privatePrefix + "/sites/{site}/annotations",
		"POST " + privatePrefix + "/sites/{site}/annotations",
		"PATCH " + privatePrefix + "/annotations/{annotation}",
		"DELETE " + privatePrefix + "/annotations/{annotation}",
		"GET " + privatePrefix + "/sites/{site}/links",
		"POST " + privatePrefix + "/sites/{site}/links",
		"GET " + privatePrefix + "/links/{link}",
		"PATCH " + privatePrefix + "/links/{link}",
		"DELETE " + privatePrefix + "/links/{link}",
		"GET " + privatePrefix + "/links/{link}/stats",
		"GET " + privatePrefix + "/sites/{site}/tracking-pixels",
		"POST " + privatePrefix + "/sites/{site}/tracking-pixels",
		"GET " + privatePrefix + "/tracking-pixels/{id}",
		"PATCH " + privatePrefix + "/tracking-pixels/{id}",
		"DELETE " + privatePrefix + "/tracking-pixels/{id}",
		"GET " + privatePrefix + "/sites/{site}/app-settings",
		"PUT " + privatePrefix + "/sites/{site}/app-settings",
		"GET " + privatePrefix + "/sites/{site}/app-link",
		"PUT " + privatePrefix + "/sites/{site}/app-link",
		"GET " + privatePrefix + "/sites/{site}/app/overview",
		"GET " + privatePrefix + "/sites/{site}/obs/metrics",
		"POST " + privatePrefix + "/sites/{site}/obs/metrics/query",
		"GET " + privatePrefix + "/sites/{site}/obs/logs",
		"GET " + privatePrefix + "/sites/{site}/obs/ingest",
		"GET " + privatePrefix + "/sites/{site}/obs/traces/{trace_id}/logs",
		"GET " + privatePrefix + "/sites/{site}/app/issues",
		"GET " + privatePrefix + "/sites/{site}/app/issues/{issue}",
		"PATCH " + privatePrefix + "/sites/{site}/app/issues/{issue}",
		"POST " + privatePrefix + "/sites/{site}/app/issues/bulk",
		"GET " + privatePrefix + "/sites/{site}/app/views",
		"POST " + privatePrefix + "/sites/{site}/app/views",
		"PATCH " + privatePrefix + "/sites/{site}/app/views/{view}",
		"DELETE " + privatePrefix + "/sites/{site}/app/views/{view}",
		"GET " + privatePrefix + "/sites/{site}/app/issues/{issue}/comments",
		"POST " + privatePrefix + "/sites/{site}/app/issues/{issue}/comments",
		"PATCH " + privatePrefix + "/sites/{site}/app/issues/{issue}/comments/{comment}",
		"DELETE " + privatePrefix + "/sites/{site}/app/issues/{issue}/comments/{comment}",
		"GET " + privatePrefix + "/sites/{site}/app/issues/{issue}/breakdowns",
		"GET " + privatePrefix + "/sites/{site}/app/issues/{issue}/events",
		"GET " + privatePrefix + "/sites/{site}/app/issues/{issue}/activity",
		"GET " + privatePrefix + "/sites/{site}/app/issues/{issue}/feedback",
		"GET " + privatePrefix + "/sites/{site}/app/feedback",
		"GET " + privatePrefix + "/sites/{site}/app/issue-webhooks",
		"PUT " + privatePrefix + "/sites/{site}/app/issue-webhooks",
		"POST " + privatePrefix + "/sites/{site}/app/issues/{issue}/merge",
		"GET " + privatePrefix + "/sites/{site}/app/issues/{issue}/merged",
		"POST " + privatePrefix + "/sites/{site}/app/issues/{issue}/unmerge",
		"GET " + privatePrefix + "/sites/{site}/app/assignees",
		"GET " + privatePrefix + "/sites/{site}/app/rules",
		"PUT " + privatePrefix + "/sites/{site}/app/rules",
		"GET " + privatePrefix + "/sites/{site}/app/monitors",
		"GET " + privatePrefix + "/sites/{site}/app/monitors/{monitor}/checkins",
		"PATCH " + privatePrefix + "/sites/{site}/app/monitors/{monitor}",
		"DELETE " + privatePrefix + "/sites/{site}/app/monitors/{monitor}",
		"GET " + privatePrefix + "/sites/{site}/app/events/{event_id}",
		"GET " + privatePrefix + "/sites/{site}/app/events/{event_id}/attachments/{idx}",
		"GET " + privatePrefix + "/sites/{site}/app/compatibility",
		"GET " + privatePrefix + "/sites/{site}/app/releases",
		"GET " + privatePrefix + "/sites/{site}/app/releases/compare",
		"GET " + privatePrefix + "/sites/{site}/app/releases/{release}",
		"GET " + privatePrefix + "/sites/{site}/app/deploys",
		"GET " + privatePrefix + "/sites/{site}/app/platforms",
		"GET " + privatePrefix + "/sites/{site}/app/debug-files",
		"DELETE " + privatePrefix + "/sites/{site}/app/debug-files/{id}",
		"GET " + privatePrefix + "/sites/{site}/app/performance",
		"GET " + privatePrefix + "/sites/{site}/app/transactions",
		"GET " + privatePrefix + "/sites/{site}/app/transactions/detail",
		"GET " + privatePrefix + "/sites/{site}/app/traces/{trace_id}",
		"GET " + privatePrefix + "/sites/{site}/app/performance/regressions",
		"GET " + privatePrefix + "/sites/{site}/app/performance/network",
		"GET " + privatePrefix + "/sites/{site}/ingest-keys",
		"POST " + privatePrefix + "/sites/{site}/ingest-keys",
		"GET " + privatePrefix + "/sites/{site}/app/dsn-keys",
		"POST " + privatePrefix + "/sites/{site}/app/dsn-keys",
		"PATCH " + privatePrefix + "/sites/{site}/app/dsn-keys/{prefix}",
		"DELETE " + privatePrefix + "/sites/{site}/app/dsn-keys/{prefix}",
		"POST " + privatePrefix + "/sites/{site}/app/users/erase",
		"GET " + privatePrefix + "/sites/{site}/app/users/erasures/{erasure}",
		"GET " + privatePrefix + "/sites/{site}/app/product/active-users",
		"GET " + privatePrefix + "/sites/{site}/app/product/adoption",
		"GET " + privatePrefix + "/sites/{site}/app/product/engagement",
		"GET " + privatePrefix + "/sites/{site}/app/product/features",
		"POST " + privatePrefix + "/sites/{site}/app/product/features",
		"DELETE " + privatePrefix + "/sites/{site}/app/product/features/{id}",
		"GET " + privatePrefix + "/sites/{site}/app/product/features/{id}/adoption",
		"GET " + privatePrefix + "/sites/{site}/pixels",
		"POST " + privatePrefix + "/sites/{site}/pixels",
		"GET " + privatePrefix + "/sites/{site}/pixels/stats",
		"PATCH " + privatePrefix + "/sites/{site}/pixels/{id}",
		"DELETE " + privatePrefix + "/sites/{site}/pixels/{id}",
		"GET " + privatePrefix + "/sites/{site}/pixel",
		"GET " + privatePrefix + "/sites/{site}/pixel/stats",
		"GET " + privatePrefix + "/sites/{site}/funnels",
		"POST " + privatePrefix + "/sites/{site}/funnels",
		"PATCH " + privatePrefix + "/funnels/{funnel}",
		"DELETE " + privatePrefix + "/funnels/{funnel}",
		"GET " + privatePrefix + "/sites/{site}/segments",
		"POST " + privatePrefix + "/sites/{site}/segments",
		"PATCH " + privatePrefix + "/segments/{segment}",
		"DELETE " + privatePrefix + "/segments/{segment}",
		"GET " + privatePrefix + "/sites/{site}/cohorts",
		"POST " + privatePrefix + "/sites/{site}/cohorts",
		"PATCH " + privatePrefix + "/cohorts/{cohort}",
		"DELETE " + privatePrefix + "/cohorts/{cohort}",
		"POST " + privatePrefix + "/cohorts/{cohort}/duplicate",
		"GET " + privatePrefix + "/sites/{site}/dashboards",
		"POST " + privatePrefix + "/sites/{site}/dashboards",
		"GET " + privatePrefix + "/sites/{site}/dashboards/default",
		"DELETE " + privatePrefix + "/sites/{site}/dashboards/default",
		"GET " + privatePrefix + "/sites/{site}/dashboards/{dashboard}",
		"PATCH " + privatePrefix + "/sites/{site}/dashboards/{dashboard}",
		"DELETE " + privatePrefix + "/sites/{site}/dashboards/{dashboard}",
		"POST " + privatePrefix + "/sites/{site}/dashboards/{dashboard}/duplicate",
		"POST " + privatePrefix + "/sites/{site}/dashboards/{dashboard}/default",
		"POST " + privatePrefix + "/sites/{site}/imports",
		"GET " + privatePrefix + "/sites/{site}/imports",
		"POST " + privatePrefix + "/sites/{site}/imports/preview",
		"DELETE " + privatePrefix + "/imports/{import}",
		"GET " + privatePrefix + "/imports/{import}",
		"GET " + privatePrefix + "/sites/{site}/imports/capabilities",
		"GET " + privatePrefix + "/sites/{site}/imports/compare",
		"POST " + privatePrefix + "/sites/{site}/imports/pull",
		"POST " + privatePrefix + "/sites/{site}/imports/pull/preview",
		"POST " + privatePrefix + "/sites/{site}/imports/ga4/connect",
		"GET " + privatePrefix + "/imports/ga4/callback",
		"GET " + privatePrefix + "/imports/ga4/connections",
		"GET " + privatePrefix + "/imports/ga4/connections/{connection}/properties",
		"DELETE " + privatePrefix + "/imports/ga4/connections/{connection}",
		"GET " + privatePrefix + "/sites/{site}/export",
		"GET " + privatePrefix + "/sites/{site}/profiles",
		"GET " + privatePrefix + "/profiles/{profile}",
		"DELETE " + privatePrefix + "/profiles/{profile}",
		"GET " + privatePrefix + "/sites/{site}/erasures",
		"GET " + privatePrefix + "/erasures/{erasure}",
		"POST " + privatePrefix + "/erasures/{erasure}/retry",
		"GET " + privatePrefix + "/sites/{site}/replays",
		"GET " + privatePrefix + "/sites/{site}/replays/{replay_path...}",
		"GET " + privatePrefix + "/sites/{site}/replay-settings",
		"PUT " + privatePrefix + "/sites/{site}/replay-settings",
		"GET " + privatePrefix + "/instance/replay-storage",
		"PUT " + privatePrefix + "/instance/replay-storage",
		"DELETE " + privatePrefix + "/instance/replay-storage/old",
		"GET " + privatePrefix + "/instance/replay-storage/left",
		"POST " + privatePrefix + "/instance/replay-storage/left",
		"POST " + privatePrefix + "/instance/replay-storage/left/{id}/confirm",
		"PUT " + privatePrefix + "/instance/replay-storage/left/{id}/keys",
		"DELETE " + privatePrefix + "/instance/replay-storage/left/{id}",
		"POST " + privatePrefix + "/instance/replay-storage/left/{id}/files-gone",
		"DELETE " + privatePrefix + "/instance/replay-storage/earlier",
	} {
		mux.Handle(pattern, platform)
	}
}

func anonymousRateLimited(limiter *apiTokenBuckets, trustedProxies []netip.Prefix, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if allowAnonymousAPIRequest(w, r, limiter, trustedProxies) {
			next.ServeHTTP(w, r)
		}
	})
}

func registerStats(mux *http.ServeMux, prefix string, h *handlers) {
	mux.HandleFunc("GET "+prefix+"/stats/summary", h.statsSummary)
	mux.HandleFunc("GET "+prefix+"/stats/timeseries", h.statsTimeseries)
	mux.HandleFunc("GET "+prefix+"/stats/breakdown", h.statsBreakdown)
}

func registerSessionExplore(mux *http.ServeMux, prefix string, h *handlers) {
	mux.HandleFunc("GET "+prefix+"/sites/{site}/sessions", h.listSessions)
	mux.HandleFunc("GET "+prefix+"/sessions/{session}", h.getSession)
}

func requestID(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var id [16]byte
		if _, err := rand.Read(id[:]); err != nil {
			copy(id[:], []byte(strconv.FormatInt(time.Now().UnixNano(), 10)))
		}
		w.Header().Set("X-Request-ID", hex.EncodeToString(id[:]))
		next.ServeHTTP(w, r)
	})
}

// recoverProblems answers 500 after a panic. If the response has started, it
// breaks off the connection instead, so that the response does not look complete.
func recoverProblems(eventPath string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// The intake streams no responses. It keeps the writer of the server, which
		// http.MaxBytesReader needs to close the connection after a body that is too large.
		var started *startedWriter
		if r.Method == http.MethodGet || readsReports(r.URL.Path, eventPath) {
			started = &startedWriter{ResponseWriter: w}
			w = started
		}
		defer func() {
			cause := recover()
			if cause == nil {
				return
			}
			if cause == http.ErrAbortHandler {
				panic(cause) // a deliberate abort; the server handles it without a log line
			}
			slog.Error("request handler panicked", "method", r.Method, "route", r.Pattern, "request_id", w.Header().Get("X-Request-ID"), "panic", cause, "stack", string(debug.Stack()))
			if started != nil && started.started.Load() {
				panic(http.ErrAbortHandler)
			}
			writeProblem(w, internalProblem())
		}()
		next.ServeHTTP(w, r)
	})
}

// startedWriter notes whether the response has started.
type startedWriter struct {
	http.ResponseWriter
	started atomic.Bool
}

func (w *startedWriter) WriteHeader(status int) {
	if status >= 200 { // an informational answer comes before the response
		w.started.Store(true)
	}
	w.ResponseWriter.WriteHeader(status)
}

func (w *startedWriter) Write(p []byte) (int, error) {
	w.started.Store(true)
	return w.ResponseWriter.Write(p)
}

// ReadFrom lets the server send files without copying them through memory.
func (w *startedWriter) ReadFrom(source io.Reader) (int64, error) {
	w.started.Store(true)
	return io.Copy(w.ResponseWriter, source)
}

func (w *startedWriter) Flush() { _ = w.FlushError() }

// FlushError is what http.ResponseController calls.
func (w *startedWriter) FlushError() error {
	w.started.Store(true)
	return http.NewResponseController(w.ResponseWriter).Flush()
}

// Unwrap lets http.ResponseController reach the writer of the server.
func (w *startedWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func authenticate(auth Authenticator, registry sites.Registry, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if auth == nil {
			writeProblem(w, unauthorized())
			return
		}
		principal, ok, err := auth.Authenticate(r)
		if err != nil {
			writeCheckFailed(w)
			return
		}
		if !ok {
			writeProblem(w, unauthorized())
			return
		}
		ctx := context.WithValue(r.Context(), principalContextKey{}, principal)
		ctx = context.WithValue(ctx, registryContextKey{}, registry)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

type apiRateLimitResult struct {
	allowed    bool
	limit      int
	remaining  int
	reset      time.Time
	retryAfter time.Duration
}

type apiTokenBucket struct {
	tokens float64
	last   time.Time
}

type apiTokenBuckets struct {
	mu      sync.Mutex
	rate    float64
	burst   int
	now     func() time.Time
	buckets map[string]apiTokenBucket
	attempt uint64
}

const (
	maxAPITokenBuckets         = 10_000
	apiTokenBucketPruneTarget  = 9_000
	apiTokenBucketIdleDuration = time.Minute
)

// newAPITokenBuckets creates a process-local limiter. Multi-process installs
// enforce an independent quota in each Supermetry process.
func newAPITokenBuckets(rate float64, burst int, now func() time.Time) *apiTokenBuckets {
	return &apiTokenBuckets{rate: rate, burst: burst, now: now, buckets: make(map[string]apiTokenBucket)}
}

func (l *apiTokenBuckets) take(keys ...string) apiRateLimitResult {
	now := l.now()
	l.mu.Lock()
	defer l.mu.Unlock()
	l.attempt++
	if l.attempt%256 == 0 {
		l.prune(now)
	}

	result := apiRateLimitResult{allowed: true, limit: l.burst, remaining: l.burst, reset: now}
	for _, key := range keys {
		bucket, ok := l.buckets[key]
		if !ok {
			if len(l.buckets) >= maxAPITokenBuckets {
				l.prune(now)
			}
			bucket = apiTokenBucket{tokens: float64(l.burst), last: now}
		} else if l.rate > 0 {
			bucket.tokens = min(float64(l.burst), bucket.tokens+now.Sub(bucket.last).Seconds()*l.rate)
		}
		bucket.last = now
		if bucket.tokens >= 1 {
			bucket.tokens--
		} else {
			result.allowed = false
		}
		l.buckets[key] = bucket

		remaining := max(0, int(math.Floor(bucket.tokens)))
		if remaining < result.remaining {
			result.remaining = remaining
		}
		if l.rate > 0 {
			untilFull := time.Duration((float64(l.burst) - bucket.tokens) / l.rate * float64(time.Second))
			if candidate := now.Add(untilFull); candidate.After(result.reset) {
				result.reset = candidate
			}
			if !result.allowed && bucket.tokens < 1 {
				untilToken := time.Duration((1 - bucket.tokens) / l.rate * float64(time.Second))
				if untilToken > result.retryAfter {
					result.retryAfter = untilToken
				}
			}
		}
	}
	return result
}

func (l *apiTokenBuckets) wouldAllow(key string) bool {
	now := l.now()
	l.mu.Lock()
	defer l.mu.Unlock()
	bucket, ok := l.buckets[key]
	if !ok {
		return l.burst >= 1
	}
	tokens := bucket.tokens
	if l.rate > 0 {
		tokens = min(float64(l.burst), tokens+now.Sub(bucket.last).Seconds()*l.rate)
	}
	return tokens >= 1
}

func (l *apiTokenBuckets) prune(now time.Time) {
	for key, bucket := range l.buckets {
		if now.Sub(bucket.last) >= apiTokenBucketIdleDuration {
			delete(l.buckets, key)
		}
	}
	if len(l.buckets) < maxAPITokenBuckets {
		return
	}
	type entry struct {
		key  string
		last time.Time
	}
	entries := make([]entry, 0, len(l.buckets))
	for key, bucket := range l.buckets {
		entries = append(entries, entry{key: key, last: bucket.last})
	}
	sort.Slice(entries, func(i, j int) bool {
		if entries[i].last.Equal(entries[j].last) {
			return entries[i].key < entries[j].key
		}
		return entries[i].last.Before(entries[j].last)
	})
	for i := 0; len(l.buckets) > apiTokenBucketPruneTarget; i++ {
		delete(l.buckets, entries[i].key)
	}
}

func authenticateRateLimited(auth Authenticator, registry sites.Registry, keyedLimiter ingest.RateLimiter, anonymousLimiter *apiTokenBuckets, trustedProxies []netip.Prefix, now func() time.Time, mcp bool, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") == "" && !anonymousLimiter.wouldAllow(anonymousAPIKey(r, trustedProxies)) {
			if !allowAnonymousAPIRequest(w, r, anonymousLimiter, trustedProxies) {
				return
			}
		}
		principal, authenticated, checkErr := Principal{}, false, error(nil)
		if auth != nil {
			principal, authenticated, checkErr = auth.Authenticate(r)
		}
		if checkErr != nil || !authenticated {
			if !allowAnonymousAPIRequest(w, r, anonymousLimiter, trustedProxies) {
				return
			}
			if checkErr != nil {
				writeCheckFailed(w)
				return
			}
			if mcp {
				writeMCPAuthorizationError(w, nil, "")
			} else {
				writeProblem(w, unauthorized())
			}
			return
		}

		key := principal.CredentialID
		if key == "" {
			key = canonicalPrincipalRateLimitKey(principal)
		}
		if !allowKeyedAPIRequest(w, keyedLimiter, key, now) {
			return
		}
		// MCP's internal resource reads call the platform handler directly.
		if !mcp && principal.mcpOnly() {
			writeProblem(w, forbidden("the credential does not grant the required scope"))
			return
		}
		ctx := context.WithValue(r.Context(), principalContextKey{}, principal)
		ctx = context.WithValue(ctx, registryContextKey{}, registry)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

func canonicalPrincipalRateLimitKey(principal Principal) string {
	encoded, _ := json.Marshal(principal)
	digest := sha256.Sum256(encoded)
	return "principal:" + hex.EncodeToString(digest[:])
}

type budgetLimiter interface {
	TakeAt(string, time.Time) ingest.TokenBudget
}

func allowKeyedAPIRequest(w http.ResponseWriter, limiter ingest.RateLimiter, key string, now func() time.Time) bool {
	buckets, ok := limiter.(budgetLimiter)
	if !ok {
		if limiter == nil || limiter.Allow(key) {
			return true
		}
		w.Header().Set("Retry-After", "1")
		writeProblem(w, rateLimited())
		return false
	}

	at := now()
	budget := buckets.TakeAt(key, at)
	result := apiRateLimitResult{
		allowed:   budget.Allowed,
		limit:     budget.Limit,
		remaining: max(0, int(budget.Tokens)),
	}
	if budget.Rate > 0 {
		untilFull := (float64(budget.Limit) - budget.Tokens) / budget.Rate
		result.reset = at.Add(time.Duration(untilFull * float64(time.Second)))
		if !budget.Allowed {
			result.retryAfter = time.Duration((1 - budget.Tokens) / budget.Rate * float64(time.Second))
		}
	}
	return writeRateLimit(w, result)
}

func allowAnonymousAPIRequest(w http.ResponseWriter, r *http.Request, limiter *apiTokenBuckets, trustedProxies []netip.Prefix) bool {
	return writeRateLimit(w, limiter.take(anonymousAPIKey(r, trustedProxies)))
}

func writeRateLimit(w http.ResponseWriter, result apiRateLimitResult) bool {
	w.Header().Set("RateLimit-Limit", strconv.Itoa(result.limit))
	w.Header().Set("RateLimit-Remaining", strconv.Itoa(result.remaining))
	if !result.reset.IsZero() {
		w.Header().Set("RateLimit-Reset", result.reset.UTC().Format(time.RFC3339Nano))
	}
	if result.allowed {
		return true
	}
	retrySeconds := max(1, int(math.Ceil(result.retryAfter.Seconds())))
	w.Header().Set("Retry-After", strconv.Itoa(retrySeconds))
	writeProblem(w, rateLimited())
	return false
}

func anonymousAPIKey(r *http.Request, trustedProxies []netip.Prefix) string {
	client := "unknown"
	if address, ok := clientip.ResolveAccessClient(r, trustedProxies); ok {
		client = address.String()
	}
	return "ip:" + client
}

func requireCSRF(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead && r.Method != http.MethodOptions && !validCSRF(r) {
			writeProblem(w, forbidden("a CSRF token is required"))
			return
		}
		next.ServeHTTP(w, r)
	})
}

func authorizeRequest(w http.ResponseWriter, r *http.Request, siteID int32, scope string) bool {
	principal, ok := r.Context().Value(principalContextKey{}).(Principal)
	if !ok {
		writeProblem(w, unauthorized())
		return false
	}
	// Hide foreign and unassigned sites before reporting any missing capability.
	if siteID != 0 && !siteAllowed(r, principal, siteID) {
		writeProblem(w, notFound("site not found"))
		return false
	}
	if !principal.hasScope(scope) {
		writeProblem(w, forbidden("the credential does not grant the required scope"))
		return false
	}
	// Negotiation and the streaming variant must not turn an ordinary read
	// credential (including a shared dashboard) into an export credential.
	if scope == "stats:read" && (wantsCSV(r) || r.URL.Query().Get("limit") == "all") && !principal.hasScope("data:export") {
		writeProblem(w, forbidden("the credential does not grant the data:export scope"))
		return false
	}
	return true
}

// siteAllowed reports whether principal may access siteID. It fails closed:
// without a registry, or for unknown or foreign sites, callers answer "not
// found" so the existence of other organizations' sites is not revealed.
func siteAllowed(r *http.Request, principal Principal, siteID int32) bool {
	registry, _ := r.Context().Value(registryContextKey{}).(sites.Registry)
	if registry == nil {
		return principal.AllSites
	}
	site, found := registry.Site(siteID)
	return found && principal.allowsSite(site)
}

func serveOpenAPI(w http.ResponseWriter, r *http.Request) {
	source, err := contractFS.ReadFile("openapi.yaml")
	if err != nil {
		writeInternal(w, r, err)
		return
	}
	var document any
	if err := yaml.Unmarshal(source, &document); err != nil {
		writeInternal(w, r, err)
		return
	}
	// The source contract also generates the dashboard client. Keep private
	// dashboard operations out of the public API document served to integrators.
	if root, ok := document.(map[string]any); ok {
		if paths, ok := root["paths"].(map[string]any); ok {
			for route := range paths {
				if strings.HasPrefix(route, privatePrefix+"/") {
					delete(paths, route)
				}
			}
		}
	}
	writeJSON(w, r, http.StatusOK, document)
}

type registryContextKey struct{}

// validCSRF implements the double-submit check: the X-CSRF-Token header must
// equal the supermetry_csrf cookie, compared in constant time.
func validCSRF(r *http.Request) bool {
	header := r.Header.Get("X-CSRF-Token")
	cookie, err := r.Cookie("supermetry_csrf")
	if header == "" || err != nil || cookie.Value == "" {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(header), []byte(cookie.Value)) == 1
}
