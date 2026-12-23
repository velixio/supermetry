package mail

import (
	"context"
	"time"
)

// Allowance limits the time that the emails of one run of a job take together, so
// that a slow mail server or a bad address does not hold up the rest of the job. A
// nil Allowance has no limits. It is for one goroutine.
type Allowance struct {
	// Start is how long the emails can take before no further one starts. One that
	// has started goes on, because the server may have it already: sending it again
	// would be a second copy.
	Start time.Duration
	// Each is for one email to one recipient.
	Each time.Duration

	spent time.Duration
	stuck bool
	heard int
}

// Heard counts the emails for which the mail server got as far as the recipient,
// whatever came of it: as long as that goes on, the others get their turn.
func (a *Allowance) Heard() int {
	if a == nil {
		return 0
	}
	return a.heard
}

// Waits reports whether no further email starts: the time is used up, or the mail
// server did not answer before it was told a recipient, which is the same for all.
func (a *Allowance) Waits() bool {
	return a != nil && (a.stuck || a.spent >= a.Start)
}

// Do sends one email with the limit for it.
func (a *Allowance) Do(ctx context.Context, send func(context.Context) error) error {
	if a == nil {
		return send(ctx)
	}
	each, cancel := context.WithTimeout(ctx, a.Each)
	defer cancel()
	started := time.Now()
	err := send(each)
	a.spent += time.Since(started)
	if err == nil || aboutRecipient(err) {
		a.heard++
	} else if TimedOut(err) {
		a.stuck = true
	}
	return err
}
