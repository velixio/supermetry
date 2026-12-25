package spans

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/dropstats"
	"supermetry/internal/testpg"
)

func TestSpansSurviveAnOutage(t *testing.T) {
	testpg.Outages(t, `select count(*), count(distinct duration_us) from spans`, func(t *testing.T) *pgxpool.Pool { return fixture(t, "UTC") },
		func(t *testing.T, pool *pgxpool.Pool, o testpg.OutageOptions) testpg.OutageWriter {
			w := newTestWriter(pool, WriterConfig{QueueSpans: o.Size, Flush: 10 * time.Millisecond, Drop: func(site int32, _ time.Time, reason dropstats.Reason) {
				if site == 7 && reason == dropstats.AppNotStored {
					o.Lost()
				}
			}}, nil, nil)
			w.stopLimit = o.StopLimit
			ctx, cancel := context.WithCancel(context.Background())
			done := make(chan struct{})
			go func() { _ = w.Run(ctx); close(done) }()
			return testpg.OutageWriter{Add: func(i int, refused bool) bool {
				s := mkSpan(i, testNow)
				if refused {
					s.Name = "a\x00b"
				}
				return w.Enqueue([]Span{s})
			}, Stop: func() { cancel(); <-done }}
		})
}
