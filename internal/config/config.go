package config

import (
	"encoding/base64"
	"errors"
	"fmt"
	"net"
	stdmail "net/mail"
	"net/netip"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"supermetry/internal/privacy"
)

const (
	defaultListen           = ":8787"
	defaultEventPath        = "/api/public/v1/events"
	defaultTrackerPath      = "/js/script.js"
	defaultQueueSize        = 65536
	defaultMaxOrgsPerUser   = 3
	defaultMaxSitesPerOrg   = 10
	defaultMaxGitHubRepos   = 5
	defaultDedupEntries     = 250000
	defaultFlushEvery       = time.Second
	defaultSessionFlush     = 10 * time.Second
	defaultQueryTimeout     = 10 * time.Second
	defaultIngestRateIP     = 1_000
	defaultIngestRateSite   = 5_000
	defaultIngestRateGlobal = 10_000
	defaultHTTPReadTimeout  = 30 * time.Second
	defaultHTTPWriteTimeout = 60 * time.Second
	minDatabaseConns        = 2
	maxDatabaseConns        = 200
	defaultSignup           = "invite"
	defaultSMTPPort         = 587
	defaultDataDir          = "./data"
	defaultMaxMind          = "GeoLite2-City,GeoLite2-ASN"
	defaultHomepageURL      = "https://supermetry.com"
	// defaultRetentionDays is what the site form offered before the setting existed.
	defaultRetentionDays = 30
)

// Realtime stream limits: the instance default is the level the load test covers.
const (
	defaultRealtimeMaxStreams     = 1000
	defaultRealtimeStreamsPerUser = 6
)

var allowedMaxMindEditions = map[string]bool{
	"GeoLite2-City":    true,
	"GeoLite2-ASN":     true,
	"GeoLite2-Country": true,
}

type SMTP struct {
	Host string
	Port int
	User string
	Pass string
	From string
	// StartTLS upgrades a plaintext connection with STARTTLS (port 587).
	StartTLS bool
	// ImplicitTLS wraps the connection in TLS from the first byte (SMTPS,
	// port 465). It takes precedence over StartTLS. With both false the
	// connection stays plaintext and authentication is refused.
	ImplicitTLS bool
	// Hello is the host name the client announces in EHLO (a real name, not
	// "localhost": some providers delay mail from clients that say localhost).
	// SUPERMETRY_SMTP_HELO, else the host of SUPERMETRY_BASE_URL, else the
	// domain of the sender address.
	Hello string
}

type Config struct {
	Tracking      TrackingMode
	TrackingPaths privacy.PathPolicy
	DatabaseURL   string
	Listen        string
	BaseURL       string
	HomepageURL   string
	// SupportURL is an optional help link (https or mailto) shown on error pages. Empty hides it.
	SupportURL string
	// DefaultRetentionDays preselects raw-event retention for new sites (7, 30, 90, 365, or 0 for forever).
	DefaultRetentionDays int
	// RetentionForever offers the "keep forever" retention. When false the API rejects retention_days 0.
	RetentionForever bool
	// Managed marks an instance run by an operator: the in-app instance administration is hidden
	// and in-app updates are refused.
	Managed              bool
	BadgeBranding        bool
	OpenCounters         bool
	OpenCounterBlocklist string
	EventPath            string
	TrackerPath          string
	// NeutralPaths makes per-site scripts loaded straight from BaseURL send to
	// /e/<site> instead of the classic intake paths (SUPERMETRY_NEUTRAL_PATHS,
	// default on). The /e/ routes are served either way.
	NeutralPaths      bool
	GeoIPPath         string
	DataDir           string
	MaxMindAccountID  string
	MaxMindLicenseKey string
	MaxMindEditions   []string
	SitesFile         string
	QueueSize         int
	// MaxOrgsPerUser and MaxSitesPerOrg limit what a user who is not an instance
	// admin may create. Instance admins are unlimited.
	MaxOrgsPerUser int
	MaxSitesPerOrg int
	// MaxGitHubReposPerOrg is how many GitHub repositories one organization may
	// track for star history unless the organization has its own limit.
	MaxGitHubReposPerOrg  int
	DedupEntries          int
	FlushEvery            time.Duration
	SessionFlush          time.Duration
	QueryTimeout          time.Duration
	IngestRateIP          int
	SentryIPPerMin        int   // Sentry-compatible intake: requests per minute per client IP
	SentryMaxInflight     int   // Sentry-compatible intake: bodies read and parsed at once
	SpansPerMin           int   // spans accepted per project per minute (token bucket)
	ElectronSymbols       bool  // fetch Electron's public symbols for native crashes (SUPERMETRY_ELECTRON_SYMBOLS, default on)
	RemoteSymbolsMB       int   // byte cap of the global remote symbol cache in MiB (SUPERMETRY_REMOTE_SYMBOLS_MB, default 4096)
	SentryFilterLocalhost bool  // drop Sentry events whose request URL is localhost; off by default so local trials show events
	AppSpikePerMin        int   // Sentry-compatible intake: events per minute per app site
	SymbolicateWorkers    int   // source map symbolication workers
	SymbolicateCacheMB    int   // parsed source map cache budget, MiB
	MinidumpInflightMB    int   // raw minidump bytes queued or in process at once, MiB
	SentryAPIIPPerMin     int   // Sentry-compatible upload API (/api/0/): requests per minute per client IP
	SentryAPITokenPerMin  int   // Sentry-compatible upload API: requests per minute per API token
	SentryOrgCapBytes     int64 // Sentry-compatible upload API: stored source map and debug file bytes per organization
	DIFMaxMB              int   // largest accepted debug file, MiB (parsed in memory, so peak RAM is about this)
	SymcacheDiskMB        int   // on-disk native symbol cache budget under <DataDir>/symcache, MiB
	IngestRateSite        int
	IngestRateGlobal      int
	HTTPReadTimeout       time.Duration
	HTTPWriteTimeout      time.Duration
	AdminAPIKey           string
	MetricsToken          string
	TrustedProxies        []netip.Prefix
	CSPMode               string // enforce (default), report-only or off
	CSPExtra              string // extra CSP sources, "directive src src; directive src"
	SecretKey             []byte
	Signup                string
	SMTP                  SMTP
	AllowPrivateWebhooks  bool
	// AllowPrivateExportEndpoints lets scheduled exports write to private or
	// loopback S3 endpoints (a local MinIO) and plain HTTP.
	AllowPrivateExportEndpoints bool
	Replay                      ReplayEnv
	// OIDC is the server's sign-in provider; nil when none is configured.
	OIDC *OIDC

	// SearchConsoleClientID and SearchConsoleClientSecret enable the Google
	// Search Console integration; it stays hidden while either is empty.
	SearchConsoleClientID     string
	SearchConsoleClientSecret string
	// GA4OAuthClientID and GA4OAuthClientSecret enable importing from the
	// Google Analytics Data API; the GA4 pull endpoints answer "not
	// configured" while either is empty.
	GA4OAuthClientID     string
	GA4OAuthClientSecret string
	E2ELoginLimit        int
	IngestDiag           bool
	ReferrerSpamFile     string
	TombstonePoll        time.Duration
	RouteHitsFile        string

	// RealtimeStream serves live updates at /api/private/realtime/stream
	// (SUPERMETRY_REALTIME_STREAM, default on). The limits bound open streams
	// in this process.
	RealtimeStream         bool
	RealtimeMaxStreams     int
	RealtimeStreamsPerUser int
}

// OIDC configures sign-in through an OpenID Connect provider.
type OIDC struct {
	Issuer       string
	ClientID     string
	ClientSecret string
	Name         string // shown as "Continue with ..."
	// AllowPrivate accepts a provider in a private network, there also over
	// plain HTTP.
	AllowPrivate bool
	// ProviderMFA says that the provider enforces a second factor, so the
	// server asks for its own no more at such a sign-in.
	ProviderMFA     bool
	SessionLifetime time.Duration
	// PasswordSignInOff leaves the provider as the only way to sign in.
	PasswordSignInOff bool
}

const maxOIDCName = 40

func parseOIDC(getenv func(string) string) (*OIDC, error) {
	c := OIDC{
		Issuer:       strings.TrimSpace(getenv("SUPERMETRY_OIDC_ISSUER")),
		ClientID:     strings.TrimSpace(getenv("SUPERMETRY_OIDC_CLIENT_ID")),
		ClientSecret: getenv("SUPERMETRY_OIDC_CLIENT_SECRET"),
		Name:         strings.TrimSpace(getenv("SUPERMETRY_OIDC_NAME")),

		SessionLifetime: 24 * time.Hour,
	}
	var errs []error
	if c.Name == "" {
		c.Name = "SSO"
	}
	if utf8.RuneCountInString(c.Name) > maxOIDCName || !utf8.ValidString(c.Name) ||
		strings.ContainsFunc(c.Name, func(r rune) bool { return !unicode.IsPrint(r) }) {
		errs = append(errs, fmt.Errorf("SUPERMETRY_OIDC_NAME must be at most %d printable characters", maxOIDCName))
	}
	parseOptionalBool(getenv("SUPERMETRY_ALLOW_PRIVATE_OIDC"), "SUPERMETRY_ALLOW_PRIVATE_OIDC", &c.AllowPrivate, &errs)
	switch getenv("SUPERMETRY_OIDC_MFA") {
	case "", "local":
	case "provider":
		c.ProviderMFA = true
	default:
		errs = append(errs, errors.New("SUPERMETRY_OIDC_MFA must be local or provider"))
	}
	if raw := getenv("SUPERMETRY_OIDC_SESSION_HOURS"); raw != "" {
		hours, err := strconv.Atoi(raw)
		if err != nil || hours < 1 || hours > 720 {
			errs = append(errs, errors.New("SUPERMETRY_OIDC_SESSION_HOURS must be between 1 and 720"))
		}
		c.SessionLifetime = time.Duration(hours) * time.Hour
	}
	passwordSignIn := true
	parseOptionalBool(getenv("SUPERMETRY_PASSWORD_SIGNIN"), "SUPERMETRY_PASSWORD_SIGNIN", &passwordSignIn, &errs)
	c.PasswordSignInOff = !passwordSignIn
	off := c.Issuer == "" && c.ClientID == "" && c.ClientSecret == ""
	if !off && (c.Issuer == "" || c.ClientID == "" || c.ClientSecret == "") {
		errs = append(errs, errors.New("SUPERMETRY_OIDC_ISSUER, _CLIENT_ID and _CLIENT_SECRET must all be set together"))
	}
	if off && c.PasswordSignInOff {
		errs = append(errs, errors.New("SUPERMETRY_PASSWORD_SIGNIN=false needs a sign-in provider: set SUPERMETRY_OIDC_ISSUER, _CLIENT_ID and _CLIENT_SECRET"))
	}
	if len(errs) > 0 || off {
		return nil, errors.Join(errs...)
	}
	return &c, nil
}

type ReplayEnv struct {
	Enabled    bool
	Mask       *bool
	SampleRate *int
	Retention  *int
	QuotaBytes *int64
	Dir        string
	S3         *S3Env
}

type S3Env struct {
	Endpoint  string
	Bucket    string
	Region    string
	AccessKey string
	SecretKey string
	Prefix    string
}

// Load accepts value-only lookup functions. Use LoadLookup for process settings
// so explicitly empty tracking values cannot be mistaken for absent values.
func Load(getenv func(string) string) (Config, error) {
	return LoadLookup(func(key string) (string, bool) { value := getenv(key); return value, value != "" })
}

// LocalBaseURLPortMismatch reports a loopback URL whose explicit/default HTTP
// port differs from the configured server listen port.
func LocalBaseURLPortMismatch(baseURL, listen string) bool {
	u, err := url.Parse(baseURL)
	if err != nil || u.Hostname() == "" {
		return false
	}
	ip := net.ParseIP(u.Hostname())
	if !strings.EqualFold(u.Hostname(), "localhost") && (ip == nil || !ip.IsLoopback()) {
		return false
	}
	urlPort := u.Port()
	if urlPort == "" {
		if u.Scheme == "https" {
			urlPort = "443"
		} else {
			urlPort = "80"
		}
	}
	_, listenPort, err := net.SplitHostPort(listen)
	if err != nil {
		listenPort = strings.TrimPrefix(listen, ":")
	}
	return listenPort != "" && urlPort != listenPort
}

// LoadLookup preserves environment presence, including explicitly empty values.
func LoadLookup(lookup func(string) (string, bool)) (Config, error) {
	getenv := func(key string) string { value, _ := lookup(key); return value }
	tracking, trackingErr := ParseTrackingMode(lookup(TrackingModeEnv))
	trackingPaths, trackingPathsErr := ParseTrackingPublicPaths(lookup(TrackingPublicPathsEnv))
	geo, geoErr := LoadGeoIP(getenv)
	var errs []error
	c := Config{
		Tracking:             tracking,
		TrackingPaths:        trackingPaths,
		DatabaseURL:          databaseURL(getenv),
		Listen:               valueOrDefault(getenv("SUPERMETRY_LISTEN"), defaultListen),
		BaseURL:              getenv("SUPERMETRY_BASE_URL"),
		HomepageURL:          valueOrDefault(getenv("SUPERMETRY_HOMEPAGE_URL"), defaultHomepageURL),
		SupportURL:           strings.TrimSpace(getenv("SUPERMETRY_SUPPORT_URL")),
		DefaultRetentionDays: defaultRetentionDays,
		RetentionForever:     true,
		BadgeBranding:        true,
		OpenCounterBlocklist: strings.TrimSpace(getenv("SUPERMETRY_OPEN_COUNTER_BLOCKLIST")),
		EventPath:            valueOrDefault(getenv("SUPERMETRY_EVENT_PATH"), defaultEventPath),
		TrackerPath:          valueOrDefault(getenv("SUPERMETRY_TRACKER_PATH"), defaultTrackerPath),
		NeutralPaths:         true,
		GeoIPPath:            geo.GeoIPPath,
		DataDir:              geo.DataDir,
		MaxMindAccountID:     geo.MaxMindAccountID,
		MaxMindLicenseKey:    geo.MaxMindLicenseKey,
		MaxMindEditions:      geo.MaxMindEditions,
		SitesFile:            getenv("SUPERMETRY_SITES_FILE"),
		QueueSize:            defaultQueueSize,
		MaxOrgsPerUser:       defaultMaxOrgsPerUser,
		MaxSitesPerOrg:       defaultMaxSitesPerOrg,
		MaxGitHubReposPerOrg: defaultMaxGitHubRepos,
		DedupEntries:         defaultDedupEntries,
		FlushEvery:           defaultFlushEvery,
		SessionFlush:         defaultSessionFlush,
		QueryTimeout:         defaultQueryTimeout,
		IngestRateIP:         defaultIngestRateIP,
		AppSpikePerMin:       600,
		SentryIPPerMin:       600,
		SentryMaxInflight:    32,
		ElectronSymbols:      true,
		RemoteSymbolsMB:      4096,
		SpansPerMin:          60000,
		SentryAPIIPPerMin:    600,
		SentryAPITokenPerMin: 300,
		SentryOrgCapBytes:    5 << 30,
		SymbolicateWorkers:   2,
		SymbolicateCacheMB:   256,
		MinidumpInflightMB:   128,
		DIFMaxMB:             512,
		SymcacheDiskMB:       2048,
		IngestRateSite:       defaultIngestRateSite,
		IngestRateGlobal:     defaultIngestRateGlobal,
		HTTPReadTimeout:      defaultHTTPReadTimeout,
		HTTPWriteTimeout:     defaultHTTPWriteTimeout,
		AdminAPIKey:          getenv("SUPERMETRY_ADMIN_API_KEY"),
		MetricsToken:         getenv("SUPERMETRY_METRICS_TOKEN"),
		Signup:               valueOrDefault(getenv("SUPERMETRY_SIGNUP"), defaultSignup),
		AllowPrivateWebhooks: false,
		IngestDiag:           getenv("SUPERMETRY_INGEST_DIAG") == "1",
		ReferrerSpamFile:     strings.TrimSpace(getenv("SUPERMETRY_REFERRER_SPAM_FILE")),
		RouteHitsFile:        getenv("SUPERMETRY_ROUTE_HITS"),
		SMTP: SMTP{
			Host:     getenv("SUPERMETRY_SMTP_HOST"),
			Port:     defaultSMTPPort,
			User:     getenv("SUPERMETRY_SMTP_USER"),
			Pass:     getenv("SUPERMETRY_SMTP_PASS"),
			From:     getenv("SUPERMETRY_SMTP_FROM"),
			StartTLS: true,
		},

		RealtimeStream:         true,
		RealtimeMaxStreams:     defaultRealtimeMaxStreams,
		RealtimeStreamsPerUser: defaultRealtimeStreamsPerUser,
	}
	if raw := getenv("SUPERMETRY_E2E_LOGIN_LIMIT"); raw != "" {
		value, err := strconv.Atoi(raw)
		if err != nil || value < 1 {
			errs = append(errs, errors.New("SUPERMETRY_E2E_LOGIN_LIMIT must be a positive integer"))
		} else {
			c.E2ELoginLimit = value
		}
	}
	if raw := getenv("SUPERMETRY_TOMBSTONE_POLL"); raw != "" {
		value, err := time.ParseDuration(raw)
		if err != nil || value <= 0 {
			errs = append(errs, errors.New("SUPERMETRY_TOMBSTONE_POLL must be a positive duration"))
		} else {
			c.TombstonePoll = value
		}
	}
	if trackingPathsErr != nil {
		errs = append(errs, trackingPathsErr)
	}
	if trackingErr != nil {
		errs = append(errs, trackingErr)
	}
	if geoErr != nil {
		errs = append(errs, geoErr)
	}
	if c.DatabaseURL == "" {
		errs = append(errs, errors.New("SUPERMETRY_DATABASE_URL is required (or SUPERMETRY_DATABASE_HOST, with the user and password as separate settings)"))
	} else if err := validateURL(c.DatabaseURL, "SUPERMETRY_DATABASE_URL", nil); err != nil {
		errs = append(errs, err)
	} else if c.DatabaseURL, err = withMaxConns(c.DatabaseURL, getenv("SUPERMETRY_DATABASE_MAX_CONNS")); err != nil {
		errs = append(errs, err)
	}
	if c.BaseURL == "" {
		errs = append(errs, errors.New("SUPERMETRY_BASE_URL is required"))
	} else if err := validateURL(c.BaseURL, "SUPERMETRY_BASE_URL", map[string]bool{"http": true, "https": true}); err != nil {
		errs = append(errs, err)
	}
	if err := validateURL(c.HomepageURL, "SUPERMETRY_HOMEPAGE_URL", map[string]bool{"http": true, "https": true}); err != nil {
		errs = append(errs, err)
	}
	secretKey, err := base64.StdEncoding.Strict().DecodeString(getenv("SUPERMETRY_SECRET_KEY"))
	if err != nil {
		errs = append(errs, errors.New("SUPERMETRY_SECRET_KEY must be valid base64"))
	} else if len(secretKey) < 32 {
		errs = append(errs, errors.New("SUPERMETRY_SECRET_KEY must decode to at least 32 bytes"))
	} else {
		c.SecretKey = secretKey
	}
	if c.Signup != "invite" && c.Signup != "open" {
		errs = append(errs, errors.New("SUPERMETRY_SIGNUP must be invite or open"))
	}
	c.SearchConsoleClientID = getenv("SUPERMETRY_GSC_CLIENT_ID")
	c.SearchConsoleClientSecret = getenv("SUPERMETRY_GSC_CLIENT_SECRET")
	c.GA4OAuthClientID = getenv("SUPERMETRY_GA4_OAUTH_CLIENT_ID")
	c.GA4OAuthClientSecret = getenv("SUPERMETRY_GA4_OAUTH_CLIENT_SECRET")
	if raw := getenv("SUPERMETRY_ALLOW_PRIVATE_WEBHOOKS"); raw != "" {
		value, err := strconv.ParseBool(raw)
		if err != nil {
			errs = append(errs, errors.New("SUPERMETRY_ALLOW_PRIVATE_WEBHOOKS must be a boolean"))
		} else {
			c.AllowPrivateWebhooks = value
		}
	}
	parseOptionalBool(getenv("SUPERMETRY_ALLOW_PRIVATE_EXPORT_ENDPOINTS"), "SUPERMETRY_ALLOW_PRIVATE_EXPORT_ENDPOINTS", &c.AllowPrivateExportEndpoints, &errs)
	parseOptionalBool(getenv("SUPERMETRY_REPLAY_ENABLED"), "SUPERMETRY_REPLAY_ENABLED", &c.Replay.Enabled, &errs)
	if c.OIDC, err = parseOIDC(getenv); err != nil {
		errs = append(errs, err)
	}
	parseOptionalBool(getenv("SUPERMETRY_NEUTRAL_PATHS"), "SUPERMETRY_NEUTRAL_PATHS", &c.NeutralPaths, &errs)
	parseOptionalBool(getenv("SUPERMETRY_MANAGED"), "SUPERMETRY_MANAGED", &c.Managed, &errs)
	parseOptionalBool(getenv("SUPERMETRY_RETENTION_FOREVER"), "SUPERMETRY_RETENTION_FOREVER", &c.RetentionForever, &errs)
	if raw := strings.TrimSpace(getenv("SUPERMETRY_DEFAULT_RETENTION_DAYS")); raw != "" {
		value, err := strconv.Atoi(raw)
		if err != nil || !ValidRetentionDays(value) {
			errs = append(errs, errors.New("SUPERMETRY_DEFAULT_RETENTION_DAYS must be 7, 30, 90, 365 or 0 (keep forever)"))
		} else {
			c.DefaultRetentionDays = value
		}
	}
	if c.DefaultRetentionDays == 0 && !c.RetentionForever {
		errs = append(errs, errors.New("SUPERMETRY_RETENTION_FOREVER=false needs SUPERMETRY_DEFAULT_RETENTION_DAYS set to 7, 30, 90 or 365"))
	}
	if c.SupportURL != "" {
		if err := validateSupportURL(c.SupportURL); err != nil {
			errs = append(errs, err)
		}
	}
	parseOptionalBool(getenv("SUPERMETRY_BADGE_BRANDING"), "SUPERMETRY_BADGE_BRANDING", &c.BadgeBranding, &errs)
	parseOptionalBool(getenv("SUPERMETRY_REALTIME_STREAM"), "SUPERMETRY_REALTIME_STREAM", &c.RealtimeStream, &errs)
	parseOptionalBool(getenv("SUPERMETRY_OPEN_COUNTERS"), "SUPERMETRY_OPEN_COUNTERS", &c.OpenCounters, &errs)
	parseOptionalBoolPointer(getenv("SUPERMETRY_REPLAY_MASK"), "SUPERMETRY_REPLAY_MASK", &c.Replay.Mask, &errs)
	parseOptionalIntPointer(getenv("SUPERMETRY_REPLAY_SAMPLE_RATE"), "SUPERMETRY_REPLAY_SAMPLE_RATE", 0, 100, &c.Replay.SampleRate, &errs)
	parseOptionalIntPointer(getenv("SUPERMETRY_REPLAY_RETENTION_DAYS"), "SUPERMETRY_REPLAY_RETENTION_DAYS", 1, 365, &c.Replay.Retention, &errs)
	if raw := getenv("SUPERMETRY_REPLAY_QUOTA"); raw != "" {
		value, err := ParseSize(raw)
		if err != nil {
			errs = append(errs, fmt.Errorf("SUPERMETRY_REPLAY_QUOTA: %w", err))
		} else {
			c.Replay.QuotaBytes = &value
		}
	}
	c.Replay.Dir = getenv("SUPERMETRY_REPLAY_DIR")
	s3 := S3Env{
		Endpoint:  getenv("SUPERMETRY_REPLAY_S3_ENDPOINT"),
		Bucket:    getenv("SUPERMETRY_REPLAY_S3_BUCKET"),
		Region:    getenv("SUPERMETRY_REPLAY_S3_REGION"),
		AccessKey: getenv("SUPERMETRY_REPLAY_S3_ACCESS_KEY"),
		SecretKey: getenv("SUPERMETRY_REPLAY_S3_SECRET_KEY"),
		Prefix:    getenv("SUPERMETRY_REPLAY_S3_PREFIX"),
	}
	if raw := getenv("SUPERMETRY_REPLAY_S3_URL"); raw != "" {
		parsed, err := parseS3URL(raw)
		if err != nil {
			errs = append(errs, fmt.Errorf("SUPERMETRY_REPLAY_S3_URL: %w", err))
		} else {
			s3 = parsed
		}
	}
	// The prefix is optional. A partial S3 setup is an error rather than a
	// silent fall back to disk.
	required := []string{s3.Endpoint, s3.Bucket, s3.Region, s3.AccessKey, s3.SecretKey}
	set := 0
	for _, v := range required {
		if v != "" {
			set++
		}
	}
	switch {
	case set == len(required):
		c.Replay.S3 = &s3
	case set > 0 || s3.Prefix != "":
		errs = append(errs, errors.New("SUPERMETRY_REPLAY_S3_ENDPOINT, _BUCKET, _REGION, _ACCESS_KEY and _SECRET_KEY must all be set together"))
	}

	for name, path := range map[string]string{
		"SUPERMETRY_EVENT_PATH":   c.EventPath,
		"SUPERMETRY_TRACKER_PATH": c.TrackerPath,
	} {
		if !strings.HasPrefix(path, "/") {
			errs = append(errs, fmt.Errorf("%s must start with /", name))
		}
	}

	for _, limit := range []struct {
		name   string
		target *int
	}{
		{"SUPERMETRY_MAX_ORGS_PER_USER", &c.MaxOrgsPerUser},
		{"SUPERMETRY_MAX_SITES_PER_ORG", &c.MaxSitesPerOrg},
		{"SUPERMETRY_MAX_GITHUB_REPOS_PER_ORG", &c.MaxGitHubReposPerOrg},
		{"SUPERMETRY_REALTIME_MAX_STREAMS", &c.RealtimeMaxStreams},
		{"SUPERMETRY_REALTIME_STREAMS_PER_USER", &c.RealtimeStreamsPerUser},
	} {
		if raw := getenv(limit.name); raw != "" {
			value, err := strconv.Atoi(raw)
			if err != nil || value <= 0 {
				errs = append(errs, fmt.Errorf("%s must be a positive integer", limit.name))
			} else {
				*limit.target = value
			}
		}
	}
	if raw := getenv("SUPERMETRY_QUEUE_SIZE"); raw != "" {
		value, err := strconv.Atoi(raw)
		if err != nil || value <= 0 {
			errs = append(errs, fmt.Errorf("SUPERMETRY_QUEUE_SIZE must be a positive integer"))
		} else {
			c.QueueSize = value
		}
	}
	if raw := getenv("SUPERMETRY_DEDUP_ENTRIES"); raw != "" {
		value, err := strconv.Atoi(raw)
		if err != nil || value <= 0 {
			errs = append(errs, fmt.Errorf("SUPERMETRY_DEDUP_ENTRIES must be a positive integer"))
		} else {
			c.DedupEntries = value
		}
	}
	if raw := getenv("SUPERMETRY_SMTP_PORT"); raw != "" {
		value, err := strconv.Atoi(raw)
		if err != nil || value < 1 || value > 65535 {
			errs = append(errs, errors.New("SUPERMETRY_SMTP_PORT must be an integer from 1 to 65535"))
		} else {
			c.SMTP.Port = value
		}
	}
	startTLSRaw := strings.TrimSpace(getenv("SUPERMETRY_SMTP_STARTTLS"))
	if startTLSRaw != "" {
		value, err := strconv.ParseBool(startTLSRaw)
		if err != nil {
			errs = append(errs, errors.New("SUPERMETRY_SMTP_STARTTLS must be a boolean"))
		} else {
			c.SMTP.StartTLS = value
		}
	}
	// SUPERMETRY_SMTP_TLS picks the mode explicitly. Without it, the legacy
	// SUPERMETRY_SMTP_STARTTLS applies, and an unset pair on port 465 means
	// implicit TLS (SMTPS), which a STARTTLS client cannot speak anyway.
	switch mode := strings.ToLower(strings.TrimSpace(getenv("SUPERMETRY_SMTP_TLS"))); mode {
	case "":
		if startTLSRaw == "" && c.SMTP.Port == 465 {
			c.SMTP.StartTLS, c.SMTP.ImplicitTLS = false, true
		}
	case "starttls", "implicit", "none":
		wantStartTLS := mode == "starttls"
		if startTLSRaw != "" && c.SMTP.StartTLS != wantStartTLS && !(mode == "implicit" && !c.SMTP.StartTLS) {
			errs = append(errs, errors.New("SUPERMETRY_SMTP_TLS and SUPERMETRY_SMTP_STARTTLS disagree; set only SUPERMETRY_SMTP_TLS"))
			break
		}
		c.SMTP.StartTLS = wantStartTLS
		c.SMTP.ImplicitTLS = mode == "implicit"
	default:
		errs = append(errs, errors.New("SUPERMETRY_SMTP_TLS must be starttls, implicit or none"))
	}
	if c.SMTP.Host != "" && c.SMTP.User != "" && !c.SMTP.StartTLS && !c.SMTP.ImplicitTLS {
		errs = append(errs, errors.New("SUPERMETRY_SMTP_USER requires TLS: use SUPERMETRY_SMTP_TLS=starttls or implicit"))
	}
	if c.SMTP.Host != "" && c.SMTP.From == "" {
		errs = append(errs, errors.New("SUPERMETRY_SMTP_FROM is required when SUPERMETRY_SMTP_HOST is set"))
	}
	if raw := strings.TrimSpace(getenv("SUPERMETRY_SMTP_HELO")); raw != "" && !validHelloName(raw) {
		errs = append(errs, errors.New("SUPERMETRY_SMTP_HELO must be a host name"))
	} else {
		c.SMTP.Hello = SMTPHelloName(raw, c.BaseURL, c.SMTP.From)
	}

	parsePositiveDuration(getenv("SUPERMETRY_FLUSH_EVERY"), "SUPERMETRY_FLUSH_EVERY", &c.FlushEvery, &errs)
	parsePositiveDuration(getenv("SUPERMETRY_SESSION_FLUSH"), "SUPERMETRY_SESSION_FLUSH", &c.SessionFlush, &errs)
	parseDurationRange(getenv("SUPERMETRY_QUERY_TIMEOUT"), "SUPERMETRY_QUERY_TIMEOUT", time.Second, 5*time.Minute, &c.QueryTimeout, &errs)
	parsePositiveInt(getenv("SUPERMETRY_SENTRY_IP_PER_MIN"), "SUPERMETRY_SENTRY_IP_PER_MIN", &c.SentryIPPerMin, &errs)
	parseOptionalBool(getenv("SUPERMETRY_SENTRY_FILTER_LOCALHOST"), "SUPERMETRY_SENTRY_FILTER_LOCALHOST", &c.SentryFilterLocalhost, &errs)
	parsePositiveInt(getenv("SUPERMETRY_SENTRY_MAX_INFLIGHT"), "SUPERMETRY_SENTRY_MAX_INFLIGHT", &c.SentryMaxInflight, &errs)
	parseOptionalBool(getenv("SUPERMETRY_ELECTRON_SYMBOLS"), "SUPERMETRY_ELECTRON_SYMBOLS", &c.ElectronSymbols, &errs)
	parsePositiveInt(getenv("SUPERMETRY_REMOTE_SYMBOLS_MB"), "SUPERMETRY_REMOTE_SYMBOLS_MB", &c.RemoteSymbolsMB, &errs)
	parsePositiveInt(getenv("SUPERMETRY_SPANS_PER_MIN"), "SUPERMETRY_SPANS_PER_MIN", &c.SpansPerMin, &errs)
	parsePositiveInt(getenv("SUPERMETRY_SENTRY_API_IP_PER_MIN"), "SUPERMETRY_SENTRY_API_IP_PER_MIN", &c.SentryAPIIPPerMin, &errs)
	parsePositiveInt(getenv("SUPERMETRY_SENTRY_API_TOKEN_PER_MIN"), "SUPERMETRY_SENTRY_API_TOKEN_PER_MIN", &c.SentryAPITokenPerMin, &errs)
	if raw := getenv("SUPERMETRY_SENTRY_ORG_CAP"); raw != "" {
		if value, err := ParseSize(raw); err != nil || value <= 0 {
			errs = append(errs, fmt.Errorf("SUPERMETRY_SENTRY_ORG_CAP must be a positive size such as 5GB"))
		} else {
			c.SentryOrgCapBytes = value
		}
	}
	parsePositiveInt(getenv("SUPERMETRY_SYMBOLICATE_WORKERS"), "SUPERMETRY_SYMBOLICATE_WORKERS", &c.SymbolicateWorkers, &errs)
	parsePositiveInt(getenv("SUPERMETRY_SYMBOLICATE_CACHE_MB"), "SUPERMETRY_SYMBOLICATE_CACHE_MB", &c.SymbolicateCacheMB, &errs)
	parsePositiveInt(getenv("SUPERMETRY_MINIDUMP_INFLIGHT_MB"), "SUPERMETRY_MINIDUMP_INFLIGHT_MB", &c.MinidumpInflightMB, &errs)
	parsePositiveInt(getenv("SUPERMETRY_DIF_MAX_MB"), "SUPERMETRY_DIF_MAX_MB", &c.DIFMaxMB, &errs)
	parsePositiveInt(getenv("SUPERMETRY_SYMCACHE_DISK_MB"), "SUPERMETRY_SYMCACHE_DISK_MB", &c.SymcacheDiskMB, &errs)
	parsePositiveInt(getenv("SUPERMETRY_APP_SPIKE_PER_MIN"), "SUPERMETRY_APP_SPIKE_PER_MIN", &c.AppSpikePerMin, &errs)
	parsePositiveInt(getenv("SUPERMETRY_INGEST_RATE_IP"), "SUPERMETRY_INGEST_RATE_IP", &c.IngestRateIP, &errs)
	parsePositiveInt(getenv("SUPERMETRY_INGEST_RATE_SITE"), "SUPERMETRY_INGEST_RATE_SITE", &c.IngestRateSite, &errs)
	parsePositiveInt(getenv("SUPERMETRY_INGEST_RATE_GLOBAL"), "SUPERMETRY_INGEST_RATE_GLOBAL", &c.IngestRateGlobal, &errs)
	parsePositiveDuration(getenv("SUPERMETRY_HTTP_READ_TIMEOUT"), "SUPERMETRY_HTTP_READ_TIMEOUT", &c.HTTPReadTimeout, &errs)
	parsePositiveDuration(getenv("SUPERMETRY_HTTP_WRITE_TIMEOUT"), "SUPERMETRY_HTTP_WRITE_TIMEOUT", &c.HTTPWriteTimeout, &errs)
	switch mode := strings.ToLower(strings.TrimSpace(getenv("SUPERMETRY_CSP"))); mode {
	case "", "enforce":
		c.CSPMode = "enforce"
	case "report-only", "off":
		c.CSPMode = mode
	default:
		errs = append(errs, fmt.Errorf("SUPERMETRY_CSP must be enforce, report-only or off"))
	}
	c.CSPExtra = strings.TrimSpace(getenv("SUPERMETRY_CSP_EXTRA"))
	switch raw := strings.TrimSpace(getenv("SUPERMETRY_TRUSTED_PROXIES")); {
	case raw == "":
		// A proxy on the same host, LAN or Docker network connects from a
		// loopback or private address; trust those so the visitor's
		// X-Forwarded-For is used without extra setup. Public peers are never
		// trusted by default, so internet clients cannot spoof their address.
		c.TrustedProxies = defaultTrustedProxies()
	case raw == DockerGateway:
		gateway, err := loadDockerGateway()
		if err != nil {
			errs = append(errs, fmt.Errorf("SUPERMETRY_TRUSTED_PROXIES: %w", err))
		} else {
			c.TrustedProxies = []netip.Prefix{gateway}
		}
	case strings.EqualFold(raw, "none"):
	default:
		for _, item := range strings.Split(raw, ",") {
			proxy, err := parseTrustedProxy(strings.TrimSpace(item))
			if err != nil {
				errs = append(errs, fmt.Errorf("SUPERMETRY_TRUSTED_PROXIES: %w", err))
				continue
			}
			c.TrustedProxies = append(c.TrustedProxies, proxy)
		}
	}

	return c, errors.Join(errs...)
}

// LoadGeoIP loads only the settings needed by the geoip command. It does not
// require database or HTTP server configuration.
func LoadGeoIP(getenv func(string) string) (Config, error) {
	c := Config{
		GeoIPPath:         getenv("SUPERMETRY_GEOIP_PATH"),
		DataDir:           valueOrDefault(getenv("SUPERMETRY_DATA_DIR"), defaultDataDir),
		MaxMindAccountID:  getenv("SUPERMETRY_MAXMIND_ACCOUNT_ID"),
		MaxMindLicenseKey: getenv("SUPERMETRY_MAXMIND_LICENSE_KEY"),
		MaxMindEditions:   strings.Split(valueOrDefault(getenv("SUPERMETRY_MAXMIND_EDITIONS"), defaultMaxMind), ","),
	}
	var errs []error
	if (c.MaxMindAccountID == "") != (c.MaxMindLicenseKey == "") {
		errs = append(errs, errors.New("SUPERMETRY_MAXMIND_ACCOUNT_ID and SUPERMETRY_MAXMIND_LICENSE_KEY must both be set or both be empty"))
	}
	seenEditions := make(map[string]bool, len(c.MaxMindEditions))
	for index, edition := range c.MaxMindEditions {
		edition = strings.TrimSpace(edition)
		c.MaxMindEditions[index] = edition
		if !allowedMaxMindEditions[edition] || seenEditions[edition] {
			errs = append(errs, fmt.Errorf("SUPERMETRY_MAXMIND_EDITIONS contains invalid or duplicate edition %q", edition))
			continue
		}
		seenEditions[edition] = true
	}
	return c, errors.Join(errs...)
}

func defaultTrustedProxies() []netip.Prefix {
	raw := []string{"127.0.0.0/8", "::1/128", "10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16", "fc00::/7"}
	prefixes := make([]netip.Prefix, len(raw))
	for i, item := range raw {
		prefixes[i] = netip.MustParsePrefix(item)
	}
	return prefixes
}

func parseTrustedProxy(raw string) (netip.Prefix, error) {
	if prefix, err := netip.ParsePrefix(raw); err == nil {
		return prefix.Masked(), nil
	}
	addr, err := netip.ParseAddr(raw)
	if err != nil {
		return netip.Prefix{}, fmt.Errorf("%q is not an IP address or prefix", raw)
	}
	return netip.PrefixFrom(addr, addr.BitLen()), nil
}

func valueOrDefault(value, fallback string) string {
	if value == "" {
		return fallback
	}
	return value
}

// ValidRetentionDays reports whether days is a supported raw-event retention; 0 keeps events forever.
func ValidRetentionDays(days int) bool {
	switch days {
	case 0, 7, 30, 90, 365:
		return true
	}
	return false
}

func validateSupportURL(raw string) error {
	parsed, err := url.Parse(raw)
	if err == nil && parsed.Scheme == "mailto" && strings.Contains(parsed.Opaque, "@") {
		return nil
	}
	return validateURL(raw, "SUPERMETRY_SUPPORT_URL", map[string]bool{"http": true, "https": true})
}

func validateURL(raw, name string, schemes map[string]bool) error {
	parsed, err := url.Parse(raw)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return fmt.Errorf("%s must be a valid URL", name)
	}
	if schemes != nil && !schemes[parsed.Scheme] {
		return fmt.Errorf("%s must use http or https", name)
	}
	return nil
}

func parsePositiveDuration(raw, name string, target *time.Duration, errs *[]error) {
	if raw == "" {
		return
	}
	value, err := time.ParseDuration(raw)
	if err != nil || value <= 0 {
		*errs = append(*errs, fmt.Errorf("%s must be a positive duration", name))
		return
	}
	*target = value
}

func parseDurationRange(raw, name string, minimum, maximum time.Duration, target *time.Duration, errs *[]error) {
	if raw == "" {
		return
	}
	value, err := time.ParseDuration(raw)
	if err != nil || value < minimum || value > maximum {
		*errs = append(*errs, fmt.Errorf("%s must be a duration from %s to %s", name, minimum, maximum))
		return
	}
	*target = value
}

func parsePositiveInt(raw, name string, target *int, errs *[]error) {
	if raw == "" {
		return
	}
	value, err := strconv.Atoi(raw)
	if err != nil || value <= 0 || value > int(^uint(0)>>1)/2 {
		*errs = append(*errs, fmt.Errorf("%s must be a positive integer no greater than %d", name, int(^uint(0)>>1)/2))
		return
	}
	*target = value
}

func parseOptionalBool(raw, name string, target *bool, errs *[]error) {
	if raw == "" {
		return
	}
	value, err := strconv.ParseBool(raw)
	if err != nil {
		*errs = append(*errs, fmt.Errorf("%s must be a boolean", name))
		return
	}
	*target = value
}

func parseOptionalBoolPointer(raw, name string, target **bool, errs *[]error) {
	if raw == "" {
		return
	}
	value, err := strconv.ParseBool(raw)
	if err != nil {
		*errs = append(*errs, fmt.Errorf("%s must be a boolean", name))
		return
	}
	*target = &value
}

func parseOptionalIntPointer(raw, name string, minimum, maximum int, target **int, errs *[]error) {
	if raw == "" {
		return
	}
	value, err := strconv.Atoi(raw)
	if err != nil || value < minimum || value > maximum {
		*errs = append(*errs, fmt.Errorf("%s must be an integer from %d to %d", name, minimum, maximum))
		return
	}
	*target = &value
}

// ParseSize parses a positive binary size written with a B, KB, MB, GB or TB
// suffix. The short K, M, G and T suffixes are accepted as aliases.
func ParseSize(raw string) (int64, error) {
	value := strings.ToUpper(strings.TrimSpace(raw))
	if value == "" {
		return 0, errors.New("size must not be empty")
	}

	digitEnd := 0
	for digitEnd < len(value) && value[digitEnd] >= '0' && value[digitEnd] <= '9' {
		digitEnd++
	}
	if digitEnd == 0 {
		return 0, fmt.Errorf("invalid size %q", raw)
	}
	number, err := strconv.ParseInt(value[:digitEnd], 10, 64)
	if err != nil || number <= 0 {
		return 0, fmt.Errorf("invalid size %q", raw)
	}
	multipliers := map[string]int64{
		"B":  1,
		"K":  1 << 10,
		"KB": 1 << 10,
		"M":  1 << 20,
		"MB": 1 << 20,
		"G":  1 << 30,
		"GB": 1 << 30,
		"T":  1 << 40,
		"TB": 1 << 40,
	}
	multiplier, ok := multipliers[value[digitEnd:]]
	if !ok || number > int64(^uint64(0)>>1)/multiplier {
		return 0, fmt.Errorf("invalid size %q", raw)
	}
	return number * multiplier, nil
}

// parseS3URL reads https://ACCESS:SECRET@host/bucket/optional/prefix?region=r.
// Credentials are percent-decoded. The error never echoes the raw value.
func parseS3URL(raw string) (S3Env, error) {
	u, err := url.Parse(raw)
	if err != nil {
		return S3Env{}, errors.New("not a valid URL")
	}
	if (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return S3Env{}, errors.New("must look like https://ACCESS_KEY:SECRET_KEY@host/bucket[/prefix]?region=REGION")
	}
	secret, hasSecret := u.User.Password()
	bucket, prefix, _ := strings.Cut(strings.Trim(u.EscapedPath(), "/"), "/")
	bucket, err = url.PathUnescape(bucket)
	if err != nil {
		return S3Env{}, errors.New("bucket is not valid percent-encoding")
	}
	prefix, err = url.PathUnescape(strings.Trim(prefix, "/"))
	if err != nil {
		return S3Env{}, errors.New("prefix is not valid percent-encoding")
	}
	out := S3Env{
		Endpoint:  u.Scheme + "://" + u.Host,
		Bucket:    bucket,
		Region:    u.Query().Get("region"),
		AccessKey: u.User.Username(),
		SecretKey: secret,
		Prefix:    prefix,
	}
	if !hasSecret || out.AccessKey == "" || out.Bucket == "" || out.Region == "" {
		return S3Env{}, errors.New("needs access key, secret key, bucket and a region query parameter")
	}
	return out, nil
}

// databaseURL returns SUPERMETRY_DATABASE_URL when it is set, and that always
// wins. Otherwise, when SUPERMETRY_DATABASE_HOST is set, it builds the URL from
// separate settings: the bundled-database setup keeps the user and password
// apart from any URL. User, password and database each fall back to the
// POSTGRES_* variables the bundled PostgreSQL container reads, then to
// "supermetry".
func databaseURL(getenv func(string) string) string {
	if raw := getenv("SUPERMETRY_DATABASE_URL"); raw != "" {
		return raw
	}
	host := getenv("SUPERMETRY_DATABASE_HOST")
	if host == "" {
		return ""
	}
	first := func(values ...string) string {
		for _, value := range values {
			if value != "" {
				return value
			}
		}
		return ""
	}
	database := url.URL{
		Scheme:   "postgres",
		User:     url.UserPassword(first(getenv("SUPERMETRY_DATABASE_USER"), getenv("POSTGRES_USER"), "supermetry"), first(getenv("SUPERMETRY_DATABASE_PASSWORD"), getenv("POSTGRES_PASSWORD"), "supermetry")),
		Host:     net.JoinHostPort(host, first(getenv("SUPERMETRY_DATABASE_PORT"), "5432")),
		Path:     "/" + first(getenv("SUPERMETRY_DATABASE_NAME"), getenv("POSTGRES_DB"), "supermetry"),
		RawQuery: "sslmode=" + first(getenv("SUPERMETRY_DATABASE_SSLMODE"), "disable"),
	}
	return database.String()
}

// withMaxConns sets the size of the connection pool in the database URL, also
// when the URL has one already. An empty raw leaves the URL as it is.
func withMaxConns(database, raw string) (string, error) {
	if raw == "" {
		return database, nil
	}
	conns, err := strconv.Atoi(raw)
	if err != nil || conns < minDatabaseConns || conns > maxDatabaseConns {
		return database, fmt.Errorf("SUPERMETRY_DATABASE_MAX_CONNS must be a whole number from %d to %d", minDatabaseConns, maxDatabaseConns)
	}
	parsed, err := url.Parse(database)
	if err != nil {
		return database, errors.New("SUPERMETRY_DATABASE_URL must be a valid URL")
	}
	options, err := url.ParseQuery(parsed.RawQuery)
	if err != nil {
		return database, errors.New("SUPERMETRY_DATABASE_URL has options that cannot be read")
	}
	options.Set("pool_max_conns", strconv.Itoa(conns))
	parsed.RawQuery = options.Encode()
	return parsed.String(), nil
}

var helloNamePattern = regexp.MustCompile(`^[A-Za-z0-9]([A-Za-z0-9.-]{0,251}[A-Za-z0-9])?$`)

func validHelloName(name string) bool { return helloNamePattern.MatchString(name) }

// SMTPHelloName picks the name the SMTP client announces in EHLO: the explicit
// setting; else the host of the public base URL; else the domain of the sender
// address; else "localhost". A name without a dot (and "localhost" itself, or
// an IP address) is not used from the derived sources, because mail providers
// treat it as a sign of an unconfigured client and may hold the message.
func SMTPHelloName(explicit, baseURL, from string) string {
	if explicit = strings.TrimSpace(explicit); explicit != "" {
		return explicit
	}
	usable := func(host string) bool {
		host = strings.ToLower(strings.TrimSpace(host))
		if host == "" || host == "localhost" || !strings.Contains(host, ".") || !validHelloName(host) {
			return false
		}
		_, err := netip.ParseAddr(host)
		return err != nil
	}
	if u, err := url.Parse(baseURL); err == nil && usable(u.Hostname()) {
		return strings.ToLower(u.Hostname())
	}
	if a, err := stdmail.ParseAddress(from); err == nil {
		if i := strings.LastIndexByte(a.Address, '@'); i >= 0 && usable(a.Address[i+1:]) {
			return strings.ToLower(a.Address[i+1:])
		}
	}
	return "localhost"
}

// ValidateSMTP applies the same rules as Load to SMTP settings that come from
// somewhere else (the instance admin screen). It returns every problem found,
// one message per line.
func ValidateSMTP(s SMTP) error {
	var errs []error
	host := strings.TrimSpace(s.Host)
	if host == "" || strings.ContainsAny(host, " \t\r\n/@") {
		errs = append(errs, errors.New("SMTP host must be a host name or IP address"))
	}
	if s.Port < 1 || s.Port > 65535 {
		errs = append(errs, errors.New("SMTP port must be an integer from 1 to 65535"))
	}
	if strings.TrimSpace(s.From) == "" {
		errs = append(errs, errors.New("SMTP from address is required"))
	} else if strings.ContainsAny(s.From, "\r\n") {
		errs = append(errs, errors.New("SMTP from address must not contain line breaks"))
	} else if _, err := stdmail.ParseAddress(s.From); err != nil {
		errs = append(errs, errors.New("SMTP from address must be an email address, optionally with a display name"))
	}
	if s.Hello != "" && !validHelloName(s.Hello) {
		errs = append(errs, errors.New("SMTP HELO name must be a host name"))
	}
	if s.StartTLS && s.ImplicitTLS {
		errs = append(errs, errors.New("SMTP TLS mode must be one of starttls, implicit or none"))
	}
	if s.User != "" && !s.StartTLS && !s.ImplicitTLS {
		errs = append(errs, errors.New("SMTP username requires TLS: choose starttls or implicit"))
	}
	if strings.ContainsAny(s.User, "\r\n") || strings.ContainsAny(s.Pass, "\r\n") {
		errs = append(errs, errors.New("SMTP username and password must not contain line breaks"))
	}
	return errors.Join(errs...)
}
