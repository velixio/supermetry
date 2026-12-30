package main

import (
	"context"
	"crypto/rand"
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
	"slices"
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
	"supermetry/internal/deletedvisits"
	"supermetry/internal/demo"
	"supermetry/internal/detailremoval"
	"supermetry/internal/dict"
	"supermetry/internal/dropstats"
	"supermetry/internal/exportschedule"
	"supermetry/internal/feedbackcopy"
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
	"supermetry/internal/refusedhosts"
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
	"supermetry/internal/tracker"
	"supermetry/internal/updatecheck"
	"supermetry/internal/writer"
)

const (
	replayShutdownTimeout = 10 * time.Second
	auditShutdownTimeout  = 10 * time.Second
	mailShutdownTimeout   = 3 * time.Second
	// symbolicationDrainTimeout is how long queued events may take to be resolved
	// at shutdown.
	symbolicationDrainTimeout = 10 * time.Second
	// symbolicationEndTimeout is for handing over the events that are not resolved then.
	symbolicationEndTimeout = 3 * time.Second
	partitionLookahead      = 7 * 24 * time.Hour
	lateEventDays           = 30 // the highest max_report_age_days of an app project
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
	// every gives the interval of background work, running is called once with
	// the running parts. Both are for tests.
	every   func(time.Duration) time.Duration
	running func(*background, backgroundInput)
	diskLow func(directory string) bool
	stop    stopLimits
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
		options.every = func(usual time.Duration) time.Duration { return min(usual, every) }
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
	settings := serveOptions{clock: wallClock{}, geoUpdate: geoupdate.Update, listen: net.Listen, every: func(d time.Duration) time.Duration { return d }, diskLow: replay.DiskLow, stop: usualStop}
	for _, option := range options {
		option(&settings)
	}
	ending := &stopping{stopLimits: settings.stop}
	geo, err := prepareGeoIP(ctx, cfg, settings.geoUpdate)
	if err != nil {
		return err
	}
	defer geo.Close()

	pool, err := db.OpenForServer(ctx, cfg.DatabaseURL)
	if err != nil {
		return err
	}
	defer ending.close("database connections", pool.Close)
	if err := db.Migrate(ctx, pool); err != nil {
		return err
	}
	servers := &detailremoval.Servers{Pool: pool, Version: programVersion(), ID: rand.Text(), Every: settings.every(time.Minute)}
	showAtStart(ctx, servers)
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
	if err := sortReplayParts(ctx, pool, replayStorage, cfg.Replay, cfg.DataDir, cfg.SecretKey); err != nil {
		slog.Error("the waiting parts of recordings from an older version are not taken over", "error", err)
	}
	replayStore, err = openReplayStore(replayStorage, cfg.DataDir)
	if err != nil {
		return fmt.Errorf("initialize replay %s storage: %w", replayStorage.Backend.V, err)
	}
	if replayStore, err = withOldReplayStore(ctx, pool, replayStorage, replayStore, cfg.Replay, cfg.DataDir, cfg.SecretKey); err != nil {
		return err
	}
	leftStorages := replay.NewLeftStorages(pool, cfg.SecretKey, replayStorage, replayStore, func(storage replay.StorageSettings) (replay.BlobStore, error) {
		return openReplayStore(storage, cfg.DataDir)
	})
	if err := noteReplayStorage(ctx, platformStore, replay.StartedStorage{MasterKey: cfg.SecretKey, Env: cfg.Replay, DataDir: cfg.DataDir, Running: replayStorage, Pool: pool, Store: replayStore}); err != nil {
		leftStorages.HoldAll()
		slog.Error("the storage of this start is not noted, so nothing is deleted in the storages used before until the next start", "error", err)
	}
	// For what the erasure of a person, a project or a release deletes.
	erasingStore := replay.Erasing(replayStore, leftStorages)
	replayIndex := replay.NewIndexWriter(pool, settings.every(5*time.Second), func() { health.ReplayDropped.Add(1) })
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
	defer ending.close("projects", databaseRegistry.Close)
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
	w := writer.New(pool, sessions, raiseQueueSize(slog.Default(), cfg.QueueSize), settings.every(cfg.FlushEvery), settings.every(cfg.SessionFlush))
	w.SetClock(settings.clock)
	profileTombstones := profiletombstone.NewWithPollInterval(pool, settings.clock, cfg.TombstonePoll)
	profileTombstones.SetSessions(sessions)
	if err := profileTombstones.Load(ctx); err != nil {
		return fmt.Errorf("load profile tombstones: %w", err)
	}
	w.SetProfileTombstones(profileTombstones)
	w.SetTrackingPolicy(cfg.Tracking.Mode, registry)
	sessions.SetSourcePolicy(cfg.Tracking.Mode, registry.Site)
	w.SetPathPolicy(cfg.TrackingPaths, dictionary)
	engine := query.NewEngine(pool, dictionary, registry)
	engine.SetQueryTimeout(cfg.QueryTimeout)
	engine.SetCache(query.NewCache(0))
	w.SetQueryInvalidator(engine.InvalidateSite)
	readPlaces := querylimit.NewPlaces(pool.Config().MaxConns)
	engine.SetLimiter(readPlaces.Website(cfg.QueryTimeout).Within(cfg.HTTPWriteTimeout))
	appReads := readPlaces.App(cfg.QueryTimeout).Within(cfg.HTTPWriteTimeout)
	engine.SetTrackingMode(cfg.Tracking.Mode)
	engine.SetPathPolicy(cfg.TrackingPaths)
	profileErasures := profileerasure.New(pool)
	appErasures := profileerasure.NewAppStore(pool)
	appErasureWorker := profileerasure.NewAppWorker(pool, appErasures)
	profileErasureWorker := profileerasure.NewWorker(pool, profileErasures, erasingStore, settings.clock, engine.InvalidateSite)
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
	inviteService := invites.New(platformStore, accounts, sender, cfg.BaseURL)
	ssoName, err := enableSSO(authService, inviteService, cfg)
	if err != nil {
		return err
	}
	if err := applyPasswordSignIn(ctx, authService); err != nil {
		return fmt.Errorf("turn off password sign-in: %w", err)
	}
	if authService.PasswordSignInTurnedOff() {
		adminService.RequireInvitations()
	}
	adminService.SetResetStarter(authService.StartAccountSetup)
	adminService.SetPasswordResetStarter(authService.StartReset)
	orgService := orgs.New(platformStore, databaseRegistry)
	keyService := keys.New(platformStore)
	defer ending.close("last use of API keys", keyService.Close)
	// Last-use country comes from the local GeoIP database; the address is not kept.
	keyService.SetCountryResolver(func(r *http.Request) string {
		if ip, ok := clientip.ResolveAccessClient(r, cfg.TrustedProxies); ok && ip.IsGlobalUnicast() && !ip.IsPrivate() && !ip.IsLoopback() {
			return enricher.Country(ip)
		}
		return ""
	})
	shareService := shares.New(platformStore)
	definitionService := goals.New(platformStore, 30*time.Second)
	defer ending.close("goals", definitionService.Close)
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
	linkRecorder := links.NewRecorder(pool, links.RecorderOptions{FlushEvery: settings.every(5 * time.Second)})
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
	pixelRecorder.FlushEvery = settings.every(10 * time.Second)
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
		counterRecorder.FlushEvery = settings.every(10 * time.Second)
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
	refusedHosts := refusedhosts.New()
	symbolDisk := debugfile.NewDiskCache(filepath.Join(cfg.DataDir, "symcache"), int64(cfg.SymcacheDiskMB)<<20)
	artifacts := sentryingest.NewPGArtifactStore(pool)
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
		RefusedHosts:       refusedHosts,
		DetailRemoval:      detailRemovalState{newDetailRemoval(pool, nil, engine, definitionService, nil)},
		MaxOrgsPerUser:     cfg.MaxOrgsPerUser,
		MaxSitesPerOrg:     cfg.MaxSitesPerOrg,
		BaseURL:            cfg.BaseURL, HomepageURL: cfg.HomepageURL, GeoIPSource: enricher.GeoIPSource, TrackerPath: cfg.TrackerPath, EventPath: cfg.EventPath,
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
		SSOName:            ssoName,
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
		ReplayOpenWait:     platformhttp.ReplayOpenWait(cfg.HTTPWriteTimeout),
		Exporter:           exporter,
		ExportSchedules:    exportSchedules,
		OrgBundle:          orgBundle,
		ReplayEnv:          cfg.Replay,
		ReplayRunning:      &replayStorage,
		ReplayLeft:         leftStorages,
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
		AppPreview:         sentryingest.NewPreviewer(artifacts, replayStore, symbolDisk),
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
	dropRecorder := dropstats.New(pool, dropstats.Options{FlushEvery: settings.every(30 * time.Second)})
	nativeCache := sentryapi.CacheBuilder{Version: symcache.Version, Build: symcache.BuildFunc(filepath.Join(cfg.DataDir, "symcache-tmp"))}
	sentryAPI := sentryapi.New(sentryapi.Deps{Pool: pool, Keys: keyService, Sites: registry, Blobs: replayStore, Now: settings.clock.Now, BaseURL: cfg.BaseURL, TempDir: filepath.Join(cfg.DataDir, "sentry-upload-tmp"),
		IPPerMin: cfg.SentryAPIIPPerMin, TokenPerMin: cfg.SentryAPITokenPerMin, TrustedProxies: cfg.TrustedProxies, OrgCapBytes: cfg.SentryOrgCapBytes, DIFMaxBytes: int64(cfg.DIFMaxMB) << 20,
		Builders: map[string]sentryapi.CacheBuilder{"proguard": {Version: 1, Build: sentryingest.BuildProguardCache}, "breakpad": {Version: 1, Build: breakpad.BuildFunc(filepath.Join(cfg.DataDir, "symcache-tmp"))}, "elf": nativeCache, "macho": nativeCache}})
	sentryAPI.Start(ctx)
	defer ending.close("uploaded debug files", sentryAPI.Close)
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
		defer ending.close("downloaded symbols", electronSymbols.Close)
	}
	// A typed nil pointer in an interface is not nil, so only a built fetcher is passed on.
	var remoteSymbols sentryingest.RemoteSymbols
	if electronSymbols != nil {
		remoteSymbols = electronSymbols
	}
	light := approllup.NewLight(pool, registry, settings.clock.Now)
	light.Pause = settings.every(light.Pause)
	appIntake := appingest.NewIntake(appIntakeConfig(cfg, dropRecorder))
	appProduct := appproduct.New(w, sessions, dictionary, dropRecorder, settings.clock.Now)
	keySaver := appingest.NewKeySaver(platformStore.SaveAppKey, refreshRegistry)
	appHandler := appingest.NewHandler(registry, appIntake, cfg.TrustedProxies, settings.clock.Now).WithProduct(appProduct).WithKeySaver(keySaver)
	appWriter := appingest.NewWriter(pool, appIntake, appingest.WriterConfig{Stored: light.Stored, FlushEvery: settings.every(time.Second)})
	countLost := countDrop(registry, appIntake)
	appBodies := appingest.NewBodyWriter(pool, appingest.BodyWriterConfig{FlushEvery: settings.every(time.Second), Drop: countLost})
	appReports := appingest.NewClientReports(pool, settings.every(30*time.Second))
	appFeedback := appissues.NewFeedbackWriter(pool, 0)
	appFeedback.CountDrops(countLost)
	spanWriter := spans.NewWriter(pool, spans.WriterConfig{
		Flush: settings.every(time.Second),
		Location: func(id int32) *time.Location {
			if site, ok := registry.Site(id); ok {
				return site.TZ
			}
			return nil
		},
		Drop: countLost,
	}, spans.HealthStats{}, nil)
	spanBudget := spans.NewBudget(cfg.SpansPerMin)
	// The log writer starts its own flush goroutine; the OTLP and Sentry log
	// front doors enqueue into it. Close flushes it before the pool closes.
	logWriter := obslogs.NewWriter(pool, obslogs.WriterConfig{Now: settings.clock.Now, Drop: countLost}, obslogs.HealthStats{})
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
	metricWriter := obsmetrics.NewWriter(pool, metricRegistry, obsmetrics.WriterConfig{Flush: settings.every(time.Second), OnWritten: metricRollup.NoteLate, Drop: countLost}, obsmetrics.HealthStats{})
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
		symbolicator = sentryingest.NewSymbolicator(artifacts, replayStore, sentryingest.SymbolicatorConfig{
			Workers: cfg.SymbolicateWorkers, CacheBytes: int64(cfg.SymbolicateCacheMB) << 20, MinidumpInflightBytes: int64(cfg.MinidumpInflightMB) << 20, Remote: remoteSymbols, Stats: sentryHandler.Stats(),
			Disk:      symbolDisk,
			Resolvers: []sentryingest.Resolver{sentryingest.JSResolver(), sentryingest.JVMResolver(), sentryingest.MinidumpResolver(), sentryingest.NativeResolver()}, DebugFiles: artifacts,
			Misses: symbolMisses,
		})
		sentryHandler.WithSymbolicator(symbolicator).WithSpans(spanWriter, spanBudget).WithLogs(logWriter, obsQuota)
		appSessions = appsessions.NewWriter(pool, appsessions.WriterConfig{Stored: light.Stored, Drop: countLost}, sentryHandler.Stats())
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
		RefusedHosts:      refusedHosts,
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
		Config: cfg, Version: "v" + strings.TrimPrefix(version, "v"), SchemaVersion: int64(latestSchemaVersion), Query: engine, SessionExplore: engine, Revenue: engine, Cohorts: engine, Heatmaps: heatmaps, Ingest: intake, SentryAPI: sentryAPI, AppIngest: appHandler, SentryIngest: sentryIngest, OTLPIngest: otlpIngest, Replay: replayHandler, ReplayCSS: replayCSSHandler, Sessions: sessions, MinuteSource: minutes.NewStore(pool), Sites: registry, AppQuery: appQuerier(pool, settings.clock.Now, engine).WithLimit(appReads), AppIssues: appissues.New(pool, settings.clock.Now).WithLimit(appReads), AppLogs: &obslogs.Reader{Pool: pool, Now: settings.clock.Now, Limit: appReads}, Dictionary: dictionary,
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
		FailedProfileErasures: profileErasures.NeedAttention,
		FailedAppUserErasures: appErasures.NeedAttention,
		DropStats:             dropRecorder,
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

	work := newBackground()
	siteWriter := work.start("site events", w.Run)
	appEvents := work.start("app events", appWriter.Run)
	spanEvents := work.start("spans", spanWriter.Run)
	metricPoints := work.start("metrics", metricWriter.Run)
	obsQuota.Start()
	bodies := work.start("app event details", appBodies.Run)
	reports := work.start("client reports", appReports.Run)
	feedback := work.start("app feedback", appFeedback.Run)
	dropStats := work.start("drop statistics", dropRecorder.Run)
	independent := []*backgroundPart{
		work.start("app ingest keys", keySaver.Run),
		work.start("app totals", light.Run),
		work.start("link statistics", linkRecorder.Run),
		work.start("pixel statistics", pixelRecorder.Run),
		work.start("pixel registry", func(ctx context.Context) error {
			return pixelRegistry.Run(ctx, settings.every(30*time.Second))
		}),
		work.start("replay index", replayIndex.Run),
		work.start("sign of this server", servers.Run),
		work.start("refused hosts", func(ctx context.Context) error { return refusedHosts.Run(ctx, settings.clock.Now) }),
	}
	if counterRecorder != nil {
		independent = append(independent, work.start("open counters", counterRecorder.Run))
	}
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
	jobs := scheduledJobs(pool, registry, refreshSites, dictionary, saltStore, sessions, closed, reportService, alertEvaluator, geo, erasingStore, cfg.Replay, cfg.DataDir, cfg.SecretKey, refreshReplayDiskGuard, cfg.OpenCounters, settings.clock, engine.InvalidateSite)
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
	jobs = append(jobs, light.FullJob(), storageUsageJob(storageReconciler, settings.clock), metricRollup.Job(registry))
	jobs = append(jobs, issueWebhookJob(appissues.New(pool, settings.clock.Now), issueWebhookSender{channels: alertService, dispatcher: alertDispatcher, history: alertService}, cfg.BaseURL))
	jobs = append(jobs, scheduler.Job{Name: "app-details-without-event", Every: 24 * time.Hour, Run: func(ctx context.Context) error {
		return appWriter.DeleteDetailsWithoutEvent(ctx, settings.clock.Now())
	}})
	if authService.PasswordSignInTurnedOff() {
		jobs = append(jobs, scheduler.Job{Name: "password-signin-watch", Every: time.Minute, Run: authService.WatchPasswordSignIn})
	}
	jobs = append(jobs, alertService.RetentionJob(), integrationService.SyncJob(), integrationService.RetentionJob(), stripeService.RetentionJob())
	starService.AlertChannels = alertService
	trendingService.Notifier = trendingAlerts{alerts: starService}
	starService.AlertSender = alertDispatcher
	jobs = append(jobs, starService.ReconcileJob(), starService.ImportJob(), starService.AlertsJob(), trendingService.Job())
	dataPurgeWorker := datapurge.NewWorker(pool, engine.InvalidateSite)
	jobs = append(jobs, detailRemovalJob(newDetailRemoval(pool, erasingStore, engine, definitionService, servers)))
	jobs = append(jobs, exportSchedules.Job(), deletionNotices.Job(), profileErasureWorker.Job(), profileErasureWorker.HashJob(), profileErasureWorker.LateRecordingsJob(), appErasureWorker.Job(), feedbackcopy.Job(pool), dataPurgeWorker.Job(), rollupBackfill.Job(), demoService.Job(), demoService.ExpiryJob())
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
	jobs = append(jobs, ruleEvaluator.Job(), appmonitors.Job(appMonitorStore, appCheckins))
	jobs = append(jobs,
		appissues.NewWaker(pool, settings.clock.Now).Job(),
		issueNotifier.Job(),
		appissues.NewDigester(pool, sender, cfg.BaseURL, settings.clock.Now).Job())
	jobRunner := scheduler.New(pool, nil, jobs...)
	schedule := work.start("scheduler", jobRunner.Run)
	tombstones := work.start("profile tombstones", profileTombstones.Run)
	deletedVisitsDone := make(chan struct{})
	go func() {
		deletedvisits.New(pool, sessions, engine.InvalidateSite).Run(schedulerCtx)
		close(deletedVisitsDone)
	}()
	geoRefreshDone := startGeoIPRefresh(schedulerCtx, geo, func(err error) {
		slog.Warn("GeoIP background refresh failed", "error", err)
	})
	independent = append(independent, work.start("imports", func(ctx context.Context) error {
		if err := importManager.Run(ctx); !errors.Is(err, context.Canceled) {
			return err
		}
		return nil
	}))
	if settings.running != nil {
		settings.running(work, backgroundInput{
			drops: dropRecorder, links: linkRecorder, pixels: pixelRecorder, counters: counterRecorder,
			replays: replayIndex, writer: w, sessions: sessions, bodies: appBodies, reports: appReports, feedback: appFeedback,
			spans: spanWriter, metrics: metricWriter,
		})
	}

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
	case part := <-work.ended:
		cause = fmt.Errorf("%s ended by itself", part.name) // stop adds its error
	}
	ready.Store(false)
	ending.begin()

	// Open streams never finish on their own, so end them before the graceful
	// HTTP shutdown waits for active requests.
	if realtimeHub != nil {
		realtimeHub.Close()
	}
	httpErr := stopHTTP(server, ending.requests)
	if serverDone != nil {
		cause = errors.Join(cause, <-serverDone)
	}
	// The mail server can be slow, and the flushes below must not wait for it.
	waiting := []*finishing{
		ending.start("emails", func() error {
			mailCtx, cancel := context.WithTimeout(context.Background(), mailShutdownTimeout)
			defer cancel()
			authService.StopMail(mailCtx)
			return nil
		}),
		ending.start("audit log of sign-ins", func() error {
			auditCtx, cancel := context.WithTimeout(context.Background(), auditShutdownTimeout)
			defer cancel()
			return authService.Shutdown(auditCtx)
		}),
	}

	cancelScheduler()
	cancelDemoResume()
	jobsEnd := []*finishing{
		ending.part(schedule, ending.jobs), ending.part(tombstones, ending.jobs),
		ending.start("deleted visits", func() error { <-deletedVisitsDone; return nil }),
		ending.start("demo projects", func() error { demoService.Close(); <-demoResumeDone; return nil }),
	}
	if geoRefreshDone != nil {
		jobsEnd = append(jobsEnd, ending.start("GeoIP update", func() error { <-geoRefreshDone; return nil }))
	}
	ending.wait(ending.jobs, resume(jobsEnd...)...)

	// Nothing brings new work now, so everything that does not wait for another part is
	// stopped at the same time. With the database away each of them tries until the same
	// moment, and none has to wait for another.
	closing := func(name string, closeBy func(until time.Time)) {
		until := ending.until(ending.data)
		waiting = append(waiting, ending.start(name, func() error { closeBy(until); return nil }))
	}
	closing("quota of logs, spans and metrics", obsQuota.CloseBy)
	closing("logs", logWriter.CloseBy)
	if appSessions != nil {
		closing("app sessions", appSessions.CloseBy)
	}
	if appCheckins != nil {
		closing("check-ins", appCheckins.CloseBy)
	}
	for _, p := range append(independent, siteWriter, spanEvents, metricPoints, reports, feedback) {
		waiting = append(waiting, ending.part(p, ending.data))
	}
	// Symbolication hands its events to the app event queue, whose writer stops after it and
	// needs time of its own. What is not resolved by then is stored as it was sent.
	left := time.Until(ending.until(ending.data))
	drain := min(symbolicationDrainTimeout, left/3)
	var feeding sync.WaitGroup
	if symbolicator != nil {
		feeding.Go(func() { symbolicator.CloseWithin(drain) })
	}
	if !waitFor(&feeding, min(drain+symbolicationEndTimeout, left/2)) {
		slog.Warn("events still wait for symbolication at shutdown and are dropped")
	}
	// Workers may report misses until the queue drains; write what is left.
	if symbolMisses != nil {
		closing("missing debug files", symbolMisses.CloseBy)
	}
	ending.wait(ending.data, append(waiting, ending.part(appEvents, ending.data), ending.part(bodies, ending.data))...)
	// The others count what they lose, so this one comes after them.
	ending.wait(ending.counts, ending.part(dropStats, ending.counts))

	ending.wait(ending.erase, resume(ending.start("erase of deleted projects", func() error {
		return eraseAtShutdown(pool, erasingStore, settings.clock.Now(), min(eraseShutdownTimeout, time.Until(ending.began.Add(ending.erase))))
	}))...)
	if closer, ok := replay.Opened(replayStore).(interface{ Close(context.Context) error }); ok {
		ending.wait(ending.uploads, resume(ending.start("uploads of recordings", func() error {
			closeCtx, cancel := context.WithTimeout(context.Background(), min(replayShutdownTimeout, time.Until(ending.began.Add(ending.uploads))))
			defer cancel()
			return closer.Close(closeCtx)
		}))...)
	}
	return errors.Join(cause, ending.err, httpErr)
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

// newCheckInWriter starts the monitor writer and counts the check-ins it
// does not store in the drop statistics of their project.
func newCheckInWriter(rec appmonitors.Recorder, registry sites.Registry, intake *appingest.Intake, stats appmonitors.Stats) *appmonitors.Writer {
	return appmonitors.NewWriter(rec, 0, stats, countDrop(registry, intake))
}

// countDrop counts what a writer does not store in the drop statistics of its project.
func countDrop(registry sites.Registry, intake *appingest.Intake) func(siteID int32, at time.Time, reason dropstats.Reason) {
	return func(siteID int32, at time.Time, reason dropstats.Reason) {
		intake.DropRequest(registry, siteID, at, reason)
	}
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
	if requestPath == sentryingest.DialogPath {
		// A script that pages of other origins load.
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
	if requestPath == trackerPath || requestPath == tracker.FullPath(trackerPath) {
		return true
	}
	dir := path.Dir(trackerPath)
	if dir == "/" {
		return tracker.IsRootSitePath(requestPath)
	}
	return strings.HasPrefix(requestPath, dir+"/") && strings.HasSuffix(requestPath, ".js")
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

func openReplayStore(settings replay.StorageSettings, dataDir string) (replay.BlobStore, error) {
	switch settings.Backend.V {
	case "disk":
		return replay.NewDiskStore(settings.Dir.V)
	case "s3":
		spills, err := replay.SpillDir(replaySpillDir(dataDir), settings.S3.V)
		if err != nil {
			return nil, err
		}
		return replay.NewS3Store(settings.S3.V, spills)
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
	erasingStore replay.BlobStore, // see replay.Erasing
	replayEnvironment config.ReplayEnv,
	dataDir string,
	secretKey []byte,
	refreshReplayDiskGuard func(),
	openCounters bool,
	clk clock,
	closeInvalidators ...func(int32),
) []scheduler.Job {
	started := clk.Now()
	replayStore := replay.InUse(erasingStore)
	jobs := []scheduler.Job{
		minutes.NewStore(pool).Job(clk.Now),
		{Name: "close-days", Every: time.Minute, Run: func(ctx context.Context) error {
			return closeDueDays(ctx, pool, registry, closed, clk.Now(), closeInvalidators...)
		}},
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
			return eraseDeletedSites(ctx, pool, erasingStore, clk.Now())
		}},
		// Again for what an upload stored during an erase, after an error, and once for
		// projects that were erased before the server did this.
		{Name: "release-data-erasure", Every: time.Hour, RunOnStart: true, Run: func(ctx context.Context) error {
			return eraseReleaseData(ctx, pool, erasingStore)
		}},
		{Name: "site-leftovers-erasure", Every: leftoversPeriod, RunOnStart: true, Run: func(ctx context.Context) error {
			if err := eraseLeftovers(ctx, pool, erasingStore, clk.Now()); err != nil {
				// A storage can be away for days, so not sooner than usual.
				return scheduler.Again(leftoversPeriod, err)
			}
			return nil
		}},
		{Name: "organization-leftovers-erasure", Every: 24 * time.Hour, RunOnStart: true, Run: func(ctx context.Context) error {
			return eraseOrgLeftovers(ctx, pool, clk.Now(), true)
		}},
		{Name: "user-session-cleanup", Every: time.Hour, Run: func(ctx context.Context) error {
			now := clk.Now()
			_, err := pool.Exec(ctx, `delete from user_sessions where expires_at <= $1 or last_seen_at <= $2`, now, now.Add(-14*24*time.Hour))
			return err
		}},
		{Name: "identity-cleanup", Every: 24 * time.Hour, Run: func(ctx context.Context) error {
			return errors.Join(store.DeleteIdentitiesOfDeletedUsers(ctx, pool), store.DeleteExpiredSignInAnswers(ctx, pool, clk.Now()))
		}},
		{Name: "invitation-cleanup", Every: time.Hour, Run: func(ctx context.Context) error {
			_, err := pool.Exec(ctx, `delete from invitations where expires_at <= $1 or accepted_at is not null or revoked_at is not null`, clk.Now())
			return err
		}},
	}
	if replayStore != nil {
		jobs = append(jobs, scheduler.Job{Name: "sentry-artifact-sweep", Every: 24 * time.Hour, Run: func(ctx context.Context) error {
			if _, err := sentryapi.Sweep(ctx, pool, erasingStore, clk.Now(), sentryapi.ChunkGrace); err != nil {
				return scheduler.Again(time.Hour, err)
			}
			return nil
		}})
		jobs = append(jobs, scheduler.Job{Name: "replay-retention", Every: time.Hour, Run: func(ctx context.Context) error {
			return replay.RunRetentionConfigured(ctx, pool, replayStore, clk.Now(), replayEnvironment)
		}})
		jobs = append(jobs, scheduler.Job{Name: "storages-used-before", Every: time.Hour, Run: func(ctx context.Context) error {
			return cleanLeftStorages(ctx, pool, erasingStore, replayEnvironment, secretKey, clk.Now())
		}})
		orphans := replay.NewOrphanCleaner(pool, replayStore, replayEnvironment)
		jobs = append(jobs, scheduler.Job{Name: "replay-files-without-entry", Every: 24 * time.Hour, Run: func(ctx context.Context) error {
			return orphans.Run(ctx, clk.Now())
		}})
		if s3, ok := replay.Opened(replayStore).(*replay.S3Store); ok {
			jobs = append(jobs, scheduler.Job{Name: "replay-spill-flush", Every: time.Minute, Run: func(ctx context.Context) error {
				return s3.CloseIdleSessions(ctx, clk.Now().Add(-session.IdleTimeout))
			}})
		}
		if disk, ok := replay.Opened(replayStore).(*replay.DiskStore); ok {
			jobs = append(jobs, scheduler.Job{Name: "storage-leftovers", Every: 24 * time.Hour, RunOnStart: true, Run: disk.RemoveLeftovers})
		}
		jobs = append(jobs, scheduler.Job{Name: "replay-migration", Every: time.Minute, Run: func(ctx context.Context) error {
			// During a restart, the server before this one may still store its last parts.
			if clk.Now().Sub(started) < replayMoveDelay {
				return nil
			}
			return runReplayMigration(ctx, pool, replayStore, replayEnvironment, dataDir, secretKey)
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

// cleanLeftStorages deletes what the server has deleted since it uses another storage, and looks
// what is left there. A storage without files is taken off the list.
func cleanLeftStorages(ctx context.Context, pool *pgxpool.Pool, erasingStore replay.BlobStore, environment config.ReplayEnv, secretKey []byte, now time.Time) error {
	if err := errors.Join(
		sentryapi.DeleteNoted(ctx, pool, erasingStore),
		dropEmptyStorages(ctx, &store.Store{Pool: pool}, erasingStore, environment, secretKey, now),
	); err != nil {
		return scheduler.Again(time.Hour, err)
	}
	return nil
}

// dropEmptyStorages counts the files in the storages used before, and takes those that are proven
// to have none off the list, unless something can still need them.
func dropEmptyStorages(ctx context.Context, data *store.Store, erasingStore replay.BlobStore, environment config.ReplayEnv, secretKey []byte, now time.Time) error {
	empty, failed := replay.LookAtLeft(ctx, erasingStore, environment, now)
	for _, entry := range empty {
		err := store.ChangeLeftReplayStorages(ctx, data, 0, replay.OldStorageFailure, func(left []byte) (store.LeftReplayStorageChange, error) {
			next, err := replay.EditLeft(left, entry, nil)
			return store.LeftReplayStorageChange{
				Left: next, Action: "instance.replay_storage.left_empty", Metadata: replay.LeftAudit(secretKey, []replay.LeftStorage{entry})[0],
				Gone: &store.GoneReplayStorage{ID: entry.ID, Key: entry.Marker}, Unasked: true,
			}, err
		})
		if errors.Is(err, replay.ErrLeftChanged) || errors.Is(err, store.ErrPendingDeletions) || errors.Is(err, store.ErrStorageAwaited) {
			continue // the count of the next day decides
		}
		if err != nil {
			failed = errors.Join(failed, err)
			continue
		}
		replay.Unmark(ctx, erasingStore, entry)
	}
	return failed
}

// replayMoveDelay is longer than a server takes to stop.
const replayMoveDelay = 5 * time.Minute

func loadReplayMove(ctx context.Context, pool *pgxpool.Pool, secretKey []byte) (*replay.MoveRequest, error) {
	var raw []byte
	if err := pool.QueryRow(ctx, `select settings->'replay_migration' from instance_settings where id`).Scan(&raw); err != nil {
		return nil, fmt.Errorf("load replay migration request: %w", err)
	}
	return replay.OpenMoveRequest(secretKey, raw)
}

func replaySpillDir(dataDir string) string { return filepath.Join(dataDir, "replay-spill") }

// sortReplayParts runs before the server opens its storage. It gives the waiting parts
// of an older version, which had one folder for all storages, to the storage they were
// recorded for.
func sortReplayParts(ctx context.Context, pool *pgxpool.Pool, running replay.StorageSettings, environment config.ReplayEnv, dataDir string, secretKey []byte) error {
	move, err := loadReplayMove(ctx, pool, secretKey)
	if err != nil {
		return err // the parts stay where they are until the owner is known
	}
	var owner *replay.S3Settings
	if running.Backend.V == "s3" {
		owner = &running.S3.V
	}
	var used []string
	if move != nil && !move.Finished {
		source := replay.ResolveStorage(environment, dataDir, move.From)
		if source.Backend.V == "s3" {
			if dir, err := replay.SpillDir(replaySpillDir(dataDir), source.S3.V); err == nil {
				used = append(used, dir)
			}
			// Before the first restart with the new storage, all parts are of the old one.
			// A move that an older version has begun can have parts of both. With the new
			// storage they are in the right order: what the old one still has goes before.
			if owner == nil || !move.OldVersion {
				owner = &source.S3.V
			}
		}
		if move.OldVersion {
			slog.WarnContext(ctx, "an older version has begun to move the recordings, and this one goes on: a recording that was going on during the first part of the move can be incomplete")
		}
	}
	if owner != nil {
		if err := replay.TakeSharedSpills(replaySpillDir(dataDir), *owner); err != nil {
			return err
		}
	}
	if running.Backend.V == "s3" {
		if dir, err := replay.SpillDir(replaySpillDir(dataDir), running.S3.V); err == nil {
			used = append(used, dir)
		}
	}
	others, folders, err := replay.OtherSpills(replaySpillDir(dataDir), used...)
	if err == nil && others > 0 {
		slog.WarnContext(ctx, "parts of recordings wait for a storage that is no longer used; they are uploaded if the server uses it again", "files", others, "folders", folders)
	}
	return err
}

// withOldReplayStore returns a store that also knows the storage before this one, while
// files may still be there. Without a request it returns the store as it is.
func withOldReplayStore(ctx context.Context, pool *pgxpool.Pool, running replay.StorageSettings, store replay.BlobStore, environment config.ReplayEnv, dataDir string, secretKey []byte) (replay.BlobStore, error) {
	move, err := loadReplayMove(ctx, pool, secretKey)
	if err != nil && move != nil {
		slog.ErrorContext(ctx, "the old storage of the recordings cannot be used, so nothing that may be there can be moved or deleted", "error", err)
		return replay.NewMovingStore(pool, move, store, func() (replay.BlobStore, error) { return nil, err }), nil
	}
	if err != nil {
		return nil, err
	}
	if !move.NeedsOld() {
		return store, nil
	}
	source := replay.ResolveStorage(environment, dataDir, move.From)
	destination := replay.ResolveStorage(environment, dataDir, move.To)
	// Before the restart, this server still writes to the old place, and what it writes
	// after the move of a file would be left there.
	if !replay.MoveUses(running, source, destination) {
		return store, nil
	}
	if same, err := replay.SameAsNew(source, destination); err == nil && same {
		return store, nil // the job ends the request
	}
	return replay.NewMovingStore(pool, move, store, func() (replay.BlobStore, error) {
		if same, err := replay.SameAsNew(source, destination); err != nil {
			return nil, fmt.Errorf("it is not known whether the new place is another one: %w", err)
		} else if same {
			return nil, replay.ErrSamePlace
		}
		return openReplayStore(source, dataDir)
	}), nil
}

// noteReplayStorage compares the storage that the server starts with to the one of the start
// before, see replay.StartedStorage. A disk or a database that does not answer ends it.
func noteReplayStorage(ctx context.Context, data *store.Store, started replay.StartedStorage) error {
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	stored, err := store.ReplayStorageAtStart(ctx, data)
	if err != nil {
		return err
	}
	disks, cancelDisks := context.WithTimeout(ctx, 10*time.Second)
	defer cancelDisks()
	if err := started.Resolve(disks, replay.StartState{Storage: stored.Storage, Move: stored.Move, Left: stored.Left, Used: stored.Used}); err != nil {
		return err
	}
	unconfirmed, byHand, endsMove := 0, "", false
	err = store.StartReplayStorage(ctx, data, func(stored store.ReplayStorageState) (*store.ReplayStorageStart, error) {
		change, err := started.Change(replay.StartState{Storage: stored.Storage, Move: stored.Move, Left: stored.Left, Used: stored.Used}, time.Now())
		if err != nil || change == nil {
			return nil, err
		}
		unconfirmed, byHand, endsMove = change.Unconfirmed, change.ByHand, change.EndsMove
		return &store.ReplayStorageStart{
			Left: change.Left, Used: change.Used, Notes: change.Marker, EndsMove: change.EndsMove,
			Again: replay.LeftAudit(started.MasterKey, change.Again), New: replay.LeftAudit(started.MasterKey, change.Added),
		}, nil
	})
	if err == nil && unconfirmed > 0 {
		slog.WarnContext(ctx, "the server started with another storage for recordings than before, without a change in the dashboard, or the storage has lost its ID: "+
			"nothing is deleted in the storages used before until an administrator confirms them", "storages", unconfirmed)
	}
	if err == nil && endsMove {
		slog.WarnContext(ctx, "ended the move of the recordings, because the environment sets the storage now: the files that are not moved stay in the old one, which is on the list of the storages used before")
	}
	if err == nil && byHand != "" {
		slog.WarnContext(ctx, "the folder for recordings of the last start is gone or empty, so its files count as moved by hand to the one in use. "+
			"If its disk is only not mounted, files remain there, and nothing is deleted in them: mount it, and start the server with that folder again", "folder", byHand)
	}
	if err != nil {
		return err
	}
	earlier, err := store.NoteEarlierReplayStorages(ctx, data, func(stored store.ReplayStorageState, place string) bool {
		return replay.KnownPlace(started.MasterKey, replay.StartState{Move: stored.Move, Left: stored.Left}, started.Running, func(from replay.StoredStorage) replay.StorageSettings {
			return replay.MovedFrom(started.Env, started.DataDir, from)
		}, place)
	})
	if err != nil {
		slog.WarnContext(ctx, "it is not known whether an earlier version has left storages for recordings", "error", err)
	}
	if len(earlier) > 0 {
		slog.WarnContext(ctx, "an earlier version has left storages for recordings, and deletions do not reach them: add or dismiss them in the replay storage settings", "storages", len(earlier))
	}
	return nil
}

// runReplayMigration moves the files to the storage of the settings, once this server
// runs with it.
func runReplayMigration(ctx context.Context, pool *pgxpool.Pool, store replay.BlobStore, environment config.ReplayEnv, dataDir string, secretKey []byte) error {
	move, err := loadReplayMove(ctx, pool, secretKey)
	if err != nil || !move.NeedsOld() {
		return err
	}
	source := replay.ResolveStorage(environment, dataDir, move.From)
	destination := replay.ResolveStorage(environment, dataDir, move.To)
	same, err := replay.SameAsNew(source, destination)
	if err != nil {
		return fmt.Errorf("the recordings are not moved, because it is not known whether the new place is another one: %w", err)
	}
	if same {
		slog.WarnContext(ctx, "ended the move of the recordings without touching a file: the new place is the same as the old one, or one is inside the other")
		return replay.EndMove(ctx, pool, move)
	}
	moving, ok := store.(*replay.MovingStore)
	if !ok {
		return nil // the server uses the new storage after a restart
	}
	if err := moving.Move(ctx); errors.Is(err, replay.ErrSamePlace) {
		slog.WarnContext(ctx, "ended the move of the recordings without touching a file: the new storage shows the files of the old one")
		return replay.EndMove(ctx, pool, move)
	} else if err != nil {
		return err
	}
	return endFinishedMove(ctx, pool)
}

// endFinishedMove removes the request of a move that is done. With files left behind it stays:
// what is deleted later is deleted there too. One that an older version finished stays as well:
// it runs again, and until then only the request knows the old storage.
func endFinishedMove(ctx context.Context, pool *pgxpool.Pool) error {
	_, err := pool.Exec(ctx, `
		update instance_settings set settings=settings-'replay_migration', updated_at=now()
		where id and settings->'replay_migration'->'left' is null
		  and jsonb_path_exists(settings->'replay_migration', 'strict $ ? (@.complete == true && @.version >= $version)', jsonb_build_object('version', $1::int))`, replay.MoveVersion)
	return err
}

func eraseDeletedSites(ctx context.Context, pool *pgxpool.Pool, replayStore replay.BlobStore, now time.Time) error {
	siteIDs, err := store.SitesDueForErasure(ctx, pool, now)
	if err != nil {
		return err
	}
	var claimed []int32
	var failed error
	for _, siteID := range siteIDs {
		ok, err := store.ClaimSiteErasure(ctx, pool, siteID, now)
		if ok {
			claimed = append(claimed, siteID)
		}
		failed = errors.Join(failed, err)
	}
	failed = errors.Join(failed, eraseSites(ctx, pool, replayStore, claimed, now, true))
	if ctx.Err() != nil {
		return failed
	}
	orgIDs, err := store.OrgsDueForErasure(ctx, pool, now)
	if err != nil {
		return errors.Join(failed, err)
	}
	failed = errors.Join(failed, eraseOrganizations(ctx, pool, orgIDs, now))
	if ctx.Err() != nil || len(siteIDs) == 0 && len(orgIDs) == 0 {
		return failed
	}
	return errors.Join(failed, eraseReleaseData(ctx, pool, replayStore))
}

// eraseAtShutdown goes on with the erase of deleted projects for a short time. The next
// start does the rest.
func eraseAtShutdown(pool *pgxpool.Pool, replayStore replay.BlobStore, now time.Time, limit time.Duration) error {
	ctx, cancel := context.WithTimeout(context.Background(), limit)
	defer cancel()
	err := eraseDeletedSites(ctx, pool, replayStore, now)
	if err != nil && ctx.Err() != nil {
		slog.Warn("the erase of deleted projects goes on after the next start", "error", err)
		return nil
	}
	return err
}

const (
	eraseBatch           = 10_000
	erasePause           = 10 * time.Millisecond
	eraseShutdownTimeout = 10 * time.Second
	leftoversPeriod      = 10 * time.Minute
)

// eraseAgain is when the server looks again for rows of an erased project: soon, for what
// was on its way, and later for what had to wait. A look reads some large tables
// completely, so there are only these.
var eraseAgain = []time.Duration{10 * time.Minute, 2 * time.Hour, 48 * time.Hour}

// eraseSites erases projects and marks those that are finished. The first erase of a
// project is not finished before the storage for recordings has answered: if only that is
// missing, a repeat asks the storage first and does not read the tables before it answers.
// These projects come last, because the storage can take minutes to answer. A later erase
// is finished without it, and eraseLeftovers goes on with the recordings alone.
func eraseSites(ctx context.Context, pool *pgxpool.Pool, replayStore replay.BlobStore, siteIDs []int32, now time.Time, first bool) error {
	if !first || len(siteIDs) == 0 {
		return eraseSiteRows(ctx, pool, replayStore, siteIDs, now, first, false)
	}
	waiting, err := store.SitesWaitingForRecordings(ctx, pool, siteIDs, retention.EraseVersion)
	if err != nil {
		return err
	}
	siteIDs = slices.DeleteFunc(slices.Clone(siteIDs), func(id int32) bool { return slices.Contains(waiting, id) })
	failed := eraseSiteRows(ctx, pool, replayStore, siteIDs, now, first, false)
	var answered []int32
	for _, siteID := range waiting {
		if err := eraseSiteRecordings(ctx, pool, replayStore, siteID); err != nil {
			failed = errors.Join(failed, fmt.Errorf("erase project %d: %w", siteID, err))
			continue
		}
		answered = append(answered, siteID)
	}
	return errors.Join(failed, eraseSiteRows(ctx, pool, replayStore, answered, now, first, true))
}

// eraseSiteRows erases the rows of projects and then, unless that is done, their recordings.
func eraseSiteRows(ctx context.Context, pool *pgxpool.Pool, replayStore replay.BlobStore, siteIDs []int32, now time.Time, first, recordingsDone bool) error {
	if len(siteIDs) == 0 {
		return nil
	}
	var failed error
	// The database first: it holds the access to other services, and an error of the
	// storage for recordings must not keep that.
	all := retention.EraseProjects(ctx, pool, siteIDs, eraseBatch, erasePause)
	for _, siteID := range siteIDs {
		if ctx.Err() != nil {
			return errors.Join(failed, ctx.Err())
		}
		err := all
		if err != nil && len(siteIDs) > 1 { // which of them has the error?
			err = retention.EraseProjects(ctx, pool, []int32{siteID}, eraseBatch, erasePause)
		}
		var recordings error
		if !recordingsDone {
			recordings = eraseSiteRecordings(ctx, pool, replayStore, siteID)
		}
		err = errors.Join(err, storageusage.NewStore(pool).EraseSite(ctx, siteID))
		switch {
		case err != nil:
		case recordings != nil && first:
			err = store.MarkWaitingForRecordings(ctx, pool, siteID, retention.EraseVersion)
		default:
			err = store.MarkSiteErased(ctx, pool, siteID, now, retention.EraseVersion)
			if err == nil && recordings == nil {
				err = store.MarkRecordingsErased(ctx, pool, siteID)
			}
		}
		if err = errors.Join(err, recordings); err != nil {
			failed = errors.Join(failed, fmt.Errorf("erase project %d: %w", siteID, err))
		}
	}
	return failed
}

func eraseSiteRecordings(ctx context.Context, pool *pgxpool.Pool, replayStore replay.BlobStore, siteID int32) error {
	if replayStore == nil {
		return nil
	}
	return replay.EraseSite(ctx, pool, replayStore, siteID)
}

// eraseOrganizations erases organizations whose projects are already erased.
func eraseOrganizations(ctx context.Context, pool *pgxpool.Pool, orgIDs []int64, now time.Time) error {
	if len(orgIDs) == 0 {
		return nil
	}
	all := retention.EraseOrganizations(ctx, pool, orgIDs, eraseBatch, erasePause)
	var failed error
	for _, orgID := range orgIDs {
		if ctx.Err() != nil {
			return errors.Join(failed, ctx.Err())
		}
		err := all
		if err != nil && len(orgIDs) > 1 { // which of them has the error?
			err = retention.EraseOrganizations(ctx, pool, []int64{orgID}, eraseBatch, erasePause)
		}
		if err == nil {
			err = store.MarkOrgErased(ctx, pool, orgID, now)
		}
		if err != nil {
			failed = errors.Join(failed, fmt.Errorf("erase organization %d: %w", orgID, err))
		}
	}
	return failed
}

// eraseLeftovers removes what erased projects and recently erased organizations still have:
// rows that an earlier release left, and rows and files that were written during the erase.
// If the storage for recordings does not answer, it looks for them again each time, until
// it does. Those that are deleted and not yet erased are not touched.
func eraseLeftovers(ctx context.Context, pool *pgxpool.Pool, replayStore replay.BlobStore, now time.Time) error {
	erased, err := store.ErasedSites(ctx, pool, retention.EraseVersion, now, eraseAgain...)
	if err != nil {
		return err
	}
	var withRows []int32
	for _, site := range erased {
		if site.Rows {
			withRows = append(withRows, site.ID)
		}
	}
	failed := eraseSites(ctx, pool, replayStore, withRows, now, false)
	for _, site := range erased {
		if site.Rows || ctx.Err() != nil {
			continue
		}
		err := eraseSiteRecordings(ctx, pool, replayStore, site.ID)
		if err == nil {
			err = store.MarkRecordingsErased(ctx, pool, site.ID)
		}
		if err != nil {
			failed = errors.Join(failed, fmt.Errorf("erase recordings of project %d: %w", site.ID, err))
		}
	}
	if ctx.Err() != nil {
		return failed
	}
	return errors.Join(failed, eraseOrgLeftovers(ctx, pool, now, false))
}

// eraseOrgLeftovers does the same for organizations: often for the ones that were erased in
// the last days, and once a day for the old ones, of which there can be many.
func eraseOrgLeftovers(ctx context.Context, pool *pgxpool.Pool, now time.Time, old bool) error {
	orgIDs, err := retention.OrganizationsWithLeftovers(ctx, pool, now.Add(-72*time.Hour), old)
	if err != nil {
		return err
	}
	return eraseOrganizations(ctx, pool, orgIDs, now)
}

// eraseReleaseData removes the releases, commits, API keys and uploaded files of
// erased projects and organizations.
func eraseReleaseData(ctx context.Context, pool *pgxpool.Pool, blobs replay.BlobStore) error {
	return errors.Join(sentryapi.EraseReleaseData(ctx, pool), sentryapi.SweepErased(ctx, pool, blobs))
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
	return closePendingDays(ctx, registry, closed, now, due, func(ctx context.Context, siteID int32, day time.Time) (closer.Stats, error) {
		return closer.CloseDay(ctx, pool, []int32{siteID}, day)
	}, invalidators...)
}

func closePendingDays(
	ctx context.Context, registry sites.Registry, closed *closedDays, now time.Time,
	due map[time.Time][]int32, closeDay func(context.Context, int32, time.Time) (closer.Stats, error),
	invalidators ...func(int32),
) error {
	started := time.Now()
	days := make([]time.Time, 0, len(due))
	for day := range due {
		days = append(days, day)
	}
	sort.Slice(days, func(i, j int) bool { return days[i].Before(days[j]) })
	type job struct {
		site                    int32
		day, deadline, earliest time.Time
	}
	var jobs []job
	for _, day := range days {
		ids := due[day]
		slices.Sort(ids)
		for _, id := range slices.Compact(ids) {
			site, _ := registry.Site(id)
			deadline := closer.DueAt(day, site.TZ)
			jobs = append(jobs, job{site: id, day: day, deadline: started.Add(deadline.Sub(now))})
		}
	}
	// Civil day order need not be deadline order across time zones.
	var earliest time.Time
	for i := len(jobs) - 1; i >= 0; i-- {
		if earliest.IsZero() || jobs[i].deadline.Before(earliest) {
			earliest = jobs[i].deadline
		}
		jobs[i].earliest = earliest
	}
	var failed time.Time
	var failures []error
	for _, job := range jobs {
		siteID, day := job.site, job.day
		deadline := job.earliest
		if !failed.IsZero() && failed.Before(deadline) {
			deadline = failed
		}
		health.CloseLagSeconds.SetDue(deadline)
		stats, err := closeDay(ctx, siteID, day)
		if err != nil {
			if failed.IsZero() || job.deadline.Before(failed) {
				failed = job.deadline
			}
			wrapped := fmt.Errorf("close site %d day %s: %w", siteID, day.Format(time.DateOnly), err)
			slog.Error("close day failed", "site_id", siteID, "day", day.Format(time.DateOnly), "error", err)
			failures = append(failures, wrapped)
			continue
		}
		health.CloseDurationSeconds.Observe(stats.Duration.Seconds())
		closed.Mark([]int32{siteID}, day)
		if len(invalidators) > 0 && invalidators[0] != nil {
			invalidators[0](siteID)
		}
	}
	health.CloseLagSeconds.SetDue(failed)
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
	var final []string
	for day := from; !day.After(to); day = day.AddDate(0, 0, 1) {
		stats, err := closer.CloseDay(ctx, pool, []int32{int32(*siteID)}, day)
		if err != nil {
			return fmt.Errorf("close site %d day %s: %w", *siteID, day.Format(time.DateOnly), err)
		}
		if stats.Final > 0 {
			final = append(final, day.Format(time.DateOnly))
		}
	}
	if len(final) > 0 {
		return fmt.Errorf("not closed again: %s. The single visits of these days are removed, so their totals are final", strings.Join(final, ", "))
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

// startupCheckLimit is for the question which partitions exist, after a connection to the
// database may have fallen silent.
const startupCheckLimit = 10 * time.Second

// ensureStartupPartitions is the partition job at the start.
func ensureStartupPartitions(ctx context.Context, pool *pgxpool.Pool, now time.Time) error {
	return startWithoutNewPartitions(ctx, pool, now, ensureAllPartitions(ctx, pool, now, 13))
}

// startWithoutNewPartitions decides about a failure of that job. Another program can hold a
// lock on the tables for long, for example a backup, or a connection falls silent. The server
// then starts all the same if today and tomorrow have their partitions; the hourly job makes
// the others.
func startWithoutNewPartitions(ctx context.Context, pool *pgxpool.Pool, now time.Time, err error) error {
	if err == nil || ctx.Err() != nil || !db.IsPassing(err) {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, startupCheckLimit)
	defer cancel()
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
	slog.Warn("cannot create partitions now; those of today and tomorrow exist, and the hourly job tries again", "error", err)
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

type vitalsReader interface {
	Vitals(ctx context.Context, req api.VitalsRequest) (api.VitalsResponse, error)
}

// appQuerier builds the app read querier and lets the performance overview
// show the 75th percentile Web Vitals of a linked web site.
func appQuerier(pool *pgxpool.Pool, now func() time.Time, engine vitalsReader) *appquery.Querier {
	return appquery.New(pool, now).WithVitals(linkedVitals(engine))
}

func linkedVitals(engine vitalsReader) appquery.VitalsFunc {
	return func(ctx context.Context, siteID int32, f appquery.Filter) (*float64, *float64, *float64, error) {
		res, err := engine.Vitals(ctx, api.VitalsRequest{
			SiteId:    siteID,
			DateRange: api.DateRange{From: openapi_types.Date{Time: f.From}, To: openapi_types.Date{Time: f.To}},
		})
		if early := new(api.RawRangeError); errors.As(err, &early) {
			return nil, nil, nil, &appquery.VitalsRangeError{AvailableFrom: early.AvailableFrom}
		}
		if err != nil {
			return nil, nil, nil, err
		}
		return res.Overall.Lcp.P75, res.Overall.Inp.P75, res.Overall.Cls.P75, nil
	}
}
