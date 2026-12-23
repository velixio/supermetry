package mail

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"net/textproto"
	"regexp"
	"strings"
	"time"
)

const (
	// RecipientsTimeout is for one message to all its recipients.
	RecipientsTimeout = 3 * time.Minute
	sentSaveTimeout   = 5 * time.Second
	sentSavePause     = 500 * time.Millisecond
)

// SentTo remembers who has a message, so that a new attempt leaves them out. A nil
// SentTo remembers nothing.
type SentTo struct {
	scope string
	has   map[string]bool
	save  func(ctx context.Context, key []byte) error
}

// NewSentTo makes the memory of one message. scope names the message and its
// channel, keys are those saved before, and save stores one more for good.
func NewSentTo(scope string, keys [][]byte, save func(ctx context.Context, key []byte) error) *SentTo {
	s := &SentTo{scope: scope, has: make(map[string]bool, len(keys)), save: save}
	for _, key := range keys {
		s.has[string(key)] = true
	}
	return s
}

func (s *SentTo) key(address string) []byte {
	sum := sha256.Sum256([]byte(s.scope + "\x00" + normalAddress(address)))
	return sum[:]
}

func (s *SentTo) hasAddress(address string) bool {
	return s != nil && s.has[string(s.key(address))]
}

// add saves that address has the message, also when ctx has ended meanwhile.
func (s *SentTo) add(ctx context.Context, address string) error {
	if s == nil {
		return nil
	}
	key := s.key(address)
	s.has[string(key)] = true
	save := func() error {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), sentSaveTimeout)
		defer cancel()
		return s.save(ctx, key)
	}
	err := save()
	if err != nil {
		time.Sleep(sentSavePause)
		err = save()
	}
	return err
}

// normalAddress is the form in which addresses are compared. The part before the
// @ stays as it is, because its case can matter.
func normalAddress(address string) string {
	address = strings.TrimSpace(address)
	if at := strings.LastIndexByte(address, '@'); at >= 0 {
		return address[:at] + strings.ToLower(address[at:])
	}
	return address
}

// RecipientsError says how many recipients do not have a message. It wraps the
// first cause, or the one that stopped the delivery.
type RecipientsError struct {
	Failed, Total int
	cause         error
	// sentNow is how many got it in this attempt and are saved.
	sentNow int
}

func (e *RecipientsError) Error() string {
	if e.Total == 1 {
		return e.cause.Error()
	}
	return fmt.Sprintf("%d of %d recipients failed: %v", e.Failed, e.Total, e.cause)
}

func (e *RecipientsError) Unwrap() error { return e.cause }

// GotOn reports whether err is a delivery that only ran out of time and reached
// somebody. It needs no limit of attempts, because each time fewer are left.
func GotOn(err error) bool {
	var recipients *RecipientsError
	return errors.As(err, &recipients) && recipients.sentNow > 0 &&
		(TimedOut(recipients.cause) || errors.Is(recipients.cause, context.DeadlineExceeded))
}

// SendToAll sends a message to each recipient that does not have it yet, once for
// each address. It goes on when the server refuses one address. After any other
// error, such as a server that does not answer, it stops, because the next
// recipients would only wait for the same. Those that were not tried count as failed.
func SendToAll(ctx context.Context, sender Sender, recipients []string, sent *SentTo, message Message) error {
	return sendToAll(ctx, sender, recipients, sent, message, RecipientsTimeout)
}

func sendToAll(ctx context.Context, sender Sender, recipients []string, sent *SentTo, message Message, limit time.Duration) error {
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	seen := make(map[string]bool, len(recipients))
	var open []string
	for _, recipient := range recipients {
		address := normalAddress(recipient)
		if seen[address] {
			continue
		}
		seen[address] = true
		if !sent.hasAddress(address) {
			open = append(open, recipient)
		}
	}
	failed, sentNow := 0, 0
	var first error
	for i, recipient := range open {
		err := ctx.Err()
		if err == nil {
			message.To = recipient
			err = sender.Send(ctx, message)
		}
		if err == nil {
			// More emails that cannot be saved would all be sent again, so it
			// stops here. After the last one there is nothing left to stop.
			if err := sent.add(ctx, recipient); err != nil && i < len(open)-1 {
				if first == nil {
					first = fmt.Errorf("save who has the email: %w", err)
				}
				failed += len(open) - 1 - i
				break
			} else if err == nil && sent != nil {
				sentNow++
			}
			continue
		}
		if first == nil || !recipientRefused(err) {
			first = err // what stopped it says more than one wrong address
		}
		if !recipientRefused(err) {
			failed += len(open) - i
			break
		}
		failed++
	}
	if failed == 0 {
		return nil
	}
	return &RecipientsError{Failed: failed, Total: len(seen), cause: first, sentNow: sentNow}
}

// recipientRefused reports whether err is about one recipient: the server refused
// the address, or this email after it had all of it, which some do instead.
func recipientRefused(err error) bool {
	switch ErrorStep(err) {
	case "parse SMTP recipient":
		return true
	case "set SMTP recipient", "finish SMTP message":
		var answer *textproto.Error
		return errors.As(err, &answer) && answer.Code != 421 // 421: the server closes
	}
	return false
}

var addressPattern = regexp.MustCompile(`[^\s<>"'(),;:\[\]]+@[^\s<>"'(),;:\[\]]+`)

// PublicDetail is ErrorDetail without addresses and the sign-in name, which mail
// servers often repeat in their answer.
func PublicDetail(err error) string {
	text := ErrorDetail(err)
	var failed *SendError
	if !errors.As(err, &failed) {
		return addressPattern.ReplaceAllString(text, "[address]")
	}
	// The step is our own text: a sign-in name such as "smtp" stays in it.
	before, answer, found := strings.Cut(text, failed.Error())
	if !found {
		before, answer = "", text
	} else {
		before += failed.Error()
	}
	answer = addressPattern.ReplaceAllString(answer, "[address]")
	local, _, _ := strings.Cut(failed.to, "@")
	for _, name := range []struct{ value, instead string }{{failed.user, "[sign-in name]"}, {local, "[address]"}} {
		if name.value == "" {
			continue
		}
		word := regexp.MustCompile(`(?i)(^|[^\pL\pN])` + regexp.QuoteMeta(name.value) + `($|[^\pL\pN])`)
		answer = word.ReplaceAllString(answer, "${1}"+name.instead+"${2}")
	}
	return addressPattern.ReplaceAllString(before, "[address]") + answer
}
