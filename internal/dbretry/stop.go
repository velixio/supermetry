package dbretry

import (
	"context"
	"errors"
	"time"

	"supermetry/internal/outage"
)

// StopBy is the cause with which the server cancels a part at a stop. What the part holds
// only in memory, it tries to store until this moment, which is the same for all parts: they
// stop side by side, and none of them uses up the time of another.
type StopBy time.Time

func (s StopBy) Error() string {
	return "the server stops, with time until " + time.Time(s).Format(time.TimeOnly)
}

// Unwrap makes the cause look like that of any other cancelled context.
func (StopBy) Unwrap() error { return context.Canceled }

// StopTime is until when a part goes on whose context has ended. Without StopBy as the cause
// it has the usual time from now on.
func StopTime(ctx context.Context, usual time.Duration) time.Time {
	var by StopBy
	if errors.As(context.Cause(ctx), &by) {
		return time.Time(by)
	}
	return time.Now().Add(usual)
}

// Outlast returns a context that goes on until StopTime after ctx has ended, or until end.
func Outlast(ctx context.Context, usual time.Duration) (work context.Context, end func()) {
	return outlast(ctx, func() time.Duration { return time.Until(StopTime(ctx, usual)) })
}

// OutlastBy is Outlast for one attempt: it goes on for limit, if the stop has that much time.
func OutlastBy(ctx context.Context, limit time.Duration) (attempt context.Context, end func()) {
	return outlast(ctx, func() time.Duration { return min(limit, time.Until(StopTime(ctx, limit))) })
}

func outlast(ctx context.Context, by func() time.Duration) (work context.Context, end func()) {
	work, cancel := context.WithCancel(withStopping(context.WithoutCancel(ctx), ctx.Done()))
	forget := context.AfterFunc(ctx, func() {
		timer := time.NewTimer(by())
		defer timer.Stop()
		select {
		case <-timer.C:
			cancel()
		case <-work.Done():
		}
	})
	return work, func() { forget(); cancel() }
}

// LongerPause returns the pause that follows after one of pause. It doubles up to LongestPause,
// but only up to StopPause once stopping is closed: a stop has little time, and a database that
// comes back in the middle of a long pause would leave too little of it for the write. About
// twenty writers stop side by side, and each tries on one goroutine, so together they ask a
// database that is just starting some forty times a second at most.
func LongerPause(pause time.Duration, stopping <-chan struct{}) time.Duration {
	select {
	case <-stopping:
		return min(pause*2, StopPause)
	default:
		return min(pause*2, LongestPause)
	}
}

// stoppingKey is where the context of an attempt has the channel that is closed at a stop.
type stoppingKey struct{}

func withStopping(ctx context.Context, stopping <-chan struct{}) context.Context {
	return context.WithValue(ctx, stoppingKey{}, stopping)
}

// stoppingOf is nil when nobody has said what tells of a stop.
func stoppingOf(ctx context.Context) <-chan struct{} {
	stopping, _ := ctx.Value(stoppingKey{}).(<-chan struct{})
	return stopping
}

// Tries gives each attempt of a write its time. A connection that has gone silent must not use
// up what a stop has: the attempt that is under way when Stopping is closed gets StopAttempt
// from then on, and so does the next one. After each that was cut off the time doubles, because
// the write may only be slow. Only one goroutine uses it.
type Tries struct {
	Stopping <-chan struct{}

	cuts int // attempts that were cut off during a stop
}

// stopped is for what only runs during a stop.
var stopped = func() <-chan struct{} {
	c := make(chan struct{})
	close(c)
	return c
}()

// StopTries is for writes that begin when the stop has begun.
func StopTries() *Tries { return &Tries{Stopping: stopped} }

// Begin returns the context of an attempt, which has limit while the server does not stop.
// Call end after it.
func (t *Tries) Begin(work context.Context, limit time.Duration) (attempt context.Context, end func()) {
	if t.Stopping != nil {
		work = withStopping(work, t.Stopping)
	}
	select {
	case <-t.Stopping:
		if t.cuts > 0 {
			limit = StopAttempt << min(t.cuts, 6)
		} else {
			limit = min(limit, StopAttempt)
		}
		attempt, cancel := context.WithTimeout(work, limit)
		return attempt, func() {
			if attempt.Err() != nil {
				t.cuts++
			}
			cancel()
		}
	default:
	}
	attempt, cancel := context.WithTimeout(work, limit)
	ended, cut := make(chan struct{}), make(chan bool, 1)
	go func() {
		select {
		case <-t.Stopping:
		case <-ended:
			cut <- false
			return
		}
		timer := time.NewTimer(StopAttempt)
		defer timer.Stop()
		select {
		case <-timer.C:
			cancel()
			cut <- true
		case <-ended:
			cut <- false
		}
	}()
	return attempt, func() {
		close(ended)
		if <-cut {
			t.cuts++
		}
		cancel()
	}
}

// LastWrite is the write of what is left at a stop. It is tried again until work ends while
// the database is away. what names the rows in the log.
func LastWrite(work context.Context, what string, write func(context.Context) error) error {
	k := Keeper{Stopping: stopped, Log: outage.Log{Start: what + " cannot be stored before the stop; trying again",
		Still: what + " still cannot be stored before the stop", End: what + " could be stored before the stop"}}
	return k.Do(work, write)
}
