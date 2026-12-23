package config

import (
	"encoding/base64"
	"net/netip"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

func validSecretKey() string {
	return base64.StdEncoding.EncodeToString(make([]byte, 32))
}

func baseEnv() map[string]string {
	return map[string]string{
		"SUPERMETRY_DATABASE_URL": "postgres://x",
		"SUPERMETRY_BASE_URL":     "https://a.example",
		"SUPERMETRY_SECRET_KEY":   validSecretKey(),
	}
}

func env(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func TestLoadTrustedProxies(t *testing.T) {
	c, err := Load(env(map[string]string{
		"SUPERMETRY_DATABASE_URL":    "postgres://x",
		"SUPERMETRY_BASE_URL":        "https://a.example",
		"SUPERMETRY_SECRET_KEY":      validSecretKey(),
		"SUPERMETRY_TRUSTED_PROXIES": "192.0.2.1, 2001:db8::/32",
	}))
	if err != nil {
		t.Fatal(err)
	}
	want := []netip.Prefix{netip.MustParsePrefix("192.0.2.1/32"), netip.MustParsePrefix("2001:db8::/32")}
	if len(c.TrustedProxies) != len(want) {
		t.Fatalf("TrustedProxies=%v, want %v", c.TrustedProxies, want)
	}
	for i := range want {
		if c.TrustedProxies[i] != want[i] {
			t.Fatalf("TrustedProxies[%d]=%v, want %v", i, c.TrustedProxies[i], want[i])
		}
	}

	if _, err := Load(env(map[string]string{
		"SUPERMETRY_DATABASE_URL":    "postgres://x",
		"SUPERMETRY_BASE_URL":        "https://a.example",
		"SUPERMETRY_SECRET_KEY":      validSecretKey(),
		"SUPERMETRY_TRUSTED_PROXIES": "not-an-address",
	})); err == nil {
		t.Fatal("invalid trusted proxy accepted")
	}
}

func TestLoadTrustedProxiesDefaultsToPrivateNetworks(t *testing.T) {
	c, err := Load(env(baseEnv()))
	if err != nil {
		t.Fatal(err)
	}
	trusted := func(raw string) bool {
		addr := netip.MustParseAddr(raw)
		for _, prefix := range c.TrustedProxies {
			if prefix.Contains(addr) {
				return true
			}
		}
		return false
	}
	for _, raw := range []string{"127.0.0.1", "::1", "10.1.2.3", "172.17.0.1", "192.168.1.10", "fd00::1"} {
		if !trusted(raw) {
			t.Errorf("default TrustedProxies=%v does not trust %s", c.TrustedProxies, raw)
		}
	}
	for _, raw := range []string{"8.8.8.8", "2001:4860::8888", "172.32.0.1", "169.254.1.1"} {
		if trusted(raw) {
			t.Errorf("default TrustedProxies=%v trusts public or link-local %s", c.TrustedProxies, raw)
		}
	}

	values := baseEnv()
	values["SUPERMETRY_TRUSTED_PROXIES"] = "none"
	c, err = Load(env(values))
	if err != nil {
		t.Fatal(err)
	}
	if len(c.TrustedProxies) != 0 {
		t.Fatalf("SUPERMETRY_TRUSTED_PROXIES=none gave %v, want no proxies", c.TrustedProxies)
	}
}

func TestLoadMetricsToken(t *testing.T) {
	values := baseEnv()
	values["SUPERMETRY_METRICS_TOKEN"] = "metrics-secret"
	c, err := Load(env(values))
	if err != nil {
		t.Fatal(err)
	}
	if c.MetricsToken != "metrics-secret" {
		t.Fatalf("MetricsToken = %q, want configured token", c.MetricsToken)
	}
}

func TestLoadDefaultsAndRequired(t *testing.T) {
	_, err := Load(env(map[string]string{}))
	if err == nil {
		t.Fatal("want error for missing required settings")
	}
	c, err := Load(env(baseEnv()))
	if err != nil {
		t.Fatal(err)
	}
	if c.Listen != ":8787" || c.EventPath != "/api/public/v1/events" || c.TrackerPath != "/js/script.js" || c.QueueSize != 65536 || c.DedupEntries != 250000 || c.FlushEvery != time.Second || c.QueryTimeout != 10*time.Second || c.Signup != "invite" || c.IngestRateIP != 1000 || c.IngestRateSite != 5000 || c.IngestRateGlobal != 10000 {
		t.Fatalf("bad defaults: %+v", c)
	}
	if c.HTTPReadTimeout != 30*time.Second || c.HTTPWriteTimeout != 60*time.Second {
		t.Fatalf("HTTP timeouts = (%s, %s), want (30s, 1m)", c.HTTPReadTimeout, c.HTTPWriteTimeout)
	}
	if c.DataDir != "./data" {
		t.Errorf("DataDir = %q, want ./data", c.DataDir)
	}
	if c.HomepageURL != "https://supermetry.com" {
		t.Errorf("HomepageURL = %q, want canonical default", c.HomepageURL)
	}
	if want := []string{"GeoLite2-City", "GeoLite2-ASN"}; !reflect.DeepEqual(c.MaxMindEditions, want) {
		t.Errorf("MaxMindEditions = %v, want %v", c.MaxMindEditions, want)
	}
}

func TestLocalBaseURLPortMismatch(t *testing.T) {
	for _, tc := range []struct {
		base, listen string
		want         bool
	}{
		{"http://localhost:8787", ":8787", false},
		{"http://127.0.0.1:8787", ":8080", true},
		{"https://[::1]:443", ":8787", true},
		{"https://supermetry.com", ":8080", false},
	} {
		if got := LocalBaseURLPortMismatch(tc.base, tc.listen); got != tc.want {
			t.Errorf("LocalBaseURLPortMismatch(%q,%q)=%v want %v", tc.base, tc.listen, got, tc.want)
		}
	}
}

func TestLoadQueryTimeoutBounds(t *testing.T) {
	for _, value := range []string{"1s", "5m"} {
		values := baseEnv()
		values["SUPERMETRY_QUERY_TIMEOUT"] = value
		if _, err := Load(env(values)); err != nil {
			t.Fatalf("SUPERMETRY_QUERY_TIMEOUT=%s rejected: %v", value, err)
		}
	}
	for _, value := range []string{"999ms", "5m1ns"} {
		values := baseEnv()
		values["SUPERMETRY_QUERY_TIMEOUT"] = value
		if _, err := Load(env(values)); err == nil || !strings.Contains(err.Error(), "SUPERMETRY_QUERY_TIMEOUT") {
			t.Fatalf("SUPERMETRY_QUERY_TIMEOUT=%s error = %v, want bounds validation", value, err)
		}
	}
}

func TestLoadIngestRates(t *testing.T) {
	values := baseEnv()
	values["SUPERMETRY_INGEST_RATE_IP"] = "1200"
	values["SUPERMETRY_INGEST_RATE_SITE"] = "6400"
	values["SUPERMETRY_INGEST_RATE_GLOBAL"] = "12800"
	got, err := Load(env(values))
	if err != nil {
		t.Fatal(err)
	}
	if got.IngestRateIP != 1200 || got.IngestRateSite != 6400 || got.IngestRateGlobal != 12800 {
		t.Fatalf("ingest rates = (%d, %d, %d), want (1200, 6400, 12800)", got.IngestRateIP, got.IngestRateSite, got.IngestRateGlobal)
	}

	for _, name := range []string{"SUPERMETRY_INGEST_RATE_IP", "SUPERMETRY_INGEST_RATE_SITE", "SUPERMETRY_INGEST_RATE_GLOBAL"} {
		for _, value := range []string{"0", "-1", "1.5"} {
			invalid := baseEnv()
			invalid[name] = value
			if _, err := Load(env(invalid)); err == nil || !strings.Contains(err.Error(), name) {
				t.Fatalf("%s=%s error = %v, want positive integer validation", name, value, err)
			}
		}
	}
}

func TestLoadHTTPTimeouts(t *testing.T) {
	values := baseEnv()
	values["SUPERMETRY_HTTP_READ_TIMEOUT"] = "12s"
	values["SUPERMETRY_HTTP_WRITE_TIMEOUT"] = "2m"
	got, err := Load(env(values))
	if err != nil {
		t.Fatal(err)
	}
	if got.HTTPReadTimeout != 12*time.Second || got.HTTPWriteTimeout != 2*time.Minute {
		t.Fatalf("HTTP timeouts = (%s, %s), want (12s, 2m)", got.HTTPReadTimeout, got.HTTPWriteTimeout)
	}

	for _, name := range []string{"SUPERMETRY_HTTP_READ_TIMEOUT", "SUPERMETRY_HTTP_WRITE_TIMEOUT"} {
		t.Run(name, func(t *testing.T) {
			invalid := baseEnv()
			invalid[name] = "0s"
			if _, err := Load(env(invalid)); err == nil || !strings.Contains(err.Error(), name) {
				t.Fatalf("Load() error = %v, want %s validation", err, name)
			}
		})
	}
}

func TestLoadHomepageURL(t *testing.T) {
	values := baseEnv()
	values["SUPERMETRY_HOMEPAGE_URL"] = "https://analytics.example/about"
	c, err := Load(env(values))
	if err != nil {
		t.Fatal(err)
	}
	if c.HomepageURL != values["SUPERMETRY_HOMEPAGE_URL"] {
		t.Fatalf("HomepageURL = %q", c.HomepageURL)
	}
	values["SUPERMETRY_HOMEPAGE_URL"] = "javascript:alert(1)"
	if _, err := Load(env(values)); err == nil || !strings.Contains(err.Error(), "SUPERMETRY_HOMEPAGE_URL") {
		t.Fatalf("unsafe homepage URL error = %v", err)
	}
}

func TestLoadBadgeBranding(t *testing.T) {
	values := baseEnv()
	c, err := Load(env(values))
	if err != nil || !c.BadgeBranding {
		t.Fatalf("default BadgeBranding = %v, %v", c.BadgeBranding, err)
	}
	values["SUPERMETRY_BADGE_BRANDING"] = "false"
	c, err = Load(env(values))
	if err != nil || c.BadgeBranding {
		t.Fatalf("BadgeBranding = %v, %v", c.BadgeBranding, err)
	}
}

func TestLoadOpenCounters(t *testing.T) {
	values := baseEnv()
	c, err := Load(env(values))
	if err != nil || c.OpenCounters || c.OpenCounterBlocklist != "" {
		t.Fatalf("open-counter defaults = (%v, %q), %v", c.OpenCounters, c.OpenCounterBlocklist, err)
	}
	values["SUPERMETRY_OPEN_COUNTERS"] = "true"
	values["SUPERMETRY_OPEN_COUNTER_BLOCKLIST"] = "/etc/supermetry/counters-blocklist"
	c, err = Load(env(values))
	if err != nil || !c.OpenCounters || c.OpenCounterBlocklist != values["SUPERMETRY_OPEN_COUNTER_BLOCKLIST"] {
		t.Fatalf("open-counter config = (%v, %q), %v", c.OpenCounters, c.OpenCounterBlocklist, err)
	}
	values["SUPERMETRY_OPEN_COUNTERS"] = "sometimes"
	if _, err := Load(env(values)); err == nil || !strings.Contains(err.Error(), "SUPERMETRY_OPEN_COUNTERS") {
		t.Fatalf("invalid open-counter flag error = %v", err)
	}
}

func TestLoadRejectsLegacyPrefixAsConfiguration(t *testing.T) {
	legacyPrefix := "PAN" + "EL_"
	values := map[string]string{
		legacyPrefix + "DATABASE_URL": "postgres://legacy.example/analytics",
		legacyPrefix + "BASE_URL":     "https://legacy.example",
		legacyPrefix + "SECRET_KEY":   validSecretKey(),
	}
	_, err := Load(env(values))
	if err == nil {
		t.Fatal("legacy-only configuration must not start the service")
	}
	for _, name := range []string{"SUPERMETRY_DATABASE_URL", "SUPERMETRY_BASE_URL", "SUPERMETRY_SECRET_KEY"} {
		if !strings.Contains(err.Error(), name) {
			t.Errorf("error %q does not identify missing %s", err, name)
		}
	}
}

func TestLoadDoesNotUseLegacyValuesToOverridePolicy(t *testing.T) {
	legacyPrefix := "PAN" + "EL_"
	values := baseEnv()
	values["SUPERMETRY_TRACKING_MODE"] = "anonymous"
	values["SUPERMETRY_TRACKING_PUBLIC_PATHS"] = `[]`
	values["SUPERMETRY_REPLAY_ENABLED"] = "false"
	values[legacyPrefix+"TRACKING_MODE"] = "identified"
	values[legacyPrefix+"TRACKING_PUBLIC_PATHS"] = `["/private"]`
	values[legacyPrefix+"REPLAY_ENABLED"] = "true"

	c, err := LoadLookup(func(key string) (string, bool) {
		value, ok := values[key]
		return value, ok
	})
	if err != nil {
		t.Fatal(err)
	}
	if c.Tracking.Mode.String() != "anonymous" || !c.Tracking.Explicit {
		t.Fatalf("tracking mode = %+v, want explicit anonymous", c.Tracking)
	}
	if c.Replay.Enabled {
		t.Fatal("legacy replay setting overrode the Supermetry privacy ceiling")
	}
	if got := c.TrackingPaths.PublicPath("/private"); got != "/[redacted]" {
		t.Fatalf("legacy public path resolved to %q, want redacted", got)
	}
}

func TestLoadMaxMind(t *testing.T) {
	tests := []struct {
		name     string
		account  string
		key      string
		editions string
		want     []string
		wantErr  string
	}{
		{name: "credentials and allowed editions", account: "1234", key: "top-secret", editions: "GeoLite2-Country, GeoLite2-ASN", want: []string{"GeoLite2-Country", "GeoLite2-ASN"}},
		{name: "account without key", account: "1234", wantErr: "both be set"},
		{name: "key without account", key: "top-secret", wantErr: "both be set"},
		{name: "unknown edition", account: "1234", key: "top-secret", editions: "GeoIP2-City", wantErr: "SUPERMETRY_MAXMIND_EDITIONS"},
		{name: "empty edition", account: "1234", key: "top-secret", editions: "GeoLite2-City,", wantErr: "SUPERMETRY_MAXMIND_EDITIONS"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			values := baseEnv()
			values["SUPERMETRY_MAXMIND_ACCOUNT_ID"] = tt.account
			values["SUPERMETRY_MAXMIND_LICENSE_KEY"] = tt.key
			if tt.editions != "" {
				values["SUPERMETRY_MAXMIND_EDITIONS"] = tt.editions
			}
			values["SUPERMETRY_DATA_DIR"] = "/var/lib/supermetry"

			got, err := Load(env(values))
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("Load() error = %v, want containing %q", err, tt.wantErr)
				}
				if strings.Contains(err.Error(), tt.key) && tt.key != "" {
					t.Fatalf("Load() error leaked license key: %v", err)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got.MaxMindAccountID != tt.account || got.MaxMindLicenseKey != tt.key || got.DataDir != "/var/lib/supermetry" {
				t.Fatalf("MaxMind config = %+v", got)
			}
			if !reflect.DeepEqual(got.MaxMindEditions, tt.want) {
				t.Errorf("MaxMindEditions = %v, want %v", got.MaxMindEditions, tt.want)
			}
		})
	}
}

func TestLoadGeoIPDoesNotRequireServerConfiguration(t *testing.T) {
	got, err := LoadGeoIP(env(map[string]string{
		"SUPERMETRY_MAXMIND_ACCOUNT_ID":  "1234",
		"SUPERMETRY_MAXMIND_LICENSE_KEY": "top-secret",
		"SUPERMETRY_DATA_DIR":            "/var/lib/supermetry",
	}))
	if err != nil {
		t.Fatal(err)
	}
	if got.DatabaseURL != "" || got.BaseURL != "" || got.MaxMindAccountID != "1234" || got.DataDir != "/var/lib/supermetry" {
		t.Fatalf("LoadGeoIP() = %+v", got)
	}
}

func TestRealtimeStreamSettings(t *testing.T) {
	values := baseEnv()
	got, err := Load(env(values))
	if err != nil {
		t.Fatal(err)
	}
	if !got.RealtimeStream || got.RealtimeMaxStreams != 1000 || got.RealtimeStreamsPerUser != 6 {
		t.Fatalf("defaults: stream=%t max=%d per user=%d", got.RealtimeStream, got.RealtimeMaxStreams, got.RealtimeStreamsPerUser)
	}
	values["SUPERMETRY_REALTIME_STREAM"], values["SUPERMETRY_REALTIME_MAX_STREAMS"], values["SUPERMETRY_REALTIME_STREAMS_PER_USER"] = "false", "50", "2"
	if got, err = Load(env(values)); err != nil || got.RealtimeStream || got.RealtimeMaxStreams != 50 || got.RealtimeStreamsPerUser != 2 {
		t.Fatalf("configured: %t %d %d %v", got.RealtimeStream, got.RealtimeMaxStreams, got.RealtimeStreamsPerUser, err)
	}
}

func TestLoadRejectsBadValues(t *testing.T) {
	base := baseEnv()
	for k, v := range map[string]string{"SUPERMETRY_QUEUE_SIZE": "0", "SUPERMETRY_DEDUP_ENTRIES": "-1", "SUPERMETRY_EVENT_PATH": "no-slash", "SUPERMETRY_FLUSH_EVERY": "-1s", "SUPERMETRY_REALTIME_STREAM": "maybe", "SUPERMETRY_REALTIME_MAX_STREAMS": "0", "SUPERMETRY_REALTIME_STREAMS_PER_USER": "x", "SUPERMETRY_BASE_URL": "ftp://x"} {
		m := map[string]string{}
		for a, b := range base {
			m[a] = b
		}
		m[k] = v
		if _, err := Load(env(m)); err == nil {
			t.Errorf("%s=%q accepted", k, v)
		}
	}
}

func TestConfigRequiresSecretKey(t *testing.T) {
	tests := []struct {
		name string
		key  string
	}{
		{name: "missing"},
		{name: "invalid base64", key: "not-base64"},
		{name: "too short", key: base64.StdEncoding.EncodeToString(make([]byte, 16))},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			values := baseEnv()
			values["SUPERMETRY_SECRET_KEY"] = tt.key
			if _, err := Load(env(values)); err == nil {
				t.Fatal("invalid secret key accepted")
			}
		})
	}

	values := baseEnv()
	values["SUPERMETRY_SIGNUP"] = "maybe"
	if _, err := Load(env(values)); err == nil {
		t.Fatal("invalid signup mode accepted")
	}
}

func TestLoadSMTP(t *testing.T) {
	values := baseEnv()
	values["SUPERMETRY_SIGNUP"] = "open"
	values["SUPERMETRY_SMTP_HOST"] = "smtp.supermetry.com"
	values["SUPERMETRY_SMTP_PORT"] = "2525"
	values["SUPERMETRY_SMTP_USER"] = "mailer"
	values["SUPERMETRY_SMTP_PASS"] = "secret"
	values["SUPERMETRY_SMTP_FROM"] = "Supermetry <supermetry@example.com>"
	values["SUPERMETRY_SMTP_STARTTLS"] = "true"
	c, err := Load(env(values))
	if err != nil {
		t.Fatal(err)
	}
	if c.Signup != "open" || c.SMTP.Host != "smtp.supermetry.com" || c.SMTP.Port != 2525 || c.SMTP.User != "mailer" || c.SMTP.Pass != "secret" || c.SMTP.From != "Supermetry <supermetry@example.com>" || !c.SMTP.StartTLS {
		t.Fatalf("bad platform config: %+v", c)
	}
}

func TestLoadAllowPrivateWebhooks(t *testing.T) {
	values := baseEnv()
	values["SUPERMETRY_ALLOW_PRIVATE_WEBHOOKS"] = "true"
	c, err := Load(env(values))
	if err != nil {
		t.Fatal(err)
	}
	if !c.AllowPrivateWebhooks {
		t.Fatal("AllowPrivateWebhooks = false, want true")
	}

	values["SUPERMETRY_ALLOW_PRIVATE_WEBHOOKS"] = "not-a-boolean"
	if _, err := Load(env(values)); err == nil || !strings.Contains(err.Error(), "SUPERMETRY_ALLOW_PRIVATE_WEBHOOKS") {
		t.Fatalf("Load() error = %v, want webhook boolean validation", err)
	}
}

func TestReplayDisabledByDefault(t *testing.T) {
	got, err := Load(env(baseEnv()))
	if err != nil {
		t.Fatal(err)
	}
	if got.Replay.Enabled {
		t.Fatal("Replay.Enabled = true, want false")
	}
	if got.Replay.Mask != nil || got.Replay.SampleRate != nil || got.Replay.Retention != nil || got.Replay.QuotaBytes != nil || got.Replay.Dir != "" || got.Replay.S3 != nil {
		t.Fatalf("unset replay environment = %+v, want only zero values", got.Replay)
	}
}

func TestS3EnvRequiresAllFields(t *testing.T) {
	values := baseEnv()
	values["SUPERMETRY_REPLAY_S3_ENDPOINT"] = "https://s3.example.test"
	values["SUPERMETRY_REPLAY_S3_REGION"] = "test-1"
	values["SUPERMETRY_REPLAY_S3_ACCESS_KEY"] = "access"
	values["SUPERMETRY_REPLAY_S3_SECRET_KEY"] = "secret"
	values["SUPERMETRY_REPLAY_S3_PREFIX"] = "supermetry"

	if _, err := Load(env(values)); err == nil {
		t.Fatal("Load accepted S3 settings with a missing bucket")
	}

	values["SUPERMETRY_REPLAY_S3_BUCKET"] = "replays"
	delete(values, "SUPERMETRY_REPLAY_S3_PREFIX")
	got, err := Load(env(values))
	if err != nil {
		t.Fatal(err)
	}
	if got.Replay.S3 == nil || got.Replay.S3.Prefix != "" {
		t.Fatalf("Replay.S3 = %+v without a prefix, want S3 with an empty prefix", got.Replay.S3)
	}

	values["SUPERMETRY_REPLAY_S3_PREFIX"] = "supermetry"
	got, err = Load(env(values))
	if err != nil {
		t.Fatal(err)
	}
	if got.Replay.S3 == nil || got.Replay.S3.Bucket != "replays" || got.Replay.S3.SecretKey != "secret" {
		t.Fatalf("Replay.S3 = %+v, want complete environment", got.Replay.S3)
	}
}

func TestS3URL(t *testing.T) {
	values := baseEnv()
	values["SUPERMETRY_REPLAY_S3_URL"] = "https://AKIA:s%2Fec%2Bret@s3.example.test:9000/replays/team/a?region=test-1"
	got, err := Load(env(values))
	if err != nil {
		t.Fatal(err)
	}
	want := S3Env{Endpoint: "https://s3.example.test:9000", Bucket: "replays", Region: "test-1", AccessKey: "AKIA", SecretKey: "s/ec+ret", Prefix: "team/a"}
	if got.Replay.S3 == nil || *got.Replay.S3 != want {
		t.Fatalf("Replay.S3 = %+v, want %+v", got.Replay.S3, want)
	}

	for _, bad := range []string{
		"s3.example.test/replays",
		"https://AKIA:secret@s3.example.test/?region=r",
		"https://AKIA:secret@s3.example.test/replays",
		"https://AKIA@s3.example.test/replays?region=r",
	} {
		values["SUPERMETRY_REPLAY_S3_URL"] = bad
		if _, err := Load(env(values)); err == nil {
			t.Errorf("Load accepted %q", bad)
		}
	}
}

func TestLoadReplayEnvironment(t *testing.T) {
	values := baseEnv()
	values["SUPERMETRY_REPLAY_ENABLED"] = "true"
	values["SUPERMETRY_REPLAY_MASK"] = "false"
	values["SUPERMETRY_REPLAY_SAMPLE_RATE"] = "25"
	values["SUPERMETRY_REPLAY_RETENTION_DAYS"] = "90"
	values["SUPERMETRY_REPLAY_QUOTA"] = "500MB"
	values["SUPERMETRY_REPLAY_DIR"] = "/srv/replay"

	got, err := Load(env(values))
	if err != nil {
		t.Fatal(err)
	}
	if !got.Replay.Enabled || got.Replay.Mask == nil || *got.Replay.Mask || got.Replay.SampleRate == nil || *got.Replay.SampleRate != 25 || got.Replay.Retention == nil || *got.Replay.Retention != 90 || got.Replay.QuotaBytes == nil || *got.Replay.QuotaBytes != 500*1024*1024 || got.Replay.Dir != "/srv/replay" {
		t.Fatalf("Replay = %+v", got.Replay)
	}
}

func TestLoadRejectsInvalidReplayEnvironment(t *testing.T) {
	tests := []struct {
		name  string
		value string
	}{
		{name: "SUPERMETRY_REPLAY_ENABLED", value: "sometimes"},
		{name: "SUPERMETRY_REPLAY_MASK", value: "sometimes"},
		{name: "SUPERMETRY_REPLAY_SAMPLE_RATE", value: "101"},
		{name: "SUPERMETRY_REPLAY_RETENTION_DAYS", value: "0"},
		{name: "SUPERMETRY_REPLAY_QUOTA", value: "5XB"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			values := baseEnv()
			values[tt.name] = tt.value
			if _, err := Load(env(values)); err == nil || !strings.Contains(err.Error(), tt.name) {
				t.Fatalf("Load() error = %v, want %s validation error", err, tt.name)
			}
		})
	}
}

func TestCreationLimits(t *testing.T) {
	got, err := Load(env(baseEnv()))
	if err != nil {
		t.Fatal(err)
	}
	if got.MaxOrgsPerUser != 3 || got.MaxSitesPerOrg != 10 {
		t.Fatalf("defaults = %d orgs, %d sites, want 3 and 10", got.MaxOrgsPerUser, got.MaxSitesPerOrg)
	}
	values := baseEnv()
	values["SUPERMETRY_MAX_ORGS_PER_USER"] = "7"
	values["SUPERMETRY_MAX_SITES_PER_ORG"] = "25"
	got, err = Load(env(values))
	if err != nil || got.MaxOrgsPerUser != 7 || got.MaxSitesPerOrg != 25 {
		t.Fatalf("override = %+v, %v", got, err)
	}
	for _, bad := range []string{"0", "-1", "many"} {
		values["SUPERMETRY_MAX_ORGS_PER_USER"] = bad
		if _, err := Load(env(values)); err == nil {
			t.Errorf("accepted SUPERMETRY_MAX_ORGS_PER_USER=%q", bad)
		}
	}
}

func TestDatabaseURLFromSeparateSettings(t *testing.T) {
	without := func(values map[string]string, key string) map[string]string {
		delete(values, key)
		return values
	}
	base := without(baseEnv(), "SUPERMETRY_DATABASE_URL")

	// Host only: everything else defaults to "supermetry".
	values := base
	values["SUPERMETRY_DATABASE_HOST"] = "postgres"
	got, err := Load(env(values))
	if err != nil || got.DatabaseURL != "postgres://supermetry:supermetry@postgres:5432/supermetry?sslmode=disable" {
		t.Fatalf("defaults = %q, %v", got.DatabaseURL, err)
	}

	// The POSTGRES_* variables the bundled container reads, with a special
	// character in the password that must be escaped.
	values["POSTGRES_USER"], values["POSTGRES_PASSWORD"], values["POSTGRES_DB"] = "app", "p@ss/w", "mydb"
	got, err = Load(env(values))
	if err != nil || got.DatabaseURL != "postgres://app:p%40ss%2Fw@postgres:5432/mydb?sslmode=disable" {
		t.Fatalf("POSTGRES_* = %q, %v", got.DatabaseURL, err)
	}

	// SUPERMETRY_DATABASE_* settings win over POSTGRES_*, and port and sslmode are settable.
	values["SUPERMETRY_DATABASE_USER"], values["SUPERMETRY_DATABASE_PORT"], values["SUPERMETRY_DATABASE_SSLMODE"] = "other", "6543", "require"
	got, err = Load(env(values))
	if err != nil || got.DatabaseURL != "postgres://other:p%40ss%2Fw@postgres:6543/mydb?sslmode=require" {
		t.Fatalf("overrides = %q, %v", got.DatabaseURL, err)
	}

	// A URL, when provided, is used as it is and the separate settings are ignored.
	values["SUPERMETRY_DATABASE_URL"] = "postgres://u:pw@db.example:5432/x?sslmode=disable"
	got, err = Load(env(values))
	if err != nil || got.DatabaseURL != "postgres://u:pw@db.example:5432/x?sslmode=disable" {
		t.Fatalf("URL = %q, %v", got.DatabaseURL, err)
	}

	// Neither a URL nor a host is still an error.
	if _, err := Load(env(without(without(values, "SUPERMETRY_DATABASE_URL"), "SUPERMETRY_DATABASE_HOST"))); err == nil {
		t.Fatal("Load accepted a configuration with no database")
	}
}

func TestLoadSiteRetentionPolicy(t *testing.T) {
	got, err := Load(env(baseEnv()))
	if err != nil {
		t.Fatal(err)
	}
	if got.DefaultRetentionDays != 30 || !got.RetentionForever {
		t.Fatalf("defaults = %d days, forever %v; want 30 and true", got.DefaultRetentionDays, got.RetentionForever)
	}
	for _, days := range []string{"7", "30", "90", "365", "0"} {
		values := baseEnv()
		values["SUPERMETRY_DEFAULT_RETENTION_DAYS"] = days
		got, err := Load(env(values))
		if err != nil {
			t.Fatalf("SUPERMETRY_DEFAULT_RETENTION_DAYS=%s: %v", days, err)
		}
		if want, _ := strconv.Atoi(days); got.DefaultRetentionDays != want {
			t.Fatalf("DefaultRetentionDays = %d, want %d", got.DefaultRetentionDays, want)
		}
	}
	for _, bad := range []string{"1", "60", "-7", "forever", "3650"} {
		values := baseEnv()
		values["SUPERMETRY_DEFAULT_RETENTION_DAYS"] = bad
		if _, err := Load(env(values)); err == nil || !strings.Contains(err.Error(), "SUPERMETRY_DEFAULT_RETENTION_DAYS") {
			t.Errorf("SUPERMETRY_DEFAULT_RETENTION_DAYS=%q error = %v", bad, err)
		}
	}
	values := baseEnv()
	values["SUPERMETRY_RETENTION_FOREVER"] = "false"
	values["SUPERMETRY_DEFAULT_RETENTION_DAYS"] = "90"
	got, err = Load(env(values))
	if err != nil || got.RetentionForever || got.DefaultRetentionDays != 90 {
		t.Fatalf("forever off = %+v, %v", got.RetentionForever, err)
	}
	values["SUPERMETRY_DEFAULT_RETENTION_DAYS"] = "0"
	if _, err := Load(env(values)); err == nil || !strings.Contains(err.Error(), "SUPERMETRY_RETENTION_FOREVER") {
		t.Fatalf("a forever default with forever disabled was accepted: %v", err)
	}
	values["SUPERMETRY_RETENTION_FOREVER"] = "sometimes"
	if _, err := Load(env(values)); err == nil {
		t.Fatal("accepted SUPERMETRY_RETENTION_FOREVER=sometimes")
	}
}

func TestLoadManaged(t *testing.T) {
	got, err := Load(env(baseEnv()))
	if err != nil || got.Managed {
		t.Fatalf("default Managed = %v, %v", got.Managed, err)
	}
	values := baseEnv()
	values["SUPERMETRY_MANAGED"] = "true"
	got, err = Load(env(values))
	if err != nil || !got.Managed {
		t.Fatalf("Managed = %v, %v", got.Managed, err)
	}
	values["SUPERMETRY_MANAGED"] = "yes please"
	if _, err := Load(env(values)); err == nil || !strings.Contains(err.Error(), "SUPERMETRY_MANAGED") {
		t.Fatalf("invalid SUPERMETRY_MANAGED error = %v", err)
	}
}

func TestLoadSupportURL(t *testing.T) {
	got, err := Load(env(baseEnv()))
	if err != nil || got.SupportURL != "" {
		t.Fatalf("default SupportURL = %q, %v", got.SupportURL, err)
	}
	values := baseEnv()
	values["SUPERMETRY_SUPPORT_URL"] = "https://help.example/contact"
	got, err = Load(env(values))
	if err != nil || got.SupportURL != "https://help.example/contact" {
		t.Fatalf("SupportURL = %q, %v", got.SupportURL, err)
	}
	values["SUPERMETRY_SUPPORT_URL"] = "mailto:help@example.com"
	if got, err = Load(env(values)); err != nil || got.SupportURL != "mailto:help@example.com" {
		t.Fatalf("mailto SupportURL = %q, %v", got.SupportURL, err)
	}
	values["SUPERMETRY_SUPPORT_URL"] = "javascript:alert(1)"
	if _, err := Load(env(values)); err == nil || !strings.Contains(err.Error(), "SUPERMETRY_SUPPORT_URL") {
		t.Fatalf("unsafe support URL error = %v", err)
	}
}

func TestSMTPHelloName(t *testing.T) {
	cases := []struct {
		name, explicit, baseURL, from, want string
	}{
		{"explicit wins", "mail.example.org", "https://app.example.com", "Name <a@example.net>", "mail.example.org"},
		{"base URL host", "", "https://App.Example.com/", "Name <a@example.net>", "app.example.com"},
		{"localhost base URL falls back to the sender domain", "", "http://localhost:8787", "Name <a@example.net>", "example.net"},
		{"IP base URL falls back to the sender domain", "", "http://203.0.113.9:8787", "a@example.net", "example.net"},
		{"single label host is not used", "", "http://intranet", "a@example.net", "example.net"},
		{"nothing usable", "", "http://localhost", "a@localhost", "localhost"},
		{"no sender either", "", "", "", "localhost"},
	}
	for _, tc := range cases {
		if got := SMTPHelloName(tc.explicit, tc.baseURL, tc.from); got != tc.want {
			t.Errorf("%s: SMTPHelloName = %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestLoadSMTPHello(t *testing.T) {
	e := baseEnv()
	e["SUPERMETRY_SMTP_HOST"] = "smtp.example.net"
	e["SUPERMETRY_SMTP_FROM"] = "Supermetry <noreply@example.net>"
	c, err := Load(env(e))
	if err != nil {
		t.Fatal(err)
	}
	if c.SMTP.Hello != "a.example" {
		t.Fatalf("derived Hello = %q, want the base URL host a.example", c.SMTP.Hello)
	}
	e["SUPERMETRY_SMTP_HELO"] = "mail.example.org"
	if c, err = Load(env(e)); err != nil || c.SMTP.Hello != "mail.example.org" {
		t.Fatalf("explicit Hello = %q, %v", c.SMTP.Hello, err)
	}
	e["SUPERMETRY_SMTP_HELO"] = "bad name\r\nQUIT"
	if _, err = Load(env(e)); err == nil || !strings.Contains(err.Error(), "SUPERMETRY_SMTP_HELO") {
		t.Fatalf("invalid SUPERMETRY_SMTP_HELO error = %v", err)
	}
}

func TestNeutralPathsOnByDefaultAndSwitchable(t *testing.T) {
	load := func(raw string) (Config, error) {
		values := baseEnv()
		if raw != "" {
			values["SUPERMETRY_NEUTRAL_PATHS"] = raw
		}
		return LoadLookup(func(key string) (string, bool) {
			value, ok := values[key]
			return value, ok
		})
	}
	if c, err := load(""); err != nil || !c.NeutralPaths {
		t.Fatalf("default: NeutralPaths=%v err=%v, want on", c.NeutralPaths, err)
	}
	if c, err := load("false"); err != nil || c.NeutralPaths {
		t.Fatalf("false: NeutralPaths=%v err=%v, want off", c.NeutralPaths, err)
	}
	if _, err := load("maybe"); err == nil || !strings.Contains(err.Error(), "SUPERMETRY_NEUTRAL_PATHS") {
		t.Fatalf("invalid value error = %v", err)
	}
}

func TestLoadSMTPTLSModes(t *testing.T) {
	tests := []struct {
		name     string
		env      map[string]string
		startTLS bool
		implicit bool
		wantErr  string
	}{
		{name: "default is STARTTLS", env: nil, startTLS: true},
		{name: "port 465 implies implicit TLS", env: map[string]string{"SUPERMETRY_SMTP_PORT": "465"}, implicit: true},
		{name: "port 465 with legacy STARTTLS keeps it", env: map[string]string{"SUPERMETRY_SMTP_PORT": "465", "SUPERMETRY_SMTP_STARTTLS": "true"}, startTLS: true},
		{name: "explicit implicit", env: map[string]string{"SUPERMETRY_SMTP_TLS": "implicit", "SUPERMETRY_SMTP_PORT": "2465"}, implicit: true},
		{name: "explicit none", env: map[string]string{"SUPERMETRY_SMTP_TLS": "none", "SUPERMETRY_SMTP_PORT": "25"}},
		{name: "legacy STARTTLS false is none", env: map[string]string{"SUPERMETRY_SMTP_STARTTLS": "false"}},
		{name: "explicit starttls on 465", env: map[string]string{"SUPERMETRY_SMTP_TLS": "STARTTLS", "SUPERMETRY_SMTP_PORT": "465"}, startTLS: true},
		{name: "invalid mode", env: map[string]string{"SUPERMETRY_SMTP_TLS": "ssl"}, wantErr: "SUPERMETRY_SMTP_TLS must be starttls, implicit or none"},
		{name: "conflict", env: map[string]string{"SUPERMETRY_SMTP_TLS": "none", "SUPERMETRY_SMTP_STARTTLS": "true"}, wantErr: "disagree"},
		{name: "auth needs TLS", env: map[string]string{"SUPERMETRY_SMTP_TLS": "none", "SUPERMETRY_SMTP_USER": "u"}, wantErr: "SUPERMETRY_SMTP_USER requires TLS"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			values := baseEnv()
			values["SUPERMETRY_SMTP_HOST"] = "smtp.example.test"
			values["SUPERMETRY_SMTP_FROM"] = "supermetry@example.com"
			for key, value := range tt.env {
				values[key] = value
			}
			c, err := Load(env(values))
			if tt.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tt.wantErr) {
					t.Fatalf("error = %v, want %q", err, tt.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if c.SMTP.StartTLS != tt.startTLS || c.SMTP.ImplicitTLS != tt.implicit {
				t.Fatalf("StartTLS=%v ImplicitTLS=%v", c.SMTP.StartTLS, c.SMTP.ImplicitTLS)
			}
		})
	}
}

func TestLoadSentryUploadAPILimits(t *testing.T) {
	c, err := Load(env(baseEnv()))
	if err != nil {
		t.Fatal(err)
	}
	if c.SentryAPIIPPerMin != 600 || c.SentryAPITokenPerMin != 300 || c.SentryOrgCapBytes != 5<<30 {
		t.Fatalf("defaults = %d %d %d", c.SentryAPIIPPerMin, c.SentryAPITokenPerMin, c.SentryOrgCapBytes)
	}
	values := baseEnv()
	values["SUPERMETRY_SENTRY_API_IP_PER_MIN"] = "50"
	values["SUPERMETRY_SENTRY_API_TOKEN_PER_MIN"] = "20"
	values["SUPERMETRY_SENTRY_ORG_CAP"] = "2GB"
	c, err = Load(env(values))
	if err != nil {
		t.Fatal(err)
	}
	if c.SentryAPIIPPerMin != 50 || c.SentryAPITokenPerMin != 20 || c.SentryOrgCapBytes != 2<<30 {
		t.Fatalf("configured = %d %d %d", c.SentryAPIIPPerMin, c.SentryAPITokenPerMin, c.SentryOrgCapBytes)
	}
	for _, name := range []string{"SUPERMETRY_SENTRY_API_IP_PER_MIN", "SUPERMETRY_SENTRY_API_TOKEN_PER_MIN", "SUPERMETRY_SENTRY_ORG_CAP"} {
		values := baseEnv()
		values[name] = "0"
		if _, err := Load(env(values)); err == nil {
			t.Errorf("%s=0 accepted", name)
		}
	}
}

func TestLoadSymbolicateSettings(t *testing.T) {
	c, err := Load(env(baseEnv()))
	if err != nil || c.SymbolicateWorkers != 2 || c.SymbolicateCacheMB != 256 {
		t.Fatalf("defaults = %d workers, %d MiB, err %v", c.SymbolicateWorkers, c.SymbolicateCacheMB, err)
	}
	values := baseEnv()
	values["SUPERMETRY_SYMBOLICATE_WORKERS"] = "4"
	if c.DIFMaxMB != 512 || c.SymcacheDiskMB != 2048 {
		t.Fatalf("debug file defaults = %d, %d", c.DIFMaxMB, c.SymcacheDiskMB)
	}
	values["SUPERMETRY_DIF_MAX_MB"] = "100"
	values["SUPERMETRY_SYMCACHE_DISK_MB"] = "300"
	if c, err = Load(env(values)); err != nil || c.DIFMaxMB != 100 || c.SymcacheDiskMB != 300 {
		t.Fatalf("debug file settings = %d, %d, err %v", c.DIFMaxMB, c.SymcacheDiskMB, err)
	}
	values["SUPERMETRY_SYMBOLICATE_CACHE_MB"] = "64"
	if c, err = Load(env(values)); err != nil || c.SymbolicateWorkers != 4 || c.SymbolicateCacheMB != 64 {
		t.Fatalf("set = %d, %d, err %v", c.SymbolicateWorkers, c.SymbolicateCacheMB, err)
	}
	values["SUPERMETRY_SYMBOLICATE_WORKERS"] = "0"
	if _, err = Load(env(values)); err == nil {
		t.Fatal("zero workers accepted")
	}
}

func TestLoadRemoteSymbols(t *testing.T) {
	c, err := Load(env(baseEnv()))
	if err != nil || !c.ElectronSymbols || c.RemoteSymbolsMB != 4096 {
		t.Fatalf("defaults: %v %d %v", c.ElectronSymbols, c.RemoteSymbolsMB, err)
	}
	m := baseEnv()
	m["SUPERMETRY_ELECTRON_SYMBOLS"] = "false"
	m["SUPERMETRY_REMOTE_SYMBOLS_MB"] = "512"
	c, err = Load(env(m))
	if err != nil || c.ElectronSymbols || c.RemoteSymbolsMB != 512 {
		t.Fatalf("explicit: %v %d %v", c.ElectronSymbols, c.RemoteSymbolsMB, err)
	}
}

func TestLoadCSPMode(t *testing.T) {
	base := validEnvForCSP()
	for in, want := range map[string]string{"": "enforce", "Report-Only": "report-only", "off": "off"} {
		base["SUPERMETRY_CSP"] = in
		c, err := Load(env(base))
		if err != nil || c.CSPMode != want {
			t.Fatalf("%q: mode %q err %v, want %q", in, c.CSPMode, err, want)
		}
	}
	base["SUPERMETRY_CSP"] = "bogus"
	if _, err := Load(env(base)); err == nil {
		t.Fatal("bogus SUPERMETRY_CSP accepted")
	}
}

func validEnvForCSP() map[string]string {
	return map[string]string{
		"SUPERMETRY_DATABASE_URL": "postgres://x",
		"SUPERMETRY_BASE_URL":     "https://a.example",
		"SUPERMETRY_SECRET_KEY":   validSecretKey(),
	}
}

func TestLoadDatabaseMaxConns(t *testing.T) {
	const secret = "p%40ss%2Fw%3Ard"
	for name, c := range map[string]struct {
		url, conns string
		want       int32 // 0: what the URL alone gives
	}{
		"unset":               {"postgres://u:" + secret + "@db/s?sslmode=disable", "", 0},
		"unset, in the URL":   {"postgres://u:" + secret + "@db/s?pool_max_conns=7", "", 7},
		"set":                 {"postgres://u:" + secret + "@db/s", "16", 16},
		"wins over the URL":   {"postgres://u:" + secret + "@db/s?pool_max_conns=7&sslmode=disable", "2", 2},
		"with separate parts": {"", "200", 200},
	} {
		values := baseEnv()
		values["SUPERMETRY_DATABASE_URL"], values["SUPERMETRY_DATABASE_MAX_CONNS"] = c.url, c.conns
		if c.url == "" {
			values["SUPERMETRY_DATABASE_HOST"], values["SUPERMETRY_DATABASE_USER"], values["SUPERMETRY_DATABASE_PASSWORD"] = "db", "u", "p@ss/w:rd"
		}
		got, err := Load(env(values))
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		pool, err := pgxpool.ParseConfig(got.DatabaseURL)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if c.want != 0 && pool.MaxConns != c.want || pool.ConnConfig.Host != "db" || pool.ConnConfig.Password != "p@ss/w:rd" {
			t.Errorf("%s: %d connections to %s, want %d", name, pool.MaxConns, pool.ConnConfig.Host, c.want)
		}
		if c.conns == "" && got.DatabaseURL != c.url {
			t.Errorf("%s: the URL changed", name)
		}
	}
	for _, value := range []string{"1", "0", "-4", "201", "many", "4.5", " 8"} {
		values := baseEnv()
		values["SUPERMETRY_DATABASE_MAX_CONNS"] = value
		if _, err := Load(env(values)); err == nil || !strings.Contains(err.Error(), "SUPERMETRY_DATABASE_MAX_CONNS must be a whole number from 2 to 200") {
			t.Errorf("SUPERMETRY_DATABASE_MAX_CONNS=%q: %v", value, err)
		}
	}
}
