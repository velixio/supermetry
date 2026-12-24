package appissues_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"net/textproto"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"supermetry/internal/appissues"
	"supermetry/internal/platform/mail"
)

// digestFixture is project 7 in America/New_York with the week of Monday
// 2026-11-09 (EST, UTC-5, so the week is 2026-11-09T05:00Z up to
// 2026-11-16T05:00Z) filled with hand-countable data.
type digestFixture struct {
	notifyFixture
	digester *appissues.Digester
	weekFrom time.Time
	dave     int64
}

func newDigestFixture(t *testing.T) digestFixture {
	t.Helper()
	n := newNotifyFixture(t)
	ctx := context.Background()
	mustExec := func(sql string, args ...any) {
		t.Helper()
		if _, err := n.pool.Exec(ctx, sql, args...); err != nil {
			t.Fatal(err)
		}
	}
	mustExec(`update sites set timezone='America/New_York' where id=7`)
	ny, err := time.LoadLocation("America/New_York")
	if err != nil {
		t.Fatal(err)
	}
	f := digestFixture{notifyFixture: n, weekFrom: time.Date(2026, 11, 9, 0, 0, 0, 0, ny)}
	f.digester = appissues.NewDigester(n.pool, n.sender, "https://stats.example.test", n.clock.Now)

	// Three issues first seen in the local week: one early, one late Sunday and
	// one at 23:30 EST on Sunday, which is already Monday in UTC. The decoys
	// sit just outside, 23:30 EST the Sunday before and just after the week.
	for i, at := range []string{"2026-11-10T12:00:00Z", "2026-11-15T12:00:00Z", "2026-11-16T04:30:00Z", "2026-11-09T04:30:00Z", "2026-11-16T05:30:00Z"} {
		mustExec(`insert into app_issues(site_id,fingerprint,kind,title,first_seen,last_seen,event_count) values (7,$1,'error','New issue','`+at+`','`+at+`',0)`, fmt.Sprintf("new%d", i))
	}
	mustExec(`update app_issues set regressed_at='2026-11-12T10:00:00Z' where id=$1`, n.issue)
	mustExec(`update app_issues set title='Failure for jane@corp.test' where id=$1`, n.other)
	n.events(t, n.issue, 120, time.Date(2026, 11, 12, 12, 0, 0, 0, time.UTC), nil)
	n.events(t, n.other, 30, time.Date(2026, 11, 13, 12, 0, 0, 0, time.UTC), nil)
	n.events(t, n.issue, 50, time.Date(2026, 11, 17, 12, 0, 0, 0, time.UTC), nil) // after the week

	session := func(i int, started, install, status string) {
		mustExec(`insert into app_sessions(site_id,started,session_hash,install_hash,status,updated_at) values (7,$1,$2,$3,$4,$1)`,
			started, []byte(fmt.Sprintf("s-%s-%d", started, i)), []byte(install), status)
	}
	for i := 0; i < 40; i++ { // this week: 1 of 40 installs crashed = 97.5%
		status := "exited"
		if i == 0 {
			status = "crashed"
		}
		session(i, "2026-11-12T12:00:00Z", fmt.Sprintf("inst%d", i), status)
	}
	for i := 0; i < 40; i++ { // the week before: 2 of 40 = 95%
		status := "exited"
		if i < 2 {
			status = "crashed"
		}
		session(i, "2026-11-05T12:00:00Z", fmt.Sprintf("inst%d", i), status)
	}
	session(99, "2026-11-16T05:30:00Z", "late", "crashed") // after the week: not counted

	mustExec(`insert into users(email,name,password_hash) values ('dave2@example.test','Dave2','h')`)
	if err := n.pool.QueryRow(ctx, `select id from users where email='dave2@example.test'`).Scan(&f.dave); err != nil {
		t.Fatal(err)
	}
	mustExec(`insert into memberships(org_id,user_id,role) values (1,$1,'viewer')`, f.dave)
	// alice opted in; dave (a viewer) did not; bob has no access to project 7
	// and carol is in another organisation: both opted in on paper.
	for _, u := range []int64{n.alice, n.bob, n.outsider} {
		mustExec(`insert into user_notification_prefs(user_id,site_id,weekly_digest) values ($1,7,true)`, u)
	}
	mustExec(`insert into user_notification_prefs(user_id,site_id,weekly_digest) values ($1,7,false)`, f.dave)
	return f
}

func TestDigestHandComputed(t *testing.T) {
	f := newDigestFixture(t)
	d, err := f.digester.BuildDigest(context.Background(), 7, f.weekFrom)
	if err != nil {
		t.Fatal(err)
	}
	if d.NewIssues != 3 || d.RegressedIssues != 1 {
		t.Fatalf("new=%d regressed=%d, want 3 and 1", d.NewIssues, d.RegressedIssues)
	}
	if len(d.Top) != 2 || d.Top[0].ID != f.issue || d.Top[0].Events != 120 || d.Top[1].Events != 30 {
		t.Fatalf("top = %+v, want 120 then 30 events", d.Top)
	}
	if !d.HasCrashFree || !d.HasPriorCrashFree || math.Abs(d.CrashFreeUsers-0.975) > 1e-9 || math.Abs(d.PriorCrashFreeUsers-0.95) > 1e-9 {
		t.Fatalf("crash-free users = %v (prior %v), want 0.975 and 0.95", d.CrashFreeUsers, d.PriorCrashFreeUsers)
	}
}

func TestDigestSendsOncePerWeekToOptedInReaders(t *testing.T) {
	f := newDigestFixture(t)
	ctx := context.Background()
	run := func(at string) int {
		t.Helper()
		parsed, err := time.Parse(time.RFC3339, at)
		if err != nil {
			t.Fatal(err)
		}
		f.clock.t = parsed
		sent, err := f.digester.Run(ctx)
		if err != nil {
			t.Fatal(err)
		}
		return sent
	}
	// Before Monday 09:00 in New York and from 24 hours later on nothing is sent.
	for _, at := range []string{"2026-11-15T14:30:00Z", "2026-11-16T13:59:00Z", "2026-11-17T14:00:00Z", "2026-11-18T14:30:00Z"} {
		if n := run(at); n != 0 {
			t.Fatalf("%s: sent %d, want 0 outside the 24 hours", at, n)
		}
	}
	if n := run("2026-11-16T14:30:00Z"); n != 1 {
		t.Fatalf("Monday 09:30 EST: sent %d, want 1 (alice only)", n)
	}
	if n := run("2026-11-16T14:45:00Z"); n != 0 {
		t.Fatalf("second run in the same hour sent %d, want 0", n)
	}
	if n := run("2026-11-17T13:30:00Z"); n != 0 {
		t.Fatalf("run on Tuesday morning sent %d, want 0", n)
	}
	if len(f.sender.sent) != 1 || f.sender.sent[0].To != "alice@example.test" {
		t.Fatalf("mail = %+v, want exactly one to alice", f.sender.sent)
	}
	text := f.sender.sent[0].Text
	for _, want := range []string{"New issues: 3", "Regressed issues: 1", "120 events", "97.5%", "95.0%", "https://stats.example.test/app/org/"} {
		if !strings.Contains(text, want) {
			t.Errorf("digest lacks %q:\n%s", want, text)
		}
	}
	// No user identifiers: the only address anywhere is the recipient, the
	// error title's address is redacted, and no install hash shows up.
	for _, m := range regexp.MustCompile(`[[:alnum:]._+-]+@[[:alnum:].-]+`).FindAllString(f.sender.sent[0].Subject+"\n"+text, -1) {
		if m != "alice@example.test" && !strings.HasPrefix(m, "alice@") {
			t.Errorf("digest carries another address %q:\n%s", m, text)
		}
	}
	if strings.Contains(text, "jane@") || strings.Contains(text, "inst0") {
		t.Fatalf("digest leaks user data:\n%s", text)
	}
	// The next ISO week mails again.
	if n := run("2026-11-23T14:30:00Z"); n != 1 {
		t.Fatalf("next Monday: sent %d, want 1", n)
	}
}

// scriptedSender answers each attempt with the next of errs, then takes the mail.
type scriptedSender struct {
	mu             sync.Mutex
	errs           []error
	attempts, sent int
	onSend         func()
}

func (s *scriptedSender) Enabled() bool { return true }

func (s *scriptedSender) Send(context.Context, mail.Message) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.attempts++
	if s.onSend != nil {
		s.onSend()
	}
	if len(s.errs) > 0 {
		err := s.errs[0]
		s.errs = s.errs[1:]
		return err
	}
	s.sent++
	return nil
}

var (
	errDigestDown    = errors.New("connect SMTP: refused")
	digestDue        = time.Date(2026, 11, 16, 14, 0, 0, 0, time.UTC) // Monday 09:00 in New York
	digestWindowEnds = digestDue.Add(24 * time.Hour)
)

func (f digestFixture) digesterWith(sender mail.Sender) *appissues.Digester {
	return appissues.NewDigester(f.pool, sender, "https://stats.example.test", f.clock.Now)
}

func TestDigestRetriesWithGrowingPausesForADay(t *testing.T) {
	f := newDigestFixture(t)
	sender := &scriptedSender{errs: slices.Repeat([]error{errDigestDown}, 1000)}
	digester := f.digesterWith(sender)
	var after []int
	for f.clock.t = digestDue; f.clock.t.Before(digestWindowEnds.Add(time.Hour)); f.clock.t = f.clock.t.Add(time.Minute) {
		before := sender.attempts
		_, err := digester.Run(context.Background())
		if tried := sender.attempts > before; tried != (err != nil) {
			t.Fatalf("%s: tried %t, error %v", f.clock.t, tried, err)
		} else if tried {
			after = append(after, int(f.clock.t.Sub(digestDue).Minutes()))
		}
	}
	if want := []int{0, 5, 15, 35, 75, 155, 315, 635, 1275}; !slices.Equal(after, want) {
		t.Fatalf("attempts after %v minutes, want %v", after, want)
	}
	// The next week starts anew.
	sender.errs = nil
	f.clock.t = digestDue.AddDate(0, 0, 7)
	if n, err := digester.Run(context.Background()); err != nil || n != 1 {
		t.Fatalf("next week sent %d (%v), want 1", n, err)
	}
}

// The server stops during an attempt, and another one starts hours later.
func TestDigestSurvivesARestart(t *testing.T) {
	f := newDigestFixture(t)
	ctx, stop := context.WithCancel(context.Background())
	defer stop()
	sender := &scriptedSender{errs: []error{context.Canceled}, onSend: stop}
	f.clock.t = digestDue
	if n, err := f.digesterWith(sender).Run(ctx); !errors.Is(err, context.Canceled) || n != 0 {
		t.Fatalf("stopped run sent %d (%v)", n, err)
	}
	sender.onSend = nil
	f.clock.t = digestWindowEnds.Add(-time.Minute)
	if n, err := f.digesterWith(sender).Run(context.Background()); err != nil || n != 1 {
		t.Fatalf("after the restart sent %d (%v), want 1", n, err)
	}
	if n, err := f.digesterWith(sender).Run(context.Background()); err != nil || n != 0 || sender.sent != 1 {
		t.Fatalf("after another restart sent %d (%v), %d in all; want 1 in all", n, err, sender.sent)
	}
}

func TestDigestOfTwoServersGoesOutOnce(t *testing.T) {
	f := newDigestFixture(t)
	sender := &scriptedSender{}
	f.clock.t = digestDue
	var servers sync.WaitGroup
	for range 4 {
		digester := f.digesterWith(sender)
		servers.Go(func() {
			if _, err := digester.Run(context.Background()); err != nil {
				t.Error(err)
			}
		})
	}
	servers.Wait()
	if sender.sent != 1 {
		t.Fatalf("%d digests, want 1", sender.sent)
	}
}

func TestDigestIsNotRepeatedIfItMayHaveBeenSent(t *testing.T) {
	for name, tt := range map[string]struct {
		err  error
		want int // attempts
	}{
		"no answer at the end": {fmt.Errorf("finish SMTP message: %w", io.EOF), 1},
		"refused at the end":   {fmt.Errorf("finish SMTP message: %w", &textproto.Error{Code: 451, Msg: "later"}), 2},
		"no connection":        {errDigestDown, 2},
	} {
		t.Run(name, func(t *testing.T) {
			f := newDigestFixture(t)
			sender := &scriptedSender{errs: []error{tt.err}}
			digester := f.digesterWith(sender)
			for f.clock.t = digestDue; f.clock.t.Before(digestWindowEnds); f.clock.t = f.clock.t.Add(time.Hour) {
				_, _ = digester.Run(context.Background())
			}
			if sender.attempts != tt.want || sender.sent != tt.want-1 {
				t.Fatalf("%d attempts, %d sent; want %d attempts", sender.attempts, sender.sent, tt.want)
			}
		})
	}
}

// The database can fail at the moment when a failed digest is to be freed again.
func TestDigestIsFreedLater(t *testing.T) {
	f := newDigestFixture(t)
	exec := func(sql string) {
		t.Helper()
		if _, err := f.pool.Exec(context.Background(), sql); err != nil {
			t.Fatal(err)
		}
	}
	exec(`create function refuse_release() returns trigger language plpgsql as $$ begin raise exception 'down'; end $$`)
	exec(`create trigger refuse_release before update on user_notification_prefs for each row when (new.last_digest_week is null) execute function refuse_release()`)
	sender := &scriptedSender{errs: []error{errDigestDown}}
	digester := f.digesterWith(sender)
	f.clock.t = digestDue
	if _, err := digester.Run(context.Background()); err == nil {
		t.Fatal("send failure not reported")
	}
	exec(`drop trigger refuse_release on user_notification_prefs`)
	f.clock.t = digestDue.Add(5 * time.Minute)
	if n, err := digester.Run(context.Background()); err != nil || n != 1 {
		t.Fatalf("sent %d (%v), want 1", n, err)
	}
}

func TestDigestRetriesAfterSendFailureWithoutDuplicates(t *testing.T) {
	f := newDigestFixture(t)
	ctx := context.Background()
	f.clock.t = time.Date(2026, 11, 16, 14, 10, 0, 0, time.UTC)
	f.sender.fail = true
	if _, err := f.digester.Run(ctx); err == nil {
		t.Fatal("send failure not reported")
	}
	f.sender.fail = false
	f.clock.t = f.clock.t.Add(20 * time.Minute)
	if n, err := f.digester.Run(ctx); err != nil || n != 1 {
		t.Fatalf("retry sent %d (%v), want 1", n, err)
	}
	if n, _ := f.digester.Run(ctx); n != 0 {
		t.Fatalf("third run sent %d, want 0", n)
	}
}
