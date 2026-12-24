package querylimit

import (
	"context"
	"net/http"
	"sync"
	"time"
)

// clock measures how long the reads that share it have waited for a place and a
// connection. Reads that wait at the same time count once.
type clock struct {
	mu      sync.Mutex
	since   time.Time // the wait that goes on now
	waiting int
	waited  time.Duration
}

func (c *clock) wait(change int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Now()
	if c.waiting > 0 {
		c.waited += now.Sub(c.since)
	}
	c.since = now
	c.waiting += change
}

func (c *clock) total() time.Duration {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.waiting > 0 {
		return c.waited + time.Since(c.since)
	}
	return c.waited
}

// scope is what the reads under a context belong to: a request, or the shared
// work of equal reports (see Flights).
type scope interface {
	// wait tells that one more read waits (1) or one fewer (-1).
	wait(change int)
	// until is when a read that starts to wait now must have its place. The zero
	// time means no limit.
	until(ctx context.Context, l *Limiter) time.Time
	// refusal is when the first of those who wait for the read is refused if the
	// read waits from now on. The zero time means never.
	refusal(ctx context.Context, l *Limiter) time.Time
	// left is the time that the statements may still take, if that is limited.
	left() (time.Duration, bool)
}

type scopeKey struct{}

func scopeOf(ctx context.Context) scope {
	if s, ok := ctx.Value(scopeKey{}).(scope); ok {
		return s
	}
	return &request{} // a read on its own
}

// request is one HTTP request, or one read outside of any.
type request struct {
	clock
	end time.Time // when the answer must be ready; zero for no limit
}

// PerRequest makes all reads of one request share one wait, and ends them in
// time for the answer, before the server closes the connection after
// writeTimeout. Without it, a report of many reads could wait for each of them.
func PerRequest(next http.Handler, writeTimeout time.Duration) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		req := &request{}
		if writeTimeout > 0 {
			req.end = time.Now().Add(max(writeTimeout-answerTime, writeTimeout/2))
		}
		inner := r.WithContext(context.WithValue(r.Context(), scopeKey{}, req))
		defer func() { r.Pattern = inner.Pattern }() // as without the copy
		next.ServeHTTP(w, inner)
	})
}

func (r *request) until(ctx context.Context, l *Limiter) time.Time {
	if l == nil || ctx.Value(patientKey{}) != nil || ctx.Value(backgroundKey{}) != nil {
		return r.end
	}
	end := time.Now().Add(l.wait - r.total())
	if !r.end.IsZero() && r.end.Before(end) {
		return r.end
	}
	return end
}

func (r *request) refusal(ctx context.Context, l *Limiter) time.Time { return r.until(ctx, l) }

func (r *request) left() (time.Duration, bool) {
	return time.Until(r.end), !r.end.IsZero()
}
