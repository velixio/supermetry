package platformhttp_test

import (
	"context"
	"net/http"
	"strings"
	"sync"
	"testing"
	"time"

	"supermetry/internal/platform/admin"
	platformauth "supermetry/internal/platform/auth"
	"supermetry/internal/platform/authz"
	"supermetry/internal/platform/oidc"
)

const (
	offCode     = "password_signin_off"
	viewerEmail = "lifecycle-viewer@example.test"
)

func newPasswordOffEnv(t *testing.T) *ssoEnv {
	t.Helper()
	return newSSOEnv(t, func(o *platformauth.SSO) { o.PasswordOff = true })
}

// connectAs connects a user to a person of the fake provider.
func (e *ssoEnv) connectAs(t *testing.T, userID int64, subject string) {
	t.Helper()
	e.exec(t, `insert into user_identities(user_id,issuer,subject) values ($1,$2,$3)`, userID, e.fake.Issuer(), subject)
}

func (e *ssoEnv) apply(t *testing.T) platformauth.PasswordSignInReport {
	t.Helper()
	report, err := e.auth.ApplyPasswordSignIn(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return report
}

func (b *browser) login(email string, want int, code string) {
	b.t.Helper()
	b.want(b.send("POST", "/api/private/auth/login", loginBody(email, limitsPassword)).Code, want, code)
}

func (b *browser) config() string {
	b.t.Helper()
	return b.send("GET", "/api/private/auth/config", "").Body.String()
}

func TestPasswordSignInStaysOnByDefault(t *testing.T) {
	e := newSSOEnv(t, nil)
	e.connectAs(t, e.ownerID, "subject-1")
	b := e.browser(t, "192.0.2.1")
	if config := b.config(); strings.Contains(config, "password_signin") || !strings.Contains(config, `"signup":"open"`) {
		t.Errorf("config: %s", config)
	}
	b.login(limitsOwner, http.StatusOK, "")
	if report := e.apply(t); report != (platformauth.PasswordSignInReport{State: platformauth.PasswordSignInOn}) {
		t.Errorf("report: %+v", report)
	}
	b.me(http.StatusOK)
}

func TestPasswordOffOpensNoSession(t *testing.T) {
	e := newPasswordOffEnv(t)
	e.connectAs(t, e.ownerID, "subject-1")
	b := e.browser(t, "192.0.2.1")
	if config := b.config(); !strings.Contains(config, `"password_signin":"off"`) || !strings.Contains(config, `"signup":"invite"`) {
		t.Errorf("config: %s", config)
	}
	// The answer is the same for everybody, right password or not.
	for _, email := range []string{limitsOwner, viewerEmail, "nobody@example.test"} {
		b.login(email, http.StatusForbidden, offCode)
	}
	e.clock.now = e.clock.now.Add(time.Minute)
	b.want(b.send("POST", "/api/private/auth/signup", `{"email":"n@example.test","name":"N","password":"pw-123456789","org_name":"O"}`).Code, http.StatusNotFound, "")
	if _, err := e.auth.Signup(context.Background(), "n@example.test", "N", "pw-123456789", "O", ""); err == nil {
		t.Error("signed up")
	}
	b.want(b.send("POST", "/api/private/invitations/"+e.invite+"/accept", `{"name":"N","password":"pw-123456789"}`).Code, http.StatusForbidden, offCode)
	if n := e.count(t, `select count(*) from invitations where accepted_at is not null`); n != 0 {
		t.Error("the invitation was used up")
	}
	b.me(http.StatusUnauthorized)
	b.signIn("/")
	b.me(http.StatusOK)

	// The invited person comes in through the provider.
	invited := e.browser(t, "192.0.2.2")
	e.fake.IDToken = func(c map[string]any) { c["sub"], c["email"] = "subject-3", "invited@example.test" }
	invited.callback(invited.invited(e.invite), "/")
	invited.me(http.StatusOK)
}

// A reset link sets a password that confirms actions, and signs nobody in.
func TestPasswordOffResetLink(t *testing.T) {
	for name, admins := range map[string]bool{"off": false, "administrators only": true} {
		t.Run(name, func(t *testing.T) {
			e := newPasswordOffEnv(t)
			if !admins {
				e.connectAs(t, e.ownerID, "subject-2")
			}
			e.connect(t, e.viewerID, false)
			b := e.browser(t, "192.0.2.1")
			b.want(b.send("POST", "/api/private/auth/password-reset", `{"email":"`+viewerEmail+`"}`).Code, http.StatusAccepted, "")
			e.auth.StopMail(context.Background()) // returns when the email is out
			_, link, _ := strings.Cut(e.mailer.Sent[len(e.mailer.Sent)-1].Text, "\n\n")
			token := queryToken(t, strings.TrimSpace(link))
			if got := b.send("POST", "/api/private/auth/password-reset/confirm", `{"token":"`+token+`","password":"`+limitsPassword+`","sign_in":true}`); got.Code >= 300 {
				t.Fatalf("confirm: %d %s", got.Code, got.Body)
			}
			b.me(http.StatusUnauthorized)
			if session, err := e.auth.FinishResetSignIn(context.Background(), e.resetToken(t, viewerEmail), limitsPassword, ""); err != nil || session != "" {
				t.Errorf("session %q, %v", session, err)
			}
			b.login(viewerEmail, http.StatusForbidden, offCode)
			b.signIn("/")
			b.confirm("")
			b.want(b.send("POST", "/api/private/me/totp", `{"current_password":"`+limitsPassword+`"}`).Code, http.StatusCreated, "")
			// An administrator gets in this way only while none is connected.
			session, err := e.auth.FinishResetSignIn(context.Background(), e.resetToken(t, limitsOwner), limitsPassword, "")
			if err != nil || (session != "") != admins {
				t.Errorf("administrator: session %q, %v", session, err)
			}
		})
	}
}

// The answer to a reset request is the same for every account, and comes before any
// look at the accounts: they are locked here.
func TestResetRequestsDoNotWaitForTheAccount(t *testing.T) {
	ctx := context.Background()
	for name, off := range map[string]bool{"passwords on": false, "passwords off": true} {
		t.Run(name, func(t *testing.T) {
			e := newSSOEnv(t, func(o *platformauth.SSO) { o.PasswordOff = off })
			e.connect(t, e.viewerID, false) // has no password
			e.exec(t, `insert into users(email,name,password_hash,disabled_at) values ('disabled@example.test','D','h',now())`)
			tx, err := e.data.Pool.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(ctx) }()
			if _, err := tx.Exec(ctx, `lock table users, password_resets, user_identities in access exclusive mode`); err != nil {
				t.Fatal(err)
			}
			for _, email := range []string{limitsOwner, viewerEmail, "disabled@example.test", "nobody@example.test"} {
				got := e.browser(t, "192.0.2.1").send("POST", "/api/private/auth/password-reset", `{"email":"`+email+`"}`)
				if got.Code != http.StatusAccepted || got.Body.Len() != 0 {
					t.Errorf("%s: %d %s", email, got.Code, got.Body)
				}
			}
		})
	}
}

func (e *ssoEnv) resetToken(t *testing.T, email string) string {
	t.Helper()
	link, err := e.auth.OperatorReset(context.Background(), email, true)
	if err != nil || link == "" {
		t.Fatalf("link %q, %v", link, err)
	}
	return queryToken(t, link)
}

// While no administrator can come in through the provider, they can with their
// password, and only they.
func TestPasswordOffLeavesAdministratorsAWayIn(t *testing.T) {
	e := newPasswordOffEnv(t)
	e.connectAs(t, e.viewerID, "subject-2") // no administrator
	b := e.browser(t, "192.0.2.1")
	open := func(what string) {
		t.Helper()
		e.clock.now = e.clock.now.Add(time.Minute)
		if config := b.config(); !strings.Contains(config, `"password_signin":"administrators"`) {
			t.Errorf("%s: config: %s", what, config)
		}
		b.want(b.send("POST", "/api/private/auth/login", loginBody(viewerEmail, "wrong-password")).Code, http.StatusUnauthorized, "")
		b.login(viewerEmail, http.StatusForbidden, offCode)
		b.login(limitsOwner, http.StatusOK, "")
	}
	open("nobody connected")
	b.confirm("")
	other := e.browser(t, "192.0.2.2")
	other.login(limitsOwner, http.StatusOK, "")
	b.callback(b.link(), "/app?sso=connected&tab=security")

	// Now the provider is the only way in, also for sessions that exist.
	b.me(http.StatusOK)
	other.me(http.StatusUnauthorized)
	b.login(limitsOwner, http.StatusForbidden, offCode)
	b.signIn("/")
	b.confirm("")
	b.want(b.send("DELETE", identityPath, "").Code, http.StatusConflict, offCode)
	b.want(b.send("DELETE", "/api/private/admin/users/"+itoa64(e.viewerID)+"/identity", "").Code, http.StatusConflict, offCode)
	if e.count(t, `select count(*) from user_identities`) != 2 {
		t.Error("disconnected")
	}

	for what, change := range map[string]string{
		"another issuer": `update user_identities set issuer='https://old.example' where user_id=$1`,
		"reset required": `update users set password_reset_required=true where id=$1`,
		"disabled":       `update users set disabled_at=now() where id=$1`,
	} {
		second := e.createAdmin(t, what)
		e.exec(t, change, e.ownerID)
		e.clock.now = e.clock.now.Add(time.Minute)
		e.browser(t, "192.0.2.3").login(second, http.StatusOK, "")
		e.exec(t, `update user_identities set issuer=$2 where user_id=$1`, e.ownerID, e.fake.Issuer())
		e.exec(t, `update users set password_reset_required=false,disabled_at=null where id=$1`, e.ownerID)
		e.browser(t, "192.0.2.3").login(second, http.StatusForbidden, offCode)
	}
}

func (e *ssoEnv) createAdmin(t *testing.T, name string) string {
	t.Helper()
	email := strings.ReplaceAll(name, " ", "-") + "@example.test"
	e.exec(t, `insert into users(email,name,password_hash,is_admin) select $1,$1,password_hash,true from users where id=$2`, email, e.ownerID)
	return email
}

// Someone must be able to notice that passwords work again.
func TestPasswordOffRecordsEachChange(t *testing.T) {
	ctx := context.Background()
	e := newPasswordOffEnv(t)
	entries := func(want string) {
		t.Helper()
		var got string
		if err := e.data.Pool.QueryRow(ctx, `select coalesce(string_agg(substring(action from '[a-z]+$'),' ' order by id),'') from audit_log
			where org_id is null and action like 'instance.password_signin.%'`).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Fatalf("entries %q, want %q", got, want)
		}
	}
	warnings := func(want int) {
		t.Helper()
		if got := strings.Count(e.logs.String(), "level=WARN msg=\"No administrator is connected") + strings.Count(e.logs.String(), "level=WARN msg=\"An administrator is connected"); got != want {
			t.Fatalf("%d warnings, want %d: %s", got, want, e.logs)
		}
	}
	watch := func(auth *platformauth.Auth) {
		t.Helper()
		if err := auth.WatchPasswordSignIn(ctx); err != nil {
			t.Fatal(err)
		}
	}
	e.connectAs(t, e.ownerID, "subject-1")
	e.apply(t)
	watch(e.auth)
	entries("") // nothing changed
	e.exec(t, `update user_identities set issuer='https://old.example'`)
	// The first one who makes use of it is late already.
	b := e.browser(t, "192.0.2.1")
	b.login(limitsOwner, http.StatusOK, "")
	watch(e.auth)
	e.browser(t, "192.0.2.2").login(limitsOwner, http.StatusOK, "")
	entries("opened")
	warnings(1)
	// Another server, or this one after a restart, does not repeat it.
	watch(e.secondServer(t))
	entries("opened")

	e.exec(t, `update user_identities set issuer=$1`, e.fake.Issuer())
	watch(e.auth) // nobody signs in
	watch(e.auth)
	entries("opened closed")
	warnings(3)
	e.exec(t, `update users set disabled_at=now() where id=$1`, e.ownerID)
	var wait sync.WaitGroup
	for range 5 {
		wait.Go(func() { _ = e.auth.WatchPasswordSignIn(ctx) })
	}
	wait.Wait()
	entries("opened closed opened")
	warnings(4)
}

// secondServer has the same database and settings.
func (e *ssoEnv) secondServer(t *testing.T) *platformauth.Auth {
	t.Helper()
	provider, err := oidc.New(oidc.Options{
		Issuer: e.fake.Issuer(), ClientID: e.fake.ClientID, ClientSecret: e.fake.ClientSecret, RedirectURL: e.fake.RedirectURL,
		MasterKey: limitsSecret, AllowPrivate: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	auth := platformauth.New(e.data, e.mailer, nil, "https://supermetry.example", platformauth.WithClock(e.clock))
	if err := auth.EnableSSO(platformauth.SSO{
		Provider: provider, Issuer: e.fake.Issuer(), Name: "Example", SecretKey: limitsSecret, Invites: e.invites,
		SessionLifetime: 24 * time.Hour, PasswordOff: true,
	}); err != nil {
		t.Fatal(err)
	}
	return auth
}

// Such a session is no longer than one from the provider, however active it is.
func TestPasswordOffAdministratorSessionEnds(t *testing.T) {
	for _, reset := range []bool{false, true} {
		e := newPasswordOffEnv(t)
		b := e.browser(t, "192.0.2.1")
		if reset {
			session, err := e.auth.FinishResetSignIn(context.Background(), e.resetToken(t, limitsOwner), limitsPassword, "")
			if err != nil {
				t.Fatal(err)
			}
			b.cookies[platformauth.CookieName] = session
		} else {
			b.login(limitsOwner, http.StatusOK, "")
		}
		if got := e.count(t, `select count(*) from user_sessions where user_id=$1 and hard_expires_at=$2`, e.ownerID, e.clock.now.Add(24*time.Hour)); got != 1 {
			t.Errorf("reset %v: %d sessions with a hard end after 24 hours", reset, got)
		}
		for range 23 {
			e.clock.now = e.clock.now.Add(time.Hour)
			b.me(http.StatusOK)
		}
		e.clock.now = e.clock.now.Add(time.Hour)
		b.me(http.StatusUnauthorized)
	}
	// Otherwise nothing changes.
	e := newSSOEnv(t, nil)
	b := e.browser(t, "192.0.2.1")
	b.login(limitsOwner, http.StatusOK, "")
	e.clock.now = e.clock.now.Add(48 * time.Hour)
	b.me(http.StatusOK)
}

// The connected session goes on, but no longer than one from the provider.
func TestPasswordOffConnectedSessionEnds(t *testing.T) {
	e := newPasswordOffEnv(t)
	b := e.browser(t, "192.0.2.1")
	b.login(limitsOwner, http.StatusOK, "")
	b.confirm("")
	const epoch = `select sign_in_epoch from users where id=$1`
	before := e.count(t, epoch, e.ownerID)
	b.callback(b.link(), "/app?sso=connected&tab=security")
	message := e.notice(t, limitsOwner, "connected to")
	for _, part := range []string{message.Text, message.HTML} {
		if !strings.Contains(part, "it only confirms important actions") || strings.Contains(part, "keeps working") || strings.Contains(part, "disconnect") {
			t.Errorf("email: %s", part)
		}
	}
	if e.count(t, epoch, e.ownerID) == before {
		t.Error("a password sign-in under way can still finish")
	}
	e.clock.now = e.clock.now.Add(24*time.Hour - time.Second)
	b.me(http.StatusOK)
	e.clock.now = e.clock.now.Add(time.Second)
	b.me(http.StatusUnauthorized)
}

// Turning it off keeps the session of someone who still has to connect.
func TestPasswordOffAtTheStart(t *testing.T) {
	e := newPasswordOffEnv(t)
	owner, viewer, viaProvider := e.browser(t, "192.0.2.1"), e.browser(t, "192.0.2.2"), e.browser(t, "192.0.2.3")
	owner.cookies[platformauth.CookieName] = e.passwordSession(t, e.ownerID)
	viewer.cookies[platformauth.CookieName] = e.passwordSession(t, e.viewerID)
	if report := e.apply(t); report.State != platformauth.PasswordSignInAdministrators || report.Unconnected < 2 || report.Ended != 0 {
		t.Errorf("nobody connected: %+v", report)
	}
	before := e.apply(t).Unconnected
	e.connectAs(t, e.ownerID, "subject-1")
	viaProvider.signIn("/")
	if report := e.apply(t); report.State != platformauth.PasswordSignInOff || report.Unconnected != before-1 || report.Ended < 1 {
		t.Errorf("connected: %+v", report)
	}
	owner.me(http.StatusUnauthorized)
	viaProvider.me(http.StatusOK)
	viewer.me(http.StatusOK)
	e.fake.IDToken = func(c map[string]any) { c["sub"] = "subject-2" }
	viewer.confirm("")
	viewer.callback(viewer.link(), "/app?sso=connected&tab=security")
}

func TestPasswordOffFirstSetup(t *testing.T) {
	e := newPasswordOffEnv(t)
	e.exec(t, `truncate users cascade`)
	setup, ok := e.auth.SetupURL(context.Background())
	if !ok {
		t.Fatal("no setup link")
	}
	b := e.browser(t, "192.0.2.1")
	b.want(b.send("POST", "/api/private/setup", `{"token":"`+queryToken(t, setup)+`","email":"`+limitsOwner+`","name":"A","password":"`+limitsPassword+`","org_name":"O"}`).Code, http.StatusCreated, "")
	var bounded bool
	if err := e.data.Pool.QueryRow(context.Background(), `select bool_and(hard_expires_at is not null) from user_sessions`).Scan(&bounded); err != nil || !bounded {
		t.Errorf("session of the setup ends like one of the provider = %t, %v", bounded, err)
	}
	b.login(limitsOwner, http.StatusOK, "")
	b.confirm("")
	b.callback(b.link(), "/app?sso=connected&tab=security")
	b.login(limitsOwner, http.StatusForbidden, offCode)
	b.signIn("/")
}

func TestPasswordOffAdministratorsInvite(t *testing.T) {
	e := newPasswordOffEnv(t)
	service := admin.New(e.data)
	service.RequireInvitations()
	for _, send := range []bool{false, true} {
		if _, err := service.CreateUser(context.Background(), e.ownerID, admin.CreateUserInput{Email: "new@example.test", SendReset: send}); err != admin.ErrInvitationOnly {
			t.Errorf("send=%v: %v", send, err)
		}
	}
	if _, err := e.invites.Create(context.Background(), authz.Principal{UserID: e.ownerID, OrgID: e.orgID, Role: authz.RoleOwner}, "new@example.test", authz.RoleViewer, nil); err != nil {
		t.Error(err)
	}
}
