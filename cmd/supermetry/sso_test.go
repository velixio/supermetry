package main

import (
	"strings"
	"testing"
	"time"

	"supermetry/internal/config"
	platformauth "supermetry/internal/platform/auth"
	"supermetry/internal/platform/invites"
)

func TestEnableSSO(t *testing.T) {
	invitations := invites.New(nil, nil, nil, "")
	base := config.OIDC{Issuer: "https://id.example.test", ClientID: "supermetry", ClientSecret: "client-s3cret", Name: "Example", SessionLifetime: time.Hour}
	cfg := config.Config{BaseURL: "https://stats.example.test/", SecretKey: []byte(strings.Repeat("k", 32))}

	auth := platformauth.New(nil, nil, nil, "")
	if name, err := enableSSO(auth, invitations, cfg); name != "" || err != nil || auth.SSOEnabled() {
		t.Fatalf("without a provider: %q, %v, on=%v", name, err, auth.SSOEnabled())
	}
	for name, test := range map[string]struct {
		change func(*config.OIDC)
		ok     bool
	}{
		// None of these is reachable: starting must not need the provider.
		"https":          {func(*config.OIDC) {}, true},
		"http":           {func(c *config.OIDC) { c.Issuer = "http://10.0.0.1" }, false},
		"http, opted in": {func(c *config.OIDC) { c.Issuer, c.AllowPrivate = "http://10.0.0.1", true }, true},
		"not a URL":      {func(c *config.OIDC) { c.Issuer = "id.example.test" }, false},
	} {
		c := cfg
		provider := base
		test.change(&provider)
		c.OIDC = &provider
		auth := platformauth.New(nil, nil, nil, "")
		_, err := enableSSO(auth, invitations, c)
		if (err == nil) != test.ok || auth.SSOEnabled() != test.ok {
			t.Errorf("%s: %v, on=%v", name, err, auth.SSOEnabled())
		}
		if err != nil && (!strings.Contains(err.Error(), "SUPERMETRY_OIDC_ISSUER") || strings.Contains(err.Error(), "client-s3cret")) {
			t.Errorf("%s: error %q", name, err)
		}
	}
}
