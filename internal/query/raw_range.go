package query

import (
	"context"
	"fmt"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"

	"supermetry/internal/api"
	"supermetry/internal/db"
	"supermetry/internal/sites"
)

// rawBoundary is the first civil date, in the site's time zone, whose raw rows
// are certain to be complete: today and the retention's days before it. It is
// zero when raw data is kept forever.
func rawBoundary(site sites.Site, now time.Time) time.Time {
	if site.Retention == db.RetForever {
		return time.Time{}
	}
	location := site.TZ
	if location == nil {
		location = time.UTC
	}
	return civilDate(now.In(location)).AddDate(0, 0, -int(site.Retention)+1)
}

// checkRawStart refuses a range that starts before boundary; a zero boundary
// allows every range.
func checkRawStart(from, boundary time.Time, site sites.Site) error {
	if boundary.IsZero() || !civilDate(from).Before(boundary) {
		return nil
	}
	return &api.RawRangeError{AvailableFrom: boundary, RetentionDays: int(site.Retention)}
}

// rawStart is the boundary a range starting at from has to respect. It is zero
// when nothing can be missing: raw data is kept forever, the range starts
// inside the window, or the site's data itself starts inside the window (a
// three-week-old site has all of "the last 12 months").
func (e *Engine) rawStart(ctx context.Context, site sites.Site, from, now time.Time) (time.Time, error) {
	boundary := rawBoundary(site, now)
	if boundary.IsZero() || !civilDate(from).Before(boundary) {
		return time.Time{}, nil
	}
	metadata, err := e.closeMemo.closeMetadata(ctx, e, site.ID)
	if err != nil {
		return time.Time{}, err
	}
	if !metadata.dataStart(from).Before(boundary) {
		return time.Time{}, nil
	}
	return boundary, nil
}

// requireRawRange is the check of the reports that read only raw data.
func (e *Engine) requireRawRange(ctx context.Context, site sites.Site, from, now time.Time) error {
	boundary, err := e.rawStart(ctx, site, from, now)
	if err != nil {
		return err
	}
	return checkRawStart(from, boundary, site)
}

const rawClassesTTL = 10 * time.Minute

type rawClassesEntry struct {
	classes   []int16
	expiresAt time.Time
}

type rawClassesMemo struct {
	mu      sync.Mutex
	entries map[int32]rawClassesEntry
}

// rawClasses lists the retention classes that hold raw rows of the site's
// current window. Rows keep the class they were written with, so after the
// site's retention changes the days before the change stay under the old class.
// Only classes in use are listed: naming all five would make a year-long
// report open five times as many partitions. Each class is probed in its own
// transaction for the same reason. It takes a query slot, so call it before
// acquiring one.
func (e *Engine) rawClasses(ctx context.Context, site sites.Site, now time.Time) ([]int16, error) {
	own := int16(site.Retention)
	others, ok := e.rawClassMemo.get(site.ID, now)
	if !ok {
		var err error
		if others, err = e.probeRawClasses(ctx, site, now); err != nil {
			return nil, fmt.Errorf("find raw retention classes: %w", err)
		}
		e.rawClassMemo.put(site.ID, others, now)
	}
	classes := []int16{own}
	for _, class := range others {
		if class != own {
			classes = append(classes, class)
		}
	}
	return classes, nil
}

func (e *Engine) probeRawClasses(ctx context.Context, site sites.Site, now time.Time) ([]int16, error) {
	if err := globalQuerySlots.Acquire(ctx, 1); err != nil {
		return nil, err
	}
	defer globalQuerySlots.Release(1)
	var since time.Time
	if boundary := rawBoundary(site, now); !boundary.IsZero() {
		// One day of slack covers every time zone.
		since = boundary.AddDate(0, 0, -1)
	}
	var classes []int16
	for _, class := range db.RetentionClasses() {
		used := false
		if err := WithStatementTimeout(ctx, e.pool, queryTimeout, func(tx pgx.Tx) error {
			return tx.QueryRow(ctx, `select exists(select 1 from sessions where site_id=$1 and retention_class=$2 and start>=$3)`,
				site.ID, int16(class), since).Scan(&used)
		}); err != nil {
			return nil, err
		}
		if used {
			classes = append(classes, int16(class))
		}
	}
	return classes, nil
}

func (m *rawClassesMemo) get(siteID int32, now time.Time) ([]int16, bool) {
	if m == nil {
		return nil, false
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	entry, ok := m.entries[siteID]
	return entry.classes, ok && now.Before(entry.expiresAt)
}

func (m *rawClassesMemo) put(siteID int32, classes []int16, now time.Time) {
	if m == nil {
		return
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	m.entries[siteID] = rawClassesEntry{classes: classes, expiresAt: now.Add(rawClassesTTL)}
}
