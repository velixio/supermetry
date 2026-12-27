package sentryapi

import (
	"context"
	"log/slog"
	"sync"
	"time"
)

// Start launches the assembly workers and re-queues bundles that a restart
// interrupted. Close stops them.
func (h *Handler) Start(ctx context.Context) {
	h.ctx, h.stop = context.WithCancel(ctx)
	var wg sync.WaitGroup
	bundles, difs := make(chan int64), make(chan int64)
	cutoff := time.Now()
	if err := h.deps.Pool.QueryRow(ctx, `select now()`).Scan(&cutoff); err != nil {
		slog.Error("sentryapi: use local time for upload recovery", "err", err)
	}
	kinds, versions := h.builderVersions()
	wg.Go(func() {
		h.recoverUploads(h.ctx, bundles, assembleQueue, cutoff, `select id from app_artifact_bundles
				where id>$1 and created_at<=$2 and state in ('created','assembling') order by id limit $3`)
	})
	wg.Go(func() { h.recoverDIFs(h.ctx, difs, cutoff, kinds, versions) })
	for range assembleWorkers {
		wg.Go(func() { h.work(h.queue, bundles, h.assembleBundle) })
	}
	wg.Go(func() { h.work(h.difQueue, difs, h.processDIF) })
	go func() { wg.Wait(); close(h.done) }()
}

// Recovery waits for a worker without taking queue slots from new uploads.
func (h *Handler) work(queue, recovered <-chan int64, process func(context.Context, int64)) {
	for h.ctx.Err() == nil {
		select {
		case <-h.ctx.Done():
			return
		case id := <-recovered:
			process(h.ctx, id)
		case id := <-queue:
			process(h.ctx, id)
		}
	}
}

func (h *Handler) requeueDIFs(ctx context.Context) {
	kinds, versions := h.builderVersions()
	h.recoverDIFs(ctx, h.difQueue, time.Now(), kinds, versions)
}

func (h *Handler) builderVersions() ([]string, []int16) {
	kinds := []string{}
	versions := []int16{}
	for kind, b := range h.deps.Builders {
		if b.Build != nil {
			kinds = append(kinds, kind)
			versions = append(versions, b.Version)
		}
	}
	return kinds, versions
}

func (h *Handler) recoverDIFs(ctx context.Context, queue chan<- int64, cutoff time.Time, kinds []string, versions []int16) {
	h.recoverUploads(ctx, queue, maxRequeue, cutoff, `select u.id from app_dif_uploads u
		where u.id>$1 and u.created_at<=$2 and (u.state in ('created','assembling') or
			(u.state='ok' and exists (select 1 from app_debug_files f
				join unnest($4::text[], $5::smallint[]) b(kind,version) on b.kind=f.kind
				where f.upload_id=u.id and (f.cache_state='pending' or (f.cache_state='ok' and f.cache_version<b.version)))))
		order by u.id limit $3`, kinds, versions)
}

// Only scan work predating Start. Advance past each upload even if its raw
// file is unavailable and its cache stays stale. Release the connection before
// waiting for workers, which need it to make room in the queue.
func (h *Handler) recoverUploads(ctx context.Context, queue chan<- int64, limit int, cutoff time.Time, query string, extra ...any) {
	var after int64
	for ctx.Err() == nil {
		ids, err := listIDs(ctx, h.deps.Pool, query, append([]any{after, cutoff, limit}, extra...)...)
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			slog.Error("sentryapi: recover uploads", "err", err)
			select {
			case <-ctx.Done():
				return
			case <-time.After(5 * time.Second):
				continue
			}
		}
		for _, id := range ids {
			select {
			case <-ctx.Done():
				return
			case queue <- id:
				after = id
			}
		}
		if len(ids) < limit {
			return
		}
	}
}

// Close stops the workers; a bundle being assembled stays in its state and is
// picked up again on the next start.
func (h *Handler) Close() {
	if h.stop == nil {
		return
	}
	h.stop()
	<-h.done
}
