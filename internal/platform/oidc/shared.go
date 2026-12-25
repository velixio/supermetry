package oidc

import (
	"context"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"
)

const (
	freshFor   = time.Hour
	usableFor  = 24 * time.Hour
	retryAfter = 15 * time.Second
)

// shared keeps one loaded value for all requests: fresh for an hour, usable
// for a day if reloading fails. Parallel callers share one load, and a failed
// load is not repeated for 15 seconds.
type shared[T any] struct {
	step Step
	now  func() time.Time
	// report hears about failures that callers do not see.
	report func(error)

	flight singleflight.Group

	mu       sync.Mutex
	value    T
	loadedAt time.Time // zero without a value
	failedAt time.Time
	failure  error // of the last load, nil after a success
}

// get returns the value, loading it if needed. With reload, only a new load is
// good enough. The load does not end when one caller gives up.
func (s *shared[T]) get(ctx context.Context, reload bool, load func(context.Context) (T, error)) (T, error) {
	s.mu.Lock()
	value, now := s.value, s.now()
	usable := !reload && !s.loadedAt.IsZero() && now.Sub(s.loadedAt) < usableFor
	fresh := usable && now.Sub(s.loadedAt) < freshFor
	failure := s.failure
	waiting := failure != nil && now.Sub(s.failedAt) < retryAfter
	s.mu.Unlock()

	var none T
	if fresh || usable && waiting {
		return value, nil
	}
	if waiting {
		return none, failure
	}
	result := s.flight.DoChan("", func() (any, error) {
		loaded, err := s.load(context.WithoutCancel(ctx), load)
		s.mu.Lock()
		defer s.mu.Unlock()
		if err != nil {
			s.failedAt, s.failure = s.now(), err
			if usable {
				s.report(err)
			}
			return none, err
		}
		s.value, s.loadedAt, s.failure = loaded, s.now(), nil
		return loaded, nil
	})
	select {
	case <-ctx.Done():
		return none, fail(s.step, ClassTimeout)
	case done := <-result:
		if done.Err == nil {
			return done.Val.(T), nil
		}
		if usable {
			return value, nil
		}
		return none, done.Err
	}
}

// load runs on a goroutine of singleflight, where a panic would stop the whole
// server.
func (s *shared[T]) load(ctx context.Context, load func(context.Context) (T, error)) (value T, err error) {
	defer recovered(s.step, &err)
	return load(ctx)
}
