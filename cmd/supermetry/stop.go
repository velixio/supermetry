package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"supermetry/internal/dbretry"
)

// stopLimits say how long after its start a stop goes on to the next step, whatever still
// runs. The order is by what would be lost: first what only the memory has, and last what
// the next start goes on with.
type stopLimits struct {
	requests time.Duration // running HTTP requests
	jobs     time.Duration // scheduled jobs; an interrupted one runs again
	data     time.Duration // visits, events and all else that waits in memory; its parts stop side by side
	counts   time.Duration // the drop statistics, with what the steps before have lost
	erase    time.Duration // the erase of deleted projects goes on after the next start
	uploads  time.Duration // so do the uploads of recordings, which are on the disk
	all      time.Duration // the last use of API keys and the database connections
}

// usualStop ends well before the 90 seconds that deploy/docker-compose.yml, its siblings
// and the Helm chart give the server.
var usualStop = stopLimits{
	requests: 10 * time.Second, jobs: 15 * time.Second, data: 50 * time.Second, counts: 58 * time.Second,
	erase: 62 * time.Second, uploads: 70 * time.Second, all: 75 * time.Second,
}

// stopping is one stop of the server. Only the goroutine that stops it uses it.
type stopping struct {
	stopLimits
	began time.Time
	err   error
}

func (s *stopping) begin() { s.began = time.Now() }

// finishing is something that ends by itself, but perhaps too late.
type finishing struct {
	name string
	done chan error
	// resumed says that the next start does what is left, from the database or the disk.
	resumed bool
}

// resume marks parts that lose nothing when the stop does not wait for them.
func resume(all ...*finishing) []*finishing {
	for _, e := range all {
		e.resumed = true
	}
	return all
}

func (s *stopping) start(name string, run func() error) *finishing {
	e := &finishing{name: name, done: make(chan error, 1)}
	go func() { e.done <- run() }()
	return e
}

// until is the time by which a part should have ended that is waited for until limit. It keeps
// up to three seconds for the end of the last attempt and for counting what is lost.
func (s *stopping) until(limit time.Duration) time.Time {
	end := s.began.Add(limit)
	return end.Add(-min(3*time.Second, time.Until(end)/10))
}

// part is start for a part that background has started. The part goes on until limit.
func (s *stopping) part(p *backgroundPart, limit time.Duration) *finishing {
	p.cancel(dbretry.StopBy(s.until(limit)))
	return s.start(p.name, func() error {
		<-p.done
		return p.err
	})
}

// wait waits until all have ended, but not longer than limit after the start of the stop.
// The log names those that have not; the end of the process ends them. That is an error of
// the stop only if something is lost.
func (s *stopping) wait(limit time.Duration, all ...*finishing) {
	ctx, cancel := s.context(limit)
	defer cancel()
	for _, e := range all {
		select {
		case err := <-e.done:
			s.err = errors.Join(s.err, err)
			continue
		case <-ctx.Done():
		}
		select {
		case err := <-e.done:
			s.err = errors.Join(s.err, err)
		default:
			if e.resumed {
				slog.Info("the stop interrupts work that is not finished; nothing is lost, and the next start does it again or goes on with it",
					"part", e.name, "after", time.Since(s.began).Round(time.Second))
				continue
			}
			slog.Error("the stop does not wait longer for a part of the server; what it still had to do is left out",
				"part", e.name, "after", time.Since(s.began).Round(time.Second))
			s.err = errors.Join(s.err, fmt.Errorf("%s: not finished at the stop", e.name))
		}
	}
}

// context ends limit after the start of the stop.
func (s *stopping) context(limit time.Duration) (context.Context, context.CancelFunc) {
	return context.WithDeadline(context.Background(), s.began.Add(limit))
}

// close runs a last step. Before the stop, when the start has failed, it has no limit.
func (s *stopping) close(name string, run func()) {
	if s.began.IsZero() {
		run()
		return
	}
	s.wait(s.all, s.start(name, func() error { run(); return nil }))
}
