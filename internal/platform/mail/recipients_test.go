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
	err := SendToAll(ctx, sender, recipients, saved.memory("1"), Message{Text: "x"})
	var failed *RecipientsError
	if !errors.As(err, &failed) || failed.Failed != 1 || failed.Total != 4 || err.Error() != "1 of 4 recipients failed: set SMTP recipient" {
		t.Fatalf("first attempt = %v", err)
	}
	if got := strings.Join(sender.asked, " "); got != "a@x.test b@x.test c@x.test A@x.test" {
		t.Fatalf("asked %q", got)
	}
	// The next attempt, after a change of the spelling and with one more.
	sender.asked, sender.results = nil, nil
	if err := SendToAll(ctx, sender, []string{" a@X.TEST", "b@x.test", "c@x.test", "A@x.test", "d@x.test"}, saved.memory("1"), Message{Text: "x"}); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(sender.asked, " "); got != "b@x.test d@x.test" {
		t.Fatalf("asked %q", got)
	}
	// Another message goes to all.
	sender.asked = nil
	if err := SendToAll(ctx, sender, []string{"a@x.test"}, saved.memory("2"), Message{}); err != nil || len(sender.asked) != 1 {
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
		{refusal("set SMTP recipient", 421), false},
		{refusal("set SMTP sender", 550), false},
		{refusal("authenticate SMTP", 535), false},
		{&SendError{cause: errors.New("connect SMTP: refused")}, false},
		{&SendError{cause: errors.New("set SMTP recipient: i/o timeout")}, false},
		{&SendError{cause: errors.New("finish SMTP message: i/o timeout")}, false},
		{errors.New("something else"), false},
	} {
		sender := &answers{results: map[string]error{"b@x.test": c.err}}
		err := SendToAll(context.Background(), sender, []string{"a@x.test", "b@x.test", "c@x.test"}, nil, Message{})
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

func TestSendToAllHasALimitForAllRecipients(t *testing.T) {
	sender := &answers{wait: 200 * time.Millisecond}
	recipients := make([]string, 50)
	for i := range recipients {
		recipients[i] = fmt.Sprintf("r%d@x.test", i)
	}
	saved := &savedKeys{}
	err := sendToAll(context.Background(), sender, recipients, saved.memory("1"), Message{}, time.Second)
	var failed *RecipientsError
	if !errors.As(err, &failed) || failed.Total != 50 || failed.Failed != 50-len(saved.keys) || len(saved.keys) == 0 || len(saved.keys) > 5 {
		t.Fatalf("%v with %d sent", err, len(saved.keys))
	}
	if !GotOn(err) {
		t.Errorf("%v: it reached somebody and ran out of time", err)
	}
	// Without a memory the next attempt would start at the first one again.
	if err := sendToAll(context.Background(), sender, recipients, nil, Message{}, time.Second); err == nil || GotOn(err) {
		t.Errorf("without a memory: %v", err)
	}
	// Nobody was reached, or it was no time-out.
	if err := sendToAll(context.Background(), sender, recipients, (&savedKeys{}).memory("1"), Message{}, 50*time.Millisecond); err == nil || GotOn(err) {
		t.Errorf("nobody reached: %v", err)
	}
	refused := &answers{results: map[string]error{"r1@x.test": refusal("authenticate SMTP", 535)}}
	if err := SendToAll(context.Background(), refused, recipients, (&savedKeys{}).memory("1"), Message{}); err == nil || GotOn(err) {
		t.Errorf("sign-in refused: %v", err)
	}
}

func TestSendToAllWhenASuccessCannotBeSaved(t *testing.T) {
	recipients := []string{"a@x.test", "b@x.test", "c@x.test"}
	// Once is tried again.
	sender, saved := &answers{}, &savedKeys{fail: 1}
	if err := SendToAll(context.Background(), sender, recipients, saved.memory("1"), Message{}); err != nil || len(saved.keys) != 3 {
		t.Fatalf("one failure: %v, %d saved", err, len(saved.keys))
	}
	// Then it stops, so that only one email can be sent twice.
	sender, saved = &answers{}, &savedKeys{fail: 2}
	err := SendToAll(context.Background(), sender, recipients, saved.memory("1"), Message{})
	if len(sender.asked) != 1 || err == nil || !strings.Contains(err.Error(), "2 of 3 recipients failed: save who has the email") {
		t.Fatalf("asked %q, %v", sender.asked, err)
	}
	// After the last one everybody has it.
	sender, saved = &answers{}, &savedKeys{fail: 2}
	if err := SendToAll(context.Background(), sender, recipients[:1], saved.memory("1"), Message{}); err != nil {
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
