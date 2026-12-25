package platformhttp

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"time"

	"github.com/jackc/pgx/v5"

	"supermetry/internal/platform/admin"
	platformauth "supermetry/internal/platform/auth"
	"supermetry/internal/platform/oidc"
)

// Cookies of the sign-in through a provider. All are sealed and HttpOnly. See
// oidcCookieName for the names over HTTPS.
const (
	oidcPath          = "/api/private/auth/oidc"
	oidcLoginCookie   = "supermetry_oidc"
	oidcPendingCookie = "supermetry_oidc_pending"
	oidcShownCookie   = "supermetry_oidc_shown"
)

// OIDCRedirectPath is the address to register at the provider, below the base URL.
const OIDCRedirectPath = oidcPath + "/callback"

func (h *handler) registerOIDC(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/private/auth/oidc/start", h.oidcStart)
	mux.HandleFunc("GET /api/private/auth/oidc/callback", h.oidcCallback)
	mux.HandleFunc("POST /api/private/auth/oidc/begin", h.oidcBegin)
	mux.HandleFunc("POST /api/private/auth/oidc/invite", h.oidcInvite)
	mux.HandleFunc("POST /api/private/auth/oidc/code", h.oidcCode)
	mux.HandleFunc("POST /api/private/auth/oidc/connected", h.connectedAddress)
	mux.HandleFunc("POST /api/private/me/identity", h.connectIdentity)
	mux.HandleFunc("DELETE /api/private/me/identity", h.disconnectIdentity)
	mux.HandleFunc("DELETE /api/private/admin/users/{user}/identity", h.adminDisconnectIdentity)
}

// oidcReady answers 404 while no provider is configured, as for a route that
// does not exist. A GET pattern also matches HEAD, which must not use up an answer.
func (h *handler) oidcReady(w http.ResponseWriter, r *http.Request) bool {
	w.Header().Set("Cache-Control", "no-store")
	if h.deps.Auth == nil || !h.deps.Auth.SSOEnabled() || r.Method == http.MethodHead {
		writeProblem(w, http.StatusNotFound, "Not found", "resource not found")
		return false
	}
	w.Header().Set("Referrer-Policy", "no-referrer")
	return true
}

// oidcPage is oidcReady for the routes that a browser opens as a page. Another
// site can also make it request them as an image or in a frame, unseen and as
// often as it likes. That is refused before it uses up anything. Browsers that
// do not say what a request is for are let through.
func (h *handler) oidcPage(w http.ResponseWriter, r *http.Request) bool {
	if !h.oidcReady(w, r) {
		return false
	}
	mode, dest := r.Header.Get("Sec-Fetch-Mode"), r.Header.Get("Sec-Fetch-Dest")
	if mode != "" && mode != "navigate" || dest != "" && dest != "document" {
		writeProblem(w, http.StatusForbidden, "Forbidden", "open this address as a page")
		return false
	}
	return true
}

// oidcStart sends a visitor of our sign-in page to the provider.
func (h *handler) oidcStart(w http.ResponseWriter, r *http.Request) {
	if !h.oidcPage(w, r) {
		return
	}
	next := r.URL.Query().Get("next")
	if !oidc.LocalPath(next) {
		next = ""
	}
	// A link on another site could replace the session in use with one of the
	// visitor's connected account. The sign-in page lets the person decide.
	if site := r.Header.Get("Sec-Fetch-Site"); site != "" && site != "same-origin" && site != "none" {
		if next == "" {
			oidcRedirect(w, r, "/login", "", "", "")
			return
		}
		oidcRedirect(w, r, "/login", "", "next", next)
		return
	}
	location, cookie, err := h.deps.Auth.StartSSO(h.clientContext(r), next)
	if err != nil {
		h.oidcFailed(w, r, platformauth.SSOResult{Purpose: oidc.PurposeSignIn}, err)
		return
	}
	h.setOIDCCookie(w, r, oidcLoginCookie, cookie, oidc.LoginTTL)
	http.Redirect(w, r, location, http.StatusSeeOther)
}

// oidcBegin starts a confirmation at the provider for the current session and
// returns the address to open.
func (h *handler) oidcBegin(w http.ResponseWriter, r *http.Request) {
	if !h.oidcReady(w, r) {
		return
	}
	principal, ok := h.privatePrincipal(w, r)
	if !ok {
		return
	}
	var request struct {
		Purpose string `json:"purpose"`
		Next    string `json:"next,omitempty"`
	}
	if !decodeJSON(w, r, &request) {
		return
	}
	if request.Purpose != string(oidc.PurposeReauth) || request.Next != "" && !oidc.LocalPath(request.Next) {
		writeProblem(w, http.StatusBadRequest, "Bad request", "purpose must be reauth and next a path on this server")
		return
	}
	location, cookie, err := h.deps.Auth.StartSSOReauth(h.clientContext(r), principal.UserID, request.Next)
	h.oidcGo(w, r, location, cookie, err)
}

// connectIdentity starts connecting the current account to a person at the
// provider and returns the address to open.
func (h *handler) connectIdentity(w http.ResponseWriter, r *http.Request) {
	if !h.oidcReady(w, r) {
		return
	}
	principal, ok := h.privatePrincipal(w, r)
	if !ok {
		return
	}
	var request struct {
		Next string `json:"next,omitempty"`
	}
	if !decodeJSON(w, r, &request) {
		return
	}
	if request.Next != "" && !oidc.LocalPath(request.Next) {
		writeProblem(w, http.StatusBadRequest, "Bad request", "next must be a path on this server")
		return
	}
	location, cookie, err := h.deps.Auth.StartSSOLink(h.clientContext(r), principal.UserID, request.Next)
	h.oidcGo(w, r, location, cookie, err)
}

// connectedAddress tells once, right after connecting, which address the person
// has at the provider. It is a POST because it works only once.
func (h *handler) connectedAddress(w http.ResponseWriter, r *http.Request) {
	if !h.oidcReady(w, r) {
		return
	}
	principal, ok := h.privatePrincipal(w, r)
	if !ok {
		return
	}
	email, err := h.deps.Auth.ConnectedAddress(h.clientContext(r), principal.UserID, h.oidcCookie(r, oidcShownCookie))
	switch {
	case errors.Is(err, platformauth.ErrRateLimited):
		rateLimited(w)
	case errors.Is(err, platformauth.ErrSSOExpired):
		h.clearOIDCCookie(w, r, oidcShownCookie)
		writeProblemCode(w, http.StatusNotFound, "Not found", "there is no address to show", "sso_expired")
	case err != nil:
		serviceError(w, err)
	default:
		h.clearOIDCCookie(w, r, oidcShownCookie)
		writeJSON(w, http.StatusOK, map[string]string{"email": email})
	}
}

// disconnectIdentity removes the connection of the current account.
func (h *handler) disconnectIdentity(w http.ResponseWriter, r *http.Request) {
	if !h.oidcReady(w, r) {
		return
	}
	principal, ok := h.privatePrincipal(w, r)
	if !ok {
		return
	}
	disconnected(w, h.deps.Auth.DisconnectSSO(h.clientContext(r), principal.UserID))
}

// adminDisconnectIdentity removes the connection of a user who is no
// administrator, for example after the provider gave the person a new account.
func (h *handler) adminDisconnectIdentity(w http.ResponseWriter, r *http.Request) {
	if !h.oidcReady(w, r) {
		return
	}
	principal, ok := h.adminPrincipal(w, r)
	if !ok {
		return
	}
	userID, ok := adminID(r, "user")
	if !ok {
		writeProblem(w, http.StatusBadRequest, "Bad request", "user is invalid")
		return
	}
	ctx := h.clientContext(r)
	// The admin API key has no session to confirm.
	if keyPath := h.deps.AdminServiceUserID != 0 && principal.UserID == h.deps.AdminServiceUserID; !keyPath {
		if err := h.deps.Auth.RequireConfirmation(ctx, principal.UserID); err != nil {
			serviceError(w, err)
			return
		}
	}
	disconnected(w, h.deps.Auth.DisconnectSSOByAdmin(ctx, userID, func(ctx context.Context, tx pgx.Tx) error {
		return h.deps.Admin.AllowDisconnect(ctx, tx, principal.UserID, userID)
	}))
}

func disconnected(w http.ResponseWriter, err error) {
	switch {
	case err == nil:
		w.WriteHeader(http.StatusNoContent)
	case errors.Is(err, platformauth.ErrSSONotConnected):
		writeProblemCode(w, http.StatusConflict, "Conflict", "this account is not connected to the sign-in provider", "sso_not_connected")
	case errors.Is(err, platformauth.ErrPasswordSignInOff):
		writeProblemCode(w, http.StatusConflict, "Conflict", "the sign-in provider is the only way to sign in to this server", passwordSignInOffCode)
	case errors.Is(err, platformauth.ErrSSOLastSignIn):
		writeProblemCode(w, http.StatusConflict, "Conflict", "this account has no password; set one with a password reset link first", "sso_last_sign_in")
	case errors.Is(err, admin.ErrAdminTarget):
		writeProblem(w, http.StatusForbidden, "Forbidden", "an instance administrator can only be disconnected by themselves")
	default:
		adminError(w, err)
	}
}

// oidcInvite starts a sign-in that accepts an invitation and returns the address
// to open. Accepting can create an account, so a link from elsewhere must not do
// it: this takes a POST from our own page.
func (h *handler) oidcInvite(w http.ResponseWriter, r *http.Request) {
	if !h.oidcReady(w, r) {
		return
	}
	var request struct {
		Token string `json:"token"`
	}
	if !decodeJSON(w, r, &request) {
		return
	}
	if request.Token == "" {
		writeProblem(w, http.StatusBadRequest, "Bad request", "the invitation's token is required")
		return
	}
	location, cookie, err := h.deps.Auth.StartSSOInvitation(h.clientContext(r), request.Token)
	h.oidcGo(w, r, location, cookie, err)
}

// oidcGo answers a request that starts a visit to the provider.
func (h *handler) oidcGo(w http.ResponseWriter, r *http.Request, location, cookie string, err error) {
	var failure *oidc.Error
	switch {
	case err == nil:
		h.setOIDCCookie(w, r, oidcLoginCookie, cookie, oidc.LoginTTL)
		writeJSON(w, http.StatusOK, map[string]string{"url": location})
	case errors.Is(err, platformauth.ErrRateLimited):
		rateLimited(w)
	case errors.Is(err, platformauth.ErrSetupRequired):
		writeProblemCode(w, http.StatusConflict, "Conflict", "the first administrator must set up this server", "setup_required")
	case errors.Is(err, platformauth.ErrSSONotConnected):
		writeProblemCode(w, http.StatusConflict, "Conflict", "this account does not confirm at the sign-in provider", "sso_not_connected")
	case errors.Is(err, platformauth.ErrSSOConnected):
		writeProblemCode(w, http.StatusConflict, "Conflict", "this account is already connected to the sign-in provider", "sso_connected")
	case errors.As(err, &failure):
		logOIDCFailure(r, err)
		writeProblemCode(w, http.StatusServiceUnavailable, "Service unavailable", "the sign-in provider cannot be used at the moment", "sso_unavailable")
	default:
		serviceError(w, err)
	}
}

// oidcCallback is where the provider sends the browser back to.
func (h *handler) oidcCallback(w http.ResponseWriter, r *http.Request) {
	if !h.oidcPage(w, r) {
		return
	}
	cookie := h.oidcCookie(r, oidcLoginCookie)
	result, err := h.deps.Auth.FinishSSO(h.clientContext(r), cookie, r.URL.RawQuery)
	if !otherLogin(result, err) {
		h.clearOIDCCookie(w, r, oidcLoginCookie)
	}
	if err != nil {
		h.oidcFailed(w, r, result, err)
		return
	}
	switch {
	case result.Session != "":
		csrfToken, err := randomCookieToken()
		if err != nil {
			h.oidcFailed(w, r, result, err)
			return
		}
		h.setAuthCookiesFor(w, r, result.Session, csrfToken, h.deps.Auth.SSOSessionLifetime())
		oidcRedirect(w, r, result.Next, "/", "", "")
	case result.Pending != "":
		h.setOIDCCookie(w, r, oidcPendingCookie, result.Pending, platformauth.SSOCodeTTL)
		if result.Purpose == oidc.PurposeSignIn {
			oidcRedirect(w, r, "/login", "", "sso", "code")
			return
		}
		oidcRedirect(w, r, result.Next, "/", "sso", "code")
	case result.Connected:
		if result.Shown != "" {
			h.setOIDCCookie(w, r, oidcShownCookie, result.Shown, platformauth.SSOCodeTTL)
		}
		oidcRedirect(w, r, result.Next, "/", "sso", "connected")
	default:
		oidcRedirect(w, r, result.Next, "/", "sso", "confirmed")
	}
}

// otherLogin reports whether nothing was done with the login of the cookie,
// which then goes on: the person may have started another one in a second tab.
func otherLogin(result platformauth.SSOResult, err error) bool {
	if err == nil || result.Purpose != "" {
		return false
	}
	var failure *oidc.Error
	return !errors.As(err, &failure) || failure.Class != oidc.ClassLogin && failure.Class != oidc.ClassLoginExpired
}

// oidcEnded goes with a code that says why.
const oidcEnded = "this sign-in can no longer be used; start again"

// oidcCode takes the second factor that a sign-in or a confirmation still needs.
func (h *handler) oidcCode(w http.ResponseWriter, r *http.Request) {
	if !h.oidcReady(w, r) {
		return
	}
	var request struct {
		TOTPCode string `json:"totp_code"`
	}
	if !decodeJSON(w, r, &request) {
		return
	}
	csrfToken, err := randomCookieToken()
	if err != nil {
		serviceError(w, err)
		return
	}
	cookie := h.oidcCookie(r, oidcPendingCookie)
	result, err := h.deps.Auth.FinishSSOCode(h.clientContext(r), cookie, request.TOTPCode)
	switch {
	case err == nil:
		h.clearOIDCCookie(w, r, oidcPendingCookie)
		if result.Session != "" {
			h.setAuthCookiesFor(w, r, result.Session, csrfToken, h.deps.Auth.SSOSessionLifetime())
		}
		writeJSON(w, http.StatusOK, map[string]any{"authenticated": true, "next": result.Next})
	case errors.Is(err, platformauth.ErrRateLimited):
		authRateLimited(w, err)
	case errors.Is(err, platformauth.ErrTOTPRequired):
		writeProblemCode(w, http.StatusUnauthorized, "Unauthorized", "an authentication or recovery code is required", "totp_required")
	case errors.Is(err, platformauth.ErrInvalid):
		writeProblemCode(w, http.StatusUnauthorized, "Unauthorized", "the authentication or recovery code is invalid", "invalid_credentials")
	case errors.Is(err, platformauth.ErrSSOExpired):
		h.clearOIDCCookie(w, r, oidcPendingCookie)
		writeProblemCode(w, http.StatusUnauthorized, "Unauthorized", oidcEnded, "sso_expired")
	case errors.Is(err, platformauth.ErrSSOOtherPerson):
		h.clearOIDCCookie(w, r, oidcPendingCookie)
		writeProblemCode(w, http.StatusUnauthorized, "Unauthorized", oidcEnded, "sso_person")
	case errors.Is(err, platformauth.ErrReauthRequired):
		h.clearOIDCCookie(w, r, oidcPendingCookie)
		writeProblemCode(w, http.StatusUnauthorized, "Unauthorized", oidcEnded, "sso_not_fresh")
	case errors.Is(err, platformauth.ErrSSOAccountClosed):
		h.clearOIDCCookie(w, r, oidcPendingCookie)
		writeProblemCode(w, http.StatusUnauthorized, "Unauthorized", oidcEnded, "sso_account")
	default:
		serviceError(w, err)
	}
}

// oidcFailed sends the browser back with a fixed reason. What the provider said
// is never shown.
func (h *handler) oidcFailed(w http.ResponseWriter, r *http.Request, result platformauth.SSOResult, err error) {
	logOIDCFailure(r, err)
	next := "/login"
	if result.Purpose == oidc.PurposeReauth || result.Purpose == oidc.PurposeLink {
		next = result.Next
	}
	oidcRedirect(w, r, next, "/", "sso_error", oidcReason(err))
}

// oidcReason names a failure for the page that shows it.
func oidcReason(err error) string {
	for reason, target := range map[string]error{
		"rate_limited": platformauth.ErrRateLimited, "setup": platformauth.ErrSetupRequired,
		"expired": platformauth.ErrSSOExpired, "no_account": platformauth.ErrSSONoAccount,
		"exists": platformauth.ErrSSOAccountExists, "account": platformauth.ErrSSOAccountClosed,
		"email": platformauth.ErrSSOOtherEmail, "invitation": platformauth.ErrSSOInvitation,
		"person": platformauth.ErrSSOOtherPerson, "not_connected": platformauth.ErrSSONotConnected,
		"not_fresh": platformauth.ErrReauthRequired, "needs_password": platformauth.ErrSSONeedsPassword,
		"connected": platformauth.ErrSSOConnected, "taken": platformauth.ErrSSOTaken,
	} {
		if errors.Is(err, target) {
			return reason
		}
	}
	var failure *oidc.Error
	if !errors.As(err, &failure) {
		return "server"
	}
	switch failure.Class {
	case oidc.ClassUnavailable, oidc.ClassTimeout:
		return "unavailable"
	case oidc.ClassLogin, oidc.ClassLoginExpired, oidc.ClassState, oidc.ClassCallback, oidc.ClassCodeRejected:
		return "expired"
	case oidc.ClassDenied:
		return "denied"
	case oidc.ClassNotFresh:
		return "not_fresh"
	case oidc.ClassClock:
		return "clock"
	}
	return "provider"
}

// logOIDCFailure writes what the operator can act on. The errors hold no code,
// token, subject or address. What any visitor can cause is not worth a warning.
func logOIDCFailure(r *http.Request, err error) {
	level := slog.LevelWarn
	switch oidcReason(err) {
	case "expired", "denied", "rate_limited", "setup":
		level = slog.LevelDebug
	case "server":
		level = slog.LevelError
	}
	slog.Log(r.Context(), level, "single sign-on failed", "error", err)
}

// oidcRedirect goes to a path on this server, fallback without one, and adds a
// query parameter if it has a name.
func oidcRedirect(w http.ResponseWriter, r *http.Request, next, fallback, name, value string) {
	if !oidc.LocalPath(next) {
		next = fallback
	}
	if name != "" {
		target, err := url.Parse(next)
		if err != nil {
			target = &url.URL{Path: "/"}
		}
		query := target.Query()
		query.Set(name, value)
		target.RawQuery = query.Encode()
		next = target.String()
	}
	http.Redirect(w, r, next, http.StatusSeeOther)
}

// oidcCookieName returns the name and the path of a cookie. Over HTTPS the
// prefix makes browsers refuse one that another host of the same domain set.
// It demands the path "/", and HTTPS.
func (h *handler) oidcCookieName(r *http.Request, name string) (string, string) {
	if h.cookieSecure(r) {
		return "__Host-" + name, "/"
	}
	return name, oidcPath
}

func (h *handler) oidcCookie(r *http.Request, name string) string {
	name, _ = h.oidcCookieName(r, name)
	cookie, err := r.Cookie(name)
	if err != nil {
		return ""
	}
	return cookie.Value
}

func (h *handler) setOIDCCookie(w http.ResponseWriter, r *http.Request, name, value string, maxAge time.Duration) {
	name, path := h.oidcCookieName(r, name)
	http.SetCookie(w, &http.Cookie{
		Name: name, Value: value, Path: path, MaxAge: int(maxAge.Seconds()),
		HttpOnly: true, Secure: h.cookieSecure(r), SameSite: http.SameSiteLaxMode,
	})
}

func (h *handler) clearOIDCCookie(w http.ResponseWriter, r *http.Request, name string) {
	name, path := h.oidcCookieName(r, name)
	http.SetCookie(w, &http.Cookie{
		Name: name, Path: path, MaxAge: -1, Expires: time.Unix(1, 0),
		HttpOnly: true, Secure: h.cookieSecure(r), SameSite: http.SameSiteLaxMode,
	})
}
