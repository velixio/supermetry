package pixels

import (
	"cmp"
	"context"
	"log/slog"
	"maps"
	"slices"
	"sync"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/dbretry"
)

const (
	defaultFlushEvery = 10 * time.Second
	maxKeys           = 100_000
	stopLimit         = 10 * time.Second // for the last flush, when the stop does not name one
)

type ViewKey struct {
	PixelID int64
	Day     string
	Country string
	Via     string
}

type WriteFunc func(ctx context.Context, rows map[ViewKey]int64) error

type Recorder struct {
	write   WriteFunc
	totals  *TotalCache
	mu      sync.Mutex
	rows    map[ViewKey]int64
	flushMu sync.Mutex
	dropped atomic.Int64
	// FlushEvery is the interval of Run. Set it before Run.
	FlushEvery time.Duration
}

func NewRecorder(write WriteFunc, totals *TotalCache) *Recorder {
	return &Recorder{write: write, totals: totals, rows: map[ViewKey]int64{}, FlushEvery: defaultFlushEvery}
}

func (r *Recorder) Dropped() int64 { return r.dropped.Load() }

func (r *Recorder) View(k ViewKey) {
	r.mu.Lock()
	if _, ok := r.rows[k]; !ok && len(r.rows) >= maxKeys {
		r.mu.Unlock()
		r.dropped.Add(1)
		return
	}
	r.rows[k]++
	r.mu.Unlock()
	r.totals.Add(k.PixelID, 1)
	r.totals.AddDay(k.PixelID, k.Day, 1)
}

func (r *Recorder) Flush(ctx context.Context) error {
	r.flushMu.Lock()
	defer r.flushMu.Unlock()
	r.mu.Lock()
	rows := r.rows
	r.rows = map[ViewKey]int64{}
	r.mu.Unlock()
	if len(rows) == 0 {
		return nil
	}
	if err := r.write(ctx, rows); err != nil {
		r.mu.Lock()
		for k, n := range rows {
			if _, ok := r.rows[k]; ok || len(r.rows) < maxKeys {
				r.rows[k] += n
			} else {
				r.dropped.Add(n)
			}
		}
		r.mu.Unlock()
		return err
	}
	return nil
}

func (r *Recorder) Run(ctx context.Context) error {
	ticker := time.NewTicker(r.FlushEvery)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			work, end := dbretry.Outlast(ctx, stopLimit)
			defer end()
			return dbretry.LastWrite(work, "pixel views", r.Flush)
		case <-ticker.C:
			if err := dbretry.Within(ctx, r.Flush); err != nil {
				slog.Warn("pixel view flush failed", "err", err)
			}
		}
	}
}

func PoolWriter(pool *pgxpool.Pool) WriteFunc {
	return func(ctx context.Context, rows map[ViewKey]int64) error {
		batch := &pgx.Batch{}
		// In one order: two servers that lock the same rows in different orders deadlock.
		for _, k := range slices.SortedFunc(maps.Keys(rows), func(a, b ViewKey) int {
			return cmp.Or(cmp.Compare(a.PixelID, b.PixelID), cmp.Compare(a.Day, b.Day), cmp.Compare(a.Country, b.Country), cmp.Compare(a.Via, b.Via))
		}) {
			batch.Queue(`
				with counted as (
					update pixels set total_views = total_views + $5 where id=$1 returning id
				)
				insert into pixel_views_daily(pixel_id, day, country, via, views)
				select id, $2::date, $3, $4, $5 from counted
				on conflict (pixel_id, day, country, via)
				do update set views = pixel_views_daily.views + excluded.views`,
				k.PixelID, k.Day, k.Country, k.Via, rows[k])
		}
		return dbretry.Add(ctx, pool, func(tx pgx.Tx) error {
			return tx.SendBatch(ctx, batch).Close()
		})
	}
}
