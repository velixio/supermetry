package writer

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/jackc/pgx/v5"

	"supermetry/internal/dbretry"
	"supermetry/internal/health"
)

const heatmapBatchSize = 500

// heatmapMaxCells bounds the in-memory aggregate between flushes. Queue slots
// already cap pending events (and so cells, at 200 clicks per event); this
// flushes early when many distinct cells pile up. A var so tests can lower it.
var heatmapMaxCells = 50_000

const (
	DeviceDesktop int16 = iota
	DeviceMobile
	DeviceTablet
)

// HeatmapEvent is accepted only for the dedicated heatmap intake event. It is
// aggregated before persistence and never written to the raw events table.
type HeatmapEvent struct {
	SiteID        int32
	LocalDay      time.Time
	PathID        int32
	ViewportWidth int
	Clicks        [][2]int
}

type heatmapCell struct {
	siteID int32
	day    time.Time
	pathID int32
	device int16
	gx     int16
	gy     int32
}

// EnqueueHeatmap transfers a defensive copy to the bounded heatmap queue.
func (w *Writer) EnqueueHeatmap(event HeatmapEvent) bool {
	w.stateMu.RLock()
	defer w.stateMu.RUnlock()
	if !w.accepting {
		Dropped.Add(1)
		return false
	}
	select {
	case w.heatmapSlots <- struct{}{}:
	default:
		Dropped.Add(1)
		return false
	}
	event.Clicks = append([][2]int(nil), event.Clicks...)
	select {
	case w.heatmapCh <- event:
		return true
	default:
		<-w.heatmapSlots
		Dropped.Add(1)
		return false
	}
}

func (w *Writer) runHeatmaps(ctx context.Context, write func(context.Context, map[heatmapCell]int32) error) error {
	defer w.heatmapRows.stop()
	timer := time.NewTimer(w.flushEvery)
	defer timer.Stop()
	pending := make(map[heatmapCell]int32)
	events := 0
	flush := func() error {
		attemptCtx, end := dbretry.OutlastBy(ctx, stopAttempt)
		defer end()
		if err := writeHeatmaps(ctx, attemptCtx, w.heatmapRows, pending, write); err != nil {
			return err
		}
		for range events {
			<-w.heatmapSlots
		}
		events = 0
		return nil
	}
	for {
		select {
		case event := <-w.heatmapCh:
			mergeHeatmap(pending, event)
			events++
			if events >= heatmapBatchSize || len(pending) >= heatmapMaxCells {
				if err := flush(); err != nil {
					return w.shutdownHeatmaps(pending, events, write)
				}
				timer.Reset(w.flushEvery)
			}
		case <-timer.C:
			if err := flush(); err != nil {
				return w.shutdownHeatmaps(pending, events, write)
			}
			timer.Reset(w.flushEvery)
		case <-ctx.Done():
			return w.shutdownHeatmaps(pending, events, write)
		}
	}
}

func (w *Writer) shutdownHeatmaps(pending map[heatmapCell]int32, events int, write func(context.Context, map[heatmapCell]int32) error) error {
	w.stopAccepting()
	shutdownCtx, cancel := w.shutdownContext()
	defer cancel()
	w.heatmapRows.tries = dbretry.StopTries()
	for {
		for {
			select {
			case event := <-w.heatmapCh:
				mergeHeatmap(pending, event)
				events++
			default:
				goto drained
			}
		}
	drained:
		last := len(pending) == 0
		err := writeHeatmaps(shutdownCtx, shutdownCtx, w.heatmapRows, pending, write)
		if last && err == nil {
			err = w.heatmapRows.finish(shutdownCtx, writeCells(write))
		}
		if last && err == nil {
			return nil
		}
		if err != nil {
			abandoned := int64(len(pending) + len(w.heatmapRows.held))
			ShutdownAbandoned.Add(abandoned)
			health.WriterShutdownAbandoned.Add(uint64(abandoned))
			slog.Error("writer abandoned heatmap cells during shutdown", "count", abandoned, "error", err)
			return fmt.Errorf("flush heatmaps at shutdown: %w", err)
		}
		for range events {
			<-w.heatmapSlots
		}
		events = 0
	}
}

// cellClicks is a cell with its number of clicks.
type cellClicks struct {
	cell   heatmapCell
	clicks int32
}

// writeHeatmaps writes the cells and removes those that are done, so that nobody
// adds their clicks a second time.
func writeHeatmaps(waitCtx, attemptCtx context.Context, s *stream[cellClicks], cells map[heatmapCell]int32, write func(context.Context, map[heatmapCell]int32) error) error {
	rows := make([]cellClicks, 0, len(cells))
	for cell, clicks := range cells {
		rows = append(rows, cellClicks{cell, clicks})
	}
	done, err := s.flush(waitCtx, attemptCtx, rows, writeCells(write))
	for _, row := range rows[:done] {
		delete(cells, row.cell)
	}
	return err
}

func writeCells(write func(context.Context, map[heatmapCell]int32) error) func(context.Context, []cellClicks) error {
	return func(ctx context.Context, rows []cellClicks) error {
		cells := make(map[heatmapCell]int32, len(rows))
		for _, row := range rows {
			cells[row.cell] += row.clicks
		}
		return write(ctx, cells)
	}
}

func aggregateHeatmaps(events []HeatmapEvent) map[heatmapCell]int32 {
	cells := make(map[heatmapCell]int32)
	for _, event := range events {
		mergeHeatmap(cells, event)
	}
	return cells
}

func mergeHeatmap(cells map[heatmapCell]int32, event HeatmapEvent) {
	device := DeviceDesktop
	if event.ViewportWidth < 768 {
		device = DeviceMobile
	} else if event.ViewportWidth < 1024 {
		device = DeviceTablet
	}
	for _, click := range event.Clicks {
		gx := min(click[0]/10, 99)
		key := heatmapCell{
			siteID: event.SiteID, day: event.LocalDay, pathID: event.PathID, device: device,
			gx: int16(gx), gy: int32(click[1] / 20),
		}
		cells[key]++
	}
}

func (w *Writer) upsertHeatmaps(ctx context.Context, cells map[heatmapCell]int32) error {
	pool := w.currentPool()
	if pool == nil {
		return errors.New("writer: database pool is nil")
	}
	return dbretry.Once{Pool: pool, What: "heatmap cells", Asking: w.heatmapRows.asks}.Do(ctx, w.working(ctx), func(ctx context.Context, tx pgx.Tx) (*dbretry.Sample, error) {
		if _, err := tx.Exec(ctx, `create temporary table heatmap_cells_stage (like heatmap_cells including defaults) on commit drop`); err != nil {
			return nil, err
		}
		rows := make([][]any, 0, len(cells))
		for key, clicks := range cells {
			rows = append(rows, []any{key.siteID, key.day, key.pathID, key.device, key.gx, key.gy, clicks})
		}
		columns := []string{"site_id", "day", "path_id", "device", "gx", "gy", "clicks"}
		if _, err := tx.CopyFrom(ctx, pgx.Identifier{"heatmap_cells_stage"}, columns, pgx.CopyFromRows(rows)); err != nil {
			return nil, err
		}
		// In one order: two servers that lock the same rows in different orders deadlock.
		_, err := tx.Exec(ctx, `
			insert into heatmap_cells (site_id, day, path_id, device, gx, gy, clicks)
			select site_id, day, path_id, device, gx, gy, clicks from heatmap_cells_stage
			where not exists (select 1 from sites where sites.id=site_id and (erasure_started_at is not null or erased_at is not null))
			order by site_id, day, path_id, device, gx, gy
			on conflict (site_id, day, path_id, device, gx, gy)
			do update set clicks = heatmap_cells.clicks + excluded.clicks`)
		if err != nil || len(rows) == 0 {
			return nil, err
		}
		// After a crash, a cell that had clicks before counts as stored: some clicks too few
		// are better than too many.
		return &dbretry.Sample{
			SQL:  `select exists(select 1 from heatmap_cells where site_id=$1 and day=$2 and path_id=$3 and device=$4 and gx=$5 and gy=$6)`,
			Args: rows[0][:6],
		}, nil
	})
}
