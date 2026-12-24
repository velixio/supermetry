package mail

import (
	"context"
	"errors"
	"fmt"
	"net/textproto"
	"strings"
	"testing"
	"time"
)

// answers sends with one fixed result for each address.
type answers struct {
	results map[string]error
	asked   []string
	wait    time.Duration
}

func (*answers) Enabled() bool { return true }

func (a *answers) Send(ctx context.Context, m Message) error {
	a.asked = append(a.asked, m.To)
	if a.wait > 0 {
		select {
		case <-time.After(a.wait):
		case <-ctx.Done():
			return fmt.Errorf("SMTP greeting: %w", ctx.Err())
		}
	}
	return a.results[m.To]
}

func refusal(step string, code int) error {
	return &SendError{cause: fmt.Errorf("%s: %w", step, &textproto.Error{Code: code, Msg: "no"})}
}

type savedKeys struct {
	keys [][]byte
	fail int // so many saves fail
}

func (s *savedKeys) memory(scope string) *SentTo {
	return NewSentTo(scope, s.keys, func(ctx context.Context, key []byte) error {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		if s.fail > 0 {
			s.fail--
			return errors.New("no database")
		}
		s.keys = append(s.keys, key)
		return nil
	})
}

func TestSendToAllRepeatsNobody(t *testing.T) {
	ctx := context.Background()
	recipients := []string{"a@x.test", "b@x.test", "a@X.test ", "c@x.test", "A@x.test"}
	sender := &answers{results: map[string]error{"b@x.test": refusal("set SMTP recipient", 550)}}
	saved := &savedKeys{}
	err := SendToAll(ctx, sender, recipients, saved.memory("1"), nil, Message{Text: "x"})
	var failed *RecipientsError
	if !errors.As(err, &failed) || failed.Failed != 1 || failed.Total != 4 || err.Error() != "1 of 4 recipients failed: set SMTP recipient" {
		t.Fatalf("first attempt = %v", err)
	}
	if got := strings.Join(sender.asked, " "); got != "a@x.test b@x.test c@x.test A@x.test" {
		t.Fatalf("asked %q", got)
	}
	// The next attempt, after a change of the spelling and with one more.
	sender.asked, sender.results = nil, nil
	if err := SendToAll(ctx, sender, []string{" a@X.TEST", "b@x.test", "c@x.test", "A@x.test", "d@x.test"}, saved.memory("1"), nil, Message{Text: "x"}); err != nil {
		t.Fatal(err)
	}
	// The one that failed comes last.
	if got := strings.Join(sender.asked, " "); got != "d@x.test b@x.test" {
		t.Fatalf("asked %q", got)
	}
	// Another message goes to all.
	sender.asked = nil
	if err := SendToAll(ctx, sender, []string{"a@x.test"}, saved.memory("2"), nil, Message{}); err != nil || len(sender.asked) != 1 {
		t.Fatalf("another message: %v, asked %q", err, sender.asked)
	}
	for _, key := range saved.keys {
		if len(key) != 32 || strings.Contains(string(key), "x.test") {
			t.Fatalf("saved %q", key)
		}
	}
}

func TestSendToAllStopsWhenTheServerIsTheProblem(t *testing.T) {
	for _, c := range []struct {
		err  error
		goes bool
	}{
		{refusal("set SMTP recipient", 550), true},
		{refusal("set SMTP recipient", 450), true},
		{refusal("finish SMTP message", 554), true},
		{&SendError{cause: errors.New("parse SMTP recipient: no angle-addr")}, true},
		{refusal("set SMTP recipient", 421), true},
		{refusal("set SMTP sender", 550), false},
		{refusal("authenticate SMTP", 535), false},
		{&SendError{cause: errors.New("connect SMTP: refused")}, false},
		{&SendError{cause: errors.New("set SMTP recipient: i/o timeout")}, true},
		{&SendError{cause: errors.New("finish SMTP message: i/o timeout")}, true},
		{&SendError{cause: errors.New("SMTP greeting: i/o timeout")}, false},
		{errors.New("something else"), false},
	} {
		sender := &answers{results: map[string]error{"b@x.test": c.err}}
		err := SendToAll(context.Background(), sender, []string{"a@x.test", "b@x.test", "c@x.test"}, nil, nil, Message{})
		var failed *RecipientsError
		if !errors.As(err, &failed) {
			t.Fatalf("%v: got %v", c.err, err)
		}
		wantAsked, wantFailed := 2, 2
		if c.goes {
			wantAsked, wantFailed = 3, 1
		}
		if len(sender.asked) != wantAsked || failed.Failed != wantFailed || failed.Total != 3 {
			t.Errorf("%v: asked %q, %v", c.err, sender.asked, err)
		}
	}
}

func timeout(step string) error {
	return &SendError{cause: fmt.Errorf("%s: %w", step, context.DeadlineExceeded)}
}

// The time that is left decides who comes next, never who is cut off.
func TestSendToAllInSeveralRuns(t *testing.T) {
	sender := &answers{wait: 100 * time.Millisecond}
	recipients := make([]string, 8)
	for i := range recipients {
		recipients[i] = fmt.Sprintf("r%d@x.test", i)
	}
	saved := &savedKeys{}
	runs := 0
	for ; runs < 8; runs++ {
		err := SendToAll(context.Background(), sender, recipients, saved.memory("1"), &Allowance{Start: 250 * time.Millisecond, Each: 10 * time.Second}, Message{})
		if err == nil {
			break
		}
		if !GotOn(err) {
			t.Fatalf("run %d: %v", runs, err)
		}
	}
	if runs == 0 || runs == 8 || len(sender.asked) != 8 || len(saved.keys) != 8 {
		t.Fatalf("%d runs, asked %q, %d saved", runs, sender.asked, len(saved.keys))
	}
	// Without a memory the next attempt starts at the first one again.
	if err := SendToAll(context.Background(), sender, recipients, nil, &Allowance{Start: 250 * time.Millisecond, Each: 10 * time.Second}, Message{}); err == nil || GotOn(err) {
		t.Errorf("without a memory: %v", err)
	}
	refused := &answers{results: map[string]error{"r1@x.test": refusal("authenticate SMTP", 535)}}
	if err := SendToAll(context.Background(), refused, recipients, (&savedKeys{}).memory("1"), nil, Message{}); err == nil || GotOn(err) {
		t.Errorf("sign-in refused: %v", err)
	}
}

// Addresses on which the server hangs use up the time only once before the others
// had their turn.
func TestSendToAllTriesBadAddressesLast(t *testing.T) {
	sender := &answers{wait: 60 * time.Millisecond, results: map[string]error{"bad1@x.test": timeout("set SMTP recipient"), "bad2@x.test": timeout("set SMTP recipient")}}
	recipients := []string{"bad1@x.test", "bad2@x.test", "a@x.test", "b@x.test"}
	saved := &savedKeys{}
	run := func() error {
		return SendToAll(context.Background(), sender, recipients, saved.memory("1"), &Allowance{Start: 50 * time.Millisecond, Each: 10 * time.Second}, Message{})
	}
	for i := range 3 { // bad1, bad2, a
		if err := run(); !GotOn(err) {
			t.Fatalf("run %d: %v", i, err)
		}
	}
	// b was the last one without a try, and is off the list before the next time-out.
	if err := run(); !GotOn(err) || sender.asked[3] != "b@x.test" {
		t.Fatalf("fourth run: %v, asked %q", err, sender.asked)
	}
	// Now only those are left that failed before: this counts.
	var failed *RecipientsError
	if err := run(); err == nil || GotOn(err) || !errors.As(err, &failed) || failed.Failed != 2 || failed.Total != 4 {
		t.Fatalf("fifth run: %v, asked %q", err, sender.asked)
	}
}

// Of those that failed, the one tried longest ago comes first, so that two hanging
// addresses do not keep a third from its second try.
func TestSendToAllTakesTurnsAmongFailed(t *testing.T) {
	sender := &answers{wait: 60 * time.Millisecond, results: map[string]error{
		"bad1@x.test": timeout("set SMTP recipient"), "bad2@x.test": timeout("set SMTP recipient"), "later@x.test": refusal("set SMTP recipient", 450)}}
	recipients := []string{"bad1@x.test", "bad2@x.test", "later@x.test"}
	saved := &savedKeys{}
	for range 6 {
		_ = SendToAll(context.Background(), sender, recipients, saved.memory("1"), &Allowance{Start: 50 * time.Millisecond, Each: 10 * time.Second}, Message{})
	}
	if got := strings.Join(sender.asked, " "); got != "bad1@x.test bad2@x.test later@x.test bad1@x.test bad2@x.test later@x.test" {
		t.Fatalf("asked %q", got)
	}
}

func TestUnsent(t *testing.T) {
	saved := &savedKeys{}
	memory := saved.memory("1")
	_ = memory.add(context.Background(), "a@x.test")
	memory.addFailed(context.Background(), "b@x.test")
	if err := Unsent([]string{"a@x.test", "b@x.test", "B@x.test", "b@X.test"}, saved.memory("1"), errors.New("late")); err.Failed != 2 || err.Total != 3 || err.Error() != "2 of 3 recipients failed: late" {
		t.Fatalf("%v", err)
	}
}

func TestAllowance(t *testing.T) {
	try := func(a *Allowance, err error) {
		if got := a.Do(context.Background(), func(context.Context) error { return err }); got != err {
			t.Fatalf("Do() = %v, want %v", got, err)
		}
	}
	for step, waits := range map[string]bool{
		"connect SMTP": true, "start SMTP TLS": true, "create SMTP client": true, "SMTP greeting": true, "authenticate SMTP": true, "set SMTP sender": true,
		"set SMTP recipient": false, "open SMTP message": false, "write SMTP message": false, "finish SMTP message": false,
	} {
		a := &Allowance{Start: time.Minute, Each: time.Minute}
		if try(a, timeout(step)); a.Waits() != waits {
			t.Errorf("after a time-out at %q: waits = %t", step, a.Waits())
		}
	}
	a := &Allowance{Start: time.Minute, Each: time.Minute}
	if try(a, refusal("authenticate SMTP", 535)); a.Waits() {
		t.Error("waits after a quick refusal")
	}
	if a = nil; a.Waits() {
		t.Error("nil waits")
	}
}

func TestSilence(t *testing.T) {
	now := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	silence := NewSilence(func() time.Time { return now })
	try := func(after time.Duration, err error) {
		now = now.Add(after)
		a := Allowance{Start: time.Minute, Each: time.Minute, Silence: silence}
		_ = a.Do(context.Background(), func(context.Context) error { return err })
	}
	lasts := func(want bool, when string) {
		t.Helper()
		if silence.Lasts(time.Hour) != want {
			t.Fatalf("%s: lasts an hour = %t", when, !want)
		}
	}
	stalled := func(after time.Duration) {
		for ; after > 0; after -= 5 * time.Minute {
			try(5*time.Minute, timeout("connect SMTP"))
		}
	}
	lasts(false, "at the start")
	try(0, timeout("connect SMTP"))
	stalled(55 * time.Minute)
	lasts(false, "after 55 minutes")
	stalled(5 * time.Minute)
	lasts(true, "after an hour")
	try(time.Second, refusal("set SMTP recipient", 550))
	lasts(false, "after a recipient was reached")
	try(time.Second, timeout("connect SMTP"))
	stalled(30 * time.Minute)
	try(3*time.Hour, timeout("connect SMTP"))
	lasts(false, "after a time without a try")
	stalled(time.Hour)
	lasts(true, "after another hour")
}

func TestSendToAllWhenASuccessCannotBeSaved(t *testing.T) {
	recipients := []string{"a@x.test", "b@x.test", "c@x.test"}
	// Once is tried again.
	sender, saved := &answers{}, &savedKeys{fail: 1}
	if err := SendToAll(context.Background(), sender, recipients, saved.memory("1"), nil, Message{}); err != nil || len(saved.keys) != 3 {
		t.Fatalf("one failure: %v, %d saved", err, len(saved.keys))
	}
	// Then it stops, so that only one email can be sent twice.
	sender, saved = &answers{}, &savedKeys{fail: 2}
	err := SendToAll(context.Background(), sender, recipients, saved.memory("1"), nil, Message{})
	if len(sender.asked) != 1 || err == nil || !strings.Contains(err.Error(), "2 of 3 recipients failed: save who has the email") {
		t.Fatalf("asked %q, %v", sender.asked, err)
	}
	// After the last one everybody has it.
	sender, saved = &answers{}, &savedKeys{fail: 2}
	if err := SendToAll(context.Background(), sender, recipients[:1], saved.memory("1"), nil, Message{}); err != nil {
		t.Fatalf("last one: %v", err)
	}
}

// The email is on its way when the server is stopped: that it was sent must be saved.
func TestSentIsSavedAfterAStop(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	saved := &savedKeys{}
	memory := saved.memory("1")
	cancel()
	if err := memory.add(ctx, "a@x.test"); err != nil || len(saved.keys) != 1 {
		t.Fatalf("add = %v, %d saved", err, len(saved.keys))
	}
}

func TestPublicDetail(t *testing.T) {
	send := func(user, to, text string) error {
		return fmt.Errorf("send alert email: %w", &SendError{cause: errors.New(text), user: user, to: to})
	}
	for _, c := range []struct {
		err  error
		want string
	}{
		{send("smtp", "bob@x.test", "connect SMTP: dial tcp: refused"), "send alert email: connect SMTP: dial tcp: refused"},
		{send("smtp", "bob@x.test", "set SMTP recipient: 550 5.1.1 <Bob@X.test>: user bob unknown"), "send alert email: set SMTP recipient: 550 5.1.1 <[address]>: user [address] unknown"},
		{send("AKIA99", "b@x.test", "authenticate SMTP: 535 akia99 is not allowed"), "send alert email: authenticate SMTP: 535 [sign-in name] is not allowed"},
		{send("me@corp.test", "b@x.test", "authenticate SMTP: 535 me@corp.test: wrong password"), "send alert email: authenticate SMTP: 535 [address]: wrong password"},
		{send("me", "b@x.test", "odd error of me for b@x.test"), "send alert email: odd error of [sign-in name] for [address]"},
		{errors.New("other for b@x.test"), "other for [address]"},
	} {
		if got := PublicDetail(c.err); got != c.want {
			t.Errorf("got  %q\nwant %q", got, c.want)
		}
	}
}
