package scrub

import (
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
)

func TestSecretName(t *testing.T) {
	for _, name := range []string{
		"token", "api_token", "apiToken", "APIToken", "API_TOKEN", "accesstoken", "csrf-token", "access_tokens", "password", "db.password", "dbPassword", "password2", "passWord",
		"passwd", "pwd", "db_pwd", "passphrase", "client_secret", "clientSecret", "secrets", "credentials", "Cookie", "Set-Cookie", "Authorization", "bearer",
		"api_key", "api-key", "api.key", "api key", "apikey", "apiKey", "APIKey", "X-Api-Key", "aws_access_key_id", "private_key", "signingKey", "ENCRYPTION_KEY",
		"session_id", "sessionId", "Session.Key", "session_token", "JSESSIONID", "PHPSESSID", "password_hash", "secret_value",
		"pass", "DB_PASS", "db_pass", "dbPass", "APIkey", "PRIVATEkey", "ACCESSkey", "apikeys", "accesstokens", "auth", "x-auth", "X-Auth", "auth_key",
		"master_key", "masterKey", "license_key", "LICENSE_KEY", "jwt", "user_jwt", "otp", "otp_code", "accessKeyId", "privateKeyPem", "otp_app_code", "otp_app_token", "jwt_otp_app", "app_otp", "otp_rates", strings.Repeat("a", 257),
	} {
		if !SecretName(name) {
			t.Errorf("%s: want a secret", name)
		}
	}
	for _, name := range []string{
		"", "_", "42", "key", "keyboard", "monkey", "public_key", "cache_key", "author", "authority", "auth_method", "oauth_provider", "geometry", "geo_region",
		"session", "session_count", "session_type", "email", "email_template", "token_type", "tokenType", "token_count", "max_tokens", "tokenizer", "password_length",
		"cookie_consent", "secretary", "passenger", "compass", "bypass", "api_version", "keynote", "team",
		"tokens", "auth_user", "laptop", "trackpad", "token_expires_at", "expires_in", "token_expires_in", "password_reset", "password_strength", "password_changed", "otp_release", "otpRelease", "erlang.otp_release", "OTP_APP", "otp_app", "pass_rate", "passRate", strings.Repeat("a", 256),
	} {
		if SecretName(name) {
			t.Errorf("%s: want no secret", name)
		}
	}
}

// The guide lists the names. Each of them must be known here, and those it says
// are kept must not be.
func TestTheGuideListsTheNamesOfSecrets(t *testing.T) {
	raw, err := os.ReadFile("../../docs/guide/apps.md")
	if err != nil {
		t.Fatal(err)
	}
	quoted := regexp.MustCompile("`[^`]+`")
	names := func(start string) []string {
		_, text, found := strings.Cut(string(raw), "\n"+start)
		if !found {
			t.Fatalf("the guide has no paragraph that starts with %q", start)
		}
		text, _, _ = strings.Cut(text, "\n\n")
		var out []string
		for _, name := range quoted.FindAllString(text, -1) {
			out = append(out, strings.Trim(name, "`"))
		}
		return out
	}
	secret, kept := names("These words make a name"), names("Names that only say something")
	if !slices.Contains(secret, "private_key") || !slices.Contains(kept, "author") {
		t.Fatalf("names of secrets %v, others %v", secret, kept)
	}
	next := names("In messages, breadcrumbs, logs, stack traces")
	for _, name := range append(secret, "password", "secret", "token", "api_key", "authorization", "cookie", "private_key") {
		if !SecretName(name) {
			t.Errorf("the guide lists %s", name)
		}
	}
	if !slices.Contains(next, "private_key") {
		t.Errorf("names next to a value: %v", next)
	}
	for _, name := range kept {
		if SecretName(name) {
			t.Errorf("the guide says that %s keeps its value", name)
		}
	}
}

func TestTag(t *testing.T) {
	for _, c := range []struct{ name, value, want string }{
		{"api_token", "plainword", "[token]"}, {"api_token", "", ""}, {"api_token", "true", "true"}, {"api_token", "false", "false"}, {"has_token", "True", "True"}, {"has_token", "FALSE", "FALSE"},
		{"note", "from ann@example.com", "from [email]"}, {"order", "1234567", "[num]"}, {"team", "web", "web"}, {"long", "abcdef", "abc"},
		{"error_code", "0x80070005", "0x80070005"}, {"error_code", "-2147024891", "-2147024891"}, {"error_code", "GPU_OOM", "GPU_OOM"},
		{"error_code", "ann@example.com", "[email]"}, {"error_code", "0x80070005 ann@example.com", "0x[num] [email]"}, {"error_code", "12345678901", "[num]"},
		{"code", "-2147024891", "-[num]"},
	} {
		limit := 200
		if c.name == "long" {
			limit = 3
		}
		if got := Tag(c.name, c.value, limit); got != c.want {
			t.Errorf("%s=%q became %q, want %q", c.name, c.value, got, c.want)
		}
	}
}
