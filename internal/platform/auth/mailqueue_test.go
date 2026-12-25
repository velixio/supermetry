package auth_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/textproto"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"supermetry/internal/platform/admin"
	"supermetry/internal/platform/auth"
	"supermetry/internal/platform/mail"
)

// heldMail is a mail server that answers when the test says so.
type heldMail struct {
	mu      sync.Mutex
	started []string
	release chan struct{}
	err     error
}

func (*heldMail) Enabled() bool { return true }

func (m *heldMail) Send(ctx context.Context, message mail.Message) error {
	m.mu.Lock()
	m.started = append(m.started, message.To)
	m.mu.Unlock()
	select {
	case <-m.release:
		return m.err
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (m *heldMail) tried() []string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return append([]string(nil), m.started...)
}

func eventually(t *testing.T, what string, ok func() bool) {
	t.Helper()
	for end := time.Now().Add(20 * time.Second); time.Now().Before(end); time.Sleep(5 * time.Millisecond) {
		if ok() {
			return
		}
	}
	t.Fatal(what)
}

func captureSlog(t *testing.T) fmt.Stringer {
	t.Helper()
	var out lockedBuffer
	before := slog.Default()
	slog.SetDefault(slog.New(slog.NewTextHandler(&out, nil)))
	t.Cleanup(func() { slog.SetDefault(before) })
	return &out
}

type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (b *lockedBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.Write(p)
}

func (b *lockedBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.String()
}

func holdMail(env accountEnv, err error) (*auth.Auth, *heldMail) {
	held := &heldMail{release: make(chan struct{}), err: err}
	return auth.New(env.store, held, nil, "https://supermetry.example", auth.WithClock(env.clock)), held
}

func newPerson(t *testing.T, env accountEnv, email string) int64 {
	t.Helper()
	return createUser(t, authEnv{a: env.a, users: env.users, clock: env.clock, store: env.store}, email, "pw-123456789")
}

// The requests are over while the mail server still holds the email. So the answer
// cannot depend on whether there was one.
func TestRequestsEndBeforeTheEmail(t *testing.T) {
	env := newAccountEnv(t)
	userID := newPerson(t, env, "u@example.test")
	newPerson(t, env, "taken@example.test")
	a, held := holdMail(env, nil)
	for _, email := range []string{"u@example.test", "missing@example.test", " U@example.test"} {
		if err := a.RequestReset(ctx, email); err != nil {
			t.Fatalf("%s: %v", email, err)
		}
	}
	for _, email := range []string{"free@example.test", "taken@example.test"} {
		if err := a.StartEmailChange(ctx, userID, email, "pw-123456789"); err != nil {
			t.Fatalf("%s: %v", email, err)
		}
	}
	eventually(t, "the emails did not start", func() bool { return len(held.tried()) == 2 })
	close(held.release)
	a.WaitForMail()
	if got := strings.Join(held.tried(), " "); got != "u@example.test free@example.test" && got != "free@example.test u@example.test" {
		t.Fatalf("sent to %q; want one email each to the account and the free address", got)
	}
}

func TestMailQueueIsBounded(t *testing.T) {
	env := newAccountEnv(t)
	total := auth.MailQueueSize + 3
	for i := range total {
		if _, err := env.store.Pool.Exec(ctx, `insert into users(email,name,password_hash) values($1,'U','h')`, fmt.Sprintf("p%d@example.test", i)); err != nil {
			t.Fatal(err)
		}
	}
	a, held := holdMail(env, nil)
	log := captureSlog(t)
	for i := range total {
		if err := a.RequestReset(ctx, fmt.Sprintf("p%d@example.test", i)); err != nil {
			t.Fatalf("request %d: %v", i, err)
		}
		if i == auth.MailSenders-1 {
			eventually(t, "the senders did not start", func() bool { return len(held.tried()) == auth.MailSenders })
		}
	}
	close(held.release)
	a.WaitForMail()
	if got := len(held.tried()); got != auth.MailQueueSize {
		t.Errorf("%d emails, want %d", got, auth.MailQueueSize)
	}
	if text := log.String(); strings.Count(text, "email not queued") != 3 || strings.Contains(text, "example.test") {
		t.Errorf("log = %q", text)
	}
}

func TestMailQueueTriesAgain(t *testing.T) {
	defer auth.SetMailRetryWaits([]time.Duration{0, 0})()
	for _, c := range []struct {
		err   error
		tries int
	}{
		{errors.New("connect SMTP: refused"), 3},
		{fmt.Errorf("set SMTP recipient: %w", &textproto.Error{Code: 450, Msg: "later for u@example.test"}), 3},
		{fmt.Errorf("set SMTP recipient: %w", &textproto.Error{Code: 550, Msg: "u@example.test unknown"}), 1},
	} {
		env := newAccountEnv(t)
		userID := newPerson(t, env, "u@example.test")
		a, held := holdMail(env, c.err)
		close(held.release)
		log := captureSlog(t)
		if err := a.StartEmailChange(ctx, userID, "new@example.test", "pw-123456789"); err != nil {
			t.Fatal(err)
		}
		a.WaitForMail()
		var open int
		if err := env.store.Pool.QueryRow(ctx, `select count(*) from email_changes`).Scan(&open); err != nil || open != 0 {
			t.Errorf("%v: %d changes left, %v", c.err, open, err)
		}
		if got := len(held.tried()); got != c.tries {
			t.Errorf("%v: %d tries, want %d", c.err, got, c.tries)
		}
		if text := log.String(); strings.Contains(text, "example.test") || strings.Count(text, "given up") != 1 || !strings.Contains(text, fmt.Sprintf("tries=%d", c.tries)) {
			t.Errorf("log = %q", text)
		}
	}
}

func TestShutdownFinishesOrDropsEmails(t *testing.T) {
	env := newAccountEnv(t)
	userID := newPerson(t, env, "u@example.test")
	a, held := holdMail(env, nil)
	if err := a.RequestReset(ctx, "u@example.test"); err != nil {
		t.Fatal(err)
	}
	eventually(t, "not started", func() bool { return len(held.tried()) == 1 })
	done := make(chan error, 1)
	go func() { a.StopMail(ctx); done <- nil }()
	select {
	case err := <-done:
		t.Fatalf("did not wait: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	close(held.release)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if err := a.RequestReset(ctx, "u@example.test"); err != nil || len(held.tried()) != 1 {
		t.Fatalf("after the stop: %v, %d emails", err, len(held.tried()))
	}

	a, held = holdMail(env, nil)
	if err := a.StartEmailChange(ctx, userID, "new@example.test", "pw-123456789"); err != nil {
		t.Fatal(err)
	}
	eventually(t, "not started", func() bool { return len(held.tried()) == 1 })
	short, cancel := context.WithTimeout(ctx, 20*time.Millisecond)
	defer cancel()
	a.StopMail(short)
	var open int
	if err := env.store.Pool.QueryRow(ctx, `select count(*) from email_changes`).Scan(&open); err != nil || open != 0 {
		t.Fatalf("%d changes left after the stop, %v", open, err)
	}
}

func linkToken(t *testing.T, text string) string {
	t.Helper()
	for _, field := range strings.Fields(text) {
		if strings.Contains(field, "/reset/") {
			return tokenFrom(t, field)
		}
	}
	t.Fatalf("no link in %q", text)
	return ""
}

func openLinks(t *testing.T, env accountEnv) (n int) {
	t.Helper()
	if err := env.store.Pool.QueryRow(ctx, `select count(*) from password_resets where used_at is null`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func TestWhatEndsPasswordLinks(t *testing.T) {
	env := newAccountEnv(t)
	newPerson(t, env, "u@example.test")
	other := newPerson(t, env, "other@example.test")
	request := func(email string) string {
		t.Helper()
		env.mailer.Sent = nil
		if err := env.a.RequestReset(ctx, email); err != nil {
			t.Fatal(err)
		}
		env.a.WaitForMail()
		if len(env.mailer.Sent) != 1 {
			t.Fatalf("%d emails", len(env.mailer.Sent))
		}
		return linkToken(t, env.mailer.Sent[0].Text)
	}
	// A new request from the sign-in page leaves the older link.
	first, second := request("u@example.test"), request("u@example.test")
	request("other@example.test")
	if n := openLinks(t, env); n != 3 {
		t.Fatalf("%d open links, want 3", n)
	}
	// A new password ends the others of this account only.
	if err := env.a.FinishReset(ctx, first, "new-password-1"); err != nil {
		t.Fatal(err)
	}
	if err := env.a.FinishReset(ctx, second, "new-password-2"); !errors.Is(err, auth.ErrInvalid) {
		t.Fatalf("second link = %v", err)
	}
	if n := openLinks(t, env); n != 1 {
		t.Fatalf("%d open links, want that of the other account", n)
	}
	// A link from an admin ends the older ones, but only when its email went out.
	a, held := holdMail(env, errors.New("connect SMTP: refused"))
	close(held.release)
	if _, err := a.StartReset(ctx, "other@example.test"); err == nil {
		t.Fatal("no error")
	}
	if n := openLinks(t, env); n != 2 {
		t.Fatalf("%d open links after a failed email, want 2", n)
	}
	if _, err := env.a.StartReset(ctx, "other@example.test"); err != nil {
		t.Fatal(err)
	}
	if n := openLinks(t, env); n != 1 {
		t.Fatalf("%d open links after a new one, want 1", n)
	}
	// So does disabling the account, and no new one comes by itself.
	actor := newPerson(t, env, "admin@example.test")
	if _, err := env.store.Pool.Exec(ctx, `update users set is_admin=true where id=$1`, actor); err != nil {
		t.Fatal(err)
	}
	disabled := true
	if err := admin.New(env.store).UpdateUser(ctx, actor, other, admin.UserPatch{Disabled: &disabled}); err != nil {
		t.Fatal(err)
	}
	if err := env.a.RequestReset(ctx, "other@example.test"); err != nil {
		t.Fatal(err)
	}
	env.a.WaitForMail()
	if n := openLinks(t, env); n != 0 {
		t.Fatalf("%d open links of a disabled account", n)
	}
}

// Two links used at the same time: one wins, the other is refused, and neither
// waits for the other without end.
func TestTwoPasswordLinksAtOnce(t *testing.T) {
	env := newAccountEnv(t)
	newPerson(t, env, "u@example.test")
	for range 2 {
		if err := env.a.RequestReset(ctx, "u@example.test"); err != nil {
			t.Fatal(err)
		}
		env.a.WaitForMail()
	}
	results := make(chan error, 2)
	for i := range 2 {
		token := linkToken(t, env.mailer.Sent[i].Text)
		go func() { results <- env.a.FinishReset(ctx, token, "new-password-1") }()
	}
	a, b := <-results, <-results
	if (a == nil) == (b == nil) || !errors.Is(errors.Join(a, b), auth.ErrInvalid) {
		t.Fatalf("results = %v, %v", a, b)
	}
}

func tooManyEmails(err error) bool {
	var limit *auth.MailLimitError
	return errors.As(err, &limit) && errors.Is(err, auth.ErrRateLimited) && limit.RetryAfter > 7*time.Minute && limit.RetryAfter <= 8*time.Minute
}

// The limit of a user is silent: the answer must not depend on an account.
func TestTheLimitOfAUserIsSilent(t *testing.T) {
	env := newAccountEnv(t)
	userID := newPerson(t, env, "u@example.test")
	a, held := holdMail(env, nil)
	close(held.release)
	log := captureSlog(t)
	for i := range auth.MailOwnerJobs + 1 {
		env.clock.Advance(time.Minute) // for the limit of password checks
		client := auth.WithClientKey(ctx, fmt.Sprintf("192.0.2.%d", i))
		if err := a.StartEmailChange(client, userID, fmt.Sprintf("new%d@example.test", i), "pw-123456789"); err != nil {
			t.Fatalf("change %d: %v", i, err)
		}
	}
	a.WaitForMail()
	if got := len(held.tried()); got != auth.MailOwnerJobs {
		t.Errorf("%d emails, want %d", got, auth.MailOwnerJobs)
	}
	if strings.Count(log.String(), "too many of one user") != 1 {
		t.Errorf("log = %q", log)
	}
}

// The mail server has the whole email, but its answer is lost: a second one would
// probably be a double, and the link in the first one must work.
func TestAnEmailThatMayBeSentIsNotRepeated(t *testing.T) {
	defer auth.SetMailRetryWaits([]time.Duration{0, 0})()
	env := newAccountEnv(t)
	userID := newPerson(t, env, "u@example.test")
	a, held := holdMail(env, errors.New("finish SMTP message: connection lost"))
	close(held.release)
	log := captureSlog(t)
	if err := a.StartEmailChange(ctx, userID, "new@example.test", "pw-123456789"); err != nil {
		t.Fatal(err)
	}
	a.WaitForMail()
	var open int
	if err := env.store.Pool.QueryRow(ctx, `select count(*) from email_changes`).Scan(&open); err != nil || open != 1 {
		t.Errorf("%d changes, %v; want the one of the link", open, err)
	}
	if got := len(held.tried()); got != 1 {
		t.Errorf("%d tries, want 1", got)
	}
	if text := log.String(); !strings.Contains(text, "may not have been sent") || strings.Contains(text, "given up") || strings.Contains(text, "example.test") {
		t.Errorf("log = %q", text)
	}
}

// Requests that need no email never wait for the mail server, a client has only some
// of the places, and an email that is tried again later holds no sender.
func TestOneClientLeavesRoomForOthers(t *testing.T) {
	env := newAccountEnv(t)
	from := func(client string) context.Context { return auth.WithClientKey(ctx, client) }
	for i := range auth.MailSenders + auth.MailOwnerJobs + 3 {
		newPerson(t, env, fmt.Sprintf("p%d@example.test", i))
	}
	a, held := holdMail(env, nil)
	log := captureSlog(t)
	for i := range auth.MailSenders {
		if err := a.RequestReset(ctx, fmt.Sprintf("p%d@example.test", i)); err != nil {
			t.Fatal(err)
		}
	}
	eventually(t, "the senders did not start", func() bool { return len(held.tried()) == auth.MailSenders })
	for i := range auth.MailQueueSize + 20 {
		if err := a.RequestReset(from(fmt.Sprintf("192.0.2.%d", i/10)), fmt.Sprintf("missing%d@example.test", i)); err != nil {
			t.Fatal(err)
		}
		eventually(t, "a request without an email waits", func() bool { return a.MailWaiting() == auth.MailSenders })
	}
	if text := log.String(); text != "" {
		t.Fatalf("log = %q", text)
	}
	for i := range auth.MailOwnerJobs + 2 {
		if i == auth.MailOwnerJobs {
			env.clock.Advance(time.Minute) // for the other limit, of requests per minute
		}
		err := a.RequestReset(from("198.51.100.1"), fmt.Sprintf("p%d@example.test", auth.MailSenders+i))
		if i < auth.MailOwnerJobs && err != nil || i >= auth.MailOwnerJobs && !tooManyEmails(err) {
			t.Fatalf("request %d: %v", i, err)
		}
	}
	last := fmt.Sprintf("p%d@example.test", auth.MailSenders+auth.MailOwnerJobs+2)
	if err := a.RequestReset(from("198.51.100.2"), last); err != nil {
		t.Fatal(err)
	}
	close(held.release)
	a.WaitForMail()
	if got := held.tried(); len(got) != auth.MailSenders+auth.MailOwnerJobs+1 || !strings.Contains(strings.Join(got, " "), last) {
		t.Fatalf("sent to %q", got)
	}
	if n := strings.Count(log.String(), "one client"); n != 2 {
		t.Fatalf("log = %q", log)
	}

	// Requests that needed no email count too, and the answer at the limit is the same
	// for every address: with an account, without one, and asked for already.
	a, held = holdMail(env, nil)
	close(held.release)
	for i := range auth.MailOwnerJobs {
		if err := a.RequestReset(from("198.51.100.3"), fmt.Sprintf("none%d@example.test", i)); err != nil {
			t.Fatal(err)
		}
	}
	env.clock.Advance(time.Minute)
	for _, email := range []string{last, "none@example.test", "none1@example.test"} {
		if err := a.RequestReset(from("198.51.100.3"), email); !tooManyEmails(err) {
			t.Errorf("%s: %v, want the limit of the client", email, err)
		}
	}
	a.WaitForMail()
	if got := held.tried(); len(got) != 0 {
		t.Fatalf("sent to %q", got)
	}

	env.clock.Advance(time.Minute)
	defer auth.SetMailRetryWaits([]time.Duration{time.Hour})()
	a, held = holdMail(env, errors.New("connect SMTP: refused"))
	close(held.release)
	for i := range auth.MailSenders + 2 {
		if err := a.RequestReset(ctx, fmt.Sprintf("p%d@example.test", i)); err != nil {
			t.Fatal(err)
		}
	}
	eventually(t, "a waiting email holds a sender", func() bool { return len(held.tried()) == auth.MailSenders+2 })
	// A stop does not wait for the pause: each has one more try.
	a.StopMail(ctx)
	if got := len(held.tried()); got != 2*(auth.MailSenders+2) {
		t.Fatalf("%d tries", got)
	}
}

func TestANewPasswordEndsChangesOfTheAddress(t *testing.T) {
	env := newAccountEnv(t)
	userID := newPerson(t, env, "u@example.test")
	session, err := env.a.Login(ctx, "u@example.test", "pw-123456789", "", "test")
	if err != nil {
		t.Fatal(err)
	}
	changes := func() (n int) {
		t.Helper()
		if err := env.store.Pool.QueryRow(ctx, `select count(*) from email_changes where used_at is null`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	password := "pw-123456789"
	start := func(a *auth.Auth, email string) {
		t.Helper()
		if err := a.StartEmailChange(ctx, userID, email, password); err != nil {
			t.Fatal(err)
		}
	}
	start(env.a, "a@example.test")
	env.a.WaitForMail()
	if n := changes(); n != 1 {
		t.Fatalf("%d open changes", n)
	}
	if err := env.a.ChangePassword(ctx, userID, password, "new-password-1", session); err != nil {
		t.Fatal(err)
	}
	password = "new-password-1"
	if n := changes(); n != 0 {
		t.Fatalf("%d open changes after a new password", n)
	}
	start(env.a, "b@example.test")
	env.a.WaitForMail()
	env.mailer.Sent = nil
	if err := env.a.RequestReset(ctx, "u@example.test"); err != nil {
		t.Fatal(err)
	}
	env.a.WaitForMail()
	token := linkToken(t, env.mailer.Sent[0].Text)

	// A lock on the table holds the next change in the queue until the password is new.
	tx, err := env.store.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, `select 1 from users where id=$1 for update`, userID); err != nil {
		t.Fatal(err)
	}
	start(env.a, "c@example.test")
	if _, err := tx.Exec(ctx, `update users set password_hash='other' where id=$1`, userID); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	env.a.WaitForMail()
	if n := changes(); n != 1 {
		t.Fatalf("%d open changes, want only the older one", n)
	}
	if err := env.a.FinishReset(ctx, token, "new-password-2"); err != nil {
		t.Fatal(err)
	}
	if n := changes(); n != 0 {
		t.Fatalf("%d open changes after a reset", n)
	}
}

// Of two links that administrators send at the same moment one works.
func TestTwoAdminLinksAtOnce(t *testing.T) {
	env := newAccountEnv(t)
	newPerson(t, env, "u@example.test")
	a, held := holdMail(env, nil)
	results := make(chan error, 2)
	for range 2 {
		go func() {
			_, err := a.StartReset(ctx, "u@example.test")
			results <- err
		}()
	}
	eventually(t, "not started", func() bool { return len(held.tried()) == 2 })
	close(held.release)
	if err := errors.Join(<-results, <-results); err != nil {
		t.Fatal(err)
	}
	if n := openLinks(t, env); n != 1 {
		t.Fatalf("%d open links, want 1", n)
	}
}

// failingFor refuses to send to one address.
type failingFor struct {
	mail.Fake
	address string
	mu      sync.Mutex
	tries   int
}

func (m *failingFor) Send(ctx context.Context, message mail.Message) error {
	if message.To != m.address {
		return m.Fake.Send(ctx, message)
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.tries++
	return errors.New("connect SMTP: refused")
}

func (m *failingFor) tried() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.tries
}

func TestALostNoticeToTheOldAddressIsAudited(t *testing.T) {
	defer auth.SetMailRetryWaits([]time.Duration{time.Hour})()
	env := newAccountEnv(t)
	userID := newPerson(t, env, "old@example.test")
	if _, err := env.store.Pool.Exec(ctx, `with o as (insert into orgs(name,slug) values ('Notice','notice') returning id)
  insert into memberships(org_id,user_id,role) select id,$1,'owner' from o`, userID); err != nil {
		t.Fatal(err)
	}
	mailer := &failingFor{address: "old@example.test"}
	a := auth.New(env.store, mailer, nil, "https://supermetry.example", auth.WithClock(env.clock))
	if err := a.StartEmailChange(ctx, userID, "new@example.test", "pw-123456789"); err != nil {
		t.Fatal(err)
	}
	a.WaitForMail()
	log := captureSlog(t)
	if err := a.ConfirmEmailChange(ctx, userID, messageToken(t, mailer.Sent[0].Text)); err != nil {
		t.Fatal(err)
	}
	eventually(t, "not tried", func() bool { return strings.Contains(log.String(), "trying again") })
	a.StopMail(ctx)
	var entries int
	if err := env.store.Pool.QueryRow(ctx, `select count(*) from audit_log where action='account.email_change_notice_failed' and target_id=$1 and actor_user_id is null`, userID).Scan(&entries); err != nil {
		t.Fatal(err)
	}
	if text := log.String(); entries != 1 || mailer.tried() != 2 || !strings.Contains(text, "given up") || strings.Contains(text, "example.test") {
		t.Fatalf("%d entries, %d tries, log = %q", entries, mailer.tried(), text)
	}
}

// Disabling an account while its new address is confirmed never fails.
func TestConfirmAndDisableAtOnce(t *testing.T) {
	env := newAccountEnv(t)
	actor := newPerson(t, env, "admin@example.test")
	if _, err := env.store.Pool.Exec(ctx, `update users set is_admin=true where id=$1`, actor); err != nil {
		t.Fatal(err)
	}
	service := admin.New(env.store)
	for i := range 40 {
		email := fmt.Sprintf("p%d@example.test", i)
		userID := newPerson(t, env, email)
		if err := env.a.StartEmailChange(ctx, userID, "new-"+email, "pw-123456789"); err != nil {
			t.Fatal(err)
		}
		env.a.WaitForMail()
		token := messageToken(t, env.mailer.Sent[len(env.mailer.Sent)-1].Text)
		confirmed := make(chan error, 1)
		go func() { confirmed <- env.a.ConfirmEmailChange(ctx, userID, token) }()
		disabled := true
		if err := service.UpdateUser(ctx, actor, userID, admin.UserPatch{Disabled: &disabled}); err != nil {
			t.Fatalf("disable: %v", err)
		}
		if err := <-confirmed; err != nil && !errors.Is(err, auth.ErrInvalid) {
			t.Fatalf("confirm: %v", err)
		}
		env.a.WaitForMail()
		env.mailer.Sent = nil
	}
}

// Two changes in a row owe the first address two notices, also while one waits.
func TestEveryChangeHasItsNotice(t *testing.T) {
	env := newAccountEnv(t)
	userID := newPerson(t, env, "old@example.test")
	a, held := holdMail(env, nil)
	token := func(email string) string {
		t.Helper()
		env.mailer.Sent = nil
		if err := env.a.StartEmailChange(ctx, userID, email, "pw-123456789"); err != nil {
			t.Fatal(err)
		}
		env.a.WaitForMail()
		return messageToken(t, env.mailer.Sent[0].Text)
	}
	for _, email := range []string{"second@example.test", "old@example.test", "third@example.test"} {
		if err := a.ConfirmEmailChange(ctx, userID, token(email)); err != nil {
			t.Fatal(err)
		}
	}
	close(held.release)
	a.WaitForMail()
	if got := strings.Join(held.tried(), " "); strings.Count(got, "old@") != 2 || strings.Count(got, "second@") != 1 {
		t.Fatalf("notices to %q", got)
	}
}

func TestTwoDeletionsAtOnce(t *testing.T) {
	env := newAccountEnv(t)
	for i := range 40 {
		userID := newPerson(t, env, fmt.Sprintf("p%d@example.test", i))
		if _, err := env.store.Pool.Exec(ctx, `with o as (insert into orgs(name,slug) values ('Gone',$2) returning id)
  insert into memberships(org_id,user_id,role) select id,$1,'viewer' from o`, userID, fmt.Sprintf("gone-%d", i)); err != nil {
			t.Fatal(err)
		}
		results := make(chan error, 2)
		for range 2 {
			go func() {
				results <- env.store.Tx(ctx, func(tx pgx.Tx) error {
					return auth.TombstoneUserTx(ctx, tx, userID, &userID, env.clock.Now(), "none")
				})
			}()
		}
		if err := errors.Join(<-results, <-results); err != nil {
			t.Fatal(err)
		}
	}
}

// A link from the command line ends the older ones and is recorded, printed or sent.
func TestOperatorPasswordLinks(t *testing.T) {
	env := newAccountEnv(t)
	newPerson(t, env, "u@example.test")
	records := func() (n int) {
		t.Helper()
		if err := env.store.Pool.QueryRow(ctx, `select count(*) from audit_log where org_id is null and action='instance.user.password_reset_started'`).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	for i, printed := range []bool{false, true, true} {
		env.mailer.Sent = nil
		link, err := env.a.OperatorReset(ctx, "u@example.test", printed)
		if err != nil {
			t.Fatal(err)
		}
		// The email is out when the call returns, because the process ends then.
		if (link != "") != printed || (len(env.mailer.Sent) == 1) == printed {
			t.Errorf("printed=%v: link %q, %d emails", printed, link, len(env.mailer.Sent))
		}
		if open, recorded := openLinks(t, env), records(); open != 1 || recorded != i+1 {
			t.Errorf("printed=%v: %d open links, want 1; %d records, want %d", printed, open, recorded, i+1)
		}
	}
	if link, err := env.a.OperatorReset(ctx, "missing@example.test", true); link != "" || err != nil || records() != 3 {
		t.Errorf("no account: link %q, %v, %d records", link, err, records())
	}
}
