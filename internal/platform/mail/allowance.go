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

	// Silence, if set, hears of what the mail server does.
	Silence *Silence

	spent time.Duration
	stuck bool
}

// silenceGap is how far apart two time-outs can be for the time between them to
// count. While emails wait, their job tries again within minutes.
const silenceGap = 10 * time.Minute

// Silence measures how long the mail server has not answered. It begins with the first
// time-out after the last email for which the server got as far as the recipient,
// whatever came of that email. Time in which nothing was tried does not count, and
// neither does what was before this process. So a restart, or another server that took
// over the job for a while, only makes an email wait longer. It lasts for all runs of
// a job, and is for one goroutine at a time.
type Silence struct {
	since, last time.Time
	now         func() time.Time
}

// NewSilence returns a Silence that has not begun. now is the clock.
func NewSilence(now func() time.Time) *Silence { return &Silence{now: now} }

// Lasts reports whether the silence is at least that long.
func (s *Silence) Lasts(d time.Duration) bool {
	return !s.since.IsZero() && s.last.Sub(s.since) >= d
}

func (s *Silence) timedOut() {
	now := s.now()
	if s.since.IsZero() || now.Sub(s.last) > silenceGap {
		s.since = now
	}
	s.last = now
}

func (s *Silence) end() { s.since = time.Time{} }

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
		if a.Silence != nil {
			a.Silence.end()
		}
	} else if TimedOut(err) {
		a.stuck = true
		if a.Silence != nil {
			a.Silence.timedOut()
		}
	}
	return err
}
