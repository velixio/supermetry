package platformhttp

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"log/slog"
	"net"
	"net/http"
	"net/netip"
	"strings"
	"time"

	"github.com/mileusna/useragent"

	"supermetry/internal/clientip"
	platformauth "supermetry/internal/platform/auth"
	platformcrypto "supermetry/internal/platform/crypto"
)

const authCookieLifetime = 90 * 24 * time.Hour

func (h *handler) registerAuth(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/private/auth/config", h.authConfig)
	mux.HandleFunc("GET /api/private/setup/status", h.setupStatus)
	mux.HandleFunc("POST /api/private/auth/login", h.login)
	mux.HandleFunc("POST /api/private/auth/signup", h.signup)
	mux.HandleFunc("POST /api/private/auth/logout", h.logout)
	mux.HandleFunc("POST /api/private/auth/reauth", h.reauthenticate)
	mux.HandleFunc("POST /api/private/auth/password-reset", h.startPasswordReset)
	mux.HandleFunc("POST /api/private/auth/password-reset/confirm", h.finishPasswordReset)
	mux.HandleFunc("GET /api/private/auth/email-change/confirm", h.confirmEmailChange)
	mux.HandleFunc("POST /api/private/auth/email-change/confirm", h.confirmEmailChange)
	mux.HandleFunc("POST /api/private/setup", h.setup)
	h.registerOIDC(mux)
}

func (h *handler) setupStatus(w http.ResponseWriter, r *http.Request) {
	if h.deps.Auth == nil {
		unavailable(w, "authentication")
		return
	}
	available, err := h.deps.Auth.SetupRequired(r.Context())
	if err != nil {
		serviceError(w, err)
		return
	}
	writeJSON(w, http.StatusOK, struct {
		Available bool `json:"available"`
	}{Available: available})
}

func (h *handler) authConfig(w http.ResponseWriter, r *http.Request) {
	if h.deps.Auth == nil {
		unavailable(w, "authentication")
		return
	}
	setupRequired, err := h.deps.Auth.SetupRequired(r.Context())
	if err != nil {
		serviceError(w, err)
		return
	}
	mode, err := h.effectiveSignupMode(r)
	if err != nil {
		serviceError(w, err)
		return
	}
	homepageURL := h.deps.HomepageURL
	if homepageURL == "" {
		homepageURL = "https://supermetry.com"
	}
	// Only the two known provider names are ever reported, whatever the source returns.
	geoIPSource := "dbip"
	if h.deps.GeoIPSource != nil && h.deps.GeoIPSource() == "maxmind" {
		geoIPSource = "maxmind"
	}
	var sso *ssoConfig
	if h.deps.Auth.SSOEnabled() {
		sso = &ssoConfig{Name: h.deps.SSOName}
	}
	passwordSignIn, err := h.deps.Auth.PasswordSignIn(r.Context())
	if err != nil {
		serviceError(w, err)
		return
	}
	if passwordSignIn == platformauth.PasswordSignInOn {
		passwordSignIn = ""
	}
	defaultRetention, retentionForever := 30, true
	if h.deps.RetentionPolicy != nil {
		defaultRetention, retentionForever = h.deps.RetentionPolicy()
	}
	writeJSON(w, http.StatusOK, struct {
		SetupRequired        bool   `json:"setup_required"`
		Signup               string `json:"signup"`
		HomepageURL          string `json:"homepage_url"`
		GeoIPSource          string `json:"geoip_source"`
		DefaultRetentionDays int    `json:"default_retention_days"`
		RetentionForever     bool   `json:"retention_forever"`
		SupportURL           string `json:"support_url,omitempty"`
		Managed              bool   `json:"managed"`
		// SSO is there only when a sign-in provider is configured.
		SSO *ssoConfig `json:"sso,omitempty"`
		// PasswordSignIn is "off" or "administrators", and missing when it is on.
		PasswordSignIn platformauth.PasswordSignIn `json:"password_signin,omitempty"`
	}{
		SetupRequired: setupRequired, Signup: mode, HomepageURL: homepageURL, GeoIPSource: geoIPSource,
		DefaultRetentionDays: defaultRetention, RetentionForever: retentionForever, SupportURL: h.deps.SupportURL,
		Managed: h.deps.Managed, SSO: sso, PasswordSignIn: passwordSignIn,
	})
}

// passwordSignInOffCode is the machine-readable code of a refusal because
// passwords open no session.
const passwordSignInOffCode = "password_signin_off"

type ssoConfig struct {
	Name string `json:"name"`
}

func (h *handler) login(w http.ResponseWriter, r *http.Request) {
	if h.deps.Auth == nil {
		unavailable(w, "authentication")
		return
	}
	var request struct {
		Email       string `json:"email"`
		Password    string `json:"password"`
		TOTPCode    string `json:"totp_code,omitempty"`
		DeviceLabel string `json:"device_label,omitempty"`
	}
	if !decodeJSON(w, r, &request) {
		return
	}
	csrfToken, err := randomCookieToken()
	if err != nil {
		internalError(w, err)
		return
	}
	token, err := h.deps.Auth.Login(h.clientContext(r), request.Email, request.Password, request.TOTPCode, request.DeviceLabel)
	if err != nil {
		switch {
		case writePasswordBusyProblem(w, err):
			return
		case errors.Is(err, platformauth.ErrRateLimited):
			authRateLimited(w, err)
		case errors.Is(err, platformauth.ErrTOTPRequired):
			writeProblem(w, http.StatusUnauthorized, "TOTP required", "a verification code or recovery code is required")
		case errors.Is(err, platformauth.ErrPasswordResetRequired):
			writeProblem(w, http.StatusForbidden, "Password reset required", "reset the password before signing in")
		case errors.Is(err, platformauth.ErrPasswordSignInOff):
			writeProblemCode(w, http.StatusForbidden, "Forbidden", "sign in through the sign-in provider", passwordSignInOffCode)
		default:
			writeAuthError(w, err, http.StatusUnauthorized, "Unauthorized", "invalid email, password, or verification code")
		}
		return
	}
	h.setAuthCookies(w, r, token, csrfToken)
	writeJSON(w, http.StatusOK, map[string]bool{"authenticated": true})
}

// writeAuthError gives the answer for a wrong credential, token or code. Any
// other error, such as a database that cannot be reached, is not the caller's.
func writeAuthError(w http.ResponseWriter, err error, status int, title, detail string) {
	if errors.Is(err, platformauth.ErrInvalid) || errors.Is(err, platformauth.ErrRateLimited) {
		writeProblem(w, status, title, detail)
		return
	}
	serviceError(w, err)
}

func (h *handler) signup(w http.ResponseWriter, r *http.Request) {
	mode, err := h.effectiveSignupMode(r)
	if err != nil {
		serviceError(w, err)
		return
	}
	if mode != "open" {
		writeProblem(w, http.StatusNotFound, "Not found", "resource not found")
		return
	}
	if h.deps.Auth == nil {
		unavailable(w, "authentication")
		return
	}
	var request struct {
		Email    string `json:"email"`
		Name     string `json:"name"`
		Password string `json:"password"`
		OrgName  string `json:"org_name"`
	}
	if !decodeJSON(w, r, &request) {
		return
	}
	csrfToken, err := randomCookieToken()
	if err != nil {
		internalError(w, err)
		return
	}
	token, err := h.deps.Auth.Signup(h.clientContext(r), request.Email, request.Name, request.Password, request.OrgName, "")
	if err != nil {
		switch {
		case writePasswordPolicyProblem(w, err), writePasswordBusyProblem(w, err):
			return
		case errors.Is(err, platformauth.ErrRateLimited):
			w.Header().Set("Retry-After", "60")
			writeProblem(w, http.StatusTooManyRequests, "Rate limit exceeded", "retry after the indicated delay")
		case errors.Is(err, platformauth.ErrInvalid):
			writeProblem(w, http.StatusBadRequest, "Bad request", "signup details are invalid")
		case errors.Is(err, platformauth.ErrSetupRequired):
			writeProblem(w, http.StatusConflict, "Setup required", "this server has no account yet; create the administrator with the one-time setup link from the server log first")
		default:
			internalError(w, err)
		}
		return
	}
	h.setAuthCookies(w, r, token, csrfToken)
	writeJSON(w, http.StatusCreated, map[string]bool{"authenticated": true})
}

func (h *handler) effectiveSignupMode(r *http.Request) (string, error) {
	mode := "invite"
	// Signing up sets a password.
	if h.deps.Auth != nil && h.deps.Auth.PasswordSignInTurnedOff() {
		return mode, nil
	}
	if h.deps.Signup == "open" {
		mode = "open"
	}
	if h.deps.Admin == nil {
		return mode, nil
	}
	settings, err := h.deps.Admin.EffectiveSettings(r.Context(), mode, h.deps.ReplayEnv.Enabled)
	return settings.SignupMode, err
}

// clientContext carries what the account checks need to know about the request:
// the client, for limits and audit, and the session.
func (h *handler) clientContext(r *http.Request) context.Context {
	ctx := platformauth.WithClientKey(r.Context(), h.clientRateKey(r))
	ctx = platformauth.WithAuditClientKey(ctx, hashClient(h.clientAddress(r)))
	if cookie, err := r.Cookie(platformauth.CookieName); err == nil {
		ctx = platformauth.WithSession(ctx, cookie.Value)
	}
	return platformauth.WithSessionMetadata(ctx, h.sessionMetadata(r))
}

// Capture only account sign-in metadata. Resolve the nearest untrusted hop,
// including private clients, rather than accepting arbitrary forwarded headers.
func (h *handler) sessionMetadata(r *http.Request) platformauth.SessionMetadata {
	var metadata platformauth.SessionMetadata
	if ip, ok := clientip.ResolveAccessClient(r, h.deps.TrustedProxies); ok {
		metadata.IPAddress = ip.String()
		if ip.IsGlobalUnicast() && !ip.IsPrivate() && !ip.IsLoopback() && h.deps.SessionCountry != nil {
			metadata.CountryCode = h.deps.SessionCountry(ip)
		}
	}
	// Do not retain the raw header. Oversized values are unknown, not truncated
	// into a potentially misleading browser identity.
	if ua := r.UserAgent(); len(ua) <= 1024 {
		parsed := useragent.Parse(ua)
		if !parsed.Bot {
			// The parser's fallback Name may contain raw header text. Persist only
			// recognized labels, never that fallback or an arbitrary product token.
			switch name := strings.TrimPrefix(parsed.Name, "Mobile "); name {
			case "Chrome", "Firefox", "Safari", "Edge", "Internet Explorer", "Opera", "Opera Mini", "Opera Touch", "Vivaldi", "Samsung Browser", "Android Browser", "Facebook App", "Instagram App", "TikTok", "Huawei Browser", "Miui Browser":
				metadata.Browser = name
			}
		}
	}
	return metadata
}

// clientAddress is the exact client address. Per-client limits use
// clientRateKey instead.
func (h *handler) clientAddress(r *http.Request) string {
	if addr, ok := clientip.ResolveAccessClient(r, h.deps.TrustedProxies); ok {
		return addr.String()
	}
	return r.RemoteAddr
}

// clientRateKey is the hashed key of the client in per-client limits. All
// addresses of one IPv6 /64 share a key.
func (h *handler) clientRateKey(r *http.Request) string {
	if addr, ok := clientip.ResolveAccessClient(r, h.deps.TrustedProxies); ok {
		return hashClient(clientip.RateLimitIdentity(addr))
	}
	return hashClient(r.RemoteAddr)
}

// withPasswordLimits attributes all password work of a request to its client, so
// that no endpoint can be left out.
func (h *handler) withPasswordLimits(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		network := ""
		if addr, ok := clientip.ResolveAccessClient(r, h.deps.TrustedProxies); ok {
			if wide := clientip.RateLimitNetwork(addr); wide != "" {
				network = hashClient(wide)
			}
		}
		ctx := platformcrypto.WithClientLimits(r.Context(), h.passwordLimits, h.clientRateKey(r), network)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

func hashClient(client string) string {
	hash := sha256.Sum256([]byte(client))
	return hex.EncodeToString(hash[:])
}

func (h *handler) setAuthCookies(w http.ResponseWriter, r *http.Request, token, csrfToken string) {
	h.setAuthCookiesFor(w, r, token, csrfToken, authCookieLifetime)
}

func (h *handler) setAuthCookiesFor(w http.ResponseWriter, r *http.Request, token, csrfToken string, lifetime time.Duration) {
	// The CSRF cookie goes first: a page that still shows the previous person sends the old token, which must
	// not match for a moment while the new session is already there.
	http.SetCookie(w, &http.Cookie{Name: "supermetry_csrf", Value: csrfToken, Path: "/", MaxAge: int(lifetime.Seconds()), Secure: h.cookieSecure(r), SameSite: http.SameSiteLaxMode})
	h.setCookie(w, r, platformauth.CookieName, token, lifetime)
}

func (h *handler) logout(w http.ResponseWriter, r *http.Request) {
	// The router enforces CSRF. Delete only the presented session directly:
	// authentication lookups collapse database errors into unauthenticated, which
	// cannot establish that logout succeeded. DELETE is idempotent for expired
	// and already-revoked sessions and propagates operational failures.
	if h.deps.Auth == nil {
		unavailable(w, "authentication")
		return
	}
	if cookie, err := r.Cookie(platformauth.CookieName); err == nil {
		if err := h.deps.Auth.Logout(r.Context(), cookie.Value); err != nil {
			serviceError(w, err)
			return
		}
	}
	h.clearCookie(w, r, platformauth.CookieName, true)
	h.clearCookie(w, r, "supermetry_csrf", false)
	w.WriteHeader(http.StatusNoContent)
}

func (h *handler) startPasswordReset(w http.ResponseWriter, r *http.Request) {
	if h.deps.Auth == nil {
		unavailable(w, "authentication")
		return
	}
	var request struct {
		Email string `json:"email"`
	}
	if !decodeJSON(w, r, &request) {
		return
	}
	if err := h.deps.Auth.RequestReset(h.clientContext(r), request.Email); err != nil {
		if errors.Is(err, platformauth.ErrRateLimited) {
			authRateLimited(w, err)
			return
		}
		serviceError(w, err)
		return
	}
	w.WriteHeader(http.StatusAccepted)
}

func (h *handler) finishPasswordReset(w http.ResponseWriter, r *http.Request) {
	if h.deps.Auth == nil {
		unavailable(w, "authentication")
		return
	}
	var request struct {
		Token    string `json:"token"`
		Password string `json:"password"`
		// SignIn asks to be signed in with the new password. Without it, or
		// when the user must use a second factor, the answer stays 204.
		SignIn bool `json:"sign_in,omitempty"`
	}
	if !decodeJSON(w, r, &request) {
		return
	}
	ctx := platformauth.WithClientKey(r.Context(), h.clientRateKey(r))
	if cookie, err := r.Cookie(platformauth.CookieName); err == nil {
		// Signing in replaces the session of this browser, also another person's.
		ctx = platformauth.WithSession(ctx, cookie.Value)
	}
	var session string
	var err error
	if request.SignIn {
		session, err = h.deps.Auth.FinishResetSignIn(ctx, request.Token, request.Password, "")
	} else {
		err = h.deps.Auth.FinishReset(ctx, request.Token, request.Password)
	}
	if err != nil {
		if writePasswordPolicyProblem(w, err) || writePasswordBusyProblem(w, err) {
			return
		}
		if errors.Is(err, platformauth.ErrRateLimited) {
			rateLimited(w)
			return
		}
		writeAuthError(w, err, http.StatusBadRequest, "Bad request", "the reset token is invalid or expired")
		return
	}
	if session == "" {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	csrfToken, err := randomCookieToken()
	if err != nil {
		internalError(w, err)
		return
	}
	h.setAuthCookies(w, r, session, csrfToken)
	writeJSON(w, http.StatusOK, map[string]bool{"authenticated": true})
}

func (h *handler) setup(w http.ResponseWriter, r *http.Request) {
	if h.deps.Auth == nil {
		unavailable(w, "authentication")
		return
	}
	var request struct {
		Token    string `json:"token"`
		Email    string `json:"email"`
		Name     string `json:"name"`
		Password string `json:"password"`
		OrgName  string `json:"org_name"`
	}
	if !decodeJSON(w, r, &request) {
		return
	}
	userID, orgID, err := h.deps.Auth.CompleteSetup(r.Context(), request.Token, request.Email, request.Name, request.Password, request.OrgName)
	if err != nil {
		if writePasswordPolicyProblem(w, err) || writePasswordBusyProblem(w, err) {
			return
		}
		writeAuthError(w, err, http.StatusBadRequest, "Bad request", "setup is invalid or has already completed")
		return
	}
	writeJSON(w, http.StatusCreated, struct {
		UserID int64 `json:"user_id"`
		OrgID  int64 `json:"org_id"`
		// Authenticated is false when the person still has to sign in.
		Authenticated bool `json:"authenticated"`
	}{userID, orgID, h.signInAfterSetup(w, r, request.Email, request.Password)})
}

// signInAfterSetup signs the first person of the server in, like login does with
// the same email and password, and reports whether that worked. The account is
// there in any case, so that a refusal only means to sign in on the sign-in page.
func (h *handler) signInAfterSetup(w http.ResponseWriter, r *http.Request, email, password string) bool {
	csrfToken, err := randomCookieToken()
	if err != nil {
		slog.ErrorContext(r.Context(), "sign in after setup", "error", err)
		return false
	}
	token, err := h.deps.Auth.Login(h.clientContext(r), email, password, "", "")
	if err != nil {
		slog.WarnContext(r.Context(), "The first account was created, but could not be signed in at once", "error", err)
		return false
	}
	h.setAuthCookies(w, r, token, csrfToken)
	return true
}

// secureRequest reports whether the client reached us over HTTPS, directly or
// through a configured TLS-terminating proxy. Cookies are marked Secure only
// then, so plain HTTP (LAN and development) still works and untrusted clients
// cannot spoof proxy transport metadata.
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

// cookieSecure is always true for https deployments (fail closed) and, for
// plain-http deployments such as LAN or development, follows the request.
func (h *handler) cookieSecure(r *http.Request) bool {
	return h.deps.SecureCookies || secureRequest(r, h.deps.TrustedProxies)
}

func (h *handler) setCookie(w http.ResponseWriter, r *http.Request, name, value string, maxAge time.Duration) {
	http.SetCookie(w, &http.Cookie{
		Name: name, Value: value, Path: "/", MaxAge: int(maxAge.Seconds()),
		HttpOnly: true, Secure: h.cookieSecure(r), SameSite: http.SameSiteLaxMode,
	})
}

func (h *handler) clearCookie(w http.ResponseWriter, r *http.Request, name string, httpOnly bool) {
	http.SetCookie(w, &http.Cookie{
		Name: name, Path: "/", MaxAge: -1, Expires: time.Unix(1, 0),
		HttpOnly: httpOnly, Secure: h.cookieSecure(r), SameSite: http.SameSiteLaxMode,
	})
}

func randomCookieToken() (string, error) {
	var value [32]byte
	if _, err := rand.Read(value[:]); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(value[:]), nil
}
