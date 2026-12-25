package main

import (
	"context"
	"fmt"
	"log/slog"
	"strings"

	"supermetry/internal/config"
	platformauth "supermetry/internal/platform/auth"
	platformhttp "supermetry/internal/platform/http"
	"supermetry/internal/platform/invites"
	"supermetry/internal/platform/oidc"
)

// enableSSO turns on sign-in through the configured provider and returns its
// name. Without one it does nothing. It does not contact the provider: the
// server must start and take in data while the provider is down.
func enableSSO(auth *platformauth.Auth, invitations *invites.Invites, cfg config.Config) (string, error) {
	if cfg.OIDC == nil {
		return "", nil
	}
	redirect := strings.TrimRight(cfg.BaseURL, "/") + platformhttp.OIDCRedirectPath
	provider, err := oidc.New(oidc.Options{
		Issuer: cfg.OIDC.Issuer, ClientID: cfg.OIDC.ClientID, ClientSecret: cfg.OIDC.ClientSecret,
		RedirectURL: redirect, MasterKey: cfg.SecretKey, AllowPrivate: cfg.OIDC.AllowPrivate, Logger: slog.Default(),
	})
	if err != nil {
		return "", fmt.Errorf("SUPERMETRY_OIDC_ISSUER: %w (SUPERMETRY_ALLOW_PRIVATE_OIDC=true allows a provider in a private network, also over http)", err)
	}
	if err := auth.EnableSSO(platformauth.SSO{
		Provider: provider, Issuer: cfg.OIDC.Issuer, Name: cfg.OIDC.Name, SecretKey: cfg.SecretKey, Invites: invitations,
		ProviderMFA: cfg.OIDC.ProviderMFA, SessionLifetime: cfg.OIDC.SessionLifetime,
		PasswordOff: cfg.OIDC.PasswordSignInOff,
	}); err != nil {
		return "", err
	}
	slog.Info("Single sign-on is on; register this redirect address at the provider", "issuer", cfg.OIDC.Issuer, "redirect_url", redirect)
	return cfg.OIDC.Name, nil
}

// applyPasswordSignIn puts SUPERMETRY_PASSWORD_SIGNIN=false into effect and tells
// the operator what it means here.
func applyPasswordSignIn(ctx context.Context, auth *platformauth.Auth) error {
	report, err := auth.ApplyPasswordSignIn(ctx)
	if err != nil || report.State == platformauth.PasswordSignInOn {
		return err
	}
	if report.State == platformauth.PasswordSignInAdministrators {
		slog.Warn("Password sign-in is off, but no administrator is connected to the sign-in provider. Until one is, administrators can sign in with a password")
	} else {
		slog.Info("Password sign-in is off. If the provider fails, set SUPERMETRY_PASSWORD_SIGNIN=true and restart")
	}
	if report.Unconnected > 0 {
		slog.Warn("Some accounts are not connected to the sign-in provider and cannot sign in. To let them connect, set SUPERMETRY_PASSWORD_SIGNIN=true for a while", "accounts", report.Unconnected)
	}
	if report.Ended > 0 {
		slog.Info("Ended sessions that connected people opened with a password", "sessions", report.Ended)
	}
	return nil
}
