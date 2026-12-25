package platformhttp_test

import (
	"context"
	"net/http"
	"testing"

	platformauth "supermetry/internal/platform/auth"
)

// Signing in with a password must not leave the session behind that this
// browser had: a page that still shows the person before could get an answer
// with it. Sessions of other browsers stay.
func TestPasswordSignInReplacesTheSessionOfThisBrowser(t *testing.T) {
	const next = "new-password-1"
	for name, signIn := range map[string]func(*testing.T, *ssoEnv, *browser){
		"the same person": func(_ *testing.T, _ *ssoEnv, b *browser) { b.login(limitsOwner, http.StatusOK, "") },
		"another person":  func(_ *testing.T, _ *ssoEnv, b *browser) { b.login(viewerEmail, http.StatusOK, "") },
		"sign-up": func(_ *testing.T, _ *ssoEnv, b *browser) {
			b.want(b.send("POST", "/api/private/auth/signup", `{"email":"new@example.test","name":"New","password":"`+next+`","org_name":"New"}`).Code, http.StatusCreated, "")
		},
		"password reset": func(t *testing.T, e *ssoEnv, b *browser) {
			b.want(b.send("POST", "/api/private/auth/password-reset/confirm", `{"token":"`+e.resetToken(t, viewerEmail)+`","password":"`+next+`","sign_in":true}`).Code, http.StatusOK, "")
		},
		// The page accepts the invitation first and then signs in.
		"password invitation": func(t *testing.T, e *ssoEnv, b *browser) {
			accepts := e.browser(t, "192.0.2.3")
			accepts.want(accepts.send("POST", "/api/private/invitations/"+e.invite+"/accept", `{"name":"Invited","password":"`+limitsPassword+`"}`).Code, http.StatusOK, "")
			b.login("invited@example.test", http.StatusOK, "")
		},
	} {
		t.Run(name, func(t *testing.T) {
			e := newSSOEnv(t, nil)
			other, b := e.browser(t, "192.0.2.2"), e.browser(t, "192.0.2.1")
			other.login(limitsOwner, http.StatusOK, "")
			b.login(limitsOwner, http.StatusOK, "")
			before := b.cookies[platformauth.CookieName]
			b.want(b.send("POST", "/api/private/auth/login", loginBody(limitsOwner, "wrong-password")).Code, http.StatusUnauthorized, "")
			b.me(http.StatusOK) // A failed sign-in changes nothing.

			signIn(t, e, b)
			if b.cookies[platformauth.CookieName] == before {
				t.Fatal("no new session")
			}
			b.me(http.StatusOK)
			if _, ok, err := e.auth.Session(context.Background(), before); ok || err != nil {
				t.Error("the session before is still open")
			}
			other.me(http.StatusOK)
		})
	}
}
