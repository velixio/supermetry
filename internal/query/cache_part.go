package query

import (
	"context"
	"fmt"
	"slices"
	"time"

	"supermetry/internal/privacy"
)

func (e *Engine) resultKey(req Normalized, m closeMetadata, through time.Time, kind string) Key {
	query := fmt.Sprintf("%s:g%d:tracking:%d:path-v%d:%s:%s", kind, m.generation, e.trackingMode,
		privacy.PathSanitizerVersion, e.pathPolicy.Fingerprint(), normalizedCacheQuery(req))
	return CacheKey(req.SiteID, query, through, m.maxCloseVersion)
}

type partReads struct {
	metadata    closeMetadata
	checkNotice bool
	pending     []*cacheEntry
}

func (e *Engine) cachedPart(ctx context.Context, req Normalized, part Part, reads *partReads) ([]resultRow, error) {
	if e.cache == nil || e.forcedRoute != nil || req.Cursor != nil || hasCohortFilter(req.Filters) {
		return e.queryPart(ctx, req, part)
	}
	m := reads.metadata
	through := m.closedThrough(part.From, part.To)
	if !through.Equal(part.To) || !m.settled([]Part{part}) {
		return e.queryPart(ctx, req, part)
	}
	// Comparisons run separately. Only the cut on this part affects its rows.
	req.From, req.To, req.cut = part.From, part.To, part.Until
	req.Compare, req.CompareUntilNow = nil, false
	kind := fmt.Sprintf("part:%d:%s:%s", part.Route, part.Since.Format(time.RFC3339Nano), part.VisitsFrom.Format(time.DateOnly))
	key := e.resultKey(req, m, through, kind)
	if entry := e.cache.lookup(key); entry != nil {
		return clonePartRows(entry.rows), nil
	}
	check := reads.checkNotice
	value, err := e.cache.results.Do(ctx, e.limit, string(key[:]), queryTimeout, func(ctx context.Context) (any, error) {
		if entry := e.cache.lookup(key); entry != nil {
			return entry.rows, nil
		}
		rows, err := e.queryPart(ctx, req, part)
		if err == nil && !check {
			e.cache.storePart(e.cache.partEntry(key, req.SiteID, rows), m.generation)
		}
		return rows, err
	})
	if err != nil {
		return nil, err
	}
	rows := value.([]resultRow)
	// Wait for the left-out event check before keeping these rows.
	if check {
		if entry := e.cache.partEntry(key, req.SiteID, rows); entry != nil {
			reads.pending = append(reads.pending, entry)
		}
	}
	return clonePartRows(rows), nil
}

func clonePartRows(rows []resultRow) []resultRow {
	cloned := make([]resultRow, len(rows))
	for i, row := range rows {
		cloned[i] = row
		cloned[i].dimensions = slices.Clone(row.dimensions)
	}
	return cloned
}

func (c *Cache) partEntry(key Key, siteID int32, rows []resultRow) *cacheEntry {
	size := entryBytes
	for _, row := range rows {
		// Two sets of sums and a slice of dimension values.
		size += 2*14*8 + 24 + textsBytes(row.dimensions)
		if size > c.maxBytes/maxEntryShare {
			return nil
		}
	}
	return &cacheEntry{key: key, partSite: siteID, rows: clonePartRows(rows), bytes: size}
}

func (c *Cache) storePart(entry *cacheEntry, generation uint64) {
	if entry == nil {
		return
	}
	c.metadataMu.RLock()
	defer c.metadataMu.RUnlock()
	if c.generation[entry.partSite] == generation {
		c.store(entry.key, entry, false)
	}
}
