package main

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"supermetry/internal/appingest"
	"supermetry/internal/appissues"
	"supermetry/internal/dropstats"
	"supermetry/internal/links"
	"supermetry/internal/obsmetrics"
	"supermetry/internal/opencounters"
	"supermetry/internal/pixels"
	"supermetry/internal/replay"
	"supermetry/internal/session"
	"supermetry/internal/spans"
	"supermetry/internal/writer"
)

// background runs the parts of the server that work beside the HTTP requests. A
// part runs until it is stopped. One that ends by itself takes the server down,
// so a part must live through anything that can pass, above all a database that
// is away: it logs, keeps its work and tries again.
// TestBackgroundPartsSurviveADatabaseOutage checks that, for every part.
type background struct {
	parts []*backgroundPart
	ended chan *backgroundPart
}

type backgroundPart struct {
	name   string
	cancel context.CancelFunc
	done   chan struct{}
	err    error // set before done closes
}

func newBackground() *background {
	return &background{ended: make(chan *backgroundPart, 1)}
}

func (b *background) start(name string, run func(context.Context) error) *backgroundPart {
	ctx, cancel := context.WithCancel(context.Background())
	p := &backgroundPart{name: name, cancel: cancel, done: make(chan struct{})}
	b.parts = append(b.parts, p)
	go func() {
		p.err = run(ctx)
		alone := ctx.Err() == nil
		close(p.done)
		if alone {
			slog.Error("a background part ended by itself, the server stops", "part", name, "error", p.err)
			select {
			case b.ended <- p:
			default: // another one ended before
			}
		}
	}()
	return p
}

// stop ends the parts at the same time and waits for them. Each brings what it
// holds to the database first, within a limit of its own.
func stop(parts ...*backgroundPart) error {
	for _, p := range parts {
		p.cancel()
	}
	var err error
	for _, p := range parts {
		<-p.done
		err = errors.Join(err, p.err)
	}
	return err
}

// waitFor waits for the group, but not longer than limit.
func waitFor(group *sync.WaitGroup, limit time.Duration) bool {
	done := make(chan struct{})
	go func() {
		group.Wait()
		close(done)
	}()
	select {
	case <-done:
		return true
	case <-time.After(limit):
		return false
	}
}

// backgroundInput is what feeds the parts. A test uses it to give each of them
// something to write.
type backgroundInput struct {
	drops    *dropstats.Recorder
	links    *links.Recorder
	pixels   *pixels.Recorder
	counters *opencounters.Recorder
	replays  *replay.IndexWriter
	writer   *writer.Writer
	sessions session.Store
	bodies   *appingest.BodyWriter
	reports  *appingest.ClientReports
	feedback *appissues.FeedbackWriter
	spans    *spans.Writer
	metrics  *obsmetrics.Writer
}
