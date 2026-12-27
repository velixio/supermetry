// Package platformhttp serves the application-platform HTTP API.
package platformhttp

import (
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"golang.org/x/sync/singleflight"

	"supermetry/internal/api"
	"supermetry/internal/appquery/search"
	"supermetry/internal/config"
	"supermetry/internal/exportschedule"
	"supermetry/internal/ghstars"
	"supermetry/internal/ghtrending"
	"supermetry/internal/httpjson"
	"supermetry/internal/imports"
	"supermetry/internal/links"
	"supermetry/internal/orgbundle"
	"supermetry/internal/pixels"
	"supermetry/internal/platform/admin"
	"supermetry/internal/platform/audit"
	platformauth "supermetry/internal/platform/auth"
	"supermetry/internal/platform/authz"
	platformcrypto "supermetry/internal/platform/crypto"
	"supermetry/internal/platform/invites"
	"supermetry/internal/platform/keys"
	"supermetry/internal/platform/orgs"
	"supermetry/internal/platform/reports"
	"supermetry/internal/platform/shares"
	"supermetry/internal/platform/sitesvc"
	"supermetry/internal/platform/store"
	"supermetry/internal/privacy"
	"supermetry/internal/problemcode"
	"supermetry/internal/profileerasure"
	"supermetry/internal/querylimit"
	"supermetry/internal/refusedhosts"
	"supermetry/internal/replay"
	"supermetry/internal/reqlog"
	"supermetry/internal/sentryingest"
	coresites "supermetry/internal/sites"
	"supermetry/internal/updatecheck"
	"supermetry/internal/updatehelper"
	"supermetry/internal/visitdays"
)

const maxBodyBytes = 1 << 20

// Authenticator resolves a request to the complete platform principal used by
// authz.Can and by transactional audit writes. It is false for a missing,
// unknown or expired credential, and an error when that could not be checked.
type Authenticator interface {
	Authenticate(*http.Request) (authz.Principal, bool, error)
}

// MutationService contains the write operations exposed by this task. The
// concrete Services adapter delegates to the platform services, while tests
// can supply a small fake without bypassing route authorization.
type MutationService interface {
	CreateSite(context.Context, authz.Principal, CreateSiteRequest) (coresites.Site, error)
	UpdateSite(context.Context, authz.Principal, int32, sitesvc.SitePatch) (coresites.Site, error)
	DeleteSite(context.Context, authz.Principal, int32) error
	CreateAPIKey(context.Context, authz.Principal, CreateAPIKeyRequest) (CreatedAPIKey, error)
	RollAPIKey(context.Context, authz.Principal, int64, RollAPIKeyRequest) (RolledAPIKey, error)
	DeleteOrg(context.Context, authz.Principal, int64) error
}

type siteIconMutationService interface {
	RefreshSiteIcon(context.Context, authz.Principal, int32) (coresites.Site, error)
}

type DemoService interface {
	Create(context.Context, authz.Principal, int64, string) (store.Site, error)
	Viewed(int32)
	Heartbeat(int32)
}

type UpdateChecker interface {
	Check(context.Context) updatecheck.Status
	Refresh(context.Context) updatecheck.Status
}

type UpdateStarter interface {
	Start(context.Context, updatehelper.Request) (updatehelper.Response, error)
	Status(context.Context, string) (updatehelper.Response, error)
}

type Deps struct {
	// SentryFilterLocalhost is the server-wide default of the per-project localhost inbound filter.
	SentryFilterLocalhost bool
	Now                   func() time.Time
	Version               string
	TrackingMode          privacy.Mode
	RefusedHosts          *refusedhosts.Recorder
	// DetailRemoval says how far the removal of old visit details of a project is, and what it
	// waits for.
	DetailRemoval interface {
		DetailRemovalStatus(ctx context.Context, siteID int32) (api.DetailRemovalStatus, error)
	}
	// MaxOrgsPerUser caps the organizations a non-admin user may own. Zero means no cap.
	MaxOrgsPerUser int
	MaxSitesPerOrg int
	BaseURL        string
	HomepageURL    string
	// SupportURL is an optional help link for error pages; empty hides it.
	SupportURL string
	// Managed marks an operator-run instance: the auth config reports it and in-app updates are refused.
	Managed bool
	// RetentionPolicy reports the default retention for new sites and whether
	// "keep forever" is offered. Nil means 30 days and forever allowed.
	RetentionPolicy func() (defaultDays int, allowForever bool)
	// GeoIPSource reports which geolocation provider is in use ("dbip" or "maxmind"), so the
	// dashboard can show the credit that provider's license requires. Nil means the bundled one.
	GeoIPSource func() string
	TrackerPath string
	EventPath   string
	// SecureCookies forces the Secure flag on every cookie. Set it when
	// SUPERMETRY_BASE_URL is https so production never downgrades, even behind a
	// proxy that omits X-Forwarded-Proto.
	SecureCookies bool
	// Snippet returns the tracking snippet (absolute script and event URLs built
	// from SUPERMETRY_BASE_URL) for a site's public ID.
	Snippet        func(publicID string, full bool) string
	Signup         string
	TrustedProxies []netip.Prefix
	// SessionCountry consults the local GeoIP database only. Nil means unknown.
	SessionCountry func(netip.Addr) string
	Authenticator  Authenticator
	Sites          coresites.Registry
	Mutations      MutationService
	Store          *store.Store
	Definitions    interface{ Invalidate() error }
	// LinkCache drops cached short-link resolutions after a change. Optional.
	LinkCache interface{ Forget(slugs ...string) }
	// TrackingPixelViews maintains registered per-tag badge totals. Optional.
	TrackingPixelViews interface {
		Register(siteID int32, tag string)
		Unregister(siteID int32, tag string)
		Reload(context.Context, links.DBTX) error
	}
	Pixels *pixels.Registry
	Auth   *platformauth.Auth
	// SSOName is what people know the sign-in provider by, if Auth has one.
	SSOName string
	// StepUp overrides how sensitive actions check for a recent sign-in; nil
	// uses Auth. It exists so tests can stand in for a session store.
	StepUp  StepUpChecker
	Orgs    *orgs.Orgs
	Keys    *keys.Keys
	Invites *invites.Invites
	Shares  *shares.Shares
	Reports *reports.Reports
	Alerts  AlertsService
	Query   interface {
		Query(context.Context, api.QueryRequest) (api.QueryResponse, error)
	}
	Imports interface {
		Create(context.Context, imports.CreateInput) (imports.Import, error)
		Get(context.Context, int64) (imports.Import, error)
		List(context.Context, int32) ([]imports.Import, error)
		Delete(context.Context, int64) (bool, error)
		SetFailed(context.Context, int64, error) error
	}
	ProfileTombstones interface {
		RememberTx(context.Context, pgx.Tx, int32, string) error
	}
	ProfileErasures *profileerasure.Store
	AppErasures     *profileerasure.AppStore
	ImportQueue     interface {
		Queue(imports.Job) error
	}
	// ImportPulls serves API-based imports (Plausible, Matomo, GA4). Optional.
	ImportPulls ImportPullService
	Exporter    interface {
		Begin(ctx context.Context, wait time.Duration) (release func(), err error)
		Write(context.Context, io.Writer, int32, time.Time, time.Time) error
	}
	ReplayStore replay.BlobStore
	// ReplayOpenWait is how long that store may take until the first bytes of a file; 0 is 30 seconds.
	ReplayOpenWait time.Duration
	// Mail serves the instance admin Email (SMTP) screen. Nil answers 404.
	Mail EmailSettings
	// AppReads bounds the App Monitoring reads. The MCP tools must share it. Nil
	// makes one with the default time limit.
	AppReads   *querylimit.Limiter
	AppPreview *sentryingest.Previewer
	// WebReads runs the larger reads of website data with a place and the time
	// limit, as the query engine does. Nil makes one with the default time limit.
	WebReads interface {
		Read(context.Context, func(pgx.Tx) error) error
		// AvailableFrom is the first day from which on all visits and events of the site are
		// there, or zero when none are gone.
		AvailableFrom(context.Context, coresites.Site) (time.Time, error)
	}
	ReplayEnv config.ReplayEnv
	// ReplayRunning is the storage that the server opened at its start. Nil means the
	// stored one.
	ReplayRunning *replay.StorageSettings
	// ReplayLeft are the storages used before in which files can be. Nil without recordings.
	ReplayLeft  *replay.LeftStorages
	DataDir     string
	SecretKey   []byte
	AdminAPIKey string
	// AdminServiceUserID is the system user the admin API key acts as on
	// /api/private/admin/* (store.AdminServiceUserID). Zero disables key auth there.
	AdminServiceUserID int64
	ReplayRefresh      func() error
	Demo               DemoService
	Overview           *sitesvc.Overview
	Admin              *admin.Service
	// GitHubStars manages the tracked repositories and serves their star history. Nil answers 404.
	GitHubStars   *ghstars.Service
	UpdateChecker UpdateChecker
	UpdateStarter UpdateStarter
	UpdateMode    updatehelper.DeploymentMode
	UpdateNonce   func() (string, error)

	// GitHubTrending serves the trending watcher status and opt-in. Nil answers 404.
	GitHubTrending *ghtrending.Service

	// Integrations serves the third-party connection endpoints. Optional.
	Integrations IntegrationsService
	// Stripe serves the per-site Stripe revenue connection. Optional.
	Stripe StripeService
	// ExportSchedules runs scheduled exports to S3-compatible storage. Nil answers 404.
	ExportSchedules *exportschedule.Service
	// OrgBundle exports and imports organization settings. Nil answers 404.
	OrgBundle *orgbundle.Service
}

// Services adapts the services built by Tasks 104 and 105 to MutationService.
type Services struct {
	Sites *sitesvc.Sites
	Keys  *keys.Keys
	Store *store.Store
}

type CreateSiteRequest struct {
	Name     string   `json:"name"`
	Kind     string   `json:"kind"`
	Hosts    []string `json:"hosts"`
	Timezone string   `json:"timezone"`
	// RetentionDays is optional; nil uses the instance default.
	RetentionDays   *int   `json:"retention_days"`
	RevenueCurrency string `json:"revenue_currency"`
	// DetailRetention is optional; a new project keeps totals only.
	DetailRetention string `json:"detail_retention"`
}

// StepUpChecker says whether the session behind a cookie signed in or
// re-authenticated recently enough for a sensitive action.
type StepUpChecker interface {
	RequireRecentAuth(ctx context.Context, cookieValue string) error
}

// CreateAPIKeyRequest picks the expiry with at most one of expires_at,
// expires_in_days (1 to 3650) or never_expires:true. With none, the key
// expires after keys.DefaultExpiry (90 days).
type CreateAPIKeyRequest struct {
	Name          string     `json:"name"`
	Scopes        []string   `json:"scopes"`
	SiteIDs       []int32    `json:"site_ids,omitempty"`
	ExpiresAt     *time.Time `json:"expires_at,omitempty"`
	ExpiresInDays *int       `json:"expires_in_days,omitempty"`
	NeverExpires  bool       `json:"never_expires,omitempty"`
}

type CreatedAPIKey struct {
	ID        int64      `json:"id"`
	Key       string     `json:"key"`
	ExpiresAt *time.Time `json:"expires_at"`
}

// RollAPIKeyRequest chooses how long the old key keeps working: grace_hours of
// 0, 1, 24 (default when omitted) or 168.
type RollAPIKeyRequest struct {
	GraceHours *int `json:"grace_hours,omitempty"`
}

// RolledAPIKey is the successor (its secret is shown once) and when the old key
// stops working.
type RolledAPIKey struct {
	ID              int64      `json:"id"`
	Key             string     `json:"key"`
	ExpiresAt       *time.Time `json:"expires_at"`
	OldKeyID        int64      `json:"old_key_id"`
	OldKeyExpiresAt *time.Time `json:"old_key_expires_at"`
}

type handler struct {
	deps            Deps
	iconDiscoveries chan struct{}
	iconDiscoveryWG sync.WaitGroup
	iconRefetchMu   sync.Mutex
	iconRefetched   map[int32]time.Time
	overviewLimitMu sync.Mutex
	overviewLimits  map[int64]overviewRateWindow
	adminLimitMu    sync.Mutex
	adminLimits     map[int64]adminRateWindow
	downloadMu      sync.Mutex
	downloads       map[int64]struct{} // organizations with a running or waiting export download
	updateTurn      chan struct{}      // full while an update gets its number; see startUpdate
	systemMu        sync.Mutex
	systemFlight    singleflight.Group
	systemCache     adminSystemResponse
	systemCachedAt  time.Time
	emailTests      map[int64]adminRateWindow
	passwordLimits  *platformcrypto.ClientLimits
}

// New returns the platform route set. It owns platform authentication so the
// complete authz.Principal is available; the analytics router may mount this
// handler as a fallback under its public and private route trees.
func New(deps Deps) http.Handler {
	if deps.Now == nil {
		deps.Now = time.Now
	}
	if deps.Version == "" {
		deps.Version = "dev"
	}
	if deps.UpdateChecker == nil {
		deps.UpdateChecker = updatecheck.New(deps.Version)
	}
	if deps.Store != nil && deps.Store.Pool != nil {
		places := querylimit.NewPlaces(deps.Store.Pool.Config().MaxConns)
		if deps.AppReads == nil {
			deps.AppReads = places.App(0)
		}
		if deps.WebReads == nil {
			deps.WebReads = webReads{deps.Store.Pool, places.Website(querylimit.DefaultTimeout)}
		}
	}
	if deps.UpdateNonce == nil {
		deps.UpdateNonce = newUpdateNonce
	}
	if deps.Shares != nil && len(deps.SecretKey) > 0 {
		deps.Shares.SetCookieSecret(deps.SecretKey)
	}
	h := &handler{
		updateTurn:      make(chan struct{}, 1),
		deps:            deps,
		iconDiscoveries: make(chan struct{}, 4),
		iconRefetched:   make(map[int32]time.Time),
		overviewLimits:  make(map[int64]overviewRateWindow),
		downloads:       make(map[int64]struct{}),
		adminLimits:     make(map[int64]adminRateWindow),
		passwordLimits:  platformcrypto.NewClientLimits(deps.Now),
	}
	mux := http.NewServeMux()
	h.registerPrivate(mux)
	h.registerAuth(mux)
	h.registerPublic(mux)
	return h.withPasswordLimits(withRouteHitRecorder(csrf(keepRequest(mux), deps.AdminAPIKey, deps.BaseURL)))
}

func (h *handler) registerPrivate(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/private/admin/users", h.adminListUsers)
	mux.HandleFunc("POST /api/private/admin/users", h.adminCreateUser)
	mux.HandleFunc("GET /api/private/admin/users/{user}", h.adminGetUser)
	mux.HandleFunc("PATCH /api/private/admin/users/{user}", h.adminUpdateUser)
	mux.HandleFunc("POST /api/private/admin/users/{user}/sessions/revoke", h.adminRevokeUserSessions)
	mux.HandleFunc("POST /api/private/admin/users/{user}/password-reset", h.adminStartPasswordReset)
	mux.HandleFunc("GET /api/private/admin/users/{user}/password-reset/{reset}", h.adminPasswordLinkState)
	mux.HandleFunc("GET /api/private/admin/system", h.adminSystem)
	mux.HandleFunc("DELETE /api/private/admin/users/{user}", h.adminDeleteUser)
	mux.HandleFunc("POST /api/private/admin/users/{user}/impersonate", h.adminImpersonateUser)
	mux.HandleFunc("GET /api/private/admin/organizations", h.adminListOrganizations)
	mux.HandleFunc("GET /api/private/admin/organizations/{org}", h.adminGetOrganization)
	mux.HandleFunc("DELETE /api/private/admin/organizations/{org}", h.adminDeleteOrganization)
	mux.HandleFunc("GET /api/private/admin/organizations/{org}/github-star-repo-limit", h.adminGitHubStarRepoLimit)
	mux.HandleFunc("PUT /api/private/admin/organizations/{org}/github-star-repo-limit", h.adminSetGitHubStarRepoLimit)
	mux.HandleFunc("DELETE /api/private/admin/organizations/{org}/github-star-repo-limit", h.adminResetGitHubStarRepoLimit)
	mux.HandleFunc("GET /api/private/admin/organizations/{org}/replay-retention-cap", h.adminReplayRetentionCap)
	mux.HandleFunc("PUT /api/private/admin/organizations/{org}/replay-retention-cap", h.adminSetReplayRetentionCap)
	mux.HandleFunc("DELETE /api/private/admin/organizations/{org}/replay-retention-cap", h.adminResetReplayRetentionCap)
	mux.HandleFunc("POST /api/private/admin/organizations/{org}/restore", h.adminRestoreOrganization)
	mux.HandleFunc("POST /api/private/admin/organizations/{org}/erase", h.adminEraseOrganization)
	mux.HandleFunc("GET /api/private/admin/sites", h.adminListSites)
	mux.HandleFunc("PATCH /api/private/admin/sites/{site_id}", h.adminSetSiteRetention)
	mux.HandleFunc("GET /api/private/admin/settings", h.adminGetSettings)
	mux.HandleFunc("PATCH /api/private/admin/settings", h.adminUpdateSettings)
	mux.HandleFunc("GET /api/private/admin/email", h.adminGetEmail)
	mux.HandleFunc("PUT /api/private/admin/email", h.adminPutEmail)
	mux.HandleFunc("DELETE /api/private/admin/email", h.adminDeleteEmail)
	mux.HandleFunc("POST /api/private/admin/email/test", h.adminTestEmail)
	mux.HandleFunc("GET /api/private/admin/security/2fa-policy", h.adminGetTwoFactorPolicy)
	mux.HandleFunc("PUT /api/private/admin/security/2fa-policy", h.adminUpdateTwoFactorPolicy)
	mux.HandleFunc("PUT /api/private/admin/security/2fa-exemptions/{user}", h.adminSetTwoFactorExemption)
	mux.HandleFunc("DELETE /api/private/admin/security/2fa-exemptions/{user}", h.adminDeleteTwoFactorExemption)
	mux.HandleFunc("GET /api/private/admin/audit", h.adminListAudit)
	mux.HandleFunc("GET /api/private/admin/update", h.adminUpdateStatus)
	mux.HandleFunc("POST /api/private/admin/update/check", h.adminCheckUpdate)
	mux.HandleFunc("POST /api/private/admin/update/apply", h.adminApplyUpdate)
	mux.HandleFunc("GET /api/private/sites", h.listSites)
	mux.HandleFunc("GET /api/private/sites/overview", h.sitesOverview)
	mux.HandleFunc("POST /api/private/sites", h.createSite)
	mux.HandleFunc("GET /api/private/sites/{site}", h.getSite)
	mux.HandleFunc("GET /api/private/sites/{site}/snippet", h.siteSnippet)
	mux.HandleFunc("GET /api/private/sites/{site}/refused-hosts", h.listRefusedHosts)
	mux.HandleFunc("GET /api/private/sites/{site}/detail-removal", h.getDetailRemoval)
	mux.HandleFunc("POST /api/private/sites/{site}/icon/refetch", h.refetchSiteIcon)
	mux.HandleFunc("PATCH /api/private/sites/{site}", h.updateSite)
	mux.HandleFunc("DELETE /api/private/sites/{site}", h.deleteSite)
	mux.HandleFunc("POST /api/private/sites/{site}/restore", h.restoreSite)
	mux.HandleFunc("GET /api/private/sites/{site}/purge-requests", h.listDataPurges)
	mux.HandleFunc("POST /api/private/sites/{site}/purge-requests", h.createDataPurge)
	mux.HandleFunc("POST /api/private/orgs/{org}/api-keys", h.createAPIKey)
	mux.HandleFunc("POST /api/private/orgs/{org}/api-keys/{key}/roll", h.rollAPIKey)
	mux.HandleFunc("GET /api/private/orgs/{org}/audit", h.listAudit)
	mux.HandleFunc("GET /api/private/orgs/{org}/sites/deleted", h.listDeletedSites)
	mux.HandleFunc("PATCH /api/private/orgs/{org}", h.renameOrg)
	mux.HandleFunc("DELETE /api/private/orgs/{org}", h.deleteOrg)
	mux.HandleFunc("GET /api/private/share/{slug}/stats/summary", h.shareStats)
	mux.HandleFunc("POST /api/private/share/{slug}/query", h.shareQuery)
	mux.HandleFunc("GET /api/private/sites/{site}/goals", h.listGoals)
	mux.HandleFunc("POST /api/private/sites/{site}/goals", h.createGoal)
	mux.HandleFunc("PATCH /api/private/goals/{goal}", h.updateGoal)
	mux.HandleFunc("DELETE /api/private/goals/{goal}", h.deleteGoal)
	mux.HandleFunc("GET /api/private/sites/{site}/annotations", h.listAnnotations)
	mux.HandleFunc("POST /api/private/sites/{site}/annotations", h.createAnnotation)
	mux.HandleFunc("PATCH /api/private/annotations/{annotation}", h.updateAnnotation)
	mux.HandleFunc("DELETE /api/private/annotations/{annotation}", h.deleteAnnotation)
	mux.HandleFunc("GET /api/private/sites/{site}/links", h.listLinks)
	mux.HandleFunc("POST /api/private/sites/{site}/links", h.createLink)
	mux.HandleFunc("GET /api/private/links/{link}", h.getLink)
	mux.HandleFunc("PATCH /api/private/links/{link}", h.updateLink)
	mux.HandleFunc("DELETE /api/private/links/{link}", h.deleteLink)
	mux.HandleFunc("GET /api/private/links/{link}/stats", h.linkStats)
	mux.HandleFunc("GET /api/private/sites/{site}/tracking-pixels", h.listTrackingPixels)
	mux.HandleFunc("POST /api/private/sites/{site}/tracking-pixels", h.createTrackingPixel)
	mux.HandleFunc("GET /api/private/tracking-pixels/{id}", h.getTrackingPixel)
	mux.HandleFunc("PATCH /api/private/tracking-pixels/{id}", h.updateTrackingPixel)
	mux.HandleFunc("DELETE /api/private/tracking-pixels/{id}", h.deleteTrackingPixel)
	mux.HandleFunc("GET /api/private/sites/{site}/app-settings", h.getAppSettings)
	mux.HandleFunc("PUT /api/private/sites/{site}/app-settings", h.updateAppSettings)
	mux.HandleFunc("GET /api/private/sites/{site}/app-link", h.getAppLink)
	mux.HandleFunc("PUT /api/private/sites/{site}/app-link", h.updateAppLink)
	mux.HandleFunc("GET /api/private/sites/{site}/app/overview", h.getAppOverview)
	mux.HandleFunc("GET /api/private/sites/{site}/obs/metrics", h.listObsMetrics)
	mux.HandleFunc("POST /api/private/sites/{site}/obs/metrics/query", h.queryObsMetrics)
	mux.HandleFunc("GET /api/private/sites/{site}/obs/logs", h.searchObsLogs)
	mux.HandleFunc("GET /api/private/sites/{site}/obs/ingest", h.obsIngestHealth)
	mux.HandleFunc("GET /api/private/sites/{site}/obs/traces/{trace_id}/logs", h.traceObsLogs)
	mux.HandleFunc("GET /api/private/sites/{site}/app/rules", h.getAppRules)
	mux.HandleFunc("PUT /api/private/sites/{site}/app/rules", h.replaceAppRules)
	mux.HandleFunc("GET /api/private/sites/{site}/app/monitors", h.listAppMonitors)
	mux.HandleFunc("GET /api/private/sites/{site}/app/monitors/{monitor}/checkins", h.listAppMonitorCheckins)
	mux.HandleFunc("PATCH /api/private/sites/{site}/app/monitors/{monitor}", h.patchAppMonitor)
	mux.HandleFunc("DELETE /api/private/sites/{site}/app/monitors/{monitor}", h.deleteAppMonitor)
	mux.HandleFunc("GET /api/private/sites/{site}/app/issues", h.listAppIssues)
	mux.HandleFunc("GET /api/private/sites/{site}/app/issues/{issue}", h.getAppIssue)
	mux.HandleFunc("GET /api/private/sites/{site}/app/issues/{issue}/breakdowns", h.getAppIssueBreakdowns)
	mux.HandleFunc("PATCH /api/private/sites/{site}/app/issues/{issue}", h.updateAppIssue)
	mux.HandleFunc("POST /api/private/sites/{site}/app/issues/bulk", h.bulkAppIssues)
	mux.HandleFunc("GET /api/private/sites/{site}/app/views", h.listAppViews)
	mux.HandleFunc("POST /api/private/sites/{site}/app/views", h.createAppView)
	mux.HandleFunc("PATCH /api/private/sites/{site}/app/views/{view}", h.updateAppView)
	mux.HandleFunc("DELETE /api/private/sites/{site}/app/views/{view}", h.deleteAppView)
	mux.HandleFunc("GET /api/private/sites/{site}/app/issues/{issue}/comments", h.listAppIssueComments)
	mux.HandleFunc("POST /api/private/sites/{site}/app/issues/{issue}/comments", h.createAppIssueComment)
	mux.HandleFunc("PATCH /api/private/sites/{site}/app/issues/{issue}/comments/{comment}", h.editAppIssueComment)
	mux.HandleFunc("DELETE /api/private/sites/{site}/app/issues/{issue}/comments/{comment}", h.deleteAppIssueComment)
	mux.HandleFunc("GET /api/private/sites/{site}/app/issues/{issue}/events", h.listAppIssueEvents)
	mux.HandleFunc("GET /api/private/sites/{site}/app/issues/{issue}/activity", h.listAppIssueActivity)
	mux.HandleFunc("GET /api/private/sites/{site}/app/issues/{issue}/feedback", h.listAppIssueFeedback)
	mux.HandleFunc("GET /api/private/sites/{site}/app/feedback", h.listAppFeedback)
	mux.HandleFunc("GET /api/private/sites/{site}/app/product/active-users", h.getAppActiveUsers)
	mux.HandleFunc("GET /api/private/sites/{site}/app/product/adoption", h.getAppAdoption)
	mux.HandleFunc("GET /api/private/sites/{site}/app/product/engagement", h.getAppEngagement)
	mux.HandleFunc("GET /api/private/sites/{site}/app/product/features", h.listAppFeatures)
	mux.HandleFunc("POST /api/private/sites/{site}/app/product/features", h.createAppFeature)
	mux.HandleFunc("DELETE /api/private/sites/{site}/app/product/features/{id}", h.deleteAppFeature)
	mux.HandleFunc("GET /api/private/sites/{site}/app/product/features/{id}/adoption", h.getAppFeatureAdoption)
	mux.HandleFunc("GET /api/private/sites/{site}/app/issue-webhooks", h.getAppIssueWebhooks)
	mux.HandleFunc("PUT /api/private/sites/{site}/app/issue-webhooks", h.updateAppIssueWebhooks)
	mux.HandleFunc("POST /api/private/sites/{site}/app/issues/{issue}/merge", h.mergeAppIssues)
	mux.HandleFunc("GET /api/private/sites/{site}/app/issues/{issue}/merged", h.listMergedAppIssues)
	mux.HandleFunc("POST /api/private/sites/{site}/app/issues/{issue}/unmerge", h.unmergeAppIssue)
	mux.HandleFunc("GET /api/private/sites/{site}/app/assignees", h.listAppAssignees)
	mux.HandleFunc("GET /api/private/sites/{site}/app/events/{event_id}", h.getAppEvent)
	mux.HandleFunc("GET /api/private/sites/{site}/app/events/{event_id}/attachments/{idx}", h.getAppEventAttachment)
	mux.HandleFunc("GET /api/private/sites/{site}/app/compatibility", h.getAppCompatibility)
	mux.HandleFunc("GET /api/private/sites/{site}/app/releases", h.getAppReleases)
	mux.HandleFunc("GET /api/private/sites/{site}/app/releases/compare", h.compareAppReleases)
	mux.HandleFunc("GET /api/private/sites/{site}/app/releases/{release}", h.getAppRelease)
	mux.HandleFunc("GET /api/private/sites/{site}/app/deploys", h.getAppDeploys)
	mux.HandleFunc("GET /api/private/sites/{site}/app/platforms", h.getAppPlatforms)
	mux.HandleFunc("GET /api/private/sites/{site}/app/debug-files", h.listAppDebugFiles)
	mux.HandleFunc("DELETE /api/private/sites/{site}/app/debug-files/{id}", h.deleteAppDebugFile)
	mux.HandleFunc("GET /api/private/sites/{site}/app/performance", h.getAppPerformance)
	mux.HandleFunc("GET /api/private/sites/{site}/app/transactions", h.listAppTransactions)
	mux.HandleFunc("GET /api/private/sites/{site}/app/transactions/detail", h.getAppTransaction)
	mux.HandleFunc("GET /api/private/sites/{site}/app/traces/{trace_id}", h.getAppTrace)
	mux.HandleFunc("GET /api/private/sites/{site}/app/performance/regressions", h.getAppRegressions)
	mux.HandleFunc("GET /api/private/sites/{site}/app/performance/network", h.getAppNetworkFailures)
	mux.HandleFunc("GET /api/private/sites/{site}/ingest-keys", h.listAppIngestKeys)
	mux.HandleFunc("POST /api/private/sites/{site}/ingest-keys", h.rotateAppIngestKey)
	mux.HandleFunc("GET /api/private/sites/{site}/app/dsn-keys", h.listAppDSNKeys)
	mux.HandleFunc("POST /api/private/sites/{site}/app/dsn-keys", h.createAppDSNKey)
	mux.HandleFunc("PATCH /api/private/sites/{site}/app/dsn-keys/{prefix}", h.updateAppDSNKey)
	mux.HandleFunc("DELETE /api/private/sites/{site}/app/dsn-keys/{prefix}", h.revokeAppDSNKey)
	mux.HandleFunc("POST /api/private/sites/{site}/app/users/erase", h.eraseAppUser)
	mux.HandleFunc("GET /api/private/sites/{site}/app/users/erasures/{erasure}", h.getAppUserErasure)
	mux.HandleFunc("GET /api/private/sites/{site}/pixels", h.listPixels)
	mux.HandleFunc("POST /api/private/sites/{site}/pixels", h.createPixel)
	mux.HandleFunc("GET /api/private/sites/{site}/pixels/stats", h.pixelProjectStats)
	mux.HandleFunc("PATCH /api/private/sites/{site}/pixels/{id}", h.updatePixel)
	mux.HandleFunc("DELETE /api/private/sites/{site}/pixels/{id}", h.deletePixel)
	mux.HandleFunc("GET /api/private/sites/{site}/pixel", h.pixelSnippet)
	mux.HandleFunc("GET /api/private/sites/{site}/pixel/stats", h.pixelStats)
	mux.HandleFunc("GET /api/private/sites/{site}/funnels", h.listFunnels)
	mux.HandleFunc("POST /api/private/sites/{site}/funnels", h.createFunnel)
	mux.HandleFunc("PATCH /api/private/funnels/{funnel}", h.updateFunnel)
	mux.HandleFunc("DELETE /api/private/funnels/{funnel}", h.deleteFunnel)
	mux.HandleFunc("GET /api/private/sites/{site}/segments", h.listSegments)
	mux.HandleFunc("POST /api/private/sites/{site}/segments", h.createSegment)
	mux.HandleFunc("PATCH /api/private/segments/{segment}", h.updateSegment)
	mux.HandleFunc("DELETE /api/private/segments/{segment}", h.deleteSegment)
	mux.HandleFunc("GET /api/private/sites/{site}/cohorts", h.listCohorts)
	mux.HandleFunc("POST /api/private/sites/{site}/cohorts", h.createCohort)
	mux.HandleFunc("PATCH /api/private/cohorts/{cohort}", h.updateCohort)
	mux.HandleFunc("DELETE /api/private/cohorts/{cohort}", h.deleteCohort)
	mux.HandleFunc("POST /api/private/cohorts/{cohort}/duplicate", h.duplicateCohort)
	mux.HandleFunc("GET /api/private/sites/{site}/dashboards", h.listDashboards)
	mux.HandleFunc("POST /api/private/sites/{site}/dashboards", h.createDashboard)
	mux.HandleFunc("GET /api/private/sites/{site}/dashboards/default", h.getDefaultDashboard)
	mux.HandleFunc("DELETE /api/private/sites/{site}/dashboards/default", h.clearDefaultDashboard)
	mux.HandleFunc("GET /api/private/sites/{site}/dashboards/{dashboard}", h.getDashboard)
	mux.HandleFunc("PATCH /api/private/sites/{site}/dashboards/{dashboard}", h.updateDashboard)
	mux.HandleFunc("DELETE /api/private/sites/{site}/dashboards/{dashboard}", h.deleteDashboard)
	mux.HandleFunc("POST /api/private/sites/{site}/dashboards/{dashboard}/duplicate", h.duplicateDashboard)
	mux.HandleFunc("POST /api/private/sites/{site}/dashboards/{dashboard}/default", h.setDefaultDashboard)
	mux.HandleFunc("POST /api/private/sites/{site}/imports", h.createImport)
	mux.HandleFunc("GET /api/private/sites/{site}/imports", h.listImports)
	mux.HandleFunc("POST /api/private/sites/{site}/imports/preview", h.previewImport)
	mux.HandleFunc("DELETE /api/private/imports/{import}", h.deleteImport)
	mux.HandleFunc("GET /api/private/imports/{import}", h.getImport)
	mux.HandleFunc("GET /api/private/sites/{site}/imports/capabilities", h.importCapabilities)
	mux.HandleFunc("GET /api/private/sites/{site}/imports/compare", h.compareImports)
	mux.HandleFunc("POST /api/private/sites/{site}/imports/pull", h.createPullImport)
	mux.HandleFunc("POST /api/private/sites/{site}/imports/pull/preview", h.previewPullImport)
	mux.HandleFunc("POST /api/private/sites/{site}/imports/ga4/connect", h.connectGA4)
	mux.HandleFunc("GET /api/private/imports/ga4/callback", h.ga4Callback)
	mux.HandleFunc("GET /api/private/imports/ga4/connections", h.listGA4Connections)
	mux.HandleFunc("GET /api/private/imports/ga4/connections/{connection}/properties", h.listGA4Properties)
	mux.HandleFunc("DELETE /api/private/imports/ga4/connections/{connection}", h.deleteGA4Connection)
	mux.HandleFunc("GET /api/private/sites/{site}/export", h.exportSite)
	mux.HandleFunc("GET /api/private/orgs/{org}/export-schedules", h.listExportSchedules)
	mux.HandleFunc("POST /api/private/orgs/{org}/export-schedules", h.createExportSchedule)
	mux.HandleFunc("PATCH /api/private/orgs/{org}/export-schedules/{schedule}", h.updateExportSchedule)
	mux.HandleFunc("DELETE /api/private/orgs/{org}/export-schedules/{schedule}", h.deleteExportSchedule)
	mux.HandleFunc("POST /api/private/orgs/{org}/export-schedules/{schedule}/run", h.runExportSchedule)
	mux.HandleFunc("POST /api/private/orgs/{org}/export-schedules/{schedule}/test", h.testExportSchedule)
	mux.HandleFunc("GET /api/private/orgs/{org}/export-schedules/{schedule}/runs", h.listExportRuns)
	mux.HandleFunc("GET /api/private/orgs/{org}/settings-export", h.exportOrgSettings)
	mux.HandleFunc("POST /api/private/orgs/{org}/settings-import", h.importOrgSettings)
	mux.HandleFunc("GET /api/private/sites/{site}/profiles", h.listProfiles)
	mux.HandleFunc("GET /api/private/profiles/{profile}", h.getProfile)
	mux.HandleFunc("DELETE /api/private/profiles/{profile}", h.deleteProfile)
	mux.HandleFunc("GET /api/private/sites/{site}/erasures", h.listOpenErasures)
	mux.HandleFunc("GET /api/private/erasures/{erasure}", h.getPrivateErasure)
	mux.HandleFunc("POST /api/private/erasures/{erasure}/retry", h.retryErasure)
	mux.HandleFunc("GET /api/private/sites/{site}/replays", h.listReplays)
	mux.HandleFunc("PUT /api/private/sites/{site}/replays/{session}/saved", h.saveReplay)
	mux.HandleFunc("DELETE /api/private/sites/{site}/replays/{session}/saved", h.unsaveReplay)
	mux.HandleFunc("GET /api/private/sites/{site}/replays/{replay_path...}", h.replayAsset)
	mux.HandleFunc("GET /api/private/sites/{site}/replay-settings", h.getReplaySettings)
	mux.HandleFunc("PUT /api/private/sites/{site}/replay-settings", h.putReplaySettings)
	mux.HandleFunc("GET /api/private/instance/replay-storage", h.getReplayStorage)
	mux.HandleFunc("PUT /api/private/instance/replay-storage", h.putReplayStorage)
	mux.HandleFunc("DELETE /api/private/instance/replay-storage/old", h.stopOldReplayStorage)
	mux.HandleFunc("GET /api/private/instance/replay-storage/left", h.listLeftReplayStorages)
	mux.HandleFunc("POST /api/private/instance/replay-storage/left", h.addLeftReplayStorage)
	mux.HandleFunc("POST /api/private/instance/replay-storage/left/{id}/confirm", h.confirmLeftReplayStorage)
	mux.HandleFunc("PUT /api/private/instance/replay-storage/left/{id}/keys", h.setLeftReplayStorageKeys)
	mux.HandleFunc("DELETE /api/private/instance/replay-storage/left/{id}", h.removeLeftReplayStorage)
	mux.HandleFunc("POST /api/private/instance/replay-storage/left/{id}/files-gone", h.confirmLeftReplayStorageGone)
	mux.HandleFunc("DELETE /api/private/instance/replay-storage/earlier", h.dismissEarlierReplayStorage)
	mux.HandleFunc("GET /api/private/me", h.me)
	mux.HandleFunc("GET /api/private/me/orgs/deleted", h.listDeletedOrgs)
	mux.HandleFunc("POST /api/private/me/orgs/{org}/restore", h.restoreOrg)
	mux.HandleFunc("POST /api/private/me/demo-prompt/dismiss", h.dismissDemoPrompt)
	mux.HandleFunc("PATCH /api/private/me", h.updateMe)
	mux.HandleFunc("DELETE /api/private/me", h.deleteAccount)
	mux.HandleFunc("POST /api/private/me/email", h.startEmailChange)
	mux.HandleFunc("POST /api/private/me/password", h.changePassword)
	mux.HandleFunc("GET /api/private/me/ip", h.currentIP)
	mux.HandleFunc("GET /api/private/me/app-notifications", h.listAppNotificationPrefs)
	mux.HandleFunc("PUT /api/private/me/app-notifications/{site}", h.putAppNotificationPrefs)
	mux.HandleFunc("GET /api/private/me/sessions", h.listSessions)
	mux.HandleFunc("DELETE /api/private/me/sessions", h.revokeOtherSessions)
	mux.HandleFunc("DELETE /api/private/me/sessions/{session}", h.revokeSession)
	mux.HandleFunc("POST /api/private/me/totp", h.enrollTOTP)
	mux.HandleFunc("PATCH /api/private/me/totp", h.confirmTOTP)
	mux.HandleFunc("DELETE /api/private/me/totp", h.disableTOTP)
	mux.HandleFunc("POST /api/private/me/totp/recovery-codes", h.regenerateTOTPRecoveryCodes)
	mux.HandleFunc("GET /api/private/orgs", h.listOrgs)
	mux.HandleFunc("POST /api/private/orgs/{org}/demo", h.createDemo)
	mux.HandleFunc("POST /api/private/sites/{site}/demo/heartbeat", h.demoHeartbeat)
	mux.HandleFunc("POST /api/private/orgs", h.createOrg)
	mux.HandleFunc("GET /api/private/orgs/{org}/github-stars/repos", h.orgStarsRepos)
	mux.HandleFunc("POST /api/private/orgs/{org}/github-stars/repos", h.orgStarsAddRepo)
	mux.HandleFunc("PATCH /api/private/orgs/{org}/github-stars/repos/{id}", h.orgStarsUpdateRepo)
	mux.HandleFunc("DELETE /api/private/orgs/{org}/github-stars/repos/{id}", h.orgStarsDeleteRepo)
	mux.HandleFunc("POST /api/private/orgs/{org}/github-stars/repos/{id}/rotate-secret", h.orgStarsRotateSecret)
	mux.HandleFunc("POST /api/private/orgs/{org}/github-stars/repos/{id}/sync", h.orgStarsSync)
	mux.HandleFunc("GET /api/private/orgs/{org}/github-stars/repos/{id}/trending", h.orgGetStarsTrending)
	mux.HandleFunc("GET /api/private/orgs/{org}/github-stars/repos/{id}/alerts", h.orgStarsAlerts)
	mux.HandleFunc("PUT /api/private/orgs/{org}/github-stars/repos/{id}/alerts", h.orgStarsSaveAlerts)
	mux.HandleFunc("POST /api/private/orgs/{org}/github-stars/repos/{id}/alerts/test", h.orgStarsTestAlert)
	mux.HandleFunc("GET /api/private/orgs/{org}/github-stars/summary", h.orgStarsSummary)
	mux.HandleFunc("GET /api/private/orgs/{org}/github-stars/series", h.orgStarsSeries)
	mux.HandleFunc("GET /api/private/orgs/{org}/github-stars/events", h.orgStarsEvents)
	mux.HandleFunc("GET /api/private/orgs/{org}/github-stars/annotations", h.orgStarsAnnotations)
	mux.HandleFunc("POST /api/private/orgs/{org}/github-stars/annotations", h.orgStarsAddAnnotation)
	mux.HandleFunc("DELETE /api/private/orgs/{org}/github-stars/annotations/{annotation}", h.orgStarsDeleteAnnotation)
	mux.HandleFunc("DELETE /api/private/orgs/{org}/github-stars/users/{login}", h.orgStarsEraseUser)
	mux.HandleFunc("GET /api/private/orgs/{org}", h.getOrg)
	mux.HandleFunc("GET /api/private/orgs/{org}/members", h.listMembers)
	mux.HandleFunc("PATCH /api/private/orgs/{org}/members/{user}", h.updateMember)
	mux.HandleFunc("DELETE /api/private/orgs/{org}/members/{user}", h.deleteMember)
	mux.HandleFunc("DELETE /api/private/orgs/{org}/membership", h.leaveOrganization)
	mux.HandleFunc("POST /api/private/orgs/{org}/invitations", h.createInvitation)
	mux.HandleFunc("GET /api/private/orgs/{org}/invitations", h.listInvitations)
	mux.HandleFunc("DELETE /api/private/orgs/{org}/invitations/{invitation}", h.revokeInvitation)
	mux.HandleFunc("GET /api/private/orgs/{org}/api-keys", h.listAPIKeys)
	mux.HandleFunc("DELETE /api/private/orgs/{org}/api-keys/{key}", h.revokeAPIKey)
	mux.HandleFunc("POST /api/private/sites/{site}/shares", h.createShare)
	mux.HandleFunc("GET /api/private/sites/{site}/shares", h.listShares)
	mux.HandleFunc("PATCH /api/private/sites/{site}/shares/{share}", h.changeShare)
	mux.HandleFunc("DELETE /api/private/sites/{site}/shares/{share}", h.revokeShare)
	mux.HandleFunc("POST /api/private/sites/{site}/reports", h.subscribeReport)
	mux.HandleFunc("GET /api/private/sites/{site}/reports", h.listReports)
	mux.HandleFunc("DELETE /api/private/sites/{site}/reports/{report}", h.deleteReport)
	mux.HandleFunc("GET /api/private/orgs/{org}/channels", h.listChannels)
	mux.HandleFunc("POST /api/private/orgs/{org}/channels", h.createChannel)
	mux.HandleFunc("PATCH /api/private/orgs/{org}/channels/{channel}", h.updateChannel)
	mux.HandleFunc("DELETE /api/private/orgs/{org}/channels/{channel}", h.deleteChannel)
	mux.HandleFunc("POST /api/private/orgs/{org}/channels/{channel}/test", h.testChannel)
	mux.HandleFunc("GET /api/private/sites/{site}/alerts", h.listAlerts)
	mux.HandleFunc("POST /api/private/sites/{site}/alerts", h.createAlert)
	mux.HandleFunc("PATCH /api/private/sites/{site}/alerts/{alert}", h.updateAlert)
	mux.HandleFunc("DELETE /api/private/sites/{site}/alerts/{alert}", h.deleteAlert)
	mux.HandleFunc("GET /api/private/sites/{site}/alert-silences", h.listAlertSilences)
	mux.HandleFunc("POST /api/private/sites/{site}/alert-silences", h.createAlertSilence)
	mux.HandleFunc("DELETE /api/private/sites/{site}/alert-silences/{silence}", h.deleteAlertSilence)
	mux.HandleFunc("GET /api/private/sites/{site}/alerts/{alert}/incidents", h.listAlertIncidents)
	mux.HandleFunc("GET /api/private/sites/{site}/notification-history", h.listNotificationHistory)
	mux.HandleFunc("POST /api/private/sites/{site}/notification-history/{delivery}/retry", h.retryNotificationDelivery)
	mux.HandleFunc("GET /api/private/orgs/{org}/notification-templates", h.listNotificationTemplates)
	mux.HandleFunc("PUT /api/private/orgs/{org}/notification-templates/{kind}", h.saveNotificationTemplate)
	mux.HandleFunc("DELETE /api/private/orgs/{org}/notification-templates/{kind}", h.resetNotificationTemplate)
	mux.HandleFunc("POST /api/private/orgs/{org}/notification-templates/{kind}/preview", h.previewNotificationTemplate)
	mux.HandleFunc("PUT /api/private/orgs/{org}/notification-settings", h.saveNotificationSettings)
	mux.HandleFunc("GET /api/private/sites/{site}/integrations", h.listIntegrations)
	mux.HandleFunc("POST /api/private/sites/{site}/integrations/{provider}/connect", h.connectIntegration)
	mux.HandleFunc("POST /api/private/sites/{site}/integrations/{provider}/backfill", h.backfillIntegration)
	mux.HandleFunc("DELETE /api/private/sites/{site}/integrations/{provider}", h.disconnectIntegration)
	mux.HandleFunc("GET /api/private/integrations/{provider}/callback", h.integrationCallback)
	mux.HandleFunc("GET /api/private/sites/{site}/integrations/stripe", h.getStripe)
	mux.HandleFunc("POST /api/private/sites/{site}/integrations/stripe", h.enableStripe)
	mux.HandleFunc("PATCH /api/private/sites/{site}/integrations/stripe", h.configureStripe)
	mux.HandleFunc("DELETE /api/private/sites/{site}/integrations/stripe", h.disconnectStripe)
	mux.HandleFunc("GET /api/private/sites/{site}/search-console/top", h.searchConsoleTop)
	mux.HandleFunc("GET /api/private/invitations/{token}", h.previewInvitation)
	mux.HandleFunc("POST /api/private/invitations/{token}/accept", h.acceptInvitation)
	mux.HandleFunc("POST /api/private/share/{slug}/open", h.openShare)
}

func (s Services) CreateSite(ctx context.Context, principal authz.Principal, request CreateSiteRequest) (coresites.Site, error) {
	if s.Sites == nil {
		return coresites.Site{}, errors.New("site service is unavailable")
	}
	retention, _ := s.Sites.RetentionPolicy()
	if request.RetentionDays != nil {
		retention = *request.RetentionDays
	}
	return s.Sites.Create(ctx, principal, sitesvc.CreateInput{
		Name: request.Name, Kind: request.Kind, Hosts: request.Hosts, Timezone: request.Timezone,
		RetentionDays: retention, RevenueCurrency: request.RevenueCurrency,
		DetailRetention: request.DetailRetention,
	})
}

func (s Services) UpdateSite(ctx context.Context, principal authz.Principal, id int32, patch sitesvc.SitePatch) (coresites.Site, error) {
	if s.Sites == nil {
		return coresites.Site{}, errors.New("site service is unavailable")
	}
	return s.Sites.Update(ctx, principal, id, patch)
}

func (s Services) RefreshSiteIcon(ctx context.Context, principal authz.Principal, id int32) (coresites.Site, error) {
	if s.Sites == nil {
		return coresites.Site{}, errors.New("site service is unavailable")
	}
	return s.Sites.RefreshIcon(ctx, principal, id)
}

func (s Services) DeleteSite(ctx context.Context, principal authz.Principal, id int32) error {
	if s.Sites == nil {
		return errors.New("site service is unavailable")
	}
	return s.Sites.Delete(ctx, principal, id)
}

func (s Services) CreateAPIKey(ctx context.Context, principal authz.Principal, request CreateAPIKeyRequest) (CreatedAPIKey, error) {
	if s.Keys == nil {
		return CreatedAPIKey{}, errors.New("API key service is unavailable")
	}
	choices := 0
	if request.ExpiresAt != nil {
		choices++
	}
	if request.ExpiresInDays != nil {
		choices++
	}
	if request.NeverExpires {
		choices++
	}
	if choices > 1 {
		return CreatedAPIKey{}, fmt.Errorf("%w: choose one of expires_at, expires_in_days or never_expires", keys.ErrInvalid)
	}
	var (
		plain string
		info  keys.KeyInfo
		err   error
	)
	switch {
	case request.NeverExpires:
		plain, info, err = s.Keys.Create(ctx, principal, request.Name, request.Scopes, request.SiteIDs, nil)
	case request.ExpiresAt != nil:
		plain, info, err = s.Keys.Create(ctx, principal, request.Name, request.Scopes, request.SiteIDs, request.ExpiresAt)
	case request.ExpiresInDays != nil:
		if *request.ExpiresInDays < 1 || *request.ExpiresInDays > 3650 {
			return CreatedAPIKey{}, fmt.Errorf("%w: expires_in_days must be between 1 and 3650", keys.ErrInvalid)
		}
		expires := time.Now().Add(time.Duration(*request.ExpiresInDays) * 24 * time.Hour)
		plain, info, err = s.Keys.Create(ctx, principal, request.Name, request.Scopes, request.SiteIDs, &expires)
	default:
		plain, info, err = s.Keys.CreateDefaultExpiry(ctx, principal, request.Name, request.Scopes, request.SiteIDs)
	}
	return CreatedAPIKey{ID: info.ID, Key: plain, ExpiresAt: info.ExpiresAt}, err
}

func (s Services) RollAPIKey(ctx context.Context, principal authz.Principal, id int64, request RollAPIKeyRequest) (RolledAPIKey, error) {
	if s.Keys == nil {
		return RolledAPIKey{}, errors.New("API key service is unavailable")
	}
	grace := keys.DefaultGraceHours
	if request.GraceHours != nil {
		grace = *request.GraceHours
	}
	plain, info, err := s.Keys.Roll(ctx, principal, id, grace)
	if err != nil {
		return RolledAPIKey{}, err
	}
	return RolledAPIKey{ID: info.ID, Key: plain, ExpiresAt: info.ExpiresAt, OldKeyID: id, OldKeyExpiresAt: info.PredecessorExpiresAt}, nil
}

func (s Services) DeleteOrg(ctx context.Context, principal authz.Principal, id int64) error {
	if s.Store == nil {
		return errors.New("organization service is unavailable")
	}
	if principal.UserID == 0 || !authz.Can(principal, authz.ActionOrgDelete, 0) {
		return orgs.ErrForbidden
	}
	if id != principal.OrgID {
		return sitesvc.ErrNotFound
	}
	err := s.Store.Tx(ctx, func(tx pgx.Tx) error {
		if err := lockLiveOrg(ctx, tx, id); err != nil {
			return err
		}
		current, err := store.CurrentMemberForUpdate(ctx, tx, id, principal.UserID)
		if errors.Is(err, pgx.ErrNoRows) {
			return orgs.ErrForbidden
		}
		if err != nil {
			return err
		}
		if !authz.Can(current, authz.ActionOrgDelete, 0) {
			return orgs.ErrForbidden
		}
		deleted, scheduled, err := deleteOrgTx(ctx, tx, id, time.Now(), "owner", principal.UserID)
		if err != nil {
			return err
		}
		return audit.Write(ctx, tx, principal, "organization.deleted", "organization", id, map[string]any{
			"scheduled": scheduled, "sites_tombstoned": int64(len(deleted)),
		})
	})
	if err != nil {
		return err
	}
	if s.Sites != nil {
		if err := s.Sites.Invalidate(); err != nil {
			return fmt.Errorf("refresh site registry: %w", err)
		}
	}
	return nil
}

func (h *handler) principal(w http.ResponseWriter, r *http.Request, allowedRoles ...authz.Role) (authz.Principal, bool) {
	if h.deps.Authenticator == nil {
		writeProblem(w, http.StatusUnauthorized, "Unauthorized", "valid authentication is required")
		return authz.Principal{}, false
	}
	principal, ok, err := h.deps.Authenticator.Authenticate(r)
	if err != nil {
		checkFailed(w)
		return authz.Principal{}, false
	}
	if !ok {
		writeProblem(w, http.StatusUnauthorized, "Unauthorized", "valid authentication is required")
		return authz.Principal{}, false
	}
	if principal.ImpersonatedBy != 0 && impersonationBlocked(r) {
		impersonationForbidden(w)
		return authz.Principal{}, false
	}
	if len(allowedRoles) == 0 || roleAllowed(principal.Role, allowedRoles) {
		return principal, true
	}
	writeProblem(w, http.StatusForbidden, "Forbidden", "the credential cannot use this route")
	return authz.Principal{}, false
}

// checkFailed answers a request whose credential could not be checked. The
// authenticator has logged the cause.
func checkFailed(w http.ResponseWriter) {
	w.Header().Set("Retry-After", "5")
	writeProblem(w, http.StatusServiceUnavailable, "Service unavailable", "the sign-in, key or shared link could not be checked; try again")
}

func impersonationForbidden(w http.ResponseWriter) {
	writeProblem(w, http.StatusForbidden, "Forbidden", "this action is not available while signed in as another user")
}

func (h *handler) privatePrincipal(w http.ResponseWriter, r *http.Request) (authz.Principal, bool) {
	if accountRequest(r) {
		principal, ok := h.principal(w, r)
		if !ok {
			return authz.Principal{}, false
		}
		if principal.UserID == 0 || principal.Role == authz.RoleKey || principal.Role == authz.RoleShare {
			writeProblem(w, http.StatusForbidden, "Forbidden", "a user session is required")
			return authz.Principal{}, false
		}
		return principal, true
	}
	return h.principal(w, r, authz.RoleOwner, authz.RoleAdmin, authz.RoleEditor, authz.RoleViewer)
}

func (h *handler) resourcePrincipal(w http.ResponseWriter, r *http.Request) (authz.Principal, bool) {
	if strings.HasPrefix(r.URL.Path, "/api/public/v1/") {
		return h.principal(w, r, authz.RoleKey)
	}
	return h.privatePrincipal(w, r)
}

func (h *handler) sitePrincipal(w http.ResponseWriter, r *http.Request, action authz.Action, roles ...authz.Role) (authz.Principal, coresites.Site, bool) {
	principal, ok := h.principal(w, r)
	if !ok {
		return authz.Principal{}, coresites.Site{}, false
	}
	siteID, err := parseInt32(r.PathValue("site"))
	if err != nil {
		writeProblem(w, http.StatusBadRequest, "Bad request", "site must be a positive integer")
		return authz.Principal{}, coresites.Site{}, false
	}
	principal, site, ok := h.visibleSite(w, principal, siteID)
	if !ok {
		return authz.Principal{}, coresites.Site{}, false
	}
	if !roleAllowed(principal.Role, roles) || !authz.Can(principal, action, siteID) {
		writeProblem(w, http.StatusForbidden, "Forbidden", "the principal cannot perform this action")
		return authz.Principal{}, coresites.Site{}, false
	}
	return principal, site, true
}

func (h *handler) authorizeSite(w http.ResponseWriter, principal authz.Principal, siteID int32, action authz.Action) (authz.Principal, coresites.Site, bool) {
	principal, site, ok := h.visibleSite(w, principal, siteID)
	if !ok {
		return authz.Principal{}, coresites.Site{}, false
	}
	if !authz.Can(principal, action, siteID) {
		writeProblem(w, http.StatusForbidden, "Forbidden", "the principal cannot perform this action")
		return authz.Principal{}, coresites.Site{}, false
	}
	return principal, site, true
}

func (h *handler) visibleSite(w http.ResponseWriter, principal authz.Principal, siteID int32) (authz.Principal, coresites.Site, bool) {
	site, found := h.findVisibleSite(principal, siteID)
	if !found {
		writeProblem(w, http.StatusNotFound, "Not found", "site not found")
		return authz.Principal{}, coresites.Site{}, false
	}
	return principal, site, true
}

func (h *handler) findVisibleSite(principal authz.Principal, siteID int32) (coresites.Site, bool) {
	if h.deps.Sites == nil {
		return coresites.Site{}, false
	}
	site, found := h.deps.Sites.Site(siteID)
	if !found || site.OrgID != principal.OrgID || !allowsSite(principal.SiteIDs, siteID) {
		return coresites.Site{}, false
	}
	if site.Demo && h.deps.Demo != nil {
		h.deps.Demo.Viewed(siteID)
	}
	return site, true
}

func roleAllowed(role authz.Role, allowed []authz.Role) bool {
	for _, candidate := range allowed {
		if role == candidate {
			return true
		}
	}
	return false
}

func decodeJSON(w http.ResponseWriter, r *http.Request, target any) bool {
	reader := http.MaxBytesReader(w, r.Body, maxBodyBytes)
	decoder := json.NewDecoder(reader)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(target); err != nil {
		writeProblem(w, http.StatusBadRequest, "Bad request", "invalid JSON request body")
		return false
	}
	if err := decoder.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		writeProblem(w, http.StatusBadRequest, "Bad request", "request body must contain one JSON value")
		return false
	}
	return true
}

func parseInt32(value string) (int32, error) {
	parsed, err := strconv.ParseInt(value, 10, 32)
	if err != nil || parsed <= 0 {
		return 0, errors.New("invalid positive integer")
	}
	return int32(parsed), nil
}

func parseInt64(value string) (int64, error) {
	parsed, err := strconv.ParseInt(value, 10, 64)
	if err != nil || parsed <= 0 {
		return 0, errors.New("invalid positive integer")
	}
	return parsed, nil
}

func allowsSite(siteIDs []int32, siteID int32) bool {
	if siteIDs == nil {
		return true
	}
	for _, allowed := range siteIDs {
		if allowed == siteID {
			return true
		}
	}
	return false
}

func csrf(next http.Handler, adminAPIKey, baseURL string) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !strings.HasPrefix(r.URL.Path, "/api/private/") || r.Method == http.MethodGet || r.Method == http.MethodHead || r.Method == http.MethodOptions {
			next.ServeHTTP(w, r)
			return
		}
		if authOriginRequired(r.URL.Path) && baseURL != "" && !sameOriginRequest(r, baseURL) {
			writeProblem(w, http.StatusForbidden, "Forbidden", "Origin or Referer must match the configured base URL")
			return
		}
		if csrfExempt(r.URL.Path) || validAdminBearer(r.Header.Get("Authorization"), adminAPIKey) {
			next.ServeHTTP(w, r)
			return
		}
		header := r.Header.Get("X-CSRF-Token")
		cookie, err := r.Cookie("supermetry_csrf")
		if err != nil || header == "" || cookie.Value == "" || subtle.ConstantTimeCompare([]byte(header), []byte(cookie.Value)) != 1 {
			writeProblem(w, http.StatusForbidden, "Forbidden", "CSRF token is missing or invalid")
			return
		}
		next.ServeHTTP(w, r)
	})
}

func authOriginRequired(path string) bool {
	switch path {
	case "/api/private/auth/login", "/api/private/auth/signup", "/api/private/auth/oidc/code", "/api/private/auth/oidc/invite", "/api/private/setup",
		"/api/private/auth/oidc/begin", "/api/private/auth/oidc/connected", "/api/private/me/identity":
		return true
	default:
		return false
	}
}

func sameOriginRequest(r *http.Request, baseURL string) bool {
	want, err := url.Parse(baseURL)
	if err != nil || want.Scheme == "" || want.Host == "" {
		return false
	}
	source := r.Header.Get("Origin")
	if source == "" {
		source = r.Header.Get("Referer")
	}
	got, err := url.Parse(source)
	return err == nil && strings.EqualFold(got.Scheme, want.Scheme) && strings.EqualFold(got.Host, want.Host)
}

func writePasswordPolicyProblem(w http.ResponseWriter, err error) bool {
	switch {
	case errors.Is(err, platformcrypto.ErrPasswordTooShort):
		writeProblem(w, http.StatusBadRequest, "Password policy", "password must be at least 6 characters")
		return true
	case errors.Is(err, platformcrypto.ErrPasswordCommon):
		writeProblem(w, http.StatusBadRequest, "Password policy", "choose a less common password")
		return true
	default:
		return false
	}
}

// passwordBusyRetrySeconds is the Retry-After of a request whose password could
// not be hashed or checked in time.
const passwordBusyRetrySeconds = "5"

// writePasswordBusyProblem answers crypto.ErrPasswordBusy with a temporary
// failure, or 429 when the client itself caused it, and reports whether err was that. The answer never depends on the
// account or the password.
func writePasswordBusyProblem(w http.ResponseWriter, err error) bool {
	if errors.Is(err, platformcrypto.ErrPasswordLimited) {
		rateLimited(w)
		return true
	}
	if !errors.Is(err, platformcrypto.ErrPasswordBusy) {
		return false
	}
	w.Header().Set("Retry-After", passwordBusyRetrySeconds)
	writeProblem(w, http.StatusServiceUnavailable, "Service unavailable", "the server is busy; retry after the indicated delay")
	return true
}

func csrfExempt(path string) bool {
	switch path {
	case "/api/private/auth/login", "/api/private/auth/signup", "/api/private/auth/oidc/code", "/api/private/auth/oidc/invite", "/api/private/auth/password-reset", "/api/private/auth/password-reset/confirm", "/api/private/setup":
		return true
	default:
		return strings.HasPrefix(path, "/api/private/invitations/") && strings.HasSuffix(path, "/accept") ||
			strings.HasPrefix(path, "/api/private/share/") && (strings.HasSuffix(path, "/open") || strings.HasSuffix(path, "/query"))
	}
}

type problem struct {
	Type   string `json:"type"`
	Title  string `json:"title"`
	Status int    `json:"status"`
	Detail string `json:"detail"`
	// Code is a stable machine-readable reason ("reauth_required"); empty for
	// problems that have none.
	Code string `json:"code,omitempty"`
	// Params are the values in the text of a problem with a code.
	Params map[string]string `json:"params,omitempty"`
	// Position is where a syntax error is, for problems about a search.
	Position *int `json:"position,omitempty"`
	// AvailableFrom is the first date a report may start on, when it starts too early.
	AvailableFrom string `json:"available_from,omitempty"`
}

// writeSearchProblem answers a search the parser rejected: 400 with the
// character position of the error.
func writeSearchProblem(w http.ResponseWriter, err *search.ParseError) {
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(http.StatusBadRequest)
	pos := err.Pos
	_ = json.NewEncoder(w).Encode(problem{
		Type: "https://supermetry.com/problems/bad-request", Title: "Bad request", Status: http.StatusBadRequest, Detail: err.Msg, Position: &pos,
	})
}

func writeProblem(w http.ResponseWriter, status int, title, detail string) {
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(status)
	code, params := problemcode.Of(detail)
	_ = json.NewEncoder(w).Encode(problem{
		Type:  "https://supermetry.com/problems/" + strings.ReplaceAll(strings.ToLower(title), " ", "-"),
		Title: title, Status: status, Detail: detail, Code: code, Params: params,
	})
}

// writeJSON answers with value, or with a logged 500 if it cannot be encoded.
func writeJSON(w http.ResponseWriter, status int, value any) {
	if err := httpjson.Write(w, status, value); err != nil {
		internalError(w, err)
	}
}

// writeQueryLimitProblem answers a read that reached its time limit, or that
// found no place in time, like the website queries do. It reports false, and
// writes nothing, for any other error.
func writeQueryLimitProblem(w http.ResponseWriter, err error) bool {
	detail := querylimit.Detail(err)
	if detail == "" {
		return false
	}
	w.Header().Set("Content-Type", "application/problem+json")
	w.WriteHeader(http.StatusServiceUnavailable)
	_ = json.NewEncoder(w).Encode(problem{
		Type:  "https://supermetry.com/problems/query-timeout",
		Title: "Query timed out", Status: http.StatusServiceUnavailable, Detail: detail,
	})
	return true
}

// webReads is the default for Deps.WebReads.
type webReads struct {
	pool  *pgxpool.Pool
	limit *querylimit.Limiter
}

func (r webReads) Read(ctx context.Context, fn func(pgx.Tx) error) error {
	return r.limit.Run(ctx, r.pool, querylimit.DefaultTimeout, fn)
}

// AvailableFrom knows only the days whose visits were removed on purpose. The query engine
// also looks for raw data that has expired.
func (r webReads) AvailableFrom(ctx context.Context, site coresites.Site) (available time.Time, err error) {
	err = r.Read(ctx, func(tx pgx.Tx) error {
		available, err = visitdays.From(ctx, tx, site.ID, time.Time{}, time.Now().AddDate(0, 0, 1))
		return err
	})
	return available, err
}

// reportError is serviceError for the reads that need a place.
func reportError(w http.ResponseWriter, err error) {
	var early *api.RawRangeError
	switch {
	case writeQueryLimitProblem(w, err):
	case errors.As(err, &early):
		w.Header().Set("Content-Type", "application/problem+json")
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(problem{
			Type:  "https://supermetry.com/problems/bad-request",
			Title: "Bad request", Status: http.StatusBadRequest, Detail: early.Error(), AvailableFrom: early.AvailableFrom.Format(time.DateOnly),
		})
	default:
		serviceError(w, err)
	}
}

// appServiceError is serviceError for the App Monitoring routes. The dashboard
// ends a request when its user leaves the page or changes a filter: then there
// is nobody to answer and nothing to log. pgx ends such a read by closing its
// connection, and sometimes reports only that. Any other error of such a request is
// still logged, and so is a cancellation while the client waits.
func appServiceError(w http.ResponseWriter, r *http.Request, err error) {
	if r.Context().Err() != nil && (errors.Is(err, context.Canceled) || errors.Is(err, pgconn.ErrConnClosed)) {
		return
	}
	serviceError(w, err)
}

func serviceError(w http.ResponseWriter, err error) {
	switch {
	case writePasswordBusyProblem(w, err):
	case errors.Is(err, platformauth.ErrReauthRequired):
		writeProblemCode(w, http.StatusForbidden, "Re-authentication required",
			"sign in again to continue with this action", reauthRequiredCode)
	case errors.Is(err, sitesvc.ErrNotFound), errors.Is(err, keys.ErrNotFound),
		errors.Is(err, orgs.ErrNotFound), errors.Is(err, invites.ErrNotFound),
		errors.Is(err, shares.ErrNotFound), errors.Is(err, reports.ErrSiteNotFound):
		writeProblem(w, http.StatusNotFound, "Not found", "resource not found")
	case errors.Is(err, sitesvc.ErrForbidden), errors.Is(err, keys.ErrForbidden),
		errors.Is(err, orgs.ErrForbidden), errors.Is(err, invites.ErrForbidden),
		errors.Is(err, shares.ErrForbidden), errors.Is(err, reports.ErrForbidden):
		writeProblem(w, http.StatusForbidden, "Forbidden", "the principal cannot perform this action")
	case errors.Is(err, sitesvc.ErrDetailsWhileImpersonating):
		impersonationForbidden(w)
	case errors.Is(err, sitesvc.ErrDetailRetentionRole):
		writeProblemCode(w, http.StatusForbidden, "Forbidden", err.Error(), "detail_retention_owner_only")
	case errors.Is(err, sitesvc.ErrConfirmDetailRemoval):
		writeProblemCode(w, http.StatusConflict, "Conflict", err.Error(), "detail_removal_confirmation_required")
	case errors.Is(err, sitesvc.ErrSlugTaken):
		writeProblem(w, http.StatusConflict, "Conflict", err.Error())
	case errors.Is(err, sitesvc.ErrLimit):
		writeProblem(w, http.StatusForbidden, "Limit reached", err.Error())
	case errors.Is(err, sitesvc.ErrInvalid), errors.Is(err, keys.ErrInvalid), errors.Is(err, keys.ErrInvalidGrace), errors.Is(err, orgs.ErrInvalidRole),
		errors.Is(err, orgs.ErrInvalidAccess),
		errors.Is(err, orgs.ErrLastOwner), errors.Is(err, invites.ErrInvalid),
		errors.Is(err, shares.ErrInvalid), errors.Is(err, shares.ErrPasswordRequired),
		errors.Is(err, reports.ErrInvalidCadence), errors.Is(err, platformauth.ErrInvalid):
		writeProblem(w, http.StatusBadRequest, "Bad request", err.Error())
	default:
		internalError(w, err)
	}
}

// internalError answers 500. The response stays generic on purpose, so the cause must reach the
// server log or an operator has no way to tell why a request failed. Errors go through here or
// serviceError; TestInternalErrorsAreLogged finds a handler that writes the status itself.
func internalError(w http.ResponseWriter, err error) {
	reqlog.Failure(w, requestOf(w), "private API request failed", err)
	writeProblem(w, http.StatusInternalServerError, "Internal server error", "the request could not be completed")
}

// requestWriter carries the request to internalError and unavailable, which many
// helpers call with only the response writer at hand.
type requestWriter struct {
	http.ResponseWriter
	request *http.Request
}

// Unwrap lets http.ResponseController reach the writer of the server.
func (w requestWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

// keepRequest wraps the mux directly: the mux notes the route in the request it
// is given, not in copies made before.
func keepRequest(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(requestWriter{w, r}, r)
	})
}

func requestOf(w http.ResponseWriter) *http.Request {
	if carrier, ok := w.(requestWriter); ok {
		return carrier.request
	}
	return &http.Request{}
}

func orgIDFromPath(w http.ResponseWriter, r *http.Request, principal authz.Principal) (int64, bool) {
	orgID, err := parseInt64(r.PathValue("org"))
	if err != nil {
		writeProblem(w, http.StatusBadRequest, "Bad request", "organization must be a positive integer")
		return 0, false
	}
	if orgID != principal.OrgID {
		writeProblem(w, http.StatusNotFound, "Not found", "organization not found")
		return 0, false
	}
	return orgID, true
}

func unavailable(w http.ResponseWriter, resource string) {
	reqlog.Failure(w, requestOf(w), "private API request failed", errors.New("the "+resource+" service is not configured"))
	writeProblem(w, http.StatusInternalServerError, "Internal server error", fmt.Sprintf("%s service is unavailable", resource))
}

// lockLiveOrg row-locks a live organization; sitesvc.ErrNotFound when it is missing or deleted.
func lockLiveOrg(ctx context.Context, tx pgx.Tx, orgID int64) error {
	var lockedID int64
	err := tx.QueryRow(ctx, `select id from orgs where id=$1 and deleted_at is null for update`, orgID).Scan(&lockedID)
	if errors.Is(err, pgx.ErrNoRows) {
		return sitesvc.ErrNotFound
	}
	return err
}

// deleteOrgTx is the transaction body shared by the owner and instance admin
// deletion paths: it tombstones the organization and its live sites with the
// restorable grace period. Callers write their own audit row. scheduled is
// false for demo-only or empty organizations, which the lifecycle sweep
// erases at once. It returns sitesvc.ErrNotFound for a missing or deleted org.
func deleteOrgTx(ctx context.Context, tx pgx.Tx, orgID int64, now time.Time, deletedByKind string, deletedByUserID int64) (deletedSites []int32, scheduled bool, err error) {
	if err := lockLiveOrg(ctx, tx, orgID); err != nil {
		return nil, false, err
	}
	if err := tx.QueryRow(ctx, `select exists(select 1 from sites where org_id=$1 and not is_demo and erased_at is null)`, orgID).Scan(&scheduled); err != nil {
		return nil, false, err
	}
	rows, err := tx.Query(ctx, `
		update sites
		set deleted_at=$3,deleted_with_org=$2,deletion_notified_at=null,deletion_reminded_at=null
		where org_id=$1 and deleted_at is null
		returning id`, orgID, scheduled, now)
	if err != nil {
		return nil, false, err
	}
	deletedSites, err = pgx.CollectRows(rows, pgx.RowTo[int32])
	if err != nil {
		return nil, false, err
	}
	org, err := tx.Exec(ctx, `
		update orgs
		set deleted_at=$2,deleted_by_kind=$3,deleted_by_user_id=$4
		where id=$1 and deleted_at is null`, orgID, now, deletedByKind, deletedByUserID)
	if err != nil {
		return nil, false, err
	}
	if org.RowsAffected() != 1 {
		return nil, false, sitesvc.ErrNotFound
	}
	return deletedSites, scheduled, nil
}

// AdminSetSiteRetention changes a site's retention class on behalf of an
// instance admin; it returns store.ErrNotFound for a missing or deleted site.
func (s Services) AdminSetSiteRetention(ctx context.Context, actorUserID int64, siteID int32, days int, confirmed sitesvc.Confirmation, recentSignIn bool) error {
	if s.Sites == nil {
		return errors.New("site service is unavailable")
	}
	_, err := s.Sites.AdminSetRetention(ctx, actorUserID, siteID, days, confirmed, recentSignIn)
	return err
}

// AdminDeleteOrg deletes an organization on behalf of an instance admin with
// the same restorable grace period as an owner deletion. It returns
// store.ErrNotFound for a missing or already deleted organization.
func (s Services) AdminDeleteOrg(ctx context.Context, actorUserID int64, orgID int64) error {
	if s.Store == nil {
		return errors.New("organization service is unavailable")
	}
	err := s.Store.Tx(ctx, func(tx pgx.Tx) error {
		if allowed, err := store.InstanceAdminActive(ctx, tx, actorUserID); err != nil {
			return err
		} else if !allowed {
			return sitesvc.ErrForbidden
		}
		deleted, scheduled, err := deleteOrgTx(ctx, tx, orgID, time.Now(), "instance_admin", actorUserID)
		if errors.Is(err, sitesvc.ErrNotFound) {
			return store.ErrNotFound
		}
		if err != nil {
			return err
		}
		return store.WriteInstanceAudit(ctx, tx, store.InstanceAuditEntry{
			ActorUserID: actorUserID, Action: "instance.organization.deleted", TargetType: "organization", TargetID: orgID,
			Metadata: map[string]any{"scheduled": scheduled, "sites_tombstoned": len(deleted)},
		})
	})
	if err != nil {
		return err
	}
	if s.Sites != nil {
		if err := s.Sites.Invalidate(); err != nil {
			return fmt.Errorf("refresh site registry: %w", err)
		}
	}
	return nil
}
