package platformhttp_test

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"supermetry/internal/platform/admin"
	platformauth "supermetry/internal/platform/auth"
	platformcrypto "supermetry/internal/platform/crypto"
	"supermetry/internal/platform/mail"
)

const identityPath = "/api/private/me/identity"

func (b *browser) want(got int, want int, code string) {
	b.t.Helper()
	if got != want || code != "" && !strings.Contains(b.last.Body.String(), `"code":"`+code+`"`) {
		b.t.Fatalf("answer: %d %s, want %d %s", got, b.last.Body, want, code)
	}
}

func (b *browser) passwordSignIn(email string) {
	b.t.Helper()
	b.want(b.send("POST", "/api/private/auth/login", loginBody(email, limitsPassword)).Code, http.StatusOK, "")
}

func (b *browser) confirm(code string) {
	b.t.Helper()
	b.want(b.send("POST", "/api/private/auth/reauth", `{"password":"`+limitsPassword+`","totp_code":"`+code+`"}`).Code, http.StatusOK, "")
}

// link starts connecting the account and returns the provider's answer.
func (b *browser) link() string {
	b.t.Helper()
	b.want(b.send("POST", identityPath, `{"next":"/app?tab=security"}`).Code, http.StatusOK, "")
	var answer struct{ URL string }
	if err := json.Unmarshal(b.last.Body.Bytes(), &answer); err != nil {
		b.t.Fatal(err)
	}
	return b.e.fake.Approve(b.t, answer.URL)
}

func (e *ssoEnv) identities(t *testing.T, userID int64) int {
	t.Helper()
	return e.count(t, `select count(*) from user_identities where user_id=$1`, userID)
}

// notice waits for an email with the subject.
func (e *ssoEnv) notice(t *testing.T, to, subject string) mail.Message {
	t.Helper()
	for deadline := time.Now().Add(10 * time.Second); time.Now().Before(deadline); time.Sleep(5 * time.Millisecond) {
		e.mailer.Mu().Lock()
		for _, message := range e.mailer.Sent {
			if message.To == to && strings.Contains(message.Subject, subject) {
				e.mailer.Mu().Unlock()
				return message
			}
		}
		e.mailer.Mu().Unlock()
	}
	t.Fatalf("no email %q", subject)
	return mail.Message{}
}

func TestSSOConnectAndDisconnect(t *testing.T) {
	e := newSSOEnv(t, nil)
	e.email("private@provider.example", true)
	b := e.browser(t, "192.0.2.1")
	b.passwordSignIn(limitsOwner)
	if b.me(http.StatusOK)["sso_linked"] != false {
		t.Error("connected before")
	}
	b.confirm("")
	b.callback(b.link(), "/app?sso=connected&tab=security")
	if b.me(http.StatusOK)["sso_linked"] != true {
		t.Error("not connected")
	}
	message := e.notice(t, limitsOwner, "connected to")
	if !strings.Contains(message.Text, "Example") || strings.Contains(message.Text, "private@provider.example") || strings.Contains(message.Text, "subject-1") {
		t.Errorf("email: %s", message.Text)
	}
	for _, part := range []string{message.Text, message.HTML} {
		if !strings.Contains(part, "Your password keeps working") || !strings.Contains(part, "disconnect it in your account") || strings.Contains(part, "only confirms") {
			t.Errorf("email: %s", part)
		}
	}
	b.want(b.send("POST", identityPath, `{}`).Code, http.StatusConflict, "sso_connected")

	elsewhere := e.browser(t, "192.0.2.2")
	elsewhere.signIn("/")
	byPassword := e.browser(t, "192.0.2.3")
	byPassword.passwordSignIn(limitsOwner)

	b.want(b.send("DELETE", identityPath, "").Code, http.StatusNoContent, "")
	e.notice(t, limitsOwner, "disconnected")
	if b.me(http.StatusOK)["sso_linked"] != false {
		t.Error("still connected")
	}
	elsewhere.me(http.StatusUnauthorized) // opened through the provider
	byPassword.me(http.StatusOK)
	elsewhere.signIn("/login?sso_error=no_account")
	b.want(b.send("DELETE", identityPath, "").Code, http.StatusConflict, "sso_not_connected")

	for _, action := range []string{"account.sso_linked", "account.sso_unlinked"} {
		if n := e.count(t, `select count(*) from audit_log where action=$1 and actor_user_id=$2 and target_id=$2 and org_id=$3`, action, e.ownerID, e.orgID); n != 1 {
			t.Errorf("%d entries %s", n, action)
		}
	}
	if n := e.count(t, `select count(*) from audit_log where metadata::text ~ 'subject-1|provider.example'`); n != 0 {
		t.Error("the audit log names the person at the provider")
	}
	for _, secret := range []string{"subject-1", "private@provider.example", limitsOwner} {
		if strings.Contains(e.logs.String(), secret) {
			t.Errorf("%q is in the log: %s", secret, e.logs)
		}
	}
}

// shown asks for the address of the person just connected.
func (b *browser) shown(want int, email string) {
	b.t.Helper()
	b.want(b.send("POST", "/api/private/auth/oidc/connected", `{}`).Code, want, "")
	if want == http.StatusOK && strings.TrimSpace(b.last.Body.String()) != `{"email":"`+email+`"}` {
		b.t.Fatalf("shown: %s", b.last.Body)
	}
}

func TestSSOShowsTheConnectedAddressOnce(t *testing.T) {
	const address, cookie = "private@provider.example", "supermetry_oidc_shown"
	connected := func(t *testing.T) (*ssoEnv, *browser) {
		e := newSSOEnv(t, nil)
		e.email(address, false)
		b := e.browser(t, "192.0.2.1")
		b.passwordSignIn(limitsOwner)
		b.confirm("")
		b.callback(b.link(), "/app?sso=connected&tab=security")
		if b.cookies[cookie] == "" || strings.Contains(b.cookies[cookie], "provider") {
			t.Fatalf("cookie %q", b.cookies[cookie])
		}
		return e, b
	}
	t.Run("once", func(t *testing.T) {
		e, b := connected(t)
		kept := b.cookies[cookie]
		b.header = map[string]string{"X-CSRF-Token": ""}
		b.shown(http.StatusForbidden, "")
		b.header = map[string]string{"Origin": "https://evil.example"}
		b.shown(http.StatusForbidden, "")
		// People without an organization connect too.
		b.header = map[string]string{"X-Supermetry-Org": ""}
		e.exec(t, `delete from memberships where user_id=$1`, e.ownerID)
		if got := b.send("GET", "/api/private/auth/oidc/connected", ""); got.Code < 400 || strings.Contains(got.Body.String(), address) {
			t.Errorf("GET: %d %s", got.Code, got.Body)
		}
		b.shown(http.StatusOK, address)
		if b.cookies[cookie] != "" {
			t.Error("the cookie was not cleared")
		}
		b.shown(http.StatusNotFound, "")
		b.cookies[cookie] = kept
		b.shown(http.StatusNotFound, "")
		// It exists nowhere else.
		if strings.Contains(e.logs.String(), address) {
			t.Errorf("the log has the address: %s", e.logs)
		}
		if n := e.count(t, `select (select count(*) from audit_log where metadata::text like '%provider.example%')+
			(select count(*) from user_identities i where i::text like '%provider.example%')+
			(select count(*) from users u where u::text like '%provider.example%')`); n != 0 {
			t.Error("the address was stored")
		}
	})
	for name, change := range map[string]func(*testing.T, *ssoEnv, *browser){
		"another session": func(_ *testing.T, _ *ssoEnv, b *browser) { b.passwordSignIn(limitsOwner) },
		"another account": func(t *testing.T, e *ssoEnv, b *browser) {
			b.cookies[platformauth.CookieName] = e.passwordSession(t, e.viewerID)
		},
		"later":          func(_ *testing.T, e *ssoEnv, _ *browser) { e.clock.now = e.clock.now.Add(platformauth.SSOCodeTTL) },
		"changed cookie": func(_ *testing.T, _ *ssoEnv, b *browser) { b.cookies[cookie] += "AAAA" },
	} {
		t.Run(name, func(t *testing.T) {
			e, b := connected(t)
			change(t, e, b)
			b.shown(http.StatusNotFound, "")
		})
	}
	t.Run("for nothing else", func(t *testing.T) {
		e, b := connected(t)
		b.cookies["supermetry_oidc_pending"] = b.cookies[cookie]
		b.code("123456", http.StatusUnauthorized)
		delete(b.cookies, platformauth.CookieName)
		b.shown(http.StatusUnauthorized, "")
		// The cookie of a second factor shows nothing.
		e.secondFactor(t, e.ownerID)
		b.signIn("/login?sso=code")
		b.cookies[cookie] = b.cookies["supermetry_oidc_pending"]
		b.cookies[platformauth.CookieName] = e.passwordSession(t, e.ownerID)
		b.shown(http.StatusNotFound, "")
	})
	t.Run("a confirmation that waits for its code", func(t *testing.T) {
		e := newSSOEnv(t, nil)
		e.connect(t, e.ownerID, false)
		secret := e.secondFactor(t, e.ownerID)
		b := e.browser(t, "192.0.2.1")
		b.signIn("/login?sso=code")
		b.code(e.codeNow(t, secret), http.StatusOK)
		e.clock.now = e.clock.now.Add(time.Minute) // each code works once
		b.reauth("/app?sso=code")
		b.cookies[cookie] = b.cookies["supermetry_oidc_pending"]
		b.shown(http.StatusNotFound, "")
		// It is not used up.
		b.code(e.codeNow(t, secret), http.StatusOK)
	})
	t.Run("no address", func(t *testing.T) {
		e := newSSOEnv(t, nil)
		e.fake.IDToken = func(c map[string]any) { c["email"] = nil }
		e.fake.UserInfo = e.fake.IDToken
		b := e.browser(t, "192.0.2.1")
		b.passwordSignIn(limitsOwner)
		b.confirm("")
		b.callback(b.link(), "/app?sso=connected&tab=security")
		b.shown(http.StatusNotFound, "")
	})
}

// The browser may be signed in at the provider as somebody else.
func TestSSOConnectingAsksWhoThePersonIs(t *testing.T) {
	for name, test := range map[string]struct {
		authTime any
		want     string
	}{
		"asked":                      {time.Now().Unix(), "sso=connected"},
		"not asked":                  {time.Now().Add(-time.Hour).Unix(), "sso_error=not_fresh"},
		"the provider does not tell": {nil, "sso=connected"},
	} {
		t.Run(name, func(t *testing.T) {
			e := newSSOEnv(t, nil)
			e.fake.IDToken = func(c map[string]any) { c["auth_time"] = test.authTime }
			b := e.browser(t, "192.0.2.1")
			b.passwordSignIn(limitsOwner)
			b.confirm("")
			answer := b.link()
			if !strings.Contains(b.last.Body.String(), "prompt=login") || !strings.Contains(b.last.Body.String(), "max_age=0") {
				t.Errorf("start: %s", b.last.Body)
			}
			b.callback(answer, "/app?"+test.want+"&tab=security")
			if got := e.identities(t, e.ownerID) == 1; got != (test.want == "sso=connected") {
				t.Errorf("connected: %v", got)
			}
		})
	}
}

// Someone at an unlocked browser must not get a lasting way in, nor take one away.
func TestSSOConnectionNeedsEveryFactor(t *testing.T) {
	e := newSSOEnv(t, nil)
	b := e.browser(t, "192.0.2.1")
	b.passwordSignIn(limitsOwner)
	both := func() {
		t.Helper()
		b.want(b.send("POST", identityPath, `{}`).Code, http.StatusForbidden, "reauth_required")
		e.connect(t, e.ownerID, true)
		b.want(b.send("DELETE", identityPath, "").Code, http.StatusForbidden, "reauth_required")
		e.exec(t, `delete from user_identities`)
	}
	both() // signing in is no confirmation
	b.confirm("")
	e.clock.now = e.clock.now.Add(platformauth.StepUpWindow)
	both()
	b.confirm("")
	answer := b.link()
	e.clock.now = e.clock.now.Add(platformauth.StepUpWindow - time.Second)
	b.confirm("") // the first one is about to become too old
	b.callback(answer, "/app?sso=connected&tab=security")
	b.want(b.send("DELETE", identityPath, "").Code, http.StatusNoContent, "")

	secret := e.secondFactor(t, e.ownerID)
	e.exec(t, `update user_sessions set reauth_at=null`)
	b.want(b.send("POST", "/api/private/auth/reauth", `{"password":"`+limitsPassword+`"}`).Code, http.StatusUnauthorized, "totp_required")
	both()
	b.confirm(e.codeNow(t, secret))
	b.callback(b.link(), "/app?sso=connected&tab=security")
}

func TestSSOConnectChecksTheAnswerAgain(t *testing.T) {
	for name, test := range map[string]struct {
		change func(*testing.T, *ssoEnv, *browser)
		want   string
	}{
		"signed out": {func(_ *testing.T, _ *ssoEnv, b *browser) { delete(b.cookies, platformauth.CookieName) }, "person"},
		"another session of the account": {func(_ *testing.T, e *ssoEnv, b *browser) {
			b.passwordSignIn(limitsOwner)
			b.confirm("")
		}, "person"},
		"another account": {func(t *testing.T, e *ssoEnv, b *browser) {
			b.cookies[platformauth.CookieName] = e.passwordSession(t, e.viewerID)
		}, "person"},
		"impersonated": {func(t *testing.T, e *ssoEnv, _ *browser) {
			e.exec(t, `update user_sessions set impersonated_by=$1,hard_expires_at=expires_at`, e.ownerID)
		}, "person"},
		"changed cookie":         {func(_ *testing.T, _ *ssoEnv, b *browser) { b.cookies["supermetry_oidc"] += "AAAA" }, ""},
		"confirmation too old":   {func(_ *testing.T, e *ssoEnv, _ *browser) { e.clock.now = e.clock.now.Add(platformauth.StepUpWindow) }, "not_fresh"},
		"confirmation withdrawn": {func(t *testing.T, e *ssoEnv, _ *browser) { e.exec(t, `update user_sessions set reauth_at=null`) }, "not_fresh"},
		"connected meanwhile": {func(t *testing.T, e *ssoEnv, _ *browser) {
			e.exec(t, `insert into user_identities(user_id,issuer,subject) values ($1,$2,'other')`, e.ownerID, e.fake.Issuer())
		}, "connected"},
		"person of another account": {func(t *testing.T, e *ssoEnv, _ *browser) { e.connect(t, e.viewerID, true) }, "taken"},
	} {
		t.Run(name, func(t *testing.T) {
			e := newSSOEnv(t, nil)
			b := e.browser(t, "192.0.2.1")
			b.passwordSignIn(limitsOwner)
			b.confirm("")
			answer := b.link()
			test.change(t, e, b)
			want := "/app?sso_error=" + test.want + "&tab=security"
			if test.want == "" {
				want = "/login?sso_error=expired"
			}
			b.callback(answer, want)
			if n := e.count(t, `select count(*) from user_identities where user_id=$1 and subject='subject-1'`, e.ownerID); n != 0 {
				t.Error("connected")
			}
			if n := e.count(t, `select count(*) from audit_log where action='account.sso_linked'`); n != 0 {
				t.Error("audited")
			}
		})
	}
}

// passwordSession opens a session of a user as after a password sign-in.
func (e *ssoEnv) passwordSession(t *testing.T, userID int64) string {
	t.Helper()
	token, hash := platformcrypto.NewToken("")
	e.exec(t, `insert into user_sessions(id_hash,user_id,created_at,last_seen_at,expires_at,device_label,reauth_at) values ($1,$2,$3,$3,$4,'',$3)`,
		hash, userID, e.clock.now, e.clock.now.Add(time.Hour))
	return token
}

func TestSSOAnswerToAConnectionIsNoSignIn(t *testing.T) {
	e := newSSOEnv(t, nil)
	b := e.browser(t, "192.0.2.1")
	b.passwordSignIn(limitsOwner)
	b.confirm("")
	answer, login := b.link(), b.cookies["supermetry_oidc"]
	e.connect(t, e.viewerID, true)
	// Brought to a browser that is signed out, it opens nothing.
	other := e.browser(t, "192.0.2.2")
	other.cookies["supermetry_oidc"] = login
	other.callback(answer, "/app?sso_error=person&tab=security")
	other.me(http.StatusUnauthorized)
}

func TestSSOConnectionRequestsNeedOurOwnPage(t *testing.T) {
	e := newSSOEnv(t, nil)
	b := e.browser(t, "192.0.2.1")
	b.passwordSignIn(limitsOwner)
	b.confirm("")
	for _, header := range []map[string]string{{"Origin": "https://evil.example"}, {"Origin": ""}, {"X-CSRF-Token": ""}} {
		b.header = header
		for range 25 {
			b.want(b.send("POST", identityPath, `{}`).Code, http.StatusForbidden, "")
			b.want(b.send("DELETE", identityPath, "").Code, http.StatusForbidden, "")
		}
	}
	b.header = nil
	if got := b.send("GET", identityPath, ""); got.Code < 400 {
		t.Errorf("GET: %d", got.Code)
	}
	b.want(b.send("POST", identityPath, `{"next":"//evil.example"}`).Code, http.StatusBadRequest, "")
	for range 20 {
		b.want(b.send("POST", identityPath, `{}`).Code, http.StatusOK, "")
	}
	b.want(b.send("POST", identityPath, `{}`).Code, http.StatusTooManyRequests, "")
	// The allowance is this route's own.
	other := e.browser(t, "192.0.2.1")
	other.passwordSignIn("lifecycle-viewer@example.test")
	other.signIn("/login?sso_error=no_account")
}

func TestSSOConnectionIsClosedToImpersonation(t *testing.T) {
	e := newSSOEnv(t, nil)
	b := e.browser(t, "192.0.2.1")
	b.passwordSignIn(limitsOwner)
	b.confirm("")
	e.connect(t, e.ownerID, true)
	e.exec(t, `update user_sessions set impersonated_by=$1,hard_expires_at=expires_at`, e.ownerID)
	for _, method := range []string{"POST", "DELETE"} {
		b.want(b.send(method, identityPath, `{}`).Code, http.StatusForbidden, "")
		if strings.Contains(b.last.Body.String(), "reauth_required") {
			t.Errorf("%s: %s", method, b.last.Body)
		}
	}
	if e.identities(t, e.ownerID) != 1 {
		t.Error("disconnected")
	}
}

func TestSSOLastSignInStays(t *testing.T) {
	e := newSSOEnv(t, nil)
	e.connect(t, e.viewerID, false)
	// A person at a provider that is no longer configured does not help.
	e.exec(t, `insert into user_identities(user_id,issuer,subject) values ($1,'https://old.example','x')`, e.viewerID)
	b := e.browser(t, "192.0.2.1")
	b.signIn("/")
	b.reauth("/app?sso=confirmed")
	b.want(b.send("DELETE", identityPath, "").Code, http.StatusConflict, "sso_last_sign_in")

	owner := e.browser(t, "192.0.2.2")
	owner.passwordSignIn(limitsOwner)
	owner.confirm("")
	path := "/api/private/admin/users/" + itoa64(e.viewerID) + "/identity"
	owner.want(owner.send("DELETE", path, "").Code, http.StatusConflict, "sso_last_sign_in")
	if e.identities(t, e.viewerID) != 2 {
		t.Fatal("disconnected")
	}
	b.me(http.StatusOK)
	if n := e.count(t, `select count(*) from audit_log where action like '%sso_unlinked'`); n != 0 {
		t.Error("audited")
	}
	// With a password it goes.
	b.sensitive(http.StatusNoContent)
	owner.want(owner.send("DELETE", path, "").Code, http.StatusNoContent, "")
}

func TestSSODisconnectByAnAdministrator(t *testing.T) {
	const viewer = "lifecycle-viewer@example.test"
	e := newSSOEnv(t, nil)
	e.connect(t, e.viewerID, true)
	secret := e.secondFactor(t, e.viewerID)
	waiting := e.browser(t, "192.0.2.3")
	waiting.signIn("/login?sso=code")
	person := e.browser(t, "192.0.2.1")
	person.signIn("/login?sso=code")
	person.code(e.codeNow(t, secret), http.StatusOK)

	path := "/api/private/admin/users/" + itoa64(e.viewerID) + "/identity"
	person.want(person.send("DELETE", path, "").Code, http.StatusForbidden, "")
	owner := e.browser(t, "192.0.2.2")
	owner.passwordSignIn(limitsOwner)
	owner.want(owner.send("DELETE", path, "").Code, http.StatusForbidden, "reauth_required")
	owner.confirm("")
	if owner.send("GET", strings.TrimSuffix(path, "/identity"), ""); !strings.Contains(owner.last.Body.String(), `"sso_linked":true`) {
		t.Errorf("detail: %s", owner.last.Body)
	}
	if e.identities(t, e.viewerID) != 1 {
		t.Fatal("disconnected without a confirmation")
	}
	owner.want(owner.send("DELETE", path, "").Code, http.StatusNoContent, "")
	person.me(http.StatusUnauthorized)
	waiting.code(e.codeNow(t, secret), http.StatusUnauthorized) // also what was not complete yet
	if message := e.notice(t, viewer, "disconnected"); !strings.Contains(message.Text, "administrator") {
		t.Errorf("email: %s", message.Text)
	}
	if n := e.count(t, `select count(*) from audit_log where action='instance.user.sso_unlinked' and org_id is null and actor_user_id=$1 and target_id=$2`, e.ownerID, e.viewerID); n != 1 {
		t.Errorf("%d audit entries", n)
	}
	owner.want(owner.send("DELETE", path, "").Code, http.StatusConflict, "sso_not_connected")
	owner.want(owner.send("DELETE", "/api/private/admin/users/999999/identity", "").Code, http.StatusNotFound, "")
	// An administrator, also oneself, only through the own account.
	e.exec(t, `delete from user_identities`)
	e.connect(t, e.ownerID, true)
	owner.want(owner.send("DELETE", "/api/private/admin/users/"+itoa64(e.ownerID)+"/identity", "").Code, http.StatusForbidden, "")
	if e.identities(t, e.ownerID) != 1 {
		t.Error("an administrator was disconnected")
	}
}

// A sign-in that is being completed while the account is disconnected gets no
// session, or one that ends with the others. It must not deadlock either.
func TestSSODisconnectDuringSignIns(t *testing.T) {
	e := newSSOEnv(t, nil)
	e.exec(t, `update users set is_admin=true where id=$1`, e.viewerID)
	for range 8 {
		e.exec(t, `delete from user_identities`)
		e.connect(t, e.ownerID, true)
		b := e.browser(t, "192.0.2.1")
		b.passwordSignIn(limitsOwner)
		b.confirm("")
		e.clock.now = e.clock.now.Add(time.Minute)
		var wait sync.WaitGroup
		for i := range 4 {
			other := e.browser(t, "192.0.2."+itoa64(int64(i+2)))
			answer := other.start("")
			wait.Go(func() { other.send("GET", "/api/private/auth/oidc/callback?"+answer, "") })
		}
		wait.Go(func() {
			if got := b.send("DELETE", identityPath, ""); got.Code != http.StatusNoContent {
				t.Errorf("disconnect: %d %s", got.Code, got.Body)
			}
		})
		wait.Wait()
		if n := e.count(t, `select count(*) from user_sessions where auth_method='oidc'`); n != 0 {
			t.Fatalf("%d sessions through the provider are left", n)
		}
	}
	if strings.Contains(e.logs.String(), "deadlock") {
		t.Error(e.logs)
	}
}

// Two accounts connect the same person at the same time: one gets it.
func TestSSOConnectsAPersonOnce(t *testing.T) {
	e := newSSOEnv(t, nil)
	first, second := e.browser(t, "192.0.2.1"), e.browser(t, "192.0.2.2")
	first.cookies[platformauth.CookieName] = e.passwordSession(t, e.ownerID)
	second.cookies[platformauth.CookieName] = e.passwordSession(t, e.viewerID)
	var wait sync.WaitGroup
	for _, b := range []*browser{first, second} {
		answer := b.link()
		wait.Go(func() { b.send("GET", "/api/private/auth/oidc/callback?"+answer, "") })
	}
	wait.Wait()
	results := map[string]int{}
	for _, b := range []*browser{first, second} {
		target, _ := url.Parse(b.location())
		results[target.Query().Get("sso")+target.Query().Get("sso_error")]++
	}
	if results["connected"] != 1 || results["taken"] != 1 || e.count(t, `select count(*) from user_identities`) != 1 {
		t.Errorf("results %v", results)
	}
}

// An administrator who loses the role at the last moment disconnects nobody.
func TestSSODisconnectChecksTheAdministratorInItsTransaction(t *testing.T) {
	e := newSSOEnv(t, nil)
	e.connect(t, e.viewerID, true)
	err := e.auth.DisconnectSSOByAdmin(context.Background(), e.viewerID, func(context.Context, pgx.Tx) error { return admin.ErrForbidden })
	if !errors.Is(err, admin.ErrForbidden) || e.identities(t, e.viewerID) != 1 {
		t.Errorf("error %v", err)
	}
}
