package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"supermetry/web"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	openapi_types "github.com/oapi-codegen/runtime/types"

	"supermetry/internal/alerts"
	"supermetry/internal/api"
	"supermetry/internal/appdebug"
	"supermetry/internal/appingest"
	"supermetry/internal/appissues"
	"supermetry/internal/appmonitors"
	"supermetry/internal/appproduct"
	"supermetry/internal/appquery"
	"supermetry/internal/approllup"
	"supermetry/internal/appsessions"
	"supermetry/internal/breakpad"
	"supermetry/internal/clientip"
	"supermetry/internal/closer"
	"supermetry/internal/config"
	"supermetry/internal/datapurge"
	"supermetry/internal/db"
	"supermetry/internal/debugfile"
	"supermetry/internal/demo"
	"supermetry/internal/dict"
	"supermetry/internal/dropstats"
	"supermetry/internal/exportschedule"
	"supermetry/internal/geoupdate"
	"supermetry/internal/ghstars"
	"supermetry/internal/ghtrending"
	"supermetry/internal/health"
	"supermetry/internal/heatmap"
	"supermetry/internal/imports"
	"supermetry/internal/ingest"
	"supermetry/internal/integrations"
	"supermetry/internal/integrations/stripe"
	"supermetry/internal/links"
	"supermetry/internal/minutes"
	"supermetry/internal/obslogs"
	"supermetry/internal/obsmetrics"
	"supermetry/internal/obsquota"
	"supermetry/internal/opencounters"
	"supermetry/internal/orgbundle"
	"supermetry/internal/otlpingest"
	"supermetry/internal/pixels"
	"supermetry/internal/platform/admin"
	"supermetry/internal/platform/audit"
	platformauth "supermetry/internal/platform/auth"
	"supermetry/internal/platform/authn"
	"supermetry/internal/platform/authz"
	platformcrypto "supermetry/internal/platform/crypto"
	"supermetry/internal/platform/goals"
	platformhttp "supermetry/internal/platform/http"
	"supermetry/internal/platform/invites"
	"supermetry/internal/platform/keys"
	"supermetry/internal/platform/lifecycle"
	"supermetry/internal/platform/mail"
	"supermetry/internal/platform/orgs"
	"supermetry/internal/platform/reports"
	"supermetry/internal/platform/shares"
	"supermetry/internal/platform/sitesvc"
	"supermetry/internal/platform/store"
	"supermetry/internal/platform/users"
	"supermetry/internal/privacy"
	"supermetry/internal/profileerasure"
	"supermetry/internal/profiletombstone"
	"supermetry/internal/query"
	"supermetry/internal/querylimit"
	"supermetry/internal/realtime"
	"supermetry/internal/rehydrate"
	"supermetry/internal/replay"
	"supermetry/internal/retention"
	"supermetry/internal/salts"
	"supermetry/internal/scheduler"
	"supermetry/internal/sentryapi"
	"supermetry/internal/sentryingest"
	"supermetry/internal/session"
	"supermetry/internal/siteexport"
	"supermetry/internal/sites"
	"supermetry/internal/spanrollup"
	"supermetry/internal/spans"
	"supermetry/internal/storageusage"
	"supermetry/internal/symcache"
	"supermetry/internal/symsource"
	"supermetry/internal/updatecheck"
	"supermetry/internal/writer"
)

const (
	httpShutdownTimeout = 10 * time.Second
	partitionLookahead  = 7 * 24 * time.Hour
	lateEventDays       = 30 // the highest max_report_age_days of an app project
)

type clock interface {
	Now() time.Time
}

type wallClock struct{}

func (wallClock) Now() time.Time { return time.Now() }

type serveOptions struct {
	clock     clock
	geoUpdate geoUpdateFunc
	listen    func(network, address string) (net.Listener, error)
	// How often the recordings' index entries and the counts of dropped events are stored.
	replayIndexEvery, dropStatsEvery time.Duration
	diskLow                          func(directory string) bool
}

type serveOption func(*serveOptions)

// withClock replaces the wall clock for same-package integration tests.
// Production callers never pass it.
func withClock(value clock) serveOption {
	return func(options *serveOptions) {
		if value != nil {
			options.clock = value
		}
	}
}

func withGeoUpdate(value geoUpdateFunc) serveOption {
	return func(options *serveOptions) {
		if value != nil {
			options.geoUpdate = value
		}
	}
}

// withFlushEvery makes the test of a database outage shorter.
func withFlushEvery(every time.Duration) serveOption {
	return func(options *serveOptions) {
		options.replayIndexEvery, options.dropStatsEvery = every, every
	}
}

// withFreeDisk lets a test record visits however full the disk is.
func withFreeDisk() serveOption {
	return func(options *serveOptions) { options.diskLow = func(string) bool { return false } }
}

func withListen(value func(network, address string) (net.Listener, error)) serveOption {
	return func(options *serveOptions) {
		if value != nil {
			options.listen = value
		}
	}
}

func serve(ctx context.Context, cfg config.Config, options ...serveOption) error {
	if err := cfg.Tracking.Validate(); err != nil {
		return err
	}
	logTrackingMode(slog.Default(), cfg.Tracking)
	warnLocalURLPortMismatch(slog.Default(), cfg.BaseURL, cfg.Listen)
	warnPublicSignup(ctx, slog.Default(), cfg.Signup)
	settings := serveOptions{clock: wallClock{}, geoUpdate: geoupdate.Update, listen: net.Listen, diskLow: replay.DiskLow}
	for _, option := range options {
		option(&settings)
	}
	geo, err := prepareGeoIP(ctx, cfg, settings.geoUpdate)
	if err != nil {
		return err
	}
	defer geo.Close()

	pool, err := db.OpenForServer(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer pool.Close()
	if err := db.Migrate(ctx, pool); err != nil {
		return err
	}
	var usersExist bool
	if err := pool.QueryRow(ctx, `select exists(select 1 from users where not is_system)`).Scan(&usersExist); err != nil {
		return fmt.Errorf("check platform users: %w", err)
	}
	logAdminSetup(slog.Default(), cfg.BaseURL, usersExist)
	platformStore := &store.Store{Pool: pool}
	// One replay blob store serves ingest, dashboard reads, retention and erasure.
	var replayStore replay.BlobStore
	replayStorageRaw, err := store.InstanceReplayStorage(ctx, platformStore)
	if err != nil {
		return err
	}
	replayStored, err := replay.OpenStoredStorage(cfg.SecretKey, replayStorageRaw)
	if err != nil {
		return err
	}
	replayStorage := replay.ResolveStorage(cfg.Replay, cfg.DataDir, replayStored)
	replayStore, err = openReplayStore(replayStorage, filepath.Join(cfg.DataDir, "replay-spill"))
	if err != nil {
		return fmt.Errorf("initialize replay %s storage: %w", replayStorage.Backend.V, err)
	}
	replayIndex := replay.NewIndexWriter(pool, cmp.Or(settings.replayIndexEvery, 5*time.Second), func() { health.ReplayDropped.Add(1) })
	var replayDiskLow atomic.Bool
	var refreshReplayDiskGuard func()
	if replayStorage.Backend.V == "disk" {
		refreshReplayDiskGuard = func() {
			low := settings.diskLow(replayStorage.Dir.V)
			replayDiskLow.Store(low)
			if low {
				health.ReplayDiskLow.Store(1)
			} else {
				health.ReplayDiskLow.Store(0)
			}
		}
		refreshReplayDiskGuard()
	} else {
		health.ReplayDiskLow.Store(0)
	}
	if created, err := sites.EnsureAppHashSecrets(ctx, pool); err != nil {
		return fmt.Errorf("ensure app hash secrets: %w", err)
	} else if created > 0 {
		slog.Info("created app hash secrets", "sites", created)
	}
	databaseRegistry := sitesvc.NewRegistry(platformStore, 30*time.Second)
	defer databaseRegistry.Close()
	var registry sites.Registry = databaseRegistry
	refreshRegistry := databaseRegistry.Invalidate
	var compatibility *compatibilityMode
	if !usersExist && cfg.SitesFile != "" {
		fileRegistry, err := newReloadableRegistry(cfg.SitesFile)
		if err != nil {
			return err
		}
		compatibility = newCompatibilityMode(pool, fileRegistry, databaseRegistry)
		registry = compatibility
		refreshRegistry = compatibility.Refresh
		slog.Warn("using SUPERMETRY_SITES_FILE benchmark compatibility because no platform user exists")
	}
	dictionary := dict.New(pool)
	if err := dictionary.Load(ctx); err != nil {
		return fmt.Errorf("load dictionary: %w", err)
	}
	saltStore := salts.New(pool, settings.clock)
	if err := saltStore.Refresh(ctx); err != nil {
		return fmt.Errorf("load salts: %w", err)
	}
	now := settings.clock.Now()
	if err := ensureStartupPartitions(ctx, pool, now); err != nil {
		return fmt.Errorf("ensure startup partitions: %w", err)
	}
	enricher := geo.enricher
	if spamFile := cfg.ReferrerSpamFile; spamFile != "" {
		if err := enricher.MergeReferrerSpamFile(spamFile); err != nil {
			return fmt.Errorf("load operator referrer spam file: %w", err)
		}
	}

	closed, err := loadClosedDays(ctx, pool)
	if err != nil {
		return err
	}
	sessions := session.NewMemory(max(runtime.GOMAXPROCS(0), 16), settings.clock)
	if _, err := rehydrate.Run(ctx, pool, sessions, now); err != nil {
		return fmt.Errorf("rehydrate sessions: %w", err)
	}
	w := writer.New(pool, sessions, raiseQueueSize(slog.Default(), cfg.QueueSize), cfg.FlushEvery, cfg.SessionFlush)
	w.SetClock(settings.clock)
	profileTombstones := profiletombstone.NewWithPollInterval(pool, settings.clock, cfg.TombstonePoll)
	profileTombstones.SetSessions(sessions)
	if err := profileTombstones.Load(ctx); err != nil {
		return fmt.Errorf("load profile tombstones: %w", err)
	}
	w.SetProfileTombstones(profileTombstones)
	w.SetTrackingPolicy(cfg.Tracking.Mode, registry)
	w.SetPathPolicy(cfg.TrackingPaths, dictionary)
	engine := query.NewEngine(pool, dictionary, registry)
	engine.SetQueryTimeout(cfg.QueryTimeout)
	engine.SetCache(query.NewCache(0))
	readPlaces := querylimit.NewPlaces(pool.Config().MaxConns)
	engine.SetLimiter(readPlaces.Website(cfg.QueryTimeout).Within(cfg.HTTPWriteTimeout))
	appReads := readPlaces.App(cfg.QueryTimeout).Within(cfg.HTTPWriteTimeout)
	engine.SetTrackingMode(cfg.Tracking.Mode)
	engine.SetPathPolicy(cfg.TrackingPaths)
	profileErasures := profileerasure.New(pool)
	appErasures := profileerasure.NewAppStore(pool)
	appErasureWorker := profileerasure.NewAppWorker(pool, appErasures)
	profileErasureWorker := profileerasure.NewWorker(pool, profileErasures, replayStore, settings.clock, engine.InvalidateSite)
	rollupBackfill := closer.NewRollupBackfill(pool, query.CurrentRollupLayout(), pauseRollupBackfill, engine.InvalidateSite)
	heatmaps := heatmap.New(engine, registry)
	smtpBox, err := platformcrypto.NewSecretBox(cfg.SecretKey, mail.SMTPSecretInfo)
	if err != nil {
		return fmt.Errorf("initialize SMTP encryption: %w", err)
	}
	// Environment settings win; otherwise the admin screen's settings apply, without a restart.
	sender := mail.NewManager(cfg.SMTP, store.SMTPSettings{Data: platformStore}, smtpBox).WithBaseURL(cfg.BaseURL)
	deletionNotices := lifecycle.NewNotices(pool, sender, cfg.BaseURL, settings.clock.Now)
	secretBox, err := platformcrypto.NewSecretBox(cfg.SecretKey, "supermetry/totp/v1")
	if err != nil {
		return fmt.Errorf("initialize TOTP encryption: %w", err)
	}
	accounts := users.New(platformStore)
	adminService := admin.New(platformStore)
	adminServiceUserID, err := adminKeyServiceUser(ctx, pool, cfg.AdminAPIKey)
	if err != nil {
		return err
	}
	authOptions := []platformauth.Option{platformauth.WithAuditSecret(cfg.SecretKey), platformauth.WithPolicySource(adminService)}
	if cfg.E2ELoginLimit > 0 {
		slog.Warn("SUPERMETRY_E2E_LOGIN_LIMIT is enabled; login throttling is reduced")
		authOptions = append(authOptions, platformauth.WithLoginAttemptCapacity(cfg.E2ELoginLimit))
	}
	authService := platformauth.New(platformStore, sender, secretBox, cfg.BaseURL, authOptions...)
	adminService.SetResetStarter(authService.StartAccountSetup)
	adminService.SetPasswordResetStarter(authService.StartReset)
	orgService := orgs.New(platformStore, databaseRegistry)
	keyService := keys.New(platformStore)
	defer keyService.Close()
	// Last-use country comes from the local GeoIP database; the address is not kept.
	keyService.SetCountryResolver(func(r *http.Request) string {
		if ip, ok := clientip.ResolveAccessClient(r, cfg.TrustedProxies); ok && ip.IsGlobalUnicast() && !ip.IsPrivate() && !ip.IsLoopback() {
			return enricher.Country(ip)
		}
		return ""
	})
	shareService := shares.New(platformStore)
	inviteService := invites.New(platformStore, accounts, sender, cfg.BaseURL)
	definitionService := goals.New(platformStore, 30*time.Second)
	defer definitionService.Close()
	// goal_id filters resolve goal definitions from this in-memory snapshot.
	engine.SetGoalLookup(definitionService)
	reportService := reports.New(platformStore, engine, registry, sender)
	reportService.SetTrackingMode(cfg.Tracking.Mode)
	reportService.SetBaseURL(cfg.BaseURL)
	alertBox, err := platformcrypto.NewSecretBox(cfg.SecretKey, "supermetry/alerts/v1")
	if err != nil {
		return fmt.Errorf("initialize alert encryption: %w", err)
	}
	webhookClient := alerts.NewWebhookClient(alerts.WebhookOptions{AllowPrivate: cfg.AllowPrivateWebhooks})
	telegramClient := alerts.NewTelegramClient(alerts.TelegramOptions{})
	alertDispatcher := alerts.NewDispatcher(sender, webhookClient, telegramClient)
	alertDispatcher.SetPagerDuty("", cfg.BaseURL)
	alertService := alerts.New(platformStore, alertBox, alertDispatcher)
	alertMetrics := alerts.NewEngineSource(engine, definitionService)
	alertEvaluator := alerts.NewEvaluator(alertService, alertMetrics, registry, sessions, alertDispatcher, settings.clock.Now,
		func(alertID, channelID int64, kind alerts.ChannelKind, deliveryErr error) {
			health.AlertDeliveryFailures.Add(1)
			slog.Warn("alert delivery failed", "alert_id", alertID, "channel_id", channelID, "channel_kind", kind, "error", deliveryErr)
		})
	appAlertStore := alerts.NewAppStore(pool)
	alertEvaluator.WithApp(appAlertStore, appAlertStore)
	integrationBox, err := platformcrypto.NewSecretBox(cfg.SecretKey, "supermetry/integrations/v1")
	if err != nil {
		return fmt.Errorf("initialize integration encryption: %w", err)
	}
	integrationService := integrations.New(platformStore, integrationBox, cfg.BaseURL, integrations.NewGoogle(integrations.GoogleOptions{
		ClientID: cfg.SearchConsoleClientID, ClientSecret: cfg.SearchConsoleClientSecret,
	}))
	stripeSecrets, err := platformcrypto.NewSecretBox(cfg.SecretKey, "supermetry/stripe/v1")
	if err != nil {
		return fmt.Errorf("initialize Stripe encryption: %w", err)
	}
	stripeTokenBox, err := platformcrypto.NewSecretBox(cfg.SecretKey, "supermetry/stripe-attribution/v1")
	if err != nil {
		return fmt.Errorf("initialize Stripe attribution encryption: %w", err)
	}
	stripeTokens := stripe.NewTokens(stripeTokenBox)
	stripeService := stripe.New(stripe.Deps{
		Store: platformStore, Secrets: stripeSecrets, Tokens: stripeTokens, Sites: registry, Dictionary: dictionary,
		Sink: stripe.WriterSink{Writer: w}, Mode: cfg.Tracking.Mode, BaseURL: cfg.BaseURL, Now: settings.clock.Now,
	})
	demoService := demo.New(demo.Deps{
		Pool: pool, Registry: databaseRegistry, Dict: dictionary,
		Authz: func(_ context.Context, principal authz.Principal, orgID int64) error {
			if principal.OrgID != orgID || !authz.Can(principal, authz.ActionSiteCreate, 0) {
				return sitesvc.ErrForbidden
			}
			return nil
		},
		Audit: func(ctx context.Context, tx pgx.Tx, principal authz.Principal, _ int64, siteID int32) error {
			return audit.Write(ctx, tx, principal, "site.created", "site", int64(siteID), map[string]any{"demo": true})
		},
		Blobs: replayStore, Index: replayIndex, Alerts: alertService, Definitions: definitionService,
		Now: settings.clock.Now, Sessions: sessions, Activity: sessions, Writer: w,
	})
	importStore := imports.NewStore(pool, engine.InvalidateSite)
	if err := importStore.FailRunningAtStartup(ctx); err != nil {
		return fmt.Errorf("recover interrupted imports: %w", err)
	}
	importBox, err := platformcrypto.NewSecretBox(cfg.SecretKey, "supermetry/imports/v1")
	if err != nil {
		return fmt.Errorf("initialize import encryption: %w", err)
	}
	importPulls := imports.NewPullService(importStore, importBox, imports.PullOptions{
		GA4: imports.GA4Config{ClientID: cfg.GA4OAuthClientID, ClientSecret: cfg.GA4OAuthClientSecret, BaseURL: cfg.BaseURL},
	})
	importManager := imports.NewManager(importStore, 32)
	importManager.SetPullRunner(importPulls)
	// Pull imports resume from their stored cursor; file imports cannot, so
	// FailRunningAtStartup above left only pulls to requeue here.
	resumable, err := importPulls.Recover(ctx)
	if err != nil {
		return fmt.Errorf("recover interrupted pull imports: %w", err)
	}
	for _, id := range resumable {
		if err := importManager.Queue(imports.Job{ImportID: id, Pull: true}); err != nil {
			_ = importStore.SetFailed(ctx, id, errors.New("import interrupted by server restart"))
		}
	}
	exporter := siteexport.New(pool)
	exporter.SetTrackingMode(cfg.Tracking.Mode)
	exportBox, err := platformcrypto.NewSecretBox(cfg.SecretKey, "supermetry/export-schedules/v1")
	if err != nil {
		return fmt.Errorf("initialize export encryption: %w", err)
	}
	exportSchedules := exportschedule.New(pool, exportBox, exporter, exportschedule.Options{
		Mailer: sender, BaseURL: cfg.BaseURL, AllowPrivate: cfg.AllowPrivateExportEndpoints, Now: settings.clock.Now,
	})
	apiAuthenticator := authn.New(authService, keyService, shareService, orgService)
	serviceAuthenticator := platformhttp.NewAuthenticator(authService, keyService, shareService, orgService)
	siteService := sitesvc.New(platformStore, databaseRegistry, cfg.Tracking.Mode)
	siteService.SetClock(settings.clock.Now)
	siteService.SetSiteLimit(cfg.MaxSitesPerOrg)
	siteService.SetRequireDomain(cfg.Managed)
	siteService.SetRetentionPolicy(cfg.DefaultRetentionDays, cfg.RetentionForever)
	siteService.SetQueryInvalidator(engine.InvalidateSite)
	orgBundle := orgbundle.New(pool, siteService, inviteService, settings.clock.Now)
	orgBundle.Refresh = refreshRegistry
	overviewService := sitesvc.NewOverview(platformStore, sessions)
	overviewService.SetClock(settings.clock.Now)
	overviewService.SetReader(engine)
	linkRecorder := links.NewRecorder(pool, links.RecorderOptions{})
	linkRecorder.Views = links.NewSiteViews()
	if err := linkRecorder.Views.Reload(ctx, pool); err != nil {
		return fmt.Errorf("load pixel impressions: %w", err)
	}
	linkHandler := &links.Handler{
		Lookup: func(ctx context.Context, slug string) (links.Link, error) {
			return links.BySlug(ctx, pool, slug)
		},
		Recorder: linkRecorder, Sites: registry, Enricher: enricher,
		Limiter: ingest.NewTokenBuckets(10, 60), MissLimiter: ingest.NewTokenBuckets(1, 20),
		TrustedProxies: cfg.TrustedProxies, Now: settings.clock.Now,
		DetectProxy: pixels.DetectProxy, ProxyLimiter: pixels.NewProxyLimiter(),
	}
	pixelTotals := pixels.NewTotalCache()
	pixelRegistry := pixels.NewRegistry(
		func(ctx context.Context) ([]pixels.Pixel, error) { return pixels.All(ctx, pool) },
		func(ctx context.Context) (map[int64]int64, error) { return pixels.Totals(ctx, pool) },
		pixelTotals,
	)
	pixelRegistry.SeedDays = func(ctx context.Context, since string) (map[int64]map[string]int64, error) {
		return pixels.RecentDayViews(ctx, pool, since)
	}
	if err := pixelRegistry.Reload(ctx); err != nil {
		return fmt.Errorf("load pixels: %w", err)
	}
	pixelRecorder := pixels.NewRecorder(pixels.PoolWriter(pool), pixelTotals)
	pixelHandler := &pixels.Handler{
		Pixels: pixelRegistry, Recorder: pixelRecorder, Sites: registry, Enricher: enricher,
		IPLimiter: ingest.NewTokenBuckets(10, 60), ProxyLimiter: pixels.NewProxyLimiter(),
		Fallback: linkHandler.ServePixel, LegacyBadge: linkHandler.BadgeStats, ClientIP: linkHandler.ClientKey,
		Branded: cfg.BadgeBranding, Now: settings.clock.Now,
	}
	var counterRecorder *opencounters.Recorder
	var counterHandler *opencounters.Handler
	if cfg.OpenCounters {
		blocklist, err := opencounters.LoadBlocklist(cfg.OpenCounterBlocklist)
		if err != nil {
			return fmt.Errorf("load open counter blocklist: %w", err)
		}
		counterRecorder = opencounters.NewRecorder(opencounters.PoolStore(pool), 50, 500)
		counterHandler = &opencounters.Handler{
			Recorder: counterRecorder, Proxy: pixels.NewProxyLimiter(), Blocklist: blocklist,
			Branded: cfg.BadgeBranding, HomepageURL: cfg.HomepageURL, Now: settings.clock.Now,
			Stats: opencounters.PoolStats(pool),
		}
	}
	starBox, err := platformcrypto.NewSecretBox(cfg.SecretKey, "supermetry/github-stars/v1")
	if err != nil {
		return fmt.Errorf("github stars secret box: %w", err)
	}
	starService := ghstars.NewService(pool, starBox, cfg.BaseURL, settings.clock.Now)
	starService.RepoLimit = cfg.MaxGitHubReposPerOrg
	trendingService := ghtrending.NewService(pool, settings.clock.Now)
	updateController, updateMode := managedUpdater(version)
	platformHandler := platformhttp.New(platformhttp.Deps{
		GitHubStars:        starService,
		GitHubTrending:     trendingService,
		LinkCache:          linkHandler,
		TrackingPixelViews: linkRecorder.Views,
		Pixels:             pixelRegistry,
		Version:            version,
		UpdateChecker:      updatecheck.New(version),
		UpdateStarter:      updateController,
		UpdateMode:         updateMode,
		TrackingMode:       cfg.Tracking.Mode,
		MaxOrgsPerUser:     cfg.MaxOrgsPerUser,
		MaxSitesPerOrg:     cfg.MaxSitesPerOrg,
		BaseURL:            cfg.BaseURL, HomepageURL: cfg.HomepageURL, GeoIPSource: enricher.GeoIPSource, TrackerPath: cfg.TrackerPath,
		SupportURL:      cfg.SupportURL,
		Managed:         cfg.Managed,
		RetentionPolicy: siteService.RetentionPolicy,
		Snippet: func(publicID string, full bool) string {
			return sitesvc.Snippet(cfg.BaseURL, cfg.TrackerPath, cfg.EventPath, publicID, full)
		},
		SecureCookies:  strings.HasPrefix(strings.ToLower(cfg.BaseURL), "https://"),
		Signup:         cfg.Signup,
		TrustedProxies: cfg.TrustedProxies,
		SessionCountry: enricher.Country,
		Authenticator:  serviceAuthenticator,
		Sites:          registry,
		Mutations: platformhttp.Services{
			Sites: siteService,
			Keys:  keyService,
			Store: platformStore,
		},
		Store:              platformStore,
		Definitions:        definitionService,
		Auth:               authService,
		Orgs:               orgService,
		Keys:               keyService,
		Invites:            inviteService,
		Shares:             shareService,
		Reports:            reportService,
		Alerts:             alertService,
		Integrations:       integrationService,
		Stripe:             stripeService,
		Query:              engine,
		Imports:            importStore,
		ImportQueue:        importManager,
		ImportPulls:        importPulls,
		ProfileTombstones:  profileTombstones,
		ProfileErasures:    profileErasures,
		AppErasures:        appErasures,
		ReplayStore:        replayStore,
		Exporter:           exporter,
		ExportSchedules:    exportSchedules,
		OrgBundle:          orgBundle,
		ReplayEnv:          cfg.Replay,
		DataDir:            cfg.DataDir,
		SecretKey:          cfg.SecretKey,
		AdminAPIKey:        cfg.AdminAPIKey,
		AdminServiceUserID: adminServiceUserID,
		ReplayRefresh:      refreshRegistry,
		Demo:               demoService,
		Overview:           overviewService,
		Admin:              adminService,
		Mail:               sender,
		AppReads:           appReads,
		WebReads:           engine,
	})
	var publicAuthenticator api.Authenticator = apiAuthenticator
	if compatibility != nil {
		publicAuthenticator = &compatibilityAuthenticator{
			mode: compatibility, platform: apiAuthenticator, fallback: api.StaticKey(cfg.AdminAPIKey),
		}
		platformHandler = transitionFromCompatibility(platformHandler, compatibility)
	}
	ipRate, siteRate, globalRate := clampIngestRates(slog.Default(), cfg.IngestRateIP, cfg.IngestRateSite, cfg.IngestRateGlobal)
	intakeLimiter := ingest.NewIngestRateLimiter(ipRate, siteRate, globalRate)
	dropRecorder := dropstats.New(pool, dropstats.Options{FlushEvery: settings.dropStatsEvery})
	nativeCache := sentryapi.CacheBuilder{Version: symcache.Version, Build: symcache.BuildFunc(filepath.Join(cfg.DataDir, "symcache-tmp"))}
	sentryAPI := sentryapi.New(sentryapi.Deps{Pool: pool, Keys: keyService, Sites: registry, Blobs: replayStore, Now: settings.clock.Now, BaseURL: cfg.BaseURL, TempDir: filepath.Join(cfg.DataDir, "sentry-upload-tmp"),
		IPPerMin: cfg.SentryAPIIPPerMin, TokenPerMin: cfg.SentryAPITokenPerMin, TrustedProxies: cfg.TrustedProxies, OrgCapBytes: cfg.SentryOrgCapBytes, DIFMaxBytes: int64(cfg.DIFMaxMB) << 20,
		Builders: map[string]sentryapi.CacheBuilder{"proguard": {Version: 1, Build: sentryingest.BuildProguardCache}, "breakpad": {Version: 1, Build: breakpad.BuildFunc(filepath.Join(cfg.DataDir, "symcache-tmp"))}, "elf": nativeCache, "macho": nativeCache}})
	sentryAPI.Start(ctx)
	defer sentryAPI.Close()
	// Electron's public symbol server: fetched on a symbolication miss by the
	// native crash path, never on the ingest path. nil when no blob store.
	var electronSymbols *symsource.Electron
	if replayStore != nil {
		electronSymbols = symsource.NewElectron(pool, replayStore, symsource.NewHTTPClient(), symsource.ElectronConfig{
			Enabled: cfg.ElectronSymbols,
			SiteEnabled: func(siteID int32) bool {
				site, ok := registry.Site(siteID)
				return ok && (site.App == nil || site.App.ElectronSymbols == nil || *site.App.ElectronSymbols)
			},
			TmpDir: filepath.Join(cfg.DataDir, "symcache-tmp"),
		})
		defer electronSymbols.Close()
	}
	// A typed nil pointer in an interface is not nil, so only a built fetcher is passed on.
	var remoteSymbols sentryingest.RemoteSymbols
	if electronSymbols != nil {
		remoteSymbols = electronSymbols
	}
	appIntake := appingest.NewIntake(appIntakeConfig(cfg, dropRecorder))
	appProduct := appproduct.New(w, sessions, dictionary, dropRecorder, settings.clock.Now)
	appWriter := appingest.NewWriter(pool, appIntake, appingest.WriterConfig{})
	appBodies := appingest.NewBodyWriter(pool, appingest.BodyWriterConfig{})
	appReports := appingest.NewClientReports(pool, 0)
	appFeedback := appissues.NewFeedbackWriter(pool, 0)
	spanWriter := spans.NewWriter(pool, spans.WriterConfig{
		Location: func(id int32) *time.Location {
			if site, ok := registry.Site(id); ok {
				return site.TZ
			}
			return nil
		},
	}, spans.HealthStats{}, func(siteID int32, localHours []time.Time) {
		// Spans landed in already-rolled hours: mark them dirty so the
		// span-rollups job rebuilds them. Runs on the writer goroutine.
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if err := spanrollup.MarkDirty(ctx, pool, siteID, localHours); err != nil {
			slog.Warn("mark span hours dirty", "site", siteID, "error", err)
		}
	})
	spanBudget := spans.NewBudget(cfg.SpansPerMin)
	// The log writer starts its own flush goroutine; the OTLP and Sentry log
	// front doors enqueue into it. Close flushes it before the pool closes.
	logWriter := obslogs.NewWriter(pool, obslogs.WriterConfig{Now: settings.clock.Now}, obslogs.HealthStats{})
	// The daily quota tracker is primed once from today's counters and then
	// served from memory; it flushes its deltas every minute.
	obsQuota := obsquota.New(pool, settings.clock.Now)
	if err := obsQuota.Prime(ctx); err != nil {
		return err
	}
	metricRegistry, err := obsmetrics.LoadRegistry(ctx, pool, obsmetrics.DefaultSeriesCap)
	if err != nil {
		return fmt.Errorf("load metric series: %w", err)
	}
	metricRollup := obsmetrics.NewRollup(pool, settings.clock.Now)
	metricWriter := obsmetrics.NewWriter(pool, metricRegistry, obsmetrics.WriterConfig{OnWritten: metricRollup.NoteLate}, obsmetrics.HealthStats{})
	var sentryIngest api.SentryIngest
	var otlpIngest api.SentryIngest
	var symbolicator *sentryingest.Symbolicator
	var symbolMisses *appdebug.MissRecorder
	var appSessions *appsessions.Writer
	var appCheckins *appmonitors.Writer
	appMonitorStore := appmonitors.NewStore(pool, settings.clock.Now)
	if dsnRegistry, ok := registry.(sites.DSNRegistry); ok {
		sentryHandler := sentryingest.NewHandler(dsnRegistry, appIntake, appBodies, enricher, cfg.TrustedProxies, settings.clock.Now).
			WithClientReports(appReports).WithFeedback(appFeedback).WithSpikeLimit(cfg.AppSpikePerMin).WithIPLimit(cfg.SentryIPPerMin).WithMaxInflight(cfg.SentryMaxInflight).WithLocalhostFilter(cfg.SentryFilterLocalhost)
		symbolMisses = appdebug.NewMissRecorder(pool, 10*time.Second, appdebug.DefaultMaxKeys)
		symbolMisses.SetStats(sentryHandler.Stats())
		symbolMisses.Start()
		symbolicator = sentryingest.NewSymbolicator(sentryingest.NewPGArtifactStore(pool), replayStore, sentryingest.SymbolicatorConfig{
			Workers: cfg.SymbolicateWorkers, CacheBytes: int64(cfg.SymbolicateCacheMB) << 20, MinidumpInflightBytes: int64(cfg.MinidumpInflightMB) << 20, Remote: remoteSymbols, Stats: sentryHandler.Stats(),
			Disk:      debugfile.NewDiskCache(filepath.Join(cfg.DataDir, "symcache"), int64(cfg.SymcacheDiskMB)<<20),
			Resolvers: []sentryingest.Resolver{sentryingest.JSResolver(), sentryingest.JVMResolver(), sentryingest.MinidumpResolver(), sentryingest.NativeResolver()}, DebugFiles: sentryingest.NewPGArtifactStore(pool),
			Misses: symbolMisses,
		})
		sentryHandler.WithSymbolicator(symbolicator).WithSpans(spanWriter, spanBudget).WithLogs(logWriter, obsQuota)
		appSessions = appsessions.NewWriter(pool, appsessions.WriterConfig{}, sentryHandler.Stats())
		sentryHandler.WithSessions(appSessions).WithProductSessions(appProduct)
		appCheckins = newCheckInWriter(appMonitorStore, registry, appIntake, sentryHandler.Stats())
		sentryHandler.WithCheckIns(appCheckins)
		sentryIngest = sentryHandler
		otlpIngest = otlpingest.NewHandler(dsnRegistry, appIntake, spanWriter, spanBudget, spans.HealthStats{}, settings.clock.Now).
			WithTrustedProxies(cfg.TrustedProxies).
			WithMetrics(metricWriter, obsQuota, obsmetrics.HealthStats{}).
			WithLogs(logWriter, obsQuota, obslogs.HealthStats{})
	}
	intake := &ingest.Handler{
		TrackingMode: cfg.Tracking.Mode,
		PathPolicy:   cfg.TrackingPaths,
		Sites:        registry, Enricher: enricher, Salts: saltStore, Dict: dictionary,
		Sessions: sessions, Writer: w, Limiter: intakeLimiter,
		TrustedProxies: cfg.TrustedProxies, Clock: settings.clock,
		Dedup:             ingest.NewDeduplicator(cfg.DedupEntries),
		DropStats:         dropRecorder,
		AppIntake:         appIntake,
		ProfileTombstones: profileTombstones,
		Diag:              cfg.IngestDiag,
	}

	// Replay owns a separate limiter, upload semaphore, blob store and index
	// queue so replay pressure cannot consume the analytics ingest queue.
	var replayHandler http.Handler
	var replayCSSHandler http.Handler
	if cfg.Replay.Enabled && replayStore != nil {
		replayLimiter := ingest.NewTokenBuckets(250, 500)
		replayHandler = replay.NewHandler(replay.HandlerDeps{
			Sites: registry, Salts: saltStore, Sessions: sessions, Blobs: replayStore, Index: replayIndex,
			Replay: cfg.Replay, Limiter: replayLimiter, TrustedProxies: cfg.TrustedProxies,
		}, replay.WithClock(settings.clock), replay.WithDiskGuard(replayDiskLow.Load),
			replay.WithSiteByteBudget(replay.DefaultSiteByteBudget, replay.DefaultSiteByteWindow))
		replayCSSHandler = replay.NewCSSHandler(replayStore, func(publicID string) (int32, bool) {
			site, ok := registry.ByPublicID(publicID)
			return site.ID, ok
		}, replay.DefaultCSSUploads, func() { health.ReplayDropped.Add(1) },
			replay.WithCSSLimiter(replayLimiter, cfg.TrustedProxies), replay.WithCSSDiskGuard(replayDiskLow.Load))
		replayCSSHandler = replay.CollectionGuard(registry, cfg.Replay, replayCSSHandler)
	}

	var ready atomic.Bool
	latestSchemaVersion, err := db.LatestMigrationVersion()
	if err != nil {
		return fmt.Errorf("read latest migration version: %w", err)
	}
	var realtimeHub *realtime.Hub
	if cfg.RealtimeStream {
		realtimeHub = realtime.NewHub(realtime.HubOptions{
			Source: sessions, Labels: dictionary, Minutes: minutes.NewStore(pool), Now: settings.clock.Now,
			CountsOnly: cfg.Tracking.Mode != privacy.Identified,
			MaxStreams: cfg.RealtimeMaxStreams, MaxStreamsPerOwner: cfg.RealtimeStreamsPerUser,
		})
		defer realtimeHub.Close()
	}
	router := api.NewRouter(api.Deps{
		UI:     web.Handler(),
		Config: cfg, Version: "v" + strings.TrimPrefix(version, "v"), SchemaVersion: int64(latestSchemaVersion), Query: engine, SessionExplore: engine, Revenue: engine, Cohorts: engine, Heatmaps: heatmaps, Ingest: intake, SentryAPI: sentryAPI, AppIngest: appingest.NewHandler(registry, appIntake, cfg.TrustedProxies, settings.clock.Now).WithProduct(appProduct), SentryIngest: sentryIngest, OTLPIngest: otlpIngest, Replay: replayHandler, ReplayCSS: replayCSSHandler, Sessions: sessions, MinuteSource: minutes.NewStore(pool), Sites: registry, AppQuery: appQuerier(pool, settings.clock.Now, engine).WithLimit(appReads), AppIssues: appissues.New(pool, settings.clock.Now).WithLimit(appReads), AppLogs: &obslogs.Reader{Pool: pool, Now: settings.clock.Now, Limit: appReads}, Dictionary: dictionary,
		PublicAuth: publicAuthenticator, PrivateAuth: apiAuthenticator, Platform: platformHandler, Links: linkHandler, Pixels: pixelHandler, GitHubWebhook: &ghstars.Handler{Service: starService},
		StripeWebhook: &stripe.WebhookHandler{Service: stripeService, Limiter: ingest.NewTokenBuckets(20, 100), TrustedProxies: cfg.TrustedProxies},
		StripeAttribution: &stripe.AttributionHandler{
			Sites: registry, Salts: saltStore, Sessions: sessions, Tokens: stripeTokens, Limiter: ingest.NewTokenBuckets(1, 10),
			TrustedProxies: cfg.TrustedProxies, Mode: cfg.Tracking.Mode, Now: settings.clock.Now,
		},
		GitHubStarCount: &ghstars.PublicCount{
			Service: starService, Limiter: ingest.NewTokenBuckets(10, 120),
			ClientKey: func(r *http.Request) string {
				if ip, ok := clientip.Resolve(r, cfg.TrustedProxies); ok {
					return ip.String()
				}
				return r.RemoteAddr
			},
		},
		OpenCounters: counterHandler, OpenCountersEnabled: cfg.OpenCounters, RealtimeStream: realtimeHub,
		Now: settings.clock.Now, Ready: func() bool { return ready.Load() && postgresReady(pool) },
		RollupBackfillProgress: func(ctx context.Context) (bool, int, int, error) {
			progress, err := rollupBackfill.Progress(ctx)
			return progress.Running, progress.DaysDone, progress.TotalDays, err
		},
		FailedProfileErasures: func(ctx context.Context) (int64, error) {
			var count int64
			err := pool.QueryRow(ctx, `select count(*) from profile_erasure_requests where status='failed'`).Scan(&count)
			return count, err
		},
		FailedAppUserErasures: func(ctx context.Context) (int64, error) {
			var count int64
			err := pool.QueryRow(ctx, `select count(*) from app_erasure_requests where status='failed'`).Scan(&count)
			return count, err
		},
		DropStats: dropRecorder,
	})
	listener, err := settings.listen("tcp", cfg.Listen)
	if err != nil {
		return fmt.Errorf("listen on %s: %w", cfg.Listen, err)
	}
	warnLoopbackProxyRisk(slog.Default(), listener.Addr(), cfg.TrustedProxies)
	if setupURL, ok := authService.SetupURL(ctx); ok {
		fmt.Fprintln(os.Stdout, setupURL)
	}
	server := newHTTPServer(router, cfg, shareService)

	writerCtx, cancelWriter := context.WithCancel(context.Background())
	writerDone := make(chan error, 1)
	go func() { writerDone <- w.Run(writerCtx) }()
	appWriterCtx, cancelAppWriter := context.WithCancel(context.Background())
	appWriterDone := make(chan error, 1)
	go func() { appWriterDone <- appWriter.Run(appWriterCtx) }()
	spanWriterCtx, cancelSpanWriter := context.WithCancel(context.Background())
	spanWriterDone := make(chan error, 1)
	go func() { spanWriterDone <- spanWriter.Run(spanWriterCtx) }()
	metricWriterCtx, cancelMetricWriter := context.WithCancel(context.Background())
	metricWriterDone := make(chan error, 1)
	go func() { metricWriterDone <- metricWriter.Run(metricWriterCtx) }()
	obsQuota.Start()
	appBodiesDone := make(chan error, 1)
	go func() { appBodiesDone <- appBodies.Run(appWriterCtx) }()
	appReportsDone := make(chan error, 1)
	go func() { appReportsDone <- appReports.Run(appWriterCtx) }()
	appFeedbackDone := make(chan error, 1)
	go func() { appFeedbackDone <- appFeedback.Run(appWriterCtx) }()
	dropStatsCtx, cancelDropStats := context.WithCancel(context.Background())
	dropStatsDone := make(chan error, 1)
	go func() { dropStatsDone <- dropRecorder.Run(dropStatsCtx) }()
	linkStatsCtx, cancelLinkStats := context.WithCancel(context.Background())
	linkStatsDone := make(chan error, 1)
	go func() { linkStatsDone <- linkRecorder.Run(linkStatsCtx) }()
	pixelStatsCtx, cancelPixelStats := context.WithCancel(context.Background())
	pixelStatsDone := make(chan error, 1)
	go func() { pixelStatsDone <- pixelRecorder.Run(pixelStatsCtx) }()
	pixelRegistryCtx, cancelPixelRegistry := context.WithCancel(context.Background())
	pixelRegistryDone := make(chan error, 1)
	go func() { pixelRegistryDone <- pixelRegistry.Run(pixelRegistryCtx, 30*time.Second) }()
	counterStatsCtx, cancelCounterStats := context.WithCancel(context.Background())
	var counterStatsDone chan error
	if counterRecorder != nil {
		counterStatsDone = make(chan error, 1)
		go func() { counterStatsDone <- counterRecorder.Run(counterStatsCtx) }()
	}
	replayIndexCtx, cancelReplayIndex := context.WithCancel(context.Background())
	replayIndexDone := make(chan error, 1)
	go func() { replayIndexDone <- replayIndex.Run(replayIndexCtx) }()
	demoResumeCtx, cancelDemoResume := context.WithCancel(context.Background())
	demoResumeDone := make(chan struct{})
	go func() {
		defer close(demoResumeDone)
		if err := demoService.ResumeUnseeded(demoResumeCtx); err != nil && !errors.Is(err, context.Canceled) {
			slog.Error("resume demo seeding failed", "error", err)
		}
	}()

	schedulerCtx, cancelScheduler := context.WithCancel(context.Background())
	// The database registry refreshes itself, on every server.
	refreshSites := func() error { return nil }
	if compatibility != nil {
		refreshSites = compatibility.Refresh
	}
	jobs := scheduledJobs(pool, registry, refreshSites, dictionary, saltStore, sessions, closed, reportService, alertEvaluator, geo, replayStore, cfg.Replay, cfg.DataDir, cfg.SecretKey, refreshReplayDiskGuard, cfg.OpenCounters, settings.clock, engine.InvalidateSite)
	if replayStore != nil {
		jobs = append(jobs, scheduler.Job{Name: "remote-symbols-sweep", Every: time.Hour, Run: func(ctx context.Context) error {
			_, err := sentryapi.SweepRemoteSymbols(ctx, pool, replayStore, settings.clock.Now(), int64(cfg.RemoteSymbolsMB)<<20)
			return err
		}})
	}
	storageStore := storageusage.NewStore(pool)
	storageScanners := []storageusage.Scanner{storageusage.NewPostgresScanner(pool, cfg.QueryTimeout), storageusage.NewArtifactScanner(pool)}
	if replayStore != nil {
		storageScanners = append(storageScanners, storageusage.NewReplayScanner(pool, replayStore))
	}
	storageReconciler := storageusage.NewReconciler(storageStore, storageusage.MeasurementVersion, storageScanners...)
	jobs = append(jobs, storageUsageJob(storageReconciler, settings.clock), metricRollup.Job(registry))
	jobs = append(jobs, issueWebhookJob(appissues.New(pool, settings.clock.Now), issueWebhookSender{channels: alertService, dispatcher: alertDispatcher, history: alertService}, cfg.BaseURL))
	jobs = append(jobs, alertService.RetentionJob(), integrationService.SyncJob(), integrationService.RetentionJob(), stripeService.RetentionJob())
	starService.AlertChannels = alertService
	trendingService.Notifier = trendingAlerts{alerts: starService}
	starService.AlertSender = alertDispatcher
	jobs = append(jobs, starService.ReconcileJob(), starService.ImportJob(), starService.AlertsJob(), trendingService.Job())
	dataPurgeWorker := datapurge.NewWorker(pool, engine.InvalidateSite)
	jobs = append(jobs, exportSchedules.Job(), deletionNotices.Job(), profileErasureWorker.Job(), profileErasureWorker.HashJob(), appErasureWorker.Job(), dataPurgeWorker.Job(), rollupBackfill.Job(), demoService.Job(), demoService.ExpiryJob())
	ruleEvaluator := alerts.NewRuleEvaluator(alertService, alertService, appAlertStore, appAlertStore, alertDispatcher, registry, settings.clock.Now,
		func(alertID, channelID int64, kind alerts.ChannelKind, deliveryErr error) {
			health.AlertDeliveryFailures.Add(1)
			slog.Warn("alert delivery failed", "alert_id", alertID, "channel_id", channelID, "channel_kind", kind, "error", deliveryErr)
		})
	issueNotifier := appissues.NewNotifier(pool, sender, cfg.BaseURL, settings.clock.Now)
	ruleEvaluator.WithActions(appissues.New(pool, settings.clock.Now), issueNotifier)
	ruleEvaluator.SetMetricSource(alerts.NewMetricStore(pool, alerts.NewPerfStore(pool), registry))
	ruleEvaluator.WithMonitors(appMonitorStore)
	ruleEvaluator.SetSilences(alertService)
	jobs = append(jobs, ruleEvaluator.Job(), appmonitors.Job(appMonitorStore))
	jobs = append(jobs,
		appissues.NewWaker(pool, settings.clock.Now).Job(),
		issueNotifier.Job(),
		appissues.NewDigester(pool, sender, cfg.BaseURL, settings.clock.Now).Job())
	jobRunner := scheduler.New(pool, nil, jobs...)
	schedulerDone := make(chan error, 1)
	go func() { schedulerDone <- jobRunner.Run(schedulerCtx) }()
	tombstoneDone := make(chan error, 1)
	go func() { tombstoneDone <- profileTombstones.Run(schedulerCtx) }()
	geoRefreshDone := startGeoIPRefresh(schedulerCtx, geo, func(err error) {
		slog.Warn("GeoIP background refresh failed", "error", err)
	})
	importCtx, cancelImports := context.WithCancel(context.Background())
	importDone := make(chan error, 1)
	go func() {
		err := importManager.Run(importCtx)
		if errors.Is(err, context.Canceled) {
			err = nil
		}
		importDone <- err
	}()

	serverDone := make(chan error, 1)
	go func() {
		err := server.Serve(listener)
		if errors.Is(err, http.ErrServerClosed) {
			err = nil
		}
		serverDone <- err
	}()
	go releaseIdleMemory(schedulerCtx)
	ready.Store(true)
	slog.Info("server started",
		"listen", listener.Addr().String(),
		"base_url", cfg.BaseURL,
		"geoip", enricher.GeoIPSource(),
		"trusted_proxies", len(cfg.TrustedProxies),
		"ingest_diag", intake.Diag,
	)

	var cause error
	select {
	case <-ctx.Done():
	case err := <-serverDone:
		cause = err
		serverDone = nil
	case err := <-writerDone:
		cause = err
		writerDone = nil
	case err := <-appWriterDone:
		cause = err
		appWriterDone = nil
	case err := <-dropStatsDone:
		cause = err
		dropStatsDone = nil
	case err := <-linkStatsDone:
		cause = err
		linkStatsDone = nil
	case err := <-pixelStatsDone:
		cause = err
		pixelStatsDone = nil
	case err := <-pixelRegistryDone:
		cause = err
		pixelRegistryDone = nil
	case err := <-counterStatsDone:
		cause = err
		counterStatsDone = nil
	case err := <-replayIndexDone:
		cause = err
		replayIndexDone = nil
	case err := <-schedulerDone:
		cause = err
		schedulerDone = nil
	case err := <-tombstoneDone:
		cause = err
		tombstoneDone = nil
	case err := <-importDone:
		cause = err
		importDone = nil
	}
	ready.Store(false)

	// Open streams never finish on their own, so end them before the graceful
	// HTTP shutdown waits for active requests.
	if realtimeHub != nil {
		realtimeHub.Close()
	}
	httpErr := stopHTTP(server, httpShutdownTimeout)
	if serverDone != nil {
		cause = errors.Join(cause, <-serverDone)
	}
	authShutdownCtx, cancelAuth := context.WithTimeout(context.Background(), httpShutdownTimeout)
	cause = errors.Join(cause, authService.Shutdown(authShutdownCtx))
	cancelAuth()

	cancelScheduler()
	if schedulerDone != nil {
		cause = errors.Join(cause, <-schedulerDone)
	}
	if tombstoneDone != nil {
		cause = errors.Join(cause, <-tombstoneDone)
	}
	if geoRefreshDone != nil {
		<-geoRefreshDone
	}
	cancelDemoResume()
	demoService.Close()
	<-demoResumeDone
	cancelWriter()
	if writerDone != nil {
		cause = errors.Join(cause, <-writerDone)
	}
	// Drain the symbolication queue into the intake before the writer stops.
	if symbolicator != nil {
		symbolicator.Close()
	}
	// Workers may report misses until the queue drains; write what is left.
	if symbolMisses != nil {
		symbolMisses.Close()
	}
	// Session updates are queued by the handler too; flush them first.
	if appSessions != nil {
		appSessions.Close()
	}
	if appCheckins != nil {
		appCheckins.Close()
	}
	// Stop the span writer: it drains on cancel, before the app writer.
	cancelSpanWriter()
	cause = errors.Join(cause, <-spanWriterDone)
	logWriter.Close()
	cancelMetricWriter()
	cause = errors.Join(cause, <-metricWriterDone)
	obsQuota.Close()
	cancelAppWriter()
	if appWriterDone != nil {
		cause = errors.Join(cause, <-appWriterDone)
	}
	cause = errors.Join(cause, <-appBodiesDone, <-appReportsDone, <-appFeedbackDone)
	// These do not need each other, so their last attempts share the time.
	cancelDropStats()
	cancelLinkStats()
	cancelPixelStats()
	cancelPixelRegistry()
	cancelCounterStats()
	cancelReplayIndex()
	if dropStatsDone != nil {
		cause = errors.Join(cause, <-dropStatsDone)
	}
	if linkStatsDone != nil {
		cause = errors.Join(cause, <-linkStatsDone)
	}
	if pixelStatsDone != nil {
		cause = errors.Join(cause, <-pixelStatsDone)
	}
	if pixelRegistryDone != nil {
		cause = errors.Join(cause, <-pixelRegistryDone)
	}
	if counterStatsDone != nil {
		cause = errors.Join(cause, <-counterStatsDone)
	}
	if replayIndexDone != nil {
		cause = errors.Join(cause, <-replayIndexDone)
	}
	cancelImports()
	if importDone != nil {
		cause = errors.Join(cause, <-importDone)
	}
	cause = errors.Join(cause, eraseDeletedSites(context.Background(), pool, replayStore, settings.clock.Now()))
	if closer, ok := replayStore.(interface{ Close(context.Context) error }); ok {
		closeCtx, cancelReplayStore := context.WithTimeout(context.Background(), httpShutdownTimeout)
		cause = errors.Join(cause, closer.Close(closeCtx))
		cancelReplayStore()
	}
	return errors.Join(cause, httpErr)
}

func warnLocalURLPortMismatch(logger *slog.Logger, baseURL, listen string) {
	if config.LocalBaseURLPortMismatch(baseURL, listen) {
		logger.Warn("loopback SUPERMETRY_BASE_URL port differs from server listen port; browser setup and login requests may fail Origin checks", "base_url", baseURL, "listen", listen)
	}
}

func logAdminSetup(logger *slog.Logger, baseURL string, usersExist bool) {
	if usersExist {
		return
	}
	logger.Info("No admin account yet: finish setup at " + strings.TrimRight(baseURL, "/") + "/app")
}

func postgresReady(pool *pgxpool.Pool) bool {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	var one int
	return pool.QueryRow(ctx, `select 1`).Scan(&one) == nil && one == 1
}

// appIntakeConfig sizes the shared App Monitoring intake. One key may use the
// whole per-project limit, so raising that limit also helps an app with one key.
// A project limit below the default leaves the key limit at the default.
func appIntakeConfig(cfg config.Config, drops *dropstats.Recorder) appingest.Config {
	return appingest.Config{DropStats: drops, KeyBudgetPerMinute: max(appingest.DefaultKeyBudget, cfg.AppSpikePerMin)}
}

// newCheckInWriter starts the monitor writer and counts the check-ins it refuses
// in the drop statistics of their project.
func newCheckInWriter(rec appmonitors.Recorder, registry sites.Registry, intake *appingest.Intake, stats appmonitors.Stats) *appmonitors.Writer {
	return appmonitors.NewWriter(appmonitors.CountRejected(rec, func(siteID int32, at time.Time, reason dropstats.Reason) {
		intake.DropRequest(registry, siteID, at, reason)
	}), 0, stats)
}

func clampIngestRates(logger *slog.Logger, ipRate, siteRate, globalRate int) (int, int, int) {
	configuredIP, configuredSite := ipRate, siteRate
	siteRate = min(siteRate, globalRate)
	ipRate = min(ipRate, siteRate)
	if ipRate != configuredIP || siteRate != configuredSite {
		logger.Warn("ingest rate limits were clamped to preserve ip <= site <= global",
			"configured_ip", configuredIP, "configured_site", configuredSite, "configured_global", globalRate,
			"effective_ip", ipRate, "effective_site", siteRate, "effective_global", globalRate)
	}
	return ipRate, siteRate, globalRate
}

// raiseQueueSize makes room for the largest request of an app: with less, such a
// request could never be stored.
func raiseQueueSize(logger *slog.Logger, configured int) int {
	size := max(configured, appingest.MaxEventsPerRequest)
	if size != configured {
		logger.Warn("SUPERMETRY_QUEUE_SIZE was raised to the minimum", "configured", configured, "effective", size)
	}
	return size
}

func warnLoopbackProxyRisk(logger *slog.Logger, addr net.Addr, trustedProxies []netip.Prefix) {
	if len(trustedProxies) != 0 {
		return
	}
	tcpAddr, ok := addr.(*net.TCPAddr)
	if !ok || !tcpAddr.IP.IsLoopback() {
		return
	}
	logger.Warn("server listens on loopback without SUPERMETRY_TRUSTED_PROXIES; visitors behind a same-host proxy may all share one IP; configure SUPERMETRY_TRUSTED_PROXIES with the proxy address")
}

// stopHTTP lets running requests end. After the timeout it closes their
// connections, which cancels them: a long export would otherwise keep its
// database connection, and the pool waits for that one when it closes.
func stopHTTP(server *http.Server, timeout time.Duration) error {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	err := server.Shutdown(ctx)
	if err != nil {
		_ = server.Close()
	}
	return err
}

func newHTTPServer(handler http.Handler, cfg config.Config, sharePolicies ...shareEmbedPolicyResolver) *http.Server {
	return &http.Server{
		Handler:           appSecurityHeaders(cfg, handler, sharePolicies...),
		ReadTimeout:       cfg.HTTPReadTimeout,
		ReadHeaderTimeout: 5 * time.Second,
		WriteTimeout:      cfg.HTTPWriteTimeout,
		IdleTimeout:       time.Minute,
		MaxHeaderBytes:    maxHeaderBytes,
	}
}

// maxHeaderBytes is much more than browsers and proxies send; Go adds 4 KB to it.
const maxHeaderBytes = 64 << 10

type securityRouteClass uint8

const (
	securityRouteApp securityRouteClass = iota
	securityRouteReplayViewer
	securityRouteAPI
	securityRouteTracker
	securityRouteCrossOriginIntake
	securityRouteShare
	securityRouteCount
)

type securityPolicy struct {
	contentSecurityPolicy string
	referrerPolicy        string
	permissionsPolicy     string
	frameOptions          string
	resourcePolicy        string
	openerPolicy          string
	allowOrigin           string
}

const (
	// The script hash permits only the pre-paint theme initializer in web/index.html.
	appContentSecurityPolicy          = "default-src 'self'; script-src 'self' 'sha256-6FzPl4r8IDd+kJsQB3auePRTyKcmc9DOh1w9K0hueio='; style-src 'self' 'unsafe-inline'; img-src 'self' data: blob: https:; font-src 'self'; connect-src 'self'; frame-src 'self' blob: https: http:; worker-src 'self' blob:; object-src 'none'; base-uri 'self'; form-action 'self'; frame-ancestors 'none'"
	replayViewerContentSecurityPolicy = "default-src 'self'; script-src 'self' 'sha256-6FzPl4r8IDd+kJsQB3auePRTyKcmc9DOh1w9K0hueio='; style-src 'self' 'unsafe-inline'; img-src 'self' data: blob: https:; font-src 'self' data: blob: https:; connect-src 'self'; frame-src 'self' blob: https: http:; worker-src 'self' blob:; object-src 'none'; base-uri 'self'; form-action 'self'; frame-ancestors 'none'"
	shareContentSecurityPolicy        = "default-src 'self'; script-src 'self' 'sha256-6FzPl4r8IDd+kJsQB3auePRTyKcmc9DOh1w9K0hueio='; style-src 'self' 'unsafe-inline'; img-src 'self' data: blob: https:; font-src 'self'; connect-src 'self'; frame-src 'self' blob: https: http:; worker-src 'self' blob:; object-src 'none'; base-uri 'self'; form-action 'self'; frame-ancestors 'none'"
	apiContentSecurityPolicy          = "default-src 'none'; frame-ancestors 'none'"
	appPermissionsPolicy              = "accelerometer=(), autoplay=(), browsing-topics=(), camera=(), clipboard-write=(self), display-capture=(), encrypted-media=(), fullscreen=(self), geolocation=(), gyroscope=(), interest-cohort=(), magnetometer=(), microphone=(), midi=(), payment=(), picture-in-picture=(), publickey-credentials-get=(), screen-wake-lock=(), serial=(), usb=(), web-share=(), xr-spatial-tracking=()"
	lockedPermissionsPolicy           = "accelerometer=(), autoplay=(), browsing-topics=(), camera=(), clipboard-write=(), display-capture=(), encrypted-media=(), fullscreen=(), geolocation=(), gyroscope=(), interest-cohort=(), magnetometer=(), microphone=(), midi=(), payment=(), picture-in-picture=(), publickey-credentials-get=(), screen-wake-lock=(), serial=(), usb=(), web-share=(), xr-spatial-tracking=()"
)

var securityPolicies = [securityRouteCount]securityPolicy{
	securityRouteApp: {
		contentSecurityPolicy: appContentSecurityPolicy,
		referrerPolicy:        "strict-origin-when-cross-origin",
		permissionsPolicy:     appPermissionsPolicy,
		frameOptions:          "DENY",
		resourcePolicy:        "same-origin",
		openerPolicy:          "same-origin",
	},
	securityRouteReplayViewer: {
		contentSecurityPolicy: replayViewerContentSecurityPolicy,
		referrerPolicy:        "strict-origin-when-cross-origin",
		permissionsPolicy:     appPermissionsPolicy,
		frameOptions:          "DENY",
		resourcePolicy:        "same-origin",
		openerPolicy:          "same-origin",
	},
	securityRouteAPI: {
		contentSecurityPolicy: apiContentSecurityPolicy,
		referrerPolicy:        "no-referrer",
		permissionsPolicy:     lockedPermissionsPolicy,
		frameOptions:          "DENY",
		resourcePolicy:        "same-origin",
	},
	securityRouteTracker: {
		referrerPolicy:    "no-referrer",
		permissionsPolicy: lockedPermissionsPolicy,
		resourcePolicy:    "cross-origin",
		allowOrigin:       "*",
	},
	securityRouteCrossOriginIntake: {
		referrerPolicy:    "no-referrer",
		permissionsPolicy: lockedPermissionsPolicy,
		resourcePolicy:    "cross-origin",
		allowOrigin:       "*",
	},
	// Share pages are not embeddable: framing stays denied until a share
	// explicitly opts in (planned with configurable shares).
	securityRouteShare: {
		contentSecurityPolicy: shareContentSecurityPolicy,
		referrerPolicy:        "no-referrer",
		permissionsPolicy:     appPermissionsPolicy,
		frameOptions:          "DENY",
		resourcePolicy:        "same-origin",
	},
}

type shareEmbedPolicyResolver interface {
	EmbedPolicy(context.Context, string) (frameAncestors string, enabled bool)
}

func appSecurityHeaders(cfg config.Config, next http.Handler, sharePolicies ...shareEmbedPolicyResolver) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		policy := securityPolicies[classifySecurityRoute(cfg, r.URL.Path)]
		if slug, ok := shareDocumentSlug(r.URL.Path); ok && len(sharePolicies) > 0 && sharePolicies[0] != nil {
			if ancestors, enabled := sharePolicies[0].EmbedPolicy(r.Context(), slug); enabled {
				policy.contentSecurityPolicy = strings.Replace(policy.contentSecurityPolicy, "frame-ancestors 'none'", "frame-ancestors "+ancestors, 1)
				policy.frameOptions = ""
				policy.resourcePolicy = "cross-origin"
			}
		}
		csp := applyCSPExtra(policy.contentSecurityPolicy, cfg.CSPExtra)
		switch cfg.CSPMode {
		case "off":
		case "report-only":
			setOptionalHeader(w.Header(), "Content-Security-Policy-Report-Only", csp)
		default:
			setOptionalHeader(w.Header(), "Content-Security-Policy", csp)
		}
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Referrer-Policy", policy.referrerPolicy)
		w.Header().Set("Permissions-Policy", policy.permissionsPolicy)
		setOptionalHeader(w.Header(), "X-Frame-Options", policy.frameOptions)
		setOptionalHeader(w.Header(), "Cross-Origin-Resource-Policy", policy.resourcePolicy)
		setOptionalHeader(w.Header(), "Cross-Origin-Opener-Policy", policy.openerPolicy)
		setOptionalHeader(w.Header(), "Access-Control-Allow-Origin", policy.allowOrigin)
		if secureRequest(r, cfg.TrustedProxies) {
			w.Header().Set("Strict-Transport-Security", "max-age=31536000")
		}
		next.ServeHTTP(w, r)
	})
}

func shareDocumentSlug(requestPath string) (string, bool) {
	const prefix = "/share/"
	if !strings.HasPrefix(requestPath, prefix) {
		return "", false
	}
	slug := strings.TrimPrefix(requestPath, prefix)
	if slug == "" || strings.Contains(slug, "/") {
		return "", false
	}
	return slug, true
}

func setOptionalHeader(header http.Header, name, value string) {
	if value != "" {
		header.Set(name, value)
	}
}

func classifySecurityRoute(cfg config.Config, requestPath string) securityRouteClass {
	if requestPath == cfg.EventPath || requestPath == "/api/replay/start" || requestPath == "/api/replay/chunk" || strings.HasPrefix(requestPath, "/api/replay/css/") {
		return securityRouteCrossOriginIntake
	}
	if requestPath == "/replay.js" || isTrackerPath(cfg.TrackerPath, requestPath) {
		return securityRouteTracker
	}
	if intake, recorder := api.NeutralPathKind(requestPath); intake {
		return securityRouteCrossOriginIntake
	} else if recorder {
		return securityRouteTracker
	}
	if strings.HasPrefix(requestPath, "/share/") {
		return securityRouteShare
	}
	if strings.HasPrefix(requestPath, "/api/") || requestPath == "/healthz" || requestPath == "/readyz" || requestPath == "/metrics" {
		return securityRouteAPI
	}
	// rrweb rebuilds the recorded document in an inherited sandboxed iframe,
	// so only viewer HTML needs the recorded page's external font sources.
	if isReplayViewerPath(requestPath) {
		return securityRouteReplayViewer
	}
	return securityRouteApp
}

func isTrackerPath(trackerPath, requestPath string) bool {
	if trackerPath == "" {
		return false
	}
	if requestPath == trackerPath || requestPath == strings.TrimSuffix(trackerPath, ".js")+".full.js" {
		return true
	}
	return strings.HasPrefix(requestPath, path.Dir(trackerPath)+"/") && strings.HasSuffix(requestPath, ".js")
}

func secureRequest(r *http.Request, trustedProxies []netip.Prefix) bool {
	if r.TLS != nil {
		return true
	}
	if !strings.EqualFold(strings.TrimSpace(r.Header.Get("X-Forwarded-Proto")), "https") {
		return false
	}
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if err != nil {
		host = r.RemoteAddr
	}
	peer, err := netip.ParseAddr(host)
	if err != nil {
		return false
	}
	peer = peer.Unmap()
	for _, prefix := range trustedProxies {
		if prefix.Contains(peer) {
			return true
		}
	}
	return false
}

func isReplayViewerPath(path string) bool {
	parts := strings.Split(strings.Trim(path, "/"), "/")
	if len(parts) < 4 || parts[0] != "app" || parts[1] == "" || parts[2] == "" {
		return false
	}
	if len(parts) == 4 {
		return parts[3] == "sessions" || parts[3] == "events" || parts[3] == "replays"
	}
	return len(parts) == 5 && parts[4] != "" && (parts[3] == "replays" || parts[3] == "profiles")
}

func pauseRollupBackfill(ctx context.Context) error {
	timer := time.NewTimer(time.Second)
	defer timer.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-timer.C:
		return nil
	}
}

func openReplayStore(settings replay.StorageSettings, spillDir string) (replay.BlobStore, error) {
	switch settings.Backend.V {
	case "disk":
		return replay.NewDiskStore(settings.Dir.V)
	case "s3":
		return replay.NewS3Store(settings.S3.V, spillDir)
	default:
		return nil, fmt.Errorf("unsupported backend %q", settings.Backend.V)
	}
}

type compatibilityMode struct {
	active   atomic.Bool
	pool     *pgxpool.Pool
	file     *reloadableRegistry
	database *sitesvc.Registry
}

func newCompatibilityMode(pool *pgxpool.Pool, file *reloadableRegistry, database *sitesvc.Registry) *compatibilityMode {
	mode := &compatibilityMode{pool: pool, file: file, database: database}
	mode.active.Store(true)
	return mode
}

func (m *compatibilityMode) ByPublicID(id string) (sites.Site, bool) {
	if m.active.Load() {
		return m.file.ByPublicID(id)
	}
	return m.database.ByPublicID(id)
}

// ByDSNKey resolves DSN keys from the database registry; file mode has none.
func (m *compatibilityMode) ByDSNKey(publicKey string) (sites.Site, sites.DSNKey, bool) {
	if m.active.Load() {
		return sites.Site{}, sites.DSNKey{}, false
	}
	return m.database.ByDSNKey(publicKey)
}

func (m *compatibilityMode) Site(id int32) (sites.Site, bool) {
	if m.active.Load() {
		return m.file.Site(id)
	}
	return m.database.Site(id)
}

func (m *compatibilityMode) All() []sites.Site {
	if m.active.Load() {
		return m.file.All()
	}
	return m.database.All()
}

func (m *compatibilityMode) Refresh() error {
	if err := m.disableWhenUsersExist(context.Background()); err != nil {
		return err
	}
	if m.active.Load() {
		return m.file.Refresh()
	}
	return m.database.Invalidate()
}

func (m *compatibilityMode) disableWhenUsersExist(ctx context.Context) error {
	if !m.active.Load() {
		return nil
	}
	var exists bool
	if err := m.pool.QueryRow(ctx, `select exists(select 1 from users where not is_system)`).Scan(&exists); err != nil {
		return fmt.Errorf("check platform users: %w", err)
	}
	if exists {
		if err := m.database.Invalidate(); err != nil {
			return err
		}
		m.active.Store(false)
	}
	return nil
}

type compatibilityAuthenticator struct {
	mode     *compatibilityMode
	platform api.Authenticator
	fallback api.Authenticator
}

func (a *compatibilityAuthenticator) Authenticate(request *http.Request) (api.Principal, bool, error) {
	if request.Header.Get("Authorization") == "" {
		return api.Principal{}, false, nil // no key to check, whichever way keys are checked
	}
	if err := a.mode.disableWhenUsersExist(request.Context()); err != nil {
		if !errors.Is(err, context.Canceled) { // the client went away
			slog.Error("check for a first user", "error", err)
		}
		return api.Principal{}, false, err
	}
	if a.mode.active.Load() {
		return a.fallback.Authenticate(request)
	}
	return a.platform.Authenticate(request)
}

func transitionFromCompatibility(next http.Handler, mode *compatibilityMode) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, request *http.Request) {
		next.ServeHTTP(w, request)
		if request.Method == http.MethodPost && request.URL.Path == "/api/private/setup" {
			_ = mode.disableWhenUsersExist(context.WithoutCancel(request.Context()))
		}
	})
}

func scheduledJobs(
	pool *pgxpool.Pool,
	registry sites.Registry,
	refreshRegistry func() error,
	dictionary *dict.Dict,
	saltStore *salts.Store,
	sessions session.Store,
	closed *closedDays,
	reportService *reports.Reports,
	alertJobs interface{ Job() scheduler.Job },
	geo *geoService,
	replayStore replay.BlobStore,
	replayEnvironment config.ReplayEnv,
	dataDir string,
	secretKey []byte,
	refreshReplayDiskGuard func(),
	openCounters bool,
	clk clock,
	closeInvalidators ...func(int32),
) []scheduler.Job {
	jobs := []scheduler.Job{
		minutes.NewStore(pool).Job(clk.Now),
		{Name: "close-days", Every: time.Minute, Run: func(ctx context.Context) error {
			return closeDueDays(ctx, pool, registry, closed, clk.Now(), closeInvalidators...)
		}},
		approllup.Job(pool, registry, clk.Now),
		spanrollup.Job(pool, registry, clk.Now),
		{Name: "salts", Every: 10 * time.Minute, Run: func(ctx context.Context) error {
			if err := saltStore.Refresh(ctx); err != nil {
				return err
			}
			_, err := saltStore.DeleteExpired(ctx)
			return err
		}},
		{Name: "partitions", Every: time.Hour, Run: func(ctx context.Context) error {
			return ensureAllPartitions(ctx, pool, clk.Now(), 1)
		}},
		{Name: "retention", Every: time.Hour, Run: func(ctx context.Context) error {
			_, err := retention.Run(ctx, pool, clk.Now())
			return err
		}},
		{Name: "dict-gc", Every: 24 * time.Hour, Run: func(ctx context.Context) error { _, err := dictionary.GarbageCollect(ctx, 0); return err }},
		{Name: "open-counters-cleanup", Every: 24 * time.Hour, Run: func(ctx context.Context) error {
			if !openCounters {
				return nil
			}
			_, err := opencounters.Cleanup(ctx, pool, clk.Now())
			return err
		}},
		{Name: "expire-sessions", Every: time.Minute, Run: func(context.Context) error {
			sessions.Expire(clk.Now())
			return nil
		}},
		{Name: "dict-sites-refresh", Every: 30 * time.Second, Run: func(ctx context.Context) error {
			if err := dictionary.Load(ctx); err != nil {
				return err
			}
			return refreshRegistry()
		}},
		{Name: "site-erasure", Every: time.Minute, Run: func(ctx context.Context) error {
			return eraseDeletedSites(ctx, pool, replayStore, clk.Now())
		}},
		{Name: "user-session-cleanup", Every: time.Hour, Run: func(ctx context.Context) error {
			now := clk.Now()
			_, err := pool.Exec(ctx, `delete from user_sessions where expires_at <= $1 or last_seen_at <= $2`, now, now.Add(-14*24*time.Hour))
			return err
		}},
		{Name: "invitation-cleanup", Every: time.Hour, Run: func(ctx context.Context) error {
			_, err := pool.Exec(ctx, `delete from invitations where expires_at <= $1 or accepted_at is not null or revoked_at is not null`, clk.Now())
			return err
		}},
	}
	if replayStore != nil {
		jobs = append(jobs, scheduler.Job{Name: "sentry-artifact-sweep", Every: 24 * time.Hour, Run: func(ctx context.Context) error {
			_, err := sentryapi.Sweep(ctx, pool, replayStore, clk.Now(), sentryapi.ChunkGrace)
			return err
		}})
		jobs = append(jobs, scheduler.Job{Name: "replay-retention", Every: time.Hour, Run: func(ctx context.Context) error {
			return replay.RunRetentionConfigured(ctx, pool, replayStore, clk.Now(), replayEnvironment)
		}})
		if s3, ok := replayStore.(*replay.S3Store); ok {
			jobs = append(jobs, scheduler.Job{Name: "replay-spill-flush", Every: time.Minute, Run: func(ctx context.Context) error {
				return s3.CloseIdleSessions(ctx, clk.Now().Add(-session.IdleTimeout))
			}})
		}
		jobs = append(jobs, scheduler.Job{Name: "replay-migration", Every: time.Minute, Run: func(ctx context.Context) error {
			return runReplayMigration(ctx, pool, replayEnvironment, dataDir, secretKey)
		}})
	}
	if refreshReplayDiskGuard != nil {
		jobs = append(jobs, scheduler.Job{Name: "replay-disk-guard", Every: 30 * time.Second, Run: func(context.Context) error {
			refreshReplayDiskGuard()
			return nil
		}})
	}
	if geo != nil && geo.maxMind {
		jobs = append(jobs, scheduler.Job{Name: "geoip-update", Every: geoIPUpdateInterval, Run: func(ctx context.Context) error {
			_, err := geo.Refresh(ctx, false)
			return err
		}})
	}
	if reportService != nil {
		jobs = append(jobs, reportService.Job())
	}
	if alertJobs != nil {
		jobs = append(jobs, alertJobs.Job())
	}
	return jobs
}

func runReplayMigration(ctx context.Context, pool *pgxpool.Pool, environment config.ReplayEnv, dataDir string, secretKey []byte) error {
	var raw []byte
	if err := pool.QueryRow(ctx, `select settings->'replay_migration' from instance_settings where id`).Scan(&raw); err != nil {
		return fmt.Errorf("load replay migration request: %w", err)
	}
	if len(raw) == 0 || string(raw) == "null" || string(raw) == "{}" {
		return nil
	}
	var request struct {
		From     json.RawMessage `json:"from"`
		To       json.RawMessage `json:"to"`
		Complete bool            `json:"complete"`
		Left     int64           `json:"left"`
	}
	if err := json.Unmarshal(raw, &request); err != nil || len(request.From) == 0 || len(request.To) == 0 {
		return errors.New("invalid replay migration request")
	}
	fromStored, err := replay.OpenStoredStorage(secretKey, request.From)
	if err != nil {
		return fmt.Errorf("open replay migration source settings: %w", err)
	}
	toStored, err := replay.OpenStoredStorage(secretKey, request.To)
	if err != nil {
		return fmt.Errorf("open replay migration destination settings: %w", err)
	}
	if request.Complete && request.Left > 0 {
		return nil // stays, so that the number of files left behind is not lost
	}
	source := replay.ResolveStorage(environment, dataDir, fromStored)
	destination := replay.ResolveStorage(environment, dataDir, toStored)
	same, err := replay.SamePlace(source, destination)
	if err != nil {
		return fmt.Errorf("the recordings are not moved, because it is not known whether the new place is another one: %w", err)
	}
	if same {
		slog.WarnContext(ctx, "ended the move of the recordings without touching a file: the new place is the same as the old one, or one is inside the other")
		return endReplayMigration(ctx, pool, raw)
	}
	from, err := openReplayStore(source, filepath.Join(dataDir, "replay-migration-from"))
	if err != nil {
		return fmt.Errorf("open replay migration source: %w", err)
	}
	to, err := openReplayStore(destination, filepath.Join(dataDir, "replay-migration-to"))
	if err != nil {
		return fmt.Errorf("open replay migration destination: %w", err)
	}
	if err := replay.RunMigration(ctx, pool, from, to); err != nil {
		return err
	}
	_, err = pool.Exec(ctx, `
		update instance_settings set settings=settings-'replay_migration', updated_at=now()
		where id and (settings->'replay_migration'->>'complete')::boolean and settings->'replay_migration'->'left' is null`)
	return err
}

// endReplayMigration removes that request, but not a newer one.
func endReplayMigration(ctx context.Context, pool *pgxpool.Pool, request []byte) error {
	_, err := pool.Exec(ctx, `
		update instance_settings set settings=settings-'replay_migration', updated_at=now()
		where id and settings->'replay_migration'=$1::jsonb`, request)
	if err != nil {
		return fmt.Errorf("end replay migration: %w", err)
	}
	return nil
}

func eraseDeletedSites(ctx context.Context, pool *pgxpool.Pool, replayStore replay.BlobStore, now time.Time) error {
	siteIDs, err := store.SitesDueForErasure(ctx, pool, now)
	if err != nil {
		return err
	}
	for _, siteID := range siteIDs {
		claimed, err := store.ClaimSiteErasure(ctx, pool, siteID, now)
		if err != nil {
			return err
		}
		if !claimed {
			continue
		}
		if replayStore != nil {
			if err := replay.EraseSite(ctx, pool, replayStore, siteID); err != nil {
				return err
			}
		}
		if err := retention.Erase(ctx, pool, siteID, 10_000, 10*time.Millisecond); err != nil {
			return err
		}
		if err := storageusage.NewStore(pool).EraseSite(ctx, siteID); err != nil {
			return err
		}
		if err := store.MarkSiteErased(ctx, pool, siteID, now); err != nil {
			return err
		}
	}
	_, err = pool.Exec(ctx, `
		update orgs o
		set erased_at=$1
		where o.deleted_at is not null and o.erased_at is null
		  and not exists(select 1 from sites s where s.org_id=o.id and s.erased_at is null)
		  and (
		    o.erase_requested_at is not null
		    or not coalesce(
		      (select (a.metadata->>'scheduled')::boolean from audit_log a
		       where a.org_id=o.id and a.action='organization.deleted' and a.target_id=o.id
		       order by a.id desc limit 1),
		      exists(select 1 from sites s where s.org_id=o.id and s.deleted_with_org)
		    )
		    or o.deleted_at <= $2
		  )`, now, now.Add(-lifecycle.DeletionGrace))
	if err != nil {
		return fmt.Errorf("mark organizations erased: %w", err)
	}
	return nil
}

func closeDueDays(ctx context.Context, pool *pgxpool.Pool, registry sites.Registry, closed *closedDays, now time.Time, invalidators ...func(int32)) error {
	starts := make(map[int32]time.Time)
	startRows, err := pool.Query(ctx, `
		select id, created_at, timezone
		from sites where deleted_at is null`)
	if err != nil {
		return fmt.Errorf("load site start days: %w", err)
	}
	for startRows.Next() {
		var siteID int32
		var createdAt time.Time
		var timezone string
		if err := startRows.Scan(&siteID, &createdAt, &timezone); err != nil {
			startRows.Close()
			return fmt.Errorf("scan site start day: %w", err)
		}
		starts[siteID] = sites.StartDay(createdAt, timezone)
	}
	if err := startRows.Err(); err != nil {
		startRows.Close()
		return fmt.Errorf("iterate site start days: %w", err)
	}
	startRows.Close()
	due := closer.Due(now, registry, closed.IsClosed, func(siteID int32) time.Time { return starts[siteID] })
	rows, err := pool.Query(ctx, `select site_id, day from dirty_day order by day, site_id`)
	if err != nil {
		return fmt.Errorf("load dirty days: %w", err)
	}
	for rows.Next() {
		var siteID int32
		var day time.Time
		if err := rows.Scan(&siteID, &day); err != nil {
			rows.Close()
			return fmt.Errorf("scan dirty day: %w", err)
		}
		due[civilDay(day)] = append(due[civilDay(day)], siteID)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return fmt.Errorf("iterate dirty days: %w", err)
	}
	rows.Close()
	days := make([]time.Time, 0, len(due))
	for day := range due {
		days = append(days, day)
	}
	sort.Slice(days, func(i, j int) bool { return days[i].Before(days[j]) })
	var failures []error
	for _, day := range days {
		siteIDs := due[day]
		sort.Slice(siteIDs, func(i, j int) bool { return siteIDs[i] < siteIDs[j] })
		seen := make(map[int32]bool, len(siteIDs))
		for _, siteID := range siteIDs {
			if seen[siteID] {
				continue
			}
			seen[siteID] = true
			if _, err := closer.CloseDay(ctx, pool, []int32{siteID}, day); err != nil {
				wrapped := fmt.Errorf("close site %d day %s: %w", siteID, day.Format(time.DateOnly), err)
				slog.Error("close day failed", "site_id", siteID, "day", day.Format(time.DateOnly), "error", err)
				failures = append(failures, wrapped)
				continue
			}
			closed.Mark([]int32{siteID}, day)
			if len(invalidators) > 0 && invalidators[0] != nil {
				invalidators[0](siteID)
			}
		}
	}
	return errors.Join(failures...)
}

func closeDays(ctx context.Context, args []string) error {
	flags := flag.NewFlagSet("close-days", flag.ContinueOnError)
	siteID := flags.Int("site", 0, "site ID")
	fromValue := flags.String("from", "", "first local day (YYYY-MM-DD)")
	toValue := flags.String("to", "", "last local day (YYYY-MM-DD)")
	if err := flags.Parse(args); err != nil {
		return err
	}
	if *siteID < 1 || *fromValue == "" || *toValue == "" {
		return errors.New("close-days requires --site, --from and --to")
	}
	from, err := time.Parse(time.DateOnly, *fromValue)
	if err != nil {
		return fmt.Errorf("parse --from: %w", err)
	}
	to, err := time.Parse(time.DateOnly, *toValue)
	if err != nil {
		return fmt.Errorf("parse --to: %w", err)
	}
	if from.After(to) {
		return errors.New("--from must not be after --to")
	}

	cfg, err := config.LoadLookup(os.LookupEnv)
	if err != nil {
		return err
	}
	registry, err := sites.LoadFile(cfg.SitesFile)
	if err != nil {
		return err
	}
	if _, ok := registry.Site(int32(*siteID)); !ok {
		return fmt.Errorf("unknown site %d", *siteID)
	}
	pool, err := db.Open(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer pool.Close()
	if err := db.Migrate(ctx, pool); err != nil {
		return err
	}
	for day := from; !day.After(to); day = day.AddDate(0, 0, 1) {
		if _, err := closer.CloseDay(ctx, pool, []int32{int32(*siteID)}, day); err != nil {
			return fmt.Errorf("close site %d day %s: %w", *siteID, day.Format(time.DateOnly), err)
		}
	}
	return nil
}

type reloadableRegistry struct {
	path string
	mu   sync.RWMutex
	file *sites.FileRegistry
}

func newReloadableRegistry(path string) (*reloadableRegistry, error) {
	r := &reloadableRegistry{path: path}
	if err := r.Refresh(); err != nil {
		return nil, err
	}
	return r, nil
}

func (r *reloadableRegistry) Refresh() error {
	loaded, err := sites.LoadFile(r.path)
	if err != nil {
		return err
	}
	r.mu.Lock()
	r.file = loaded
	r.mu.Unlock()
	return nil
}

func (r *reloadableRegistry) ByPublicID(id string) (sites.Site, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.file.ByPublicID(id)
}

func (r *reloadableRegistry) Site(id int32) (sites.Site, bool) {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.file.Site(id)
}

func (r *reloadableRegistry) All() []sites.Site {
	r.mu.RLock()
	defer r.mu.RUnlock()
	return r.file.All()
}

type closedDays struct {
	mu   sync.RWMutex
	days map[string]struct{}
}

func loadClosedDays(ctx context.Context, pool *pgxpool.Pool) (*closedDays, error) {
	index := &closedDays{days: make(map[string]struct{})}
	rows, err := pool.Query(ctx, `select site_id, day from day_close where status = 'done'`)
	if err != nil {
		return nil, fmt.Errorf("load closed days: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var siteID int32
		var day time.Time
		if err := rows.Scan(&siteID, &day); err != nil {
			return nil, fmt.Errorf("scan closed day: %w", err)
		}
		index.days[closedDayKey(siteID, day)] = struct{}{}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate closed days: %w", err)
	}
	return index, nil
}

func (c *closedDays) IsClosed(siteID int32, day time.Time) bool {
	c.mu.RLock()
	_, ok := c.days[closedDayKey(siteID, day)]
	c.mu.RUnlock()
	return ok
}

func (c *closedDays) Mark(siteIDs []int32, day time.Time) {
	c.mu.Lock()
	for _, siteID := range siteIDs {
		c.days[closedDayKey(siteID, day)] = struct{}{}
	}
	c.mu.Unlock()
}

func closedDayKey(siteID int32, day time.Time) string {
	return strconv.FormatInt(int64(siteID), 10) + ":" + civilDay(day).Format(time.DateOnly)
}

func civilDay(value time.Time) time.Time {
	value = value.UTC()
	return time.Date(value.Year(), value.Month(), value.Day(), 0, 0, 0, 0, time.UTC)
}

// ensureStartupPartitions is the partition job at the start. Another program can
// hold a lock on the tables for long, for example a backup. The server then starts
// all the same if today and tomorrow have their partitions; the hourly job makes
// the others.
func ensureStartupPartitions(ctx context.Context, pool *pgxpool.Pool, now time.Time) error {
	err := ensureAllPartitions(ctx, pool, now, 13)
	if err == nil || !db.IsLockError(err) {
		return err
	}
	var needed []string
	for _, day := range []time.Time{now, now.AddDate(0, 0, 1)} {
		for _, class := range db.RetentionClasses() {
			needed = append(needed, db.RawPartitionName("events", class, day), db.RawPartitionName("sessions", class, day))
		}
		for _, table := range []string{"spans", "metric_points", "logs"} {
			needed = append(needed, table+"_"+day.UTC().Format("20060102"))
		}
	}
	if exist, checkErr := db.HasTables(ctx, pool, needed...); checkErr != nil || !exist {
		return errors.Join(err, checkErr)
	}
	slog.Warn("cannot create partitions because of a lock on the tables; those of today and tomorrow exist, and the hourly job tries again", "error", err)
	return nil
}

// ensureAllPartitions creates the daily partitions around now, those of the spans
// from spanDays days ago on.
func ensureAllPartitions(ctx context.Context, pool *pgxpool.Pool, now time.Time, spanDays int) error {
	if err := ensureSpanPartitions(ctx, pool, now, spanDays); err != nil {
		return err
	}
	if err := ensureLogPartitions(ctx, pool, now); err != nil {
		return err
	}
	return ensureEventPartitions(ctx, pool, now)
}

// ensureSpanPartitions pre-creates the daily spans and metric_points partitions from daysBack
// days ago to 3 days ahead. Startup goes 13 days back (late spans are accepted
// that long); the hourly job only 1, so retention is not undone every hour.
// The span writer never runs DDL: a span whose day has no partition is dropped
// and counted.
func ensureSpanPartitions(ctx context.Context, pool *pgxpool.Pool, now time.Time, daysBack int) error {
	from, to := now.AddDate(0, 0, -daysBack), now.AddDate(0, 0, 3)
	if err := db.EnsureDailyPartitions(ctx, pool, "spans", from, to); err != nil {
		return err
	}
	return db.EnsureDailyPartitions(ctx, pool, "metric_points", from, to)
}

// ensureEventPartitions creates the event partitions of the days around now, those
// missed while the server was down or its machine was suspended, and those before
// the first start from which apps may still send events.
func ensureEventPartitions(ctx context.Context, pool *pgxpool.Pool, now time.Time) error {
	from := now.AddDate(0, 0, -2)
	if err := db.EnsurePartitions(ctx, pool, from, now.Add(partitionLookahead)); err != nil {
		return err
	}
	if err := db.FillRawPartitionGap(ctx, pool, from, lateEventDays); err != nil {
		return err
	}
	rows, err := pool.Query(ctx, `select retention_class, settings->'app' from sites where kind='app' and deleted_at is null`)
	if err != nil {
		return fmt.Errorf("list apps for their partitions: %w", err)
	}
	days := map[db.RetentionClass]int{}
	var class db.RetentionClass
	var raw []byte
	if _, err := pgx.ForEachRow(rows, []any{&class, &raw}, func() error {
		settings, err := sites.ParseAppSettings(raw)
		if err != nil {
			return nil // the project list reports it
		}
		age := settings.MaxReportAgeDays
		if class != db.RetForever {
			age = min(age, int(class))
		}
		days[class] = max(days[class], age)
		return nil
	}); err != nil {
		return fmt.Errorf("read apps for their partitions: %w", err)
	}
	for class, age := range days {
		if err := db.EnsureClassPartitions(ctx, pool, class, now.AddDate(0, 0, -age), from); err != nil {
			return err
		}
	}
	return nil
}

// ensureLogPartitions pre-creates the daily logs partitions from yesterday to
// 3 days ahead. The log writer never runs DDL: a record whose day has no
// partition is dropped and counted.
func ensureLogPartitions(ctx context.Context, pool *pgxpool.Pool, now time.Time) error {
	return db.EnsureDailyPartitions(ctx, pool, "logs", now.AddDate(0, 0, -1), now.AddDate(0, 0, 3))
}

// appQuerier builds the app read querier and lets the performance overview
// show the 75th percentile Web Vitals of a linked web site.
func appQuerier(pool *pgxpool.Pool, now func() time.Time, engine interface {
	Vitals(ctx context.Context, req api.VitalsRequest) (api.VitalsResponse, error)
}) *appquery.Querier {
	return appquery.New(pool, now).WithVitals(func(ctx context.Context, siteID int32, f appquery.Filter) (*float64, *float64, *float64, error) {
		res, err := engine.Vitals(ctx, api.VitalsRequest{
			SiteId:    siteID,
			DateRange: api.DateRange{From: openapi_types.Date{Time: f.From}, To: openapi_types.Date{Time: f.To}},
		})
		if err != nil {
			return nil, nil, nil, err
		}
		return res.Overall.Lcp.P75, res.Overall.Inp.P75, res.Overall.Cls.P75, nil
	})
}
