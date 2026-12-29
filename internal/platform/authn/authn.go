// Package authn resolves platform credentials into analytics API principals.
package authn

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"strconv"
	"strings"

	"supermetry/internal/api"
	"supermetry/internal/platform/auth"
	"supermetry/internal/platform/authz"
	"supermetry/internal/platform/keys"
	"supermetry/internal/platform/orgs"
	"supermetry/internal/platform/shares"
)

const (
	orgHeader       = "X-Supermetry-Org"
	ShareCookieName = "supermetry_share"
)

type Authenticator struct {
	auth   *auth.Auth
	keys   *keys.Keys
	shares *shares.Shares
	orgs   *orgs.Orgs
}

func New(a *auth.Auth, k *keys.Keys, s *shares.Shares, o *orgs.Orgs) *Authenticator {
	return &Authenticator{auth: a, keys: k, shares: s, orgs: o}
}

func (a *Authenticator) Authenticate(r *http.Request) (api.Principal, bool, error) {
	if slug, ok := shareSlug(r.URL.Path); ok {
		return a.authenticateShare(r, slug)
	}
	if pathWithin(r.URL.Path, "/api/public/v1") {
		return a.authenticateKey(r)
	}
	if pathWithin(r.URL.Path, "/api/private") {
		return a.authenticateSession(r)
	}
	return api.Principal{}, false, nil
}

func (a *Authenticator) authenticateKey(r *http.Request) (api.Principal, bool, error) {
	if a == nil || a.keys == nil {
		return api.Principal{}, false, nil
	}
	scheme, credential, ok := strings.Cut(r.Header.Get("Authorization"), " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") || credential == "" {
		return api.Principal{}, false, nil
	}
	principal, ok, err := a.keys.VerifyRequest(r, credential)
	if err != nil || !ok {
		return api.Principal{}, false, err
	}
	return apiPrincipal(principal, principal.Scopes), true, nil
}

func (a *Authenticator) authenticateSession(r *http.Request) (api.Principal, bool, error) {
	if a == nil || a.auth == nil || a.orgs == nil {
		return api.Principal{}, false, nil
	}
	cookie, err := r.Cookie(auth.CookieName)
	if err != nil || cookie.Value == "" {
		return api.Principal{}, false, nil
	}
	session, ok, err := a.auth.SessionForRequest(r, cookie.Value)
	if err != nil || !ok {
		return api.Principal{}, false, err
	}
	memberships, err := a.orgs.MembershipsFor(r.Context(), session.UserID)
	if err != nil {
		if !errors.Is(err, context.Canceled) { // the client went away
			slog.Error("load memberships of a signed-in user", "error", err)
		}
		return api.Principal{}, false, err
	}
	membership, ok := selectMembership(memberships, r.Header.Get(orgHeader))
	if !ok {
		return api.Principal{}, false, nil
	}
	principal := authz.Principal{
		UserID: session.UserID, OrgID: membership.OrgID, Role: membership.Role,
		SiteIDs: cloneSites(membership.SiteIDs), Capabilities: cloneStrings(membership.Capabilities), BillingAdmin: membership.BillingAdmin,
	}
	result := apiPrincipal(principal, authz.APIScopes(principal))
	result.UserID, result.ImpersonatedBy = session.UserID, session.ImpersonatedBy
	return result, true, nil
}

func (a *Authenticator) authenticateShare(r *http.Request, slug string) (api.Principal, bool, error) {
	if a == nil || a.shares == nil {
		return api.Principal{}, false, nil
	}
	cookieValue := ""
	if cookie, err := r.Cookie(ShareCookieName); err == nil {
		cookieValue = cookie.Value
	}
	principal, ok, err := a.shares.Principal(r.Context(), slug, cookieValue)
	if err != nil || !ok {
		return api.Principal{}, false, err
	}
	return apiPrincipal(principal, []string{"stats:read"}), true, nil
}

func selectMembership(memberships []orgs.Membership, requested string) (orgs.Membership, bool) {
	if requested == "" {
		if len(memberships) != 1 {
			return orgs.Membership{}, false
		}
		return memberships[0], true
	}
	orgID, err := strconv.ParseInt(requested, 10, 64)
	if err != nil || orgID <= 0 {
		return orgs.Membership{}, false
	}
	for _, membership := range memberships {
		if membership.OrgID == orgID {
			return membership, true
		}
	}
	return orgs.Membership{}, false
}

func apiPrincipal(principal authz.Principal, scopes []string) api.Principal {
	credentialID := ""
	if principal.KeyID > 0 {
		credentialID = "key:" + strconv.FormatInt(principal.KeyID, 10)
	}
	return api.Principal{
		OrgID:        principal.OrgID,
		Scopes:       cloneStrings(scopes),
		SiteIDs:      cloneSites(principal.SiteIDs),
		CredentialID: credentialID,
		KeyExpiresAt: principal.KeyExpiresAt,
	}
}

func shareSlug(path string) (string, bool) {
	const prefix = "/api/private/share/"
	if !strings.HasPrefix(path, prefix) {
		return "", false
	}
	slug, _, _ := strings.Cut(strings.TrimPrefix(path, prefix), "/")
	return slug, slug != ""
}

func pathWithin(path, prefix string) bool {
	return path == prefix || strings.HasPrefix(path, prefix+"/")
}

func cloneStrings(values []string) []string {
	if values == nil {
		return nil
	}
	return append([]string(nil), values...)
}

func cloneSites(values []int32) []int32 {
	if values == nil {
		return nil
	}
	out := make([]int32, len(values)) // keeps an empty restriction empty (no sites), unlike append on nil
	copy(out, values)
	return out
}

var _ api.Authenticator = (*Authenticator)(nil)
