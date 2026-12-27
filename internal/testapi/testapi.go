// Package testapi builds a production-shaped HTTP API backed by an isolated
// PostgreSQL database. It is shared by black-box endpoint matrix tests.
package testapi

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/api"
	"supermetry/internal/appissues"
	"supermetry/internal/appquery"
	"supermetry/internal/config"
	"supermetry/internal/db"
	"supermetry/internal/dict"
	"supermetry/internal/heatmap"
	"supermetry/internal/imports"
	"supermetry/internal/ingest"
	"supermetry/internal/integrations/stripe"
	"supermetry/internal/minutes"
	"supermetry/internal/obslogs"
	platformauth "supermetry/internal/platform/auth"
	"supermetry/internal/platform/authn"
	"supermetry/internal/platform/authz"
	platformcrypto "supermetry/internal/platform/crypto"
	platformgoals "supermetry/internal/platform/goals"
	platformhttp "supermetry/internal/platform/http"
	"supermetry/internal/platform/keys"
	"supermetry/internal/platform/mail"
	"supermetry/internal/platform/orgs"
	"supermetry/internal/platform/shares"
	"supermetry/internal/platform/sitesvc"
	"supermetry/internal/platform/store"
	"supermetry/internal/privacy"
	analyticsquery "supermetry/internal/query"
	"supermetry/internal/querylimit"
	"supermetry/internal/replay"
	"supermetry/internal/routehits"
	"supermetry/internal/salts"
	"supermetry/internal/session"
	"supermetry/internal/siteexport"
	coresites "supermetry/internal/sites"
	"supermetry/internal/testpg"
)

var sequence atomic.Uint64

type disabledMail struct{}

func (disabledMail) Send(context.Context, mail.Message) error { return nil }
func (disabledMail) Enabled() bool                            { return false }

type clockFunc func() time.Time

func (f clockFunc) Now() time.Time { return f() }

// User identifies a seeded platform user.
type User struct{ ID int64 }

// Org identifies a seeded organization and its owner.
type Org struct {
	ID    int64
	Owner User
}

// Site identifies a seeded site.
type Site struct {
	ID       int32
	PublicID string
	OrgID    int64
}

func (s Site) String() string { return strconv.FormatInt(int64(s.ID), 10) }

// Env owns one isolated database and a real application router.
type Env struct {
	Pool    *pgxpool.Pool
	Handler http.Handler
	Now     time.Time
	// PrivateAuth is the session authenticator behind Handler, for tests that
	// mount another router on the same database.
	PrivateAuth api.Authenticator
	data        *store.Store
	registry    *sitesvc.Registry
	sites       *sitesvc.Sites
	keys        *keys.Keys
	auth        *platformauth.Auth
	orgs        *orgs.Orgs
	definitions *platformgoals.Goals
	dictionary  *dict.Dict
	blobs       replay.BlobStore
	engine      *analyticsquery.Engine
}

// New constructs a Redis-free environment with production services.
func New(t testing.TB) *Env {
	return newEnv(t, 2, 30, nil)
}

// NewWithTracer is New for tests that look at the SQL of a request. There is no limit of requests.
func NewWithTracer(t testing.TB, tracer pgx.QueryTracer) *Env {
	return newEnv(t, 0, 30, tracer)
}

// NewWithRateLimit constructs an environment with a deterministic keyed
// limiter configuration for rate-limit contract tests.
func NewWithRateLimit(t testing.TB, rate float64, burst int) *Env {
	return newEnv(t, rate, burst, nil)
}

func newEnv(t testing.TB, rate float64, burst int, tracer pgx.QueryTracer) *Env {
	t.Helper()
	pool, _ := testpg.New(t)
	ctx := context.Background()
	if err := db.Migrate(ctx, pool); err != nil {
		t.Fatalf("migrate test database: %v", err)
	}
	if tracer != nil {
		config := pool.Config()
		config.ConnConfig.Tracer = tracer
		traced, err := pgxpool.NewWithConfig(ctx, config)
		if err != nil {
			t.Fatalf("open traced pool: %v", err)
		}
		t.Cleanup(traced.Close)
		pool = traced
	}
	now := time.Date(2026, 10, 12, 12, 0, 0, 0, time.UTC)
	if err := db.EnsurePartitions(ctx, pool, now.AddDate(0, 0, -40), now.AddDate(0, 1, 0)); err != nil {
		t.Fatalf("ensure test partitions: %v", err)
	}
	data := &store.Store{Pool: pool}
	registry := sitesvc.NewRegistry(data, 0)
	keyService := keys.New(data)
	definitions := platformgoals.New(data, 0)
	orgService := orgs.New(data, registry)
	siteService := sitesvc.New(data, registry, privacy.Identified)
	siteService.SetClock(func() time.Time { return now })
	box, err := platformcrypto.NewSecretBox([]byte("0123456789abcdef0123456789abcdef"), "supermetry/totp/v1")
	if err != nil {
		t.Fatalf("create secret box: %v", err)
	}
	authService := platformauth.New(data, disabledMail{}, box, "https://supermetry.example", platformauth.WithClock(clockFunc(func() time.Time { return now })))
	shareService := shares.New(data)
	analyticsAuthenticator := authn.New(authService, keyService, shareService, orgService)
	platformAuthenticator := platformhttp.NewAuthenticator(authService, keyService, shareService, orgService)
	dictionary := dict.New(pool)
	engine := analyticsquery.NewEngine(pool, dictionary, registry, definitions)
	engine.SetTrackingMode(privacy.Identified)
	engine.SetClock(func() time.Time { return now })
	live := session.NewMemory(4, clockFunc(func() time.Time { return now }))
	stripeSecrets, err := platformcrypto.NewSecretBox([]byte("0123456789abcdef0123456789abcdef"), "supermetry/stripe/v1")
	if err != nil {
		t.Fatalf("create Stripe secret box: %v", err)
	}
	stripeTokenBox, err := platformcrypto.NewSecretBox([]byte("0123456789abcdef0123456789abcdef"), "supermetry/stripe-attribution/v1")
	if err != nil {
		t.Fatalf("create Stripe token box: %v", err)
	}
	stripeTokens := stripe.NewTokens(stripeTokenBox)
	stripeService := stripe.New(stripe.Deps{
		Store: data, Secrets: stripeSecrets, Tokens: stripeTokens, Sites: registry, Dictionary: dictionary,
		Sink: unavailableSink{}, Mode: privacy.Identified, BaseURL: "https://supermetry.example", Now: func() time.Time { return now },
	})
	places := querylimit.NewPlaces(pool.Config().MaxConns)
	engine.SetLimiter(places.Website(0))
	reads := places.App(0)
	exporter := siteexport.New(pool)
	exporter.SetTrackingMode(privacy.Identified)
	overview := sitesvc.NewOverview(data, live)
	overview.SetReader(engine)
	// Each look is later than the short cache of the overview lasts.
	var looks atomic.Int64
	overview.SetClock(func() time.Time { return now.Add(time.Duration(looks.Add(1)) * 6 * time.Second) })
	blobs, err := replay.NewDiskStore(t.TempDir())
	if err != nil {
		t.Fatalf("open replay store: %v", err)
	}
	platform := platformhttp.New(platformhttp.Deps{
		AppReads: reads, WebReads: engine,
		Now: func() time.Time { return now }, TrackingMode: privacy.Identified,
		BaseURL: "https://supermetry.example", TrackerPath: "/js/script.js",
		Authenticator: platformAuthenticator, Sites: registry, Store: data, Auth: authService,
		Orgs: orgService, Keys: keyService, Definitions: definitions,
		Mutations: platformhttp.Services{Sites: siteService, Keys: keyService, Store: data},
		Stripe:    stripeService,
		Shares:    shareService, Query: engine, Exporter: exporter, Overview: overview, ReplayStore: blobs, Imports: imports.NewStore(pool, engine.InvalidateSite),
	})
	router := api.NewRouter(api.Deps{
		Config: config.Config{EventPath: "/api/public/v1/events", TrackerPath: "/js/script.js", Tracking: config.TrackingMode{Mode: privacy.Identified}},
		Query:  engine, SessionExplore: engine, Revenue: engine, Cohorts: engine, Heatmaps: heatmap.New(engine, registry), AppQuery: appquery.New(pool, func() time.Time { return now }).WithLimit(reads), AppIssues: appissues.New(pool, func() time.Time { return now }).WithLimit(reads), AppLogs: &obslogs.Reader{Pool: pool, Now: func() time.Time { return now }, Limit: reads},
		PublicAuth: analyticsAuthenticator, PrivateAuth: analyticsAuthenticator, Sites: registry,
		Platform: platform, Sessions: live, MinuteSource: minutes.NewStore(pool), Dictionary: dictionary,
		Now: func() time.Time { return now }, RateLimitNow: func() time.Time { return now },
		RateLimiter:   ingest.NewTokenBuckets(rate, burst),
		Ingest:        http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusAccepted) }),
		StripeWebhook: &stripe.WebhookHandler{Service: stripeService},
		StripeAttribution: &stripe.AttributionHandler{
			Sites: registry, Salts: salts.New(pool, clockFunc(func() time.Time { return now })), Sessions: live, Tokens: stripeTokens,
			Mode: privacy.Identified, Now: func() time.Time { return now },
		},
	})
	env := &Env{Pool: pool, Handler: router, Now: now, PrivateAuth: analyticsAuthenticator, data: data, registry: registry, sites: siteService, keys: keyService, auth: authService, orgs: orgService, definitions: definitions, dictionary: dictionary, blobs: blobs, engine: engine}
	t.Cleanup(func() {
		shutdownCtx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		if err := authService.Shutdown(shutdownCtx); err != nil {
			t.Errorf("shutdown auth service: %v", err)
		}
		definitions.Close()
		keyService.Close()
		registry.Close()
	})
	return env
}

// unavailableSink refuses writer capacity; the matrix never delivers signed
// Stripe events.
type unavailableSink struct{}

func (unavailableSink) Reserve() (stripe.Slot, bool) { return nil, false }

// ReloadDictionary reloads the query engine's dictionary cache after a test
// inserted dictionary rows (screen and event names) directly.
func (e *Env) ReloadDictionary(t testing.TB) {
	t.Helper()
	if err := e.dictionary.Load(context.Background()); err != nil {
		t.Fatalf("reload dictionary: %v", err)
	}
}

// Org creates an owner and organization.
func (e *Env) Org(t testing.TB) Org {
	t.Helper()
	n := sequence.Add(1)
	ctx := context.Background()
	var userID, orgID int64
	email := fmt.Sprintf("api-matrix-%d@example.test", n)
	if err := e.Pool.QueryRow(ctx, `insert into users(email,name,password_hash) values ($1,'API Matrix','hash') returning id`, email).Scan(&userID); err != nil {
		t.Fatalf("seed user: %v", err)
	}
	if err := e.data.Tx(ctx, func(tx pgx.Tx) error {
		var err error
		orgID, err = store.CreateOrg(ctx, tx, fmt.Sprintf("API Matrix %d", n), userID)
		return err
	}); err != nil {
		t.Fatalf("seed organization: %v", err)
	}
	return Org{ID: orgID, Owner: User{ID: userID}}
}

// Site creates an active UTC site for org.
func (e *Env) Site(t testing.TB, org Org) Site {
	return e.SiteInTimezone(t, org, "UTC")
}

// AppSite creates an active UTC app-kind site for org.
func (e *Env) AppSite(t testing.TB, org Org) Site {
	t.Helper()
	n := sequence.Add(1)
	created, err := e.sites.Create(context.Background(), authz.Principal{UserID: org.Owner.ID, OrgID: org.ID, Role: authz.RoleOwner}, sitesvc.CreateInput{
		Name: fmt.Sprintf("App %d", n), Kind: coresites.KindApp, Timezone: "UTC", RetentionDays: 90,
	})
	if err != nil {
		t.Fatalf("seed app site: %v", err)
	}
	return Site{ID: created.ID, PublicID: created.PublicID, OrgID: org.ID}
}

// SiteInTimezone creates an active site in an IANA time zone.
func (e *Env) SiteInTimezone(t testing.TB, org Org, timezone string) Site {
	t.Helper()
	n := sequence.Add(1)
	created, err := e.sites.Create(context.Background(), authz.Principal{UserID: org.Owner.ID, OrgID: org.ID, Role: authz.RoleOwner}, sitesvc.CreateInput{
		Name: fmt.Sprintf("Site %d", n), Hosts: []string{fmt.Sprintf("site-%d.example.test", n)}, Timezone: timezone, RetentionDays: 30, RevenueCurrency: "USD",
	})
	if err != nil {
		t.Fatalf("seed site: %v", err)
	}
	return Site{ID: created.ID, PublicID: created.PublicID, OrgID: org.ID}
}

// APIKeyForSites creates an organization key restricted to the given sites.
func (e *Env) APIKeyForSites(t testing.TB, org Org, siteIDs []int32, scopes ...string) string {
	t.Helper()
	plain, _, err := e.keys.Create(context.Background(), authz.Principal{UserID: org.Owner.ID, OrgID: org.ID, Role: authz.RoleOwner}, "API matrix restricted", scopes, siteIDs, nil)
	if err != nil {
		t.Fatalf("seed restricted API key: %v", err)
	}
	return plain
}

// APIKey creates an unrestricted organization key with scopes.
func (e *Env) APIKey(t testing.TB, org Org, scopes ...string) string {
	t.Helper()
	plain, _, err := e.keys.Create(context.Background(), authz.Principal{UserID: org.Owner.ID, OrgID: org.ID, Role: authz.RoleOwner}, "API matrix", scopes, nil, nil)
	if err != nil {
		t.Fatalf("seed API key: %v", err)
	}
	return plain
}

// Session creates an authenticated browser session.
func (e *Env) Session(t testing.TB, user User) *http.Cookie {
	t.Helper()
	token := fmt.Sprintf("api-matrix-session-%d-%d", user.ID, sequence.Add(1))
	if err := store.CreateSession(context.Background(), e.Pool, store.UserSession{
		IDHash: platformcrypto.HashToken(token), UserID: user.ID,
		CreatedAt: e.Now, ExpiresAt: e.Now.Add(time.Hour), DeviceLabel: "API matrix",
	}); err != nil {
		t.Fatalf("seed session: %v", err)
	}
	return &http.Cookie{Name: platformauth.CookieName, Value: token}
}

// Sites returns the site registry behind Handler.
func (e *Env) Sites() coresites.Registry { return e.registry }

// RefreshSites publishes database changes made directly by a test fixture.
func (e *Env) RefreshSites(t testing.TB) {
	t.Helper()
	if err := e.registry.Invalidate(); err != nil {
		t.Fatalf("refresh site registry: %v", err)
	}
}

// Req describes one request to the in-process server.
type Req struct {
	Name       string
	Method     string
	Path       string
	Body       any
	APIKey     string
	Cookie     *http.Cookie
	Headers    http.Header
	Values     map[string]string
	RemoteAddr string
}

// Resp captures the observable HTTP contract.
type Resp struct {
	Status  int
	Headers http.Header
	Body    []byte
	Problem *api.Problem
	JSON    any
}

// Do expands placeholders, executes req, and decodes JSON/problem responses.
func (e *Env) Do(t testing.TB, req Req) Resp {
	t.Helper()
	path := expand(req.Path, req.Values)
	var body io.Reader
	switch value := req.Body.(type) {
	case nil:
	case string:
		body = strings.NewReader(value)
	case []byte:
		body = bytes.NewReader(value)
	default:
		encoded, err := json.Marshal(value)
		if err != nil {
			t.Fatalf("encode request body: %v", err)
		}
		body = bytes.NewReader(encoded)
	}
	request := httptest.NewRequest(req.Method, path, body)
	if req.RemoteAddr != "" {
		request.RemoteAddr = req.RemoteAddr
	}
	request = routehits.WithTestName(request, req.Name)
	if req.Body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	if req.APIKey != "" {
		request.Header.Set("Authorization", "Bearer "+req.APIKey)
	}
	if req.Cookie != nil {
		request.AddCookie(req.Cookie)
	}
	for name, values := range req.Headers {
		request.Header[name] = append([]string(nil), values...)
	}
	recorder := httptest.NewRecorder()
	e.Handler.ServeHTTP(recorder, request)
	result := recorder.Result()
	defer result.Body.Close()
	responseBody, err := io.ReadAll(result.Body)
	if err != nil {
		t.Fatalf("read response: %v", err)
	}
	response := Resp{Status: result.StatusCode, Headers: result.Header.Clone(), Body: responseBody}
	contentType := result.Header.Get("Content-Type")
	if strings.HasPrefix(contentType, "application/problem+json") {
		var problem api.Problem
		if err := json.Unmarshal(responseBody, &problem); err != nil {
			t.Fatalf("decode problem response: %v; body=%s", err, responseBody)
		}
		response.Problem = &problem
	} else if strings.HasPrefix(contentType, "application/json") && len(responseBody) != 0 {
		if err := json.Unmarshal(responseBody, &response.JSON); err != nil {
			t.Fatalf("decode JSON response: %v; body=%s", err, responseBody)
		}
	}
	return response
}

func expand(path string, values map[string]string) string {
	for key, value := range values {
		path = strings.ReplaceAll(path, "{"+key+"}", value)
	}
	return path
}

// AuthKind selects credentials for a table case.
type AuthKind int

const (
	AuthNone AuthKind = iota
	AuthAPIKey
	AuthSession
)

// Case is the common endpoint-matrix row.
type Case struct {
	Name        string
	Method      string
	Path        string
	Auth        AuthKind
	Body        any
	Want        int
	WantProblem string
	APIKey      string
	Cookie      *http.Cookie
	Values      map[string]string
}

// RunCases executes table rows and validates status, media type, and problems.
func (e *Env) RunCases(t *testing.T, cases []Case) {
	t.Helper()
	for _, test := range cases {
		t.Run(test.Name, func(t *testing.T) {
			request := Req{Name: t.Name(), Method: test.Method, Path: test.Path, Body: test.Body, Values: test.Values}
			switch test.Auth {
			case AuthAPIKey:
				request.APIKey = test.APIKey
			case AuthSession:
				request.Cookie = test.Cookie
			}
			response := e.Do(t, request)
			if response.Status != test.Want {
				t.Fatalf("status=%d body=%s, want %d", response.Status, response.Body, test.Want)
			}
			if test.Want >= 400 {
				if response.Problem == nil {
					t.Fatalf("content-type=%q body=%s, want problem+json", response.Headers.Get("Content-Type"), response.Body)
				}
				if test.WantProblem != "" && !strings.HasSuffix(response.Problem.Type, test.WantProblem) {
					t.Fatalf("problem type=%q, want suffix %q", response.Problem.Type, test.WantProblem)
				}
			} else if response.Status != http.StatusNoContent && response.Headers.Get("Content-Type") == "" {
				t.Fatal("successful response has no Content-Type")
			}
		})
	}
}
