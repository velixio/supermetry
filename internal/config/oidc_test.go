package config

import (
	"strings"
	"testing"
	"time"
)

func TestOIDCIsOffByDefault(t *testing.T) {
	for name, values := range map[string]map[string]string{
		"nothing":        {},
		"only the extra": {"SUPERMETRY_OIDC_NAME": "Example", "SUPERMETRY_ALLOW_PRIVATE_OIDC": "true"},
	} {
		if got, err := parseOIDC(func(key string) string { return values[key] }); got != nil || err != nil {
			t.Errorf("%s: %+v, %v", name, got, err)
		}
	}
}

func TestOIDCSettings(t *testing.T) {
	required := map[string]string{
		"SUPERMETRY_OIDC_ISSUER": "https://id.example.test/realm", "SUPERMETRY_OIDC_CLIENT_ID": "supermetry", "SUPERMETRY_OIDC_CLIENT_SECRET": "s3cret",
	}
	load := func(extra map[string]string) (*OIDC, error) {
		return parseOIDC(func(key string) string {
			if value, ok := extra[key]; ok {
				return value
			}
			return required[key]
		})
	}
	got, err := load(nil)
	want := OIDC{Issuer: "https://id.example.test/realm", ClientID: "supermetry", ClientSecret: "s3cret", Name: "SSO", SessionLifetime: 24 * time.Hour}
	if err != nil || *got != want {
		t.Fatalf("defaults: %+v, %v", got, err)
	}
	got, err = load(map[string]string{
		"SUPERMETRY_OIDC_NAME": " Example ID ", "SUPERMETRY_ALLOW_PRIVATE_OIDC": "true", "SUPERMETRY_OIDC_MFA": "provider", "SUPERMETRY_OIDC_SESSION_HOURS": "8",
	})
	want.Name, want.AllowPrivate, want.ProviderMFA, want.SessionLifetime = "Example ID", true, true, 8*time.Hour
	if err != nil || *got != want {
		t.Fatalf("all: %+v, %v", got, err)
	}
	for name, value := range map[string]string{
		"SUPERMETRY_OIDC_ISSUER": "", "SUPERMETRY_OIDC_CLIENT_ID": "", "SUPERMETRY_OIDC_CLIENT_SECRET": "",
		"SUPERMETRY_OIDC_NAME": strings.Repeat("x", 41), "SUPERMETRY_ALLOW_PRIVATE_OIDC": "maybe",
		"SUPERMETRY_OIDC_MFA": "none", "SUPERMETRY_OIDC_SESSION_HOURS": "721",
	} {
		got, err := load(map[string]string{name: value})
		if got != nil || err == nil {
			t.Errorf("%s=%q: %+v accepted", name, value, got)
			continue
		}
		if !strings.Contains(err.Error(), "SUPERMETRY_") || strings.Contains(err.Error(), "s3cret") {
			t.Errorf("%s: error %q", name, err)
		}
	}
	for _, hours := range []string{"0", "-1", "x"} {
		if _, err := load(map[string]string{"SUPERMETRY_OIDC_SESSION_HOURS": hours}); err == nil {
			t.Errorf("session hours %q accepted", hours)
		}
	}
	for value, off := range map[string]bool{"": false, "true": false, "false": true, "0": true} {
		if got, err := load(map[string]string{"SUPERMETRY_PASSWORD_SIGNIN": value}); err != nil || got.PasswordSignInOff != off {
			t.Errorf("SUPERMETRY_PASSWORD_SIGNIN=%q: %+v, %v", value, got, err)
		}
	}
	if _, err := load(map[string]string{"SUPERMETRY_PASSWORD_SIGNIN": "no"}); err == nil {
		t.Error("SUPERMETRY_PASSWORD_SIGNIN=no accepted")
	}
	// Without a provider nobody could sign in.
	if _, err := parseOIDC(func(key string) string { return map[string]string{"SUPERMETRY_PASSWORD_SIGNIN": "false"}[key] }); err == nil {
		t.Error("password sign-in can be turned off without a provider")
	}
	if _, err := load(map[string]string{"SUPERMETRY_OIDC_NAME": "a\nb"}); err == nil {
		t.Error("a name with a line break was accepted")
	}
}
