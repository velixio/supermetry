package mail

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
)

const (
	sentSaveTimeout = 5 * time.Second
	sentSavePause   = 500 * time.Millisecond
)

// defaultAllowance is for a message whose sender sets no limits.
var defaultAllowance = Allowance{Start: 2 * time.Minute, Each: time.Minute}

var errNoTimeLeft = errors.New("the mail server was too slow for all recipients at once")

// SentTo remembers who has a message, so that a new attempt leaves them out, and for
// whom it failed, so that these come last. A nil SentTo remembers nothing.
type SentTo struct {
	scope string
	keys  map[string]int // the position, counted from 1
	last  int
	save  func(ctx context.Context, key []byte) error
}

// NewSentTo makes the memory of one message. scope names the message and its
// channel, keys are those saved before, and save stores one more for good.
func NewSentTo(scope string, keys [][]byte, save func(ctx context.Context, key []byte) error) *SentTo {
	s := &SentTo{scope: scope, keys: make(map[string]int, len(keys)), save: save}
	for i, key := range keys {
		s.keys[string(key)] = i + 1 // the last one counts
	}
	s.last = len(keys)
	return s
}

func (s *SentTo) key(address, what string) []byte {
	sum := sha256.Sum256([]byte(s.scope + "\x00" + normalAddress(address) + what))
	return sum[:]
}

const failedKey = "\x00failed"

func (s *SentTo) hasAddress(address string) bool {
	return s != nil && s.keys[string(s.key(address, ""))] > 0
}

// failedAt is 0 when the message has not failed for address, and otherwise grows with
// each failure of any address.
func (s *SentTo) failedAt(address string) int {
	if s == nil {
		return 0
	}
	return s.keys[string(s.key(address, failedKey))]
}

// add saves that address has the message, also when ctx has ended meanwhile.
func (s *SentTo) add(ctx context.Context, address string) error {
	if s == nil {
		return nil
	}
	key := s.key(address, "")
	s.last++
	s.keys[string(key)] = s.last
	err := s.store(ctx, key)
	if err != nil {
		time.Sleep(sentSavePause)
		err = s.store(ctx, key)
	}
	return err
}

// addFailed saves that the message failed for address just now. It reports whether
// that was the first time and is saved.
func (s *SentTo) addFailed(ctx context.Context, address string) bool {
	if s == nil {
		return false
	}
	first := s.failedAt(address) == 0
	key := s.key(address, failedKey)
	s.last++
	s.keys[string(key)] = s.last
	return s.store(ctx, key) == nil && first
}

func (s *SentTo) store(ctx context.Context, key []byte) error {
	ctx, cancel := SaveContext(ctx)
	defer cancel()
	return s.save(ctx, key)
}

// SaveContext is for saving that an email was sent. It outlives the stop of the
// server for a short time: what is not saved is sent again after the next start.
func SaveContext(ctx context.Context) (context.Context, context.CancelFunc) {
	return context.WithTimeout(context.WithoutCancel(ctx), sentSaveTimeout)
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
	// gotOn: see GotOn.
	gotOn bool
}

func (e *RecipientsError) Error() string {
	if e.Total == 1 {
		return e.cause.Error()
	}
	return fmt.Sprintf("%d of %d recipients failed: %v", e.Failed, e.Total, e.cause)
}

func (e *RecipientsError) Unwrap() error { return e.cause }

// GotOn reports whether err is a delivery that only ran out of time and got on: it
// tried somebody for the first time. It uses up no attempt, because each time fewer
// are left, so that it ends all the same.
func GotOn(err error) bool {
	var recipients *RecipientsError
	return errors.As(err, &recipients) && recipients.gotOn
}

// Unsent describes a message that is given up for cause: how many of the recipients do
// not have it.
func Unsent(recipients []string, sent *SentTo, cause error) *RecipientsError {
	seen := make(map[string]bool, len(recipients))
	failed := 0
	for _, recipient := range recipients {
		address := normalAddress(recipient)
		if !seen[address] && !sent.hasAddress(address) {
			failed++
		}
		seen[address] = true
	}
	return &RecipientsError{Failed: failed, Total: len(seen), cause: cause}
}

// SendToAll sends a message to each recipient that does not have it yet, once for
// each address. What fails for one address does not stop the others. It stops when
// the mail server itself is the problem, because the next recipients would only get
// the same, and when the time in allowance is used up. Those that were not tried
// count as failed. allowance can be nil.
func SendToAll(ctx context.Context, sender Sender, recipients []string, sent *SentTo, allowance *Allowance, message Message) error {
	if allowance == nil {
		own := defaultAllowance
		allowance = &own
	}
	seen := make(map[string]bool, len(recipients))
	var open, last []string
	for _, recipient := range recipients {
		address := normalAddress(recipient)
		if seen[address] {
			continue
		}
		seen[address] = true
		switch {
		case sent.hasAddress(address):
		case sent.failedAt(address) > 0:
			last = append(last, recipient) // it can use up the time of the others
		default:
			open = append(open, recipient)
		}
	}
	slices.SortStableFunc(last, func(a, b string) int { return sent.failedAt(a) - sent.failedAt(b) })
	open = append(open, last...)
	failed := 0
	progress, outOfTime := false, false
	var first error
	for i, recipient := range open {
		err := ctx.Err()
		if err == nil && allowance.Waits() {
			err = errNoTimeLeft
		}
		if err == nil {
			message.To = recipient
			err = allowance.Do(ctx, func(ctx context.Context) error { return sender.Send(ctx, message) })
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
				progress = true
			}
			continue
		}
		if aboutRecipient(err) && ctx.Err() == nil {
			if first == nil {
				first = err
			}
			progress = sent.addFailed(ctx, recipient) || progress
			failed++
			continue
		}
		outOfTime = err == errNoTimeLeft || TimedOut(err) || errors.Is(err, context.DeadlineExceeded)
		if first == nil || err != errNoTimeLeft {
			first = err // what stopped it says more than one wrong address
		}
		failed += len(open) - i
		break
	}
	if failed == 0 {
		return nil
	}
	return &RecipientsError{Failed: failed, Total: len(seen), cause: first, gotOn: progress && outOfTime}
}

// aboutRecipient reports whether err says something about one address only. From
// the moment the server hears the recipient it can refuse it, hang or close the
// connection because of it. Before that every email has the same.
func aboutRecipient(err error) bool {
	switch ErrorStep(err) {
	case "parse SMTP recipient", "set SMTP recipient", "open SMTP message", "write SMTP message", "finish SMTP message":
		return true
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
