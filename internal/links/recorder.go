package links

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
	defaultFlushEvery = 5 * time.Second
	defaultMaxKeys    = 20_000
	flushThreshold    = 5_000
	stopLimit         = 10 * time.Second // for the last flush, when the stop does not name one
)

type clickKey struct {
	linkID   int64
	day      string
	country  string
	referrer string
	device   string
}

// Place is where a counted pixel view came from. It never holds an address or user agent.
type Place struct {
	Country string // ISO code, empty when unknown or behind an image proxy
	City    string
	Source  string // SourceGitHub or SourceOther
}

const (
	SourceGitHub = "github"
	SourceOther  = "other"
)

type impressionKey struct {
	siteID   int32
	hour     string // site-local wall-clock hour, hourLayout
	campaign string
	place    Place
}

type hourKey struct {
	siteID   int32
	hour     string
	campaign string
}

func compareClicks(a, b clickKey) int {
	return cmp.Or(cmp.Compare(a.linkID, b.linkID), cmp.Compare(a.day, b.day), cmp.Compare(a.country, b.country),
		cmp.Compare(a.referrer, b.referrer), cmp.Compare(a.device, b.device))
}

// compareImpressions puts the hours of a day last, because they share the row of the day.
func compareImpressions(a, b impressionKey) int {
	return cmp.Or(cmp.Compare(a.siteID, b.siteID), cmp.Compare(a.hour[:len(time.DateOnly)], b.hour[:len(time.DateOnly)]), cmp.Compare(a.campaign, b.campaign),
		cmp.Compare(a.place.Country, b.place.Country), cmp.Compare(a.place.City, b.place.City), cmp.Compare(a.place.Source, b.place.Source), cmp.Compare(a.hour, b.hour))
}

func compareHours(a, b hourKey) int {
	return cmp.Or(cmp.Compare(a.siteID, b.siteID), cmp.Compare(a.campaign, b.campaign), cmp.Compare(a.hour, b.hour))
}

// hourLayout formats a site-local hour bucket; its first 10 bytes are the day.
const hourLayout = "2006-01-02T15:00"

// Recorder aggregates clicks and impressions in memory and persists them in
// batches. Request goroutines only take a mutex around a map increment and
// never wait for the database. The key space is bounded: when it is full, new
// keys are dropped and counted rather than growing memory or blocking.
type Recorder struct {
	pool       *pgxpool.Pool
	flushEvery time.Duration
	maxKeys    int
	wake       chan struct{}
	// Views, when set, mirrors recorded impressions for in-memory badges.
	Views *SiteViews

	mu          sync.Mutex
	clicks      map[clickKey]int64
	impressions map[impressionKey]int64
	pending     map[int64]int64 // unflushed clicks per link, for click limits

	dropped atomic.Int64
	flushMu sync.Mutex
}

// RecorderOptions tunes batching; zero values select the defaults.
type RecorderOptions struct {
	FlushEvery time.Duration
	MaxKeys    int
}

// NewRecorder constructs a recorder. A nil pool keeps data in memory only,
// which is useful for tests that inspect the buffers.
func NewRecorder(pool *pgxpool.Pool, options RecorderOptions) *Recorder {
	if options.FlushEvery <= 0 {
		options.FlushEvery = defaultFlushEvery
	}
	if options.MaxKeys <= 0 {
		options.MaxKeys = defaultMaxKeys
	}
	return &Recorder{
		pool: pool, flushEvery: options.FlushEvery, maxKeys: options.MaxKeys,
		wake:        make(chan struct{}, 1),
		clicks:      make(map[clickKey]int64),
		impressions: make(map[impressionKey]int64),
		pending:     make(map[int64]int64),
	}
}

// Dropped returns how many events were discarded because the buffer was full.
func (r *Recorder) Dropped() int64 { return r.dropped.Load() }

// Pending returns clicks recorded for a link but not yet flushed.
func (r *Recorder) Pending(linkID int64) int64 {
	if r == nil {
		return 0
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.pending[linkID]
}

// Click records one human click. It never blocks on the database.
func (r *Recorder) Click(linkID int64, day, country, referrer, device string) {
	key := clickKey{linkID, day, country, referrer, device}
	r.mu.Lock()
	if _, ok := r.clicks[key]; !ok && len(r.clicks)+len(r.impressions) >= r.maxKeys {
		r.mu.Unlock()
		r.dropped.Add(1)
		return
	}
	r.clicks[key]++
	r.pending[linkID]++
	full := len(r.clicks)+len(r.impressions) >= flushThreshold
	r.mu.Unlock()
	if full {
		r.nudge()
	}
}

// Impression records one pixel load at local, the wall-clock time in the
// site's time zone. It never blocks on the database.
func (r *Recorder) Impression(siteID int32, local time.Time, campaign string, place Place) {
	if r == nil || campaign == "" || r.Views == nil || !r.Views.Registered(siteID, campaign) {
		return
	}
	if place.Source != SourceGitHub {
		place.Source = SourceOther
	}
	hour := local.Format(hourLayout)
	key := impressionKey{siteID, hour, campaign, place}
	r.mu.Lock()
	if _, ok := r.impressions[key]; !ok && len(r.clicks)+len(r.impressions) >= r.maxKeys {
		r.mu.Unlock()
		r.dropped.Add(1)
		return
	}
	r.impressions[key]++
	full := len(r.clicks)+len(r.impressions) >= flushThreshold
	r.mu.Unlock()
	r.Views.Add(siteID, campaign, hour[:len(time.DateOnly)], 1)
	if full {
		r.nudge()
	}
}

func (r *Recorder) nudge() {
	select {
	case r.wake <- struct{}{}:
	default:
	}
}

// Run flushes on an interval, on size pressure and once more on shutdown.
func (r *Recorder) Run(ctx context.Context) error {
	ticker := time.NewTicker(r.flushEvery)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			work, end := dbretry.Outlast(ctx, stopLimit)
			defer end()
			return dbretry.LastWrite(work, "link statistics", r.Flush)
		case <-ticker.C:
		case <-r.wake:
		}
		if err := dbretry.Within(ctx, r.Flush); err != nil && ctx.Err() == nil {
			slog.Warn("link statistics flush failed; will retry", "error", err)
		}
	}
}

// snapshot returns copies of the buffered aggregates for tests.
func (r *Recorder) snapshot() (map[clickKey]int64, map[impressionKey]int64) {
	r.mu.Lock()
	defer r.mu.Unlock()
	clicks := make(map[clickKey]int64, len(r.clicks))
	for k, v := range r.clicks {
		clicks[k] = v
	}
	impressions := make(map[impressionKey]int64, len(r.impressions))
	for k, v := range r.impressions {
		impressions[k] = v
	}
	return clicks, impressions
}

// Flush writes the buffered aggregates in several transactions. After an error the rest stays
// for the next flush. Rows whose link or site was deleted meanwhile are skipped by the
// insert's existence guard.
func (r *Recorder) Flush(ctx context.Context) error {
	if r.pool == nil {
		return nil
	}
	r.flushMu.Lock()
	defer r.flushMu.Unlock()

	r.mu.Lock()
	clicks, impressions := slices.Collect(maps.Keys(r.clicks)), slices.Collect(maps.Keys(r.impressions))
	r.mu.Unlock()
	slices.SortFunc(clicks, compareClicks)
	slices.SortFunc(impressions, compareImpressions)
	if err := dbretry.StoreCounts(&r.mu, &r.clicks, clicks, func(clicks map[clickKey]int64) error { return r.storeClicks(ctx, clicks) }); err != nil {
		return err
	}
	return dbretry.StoreCounts(&r.mu, &r.impressions, impressions, func(impressions map[impressionKey]int64) error {
		return r.storeImpressions(ctx, impressions)
	})
}

func (r *Recorder) storeClicks(ctx context.Context, clicks map[clickKey]int64) error {
	perLink := make(map[int64]int64)
	batch := &pgx.Batch{}
	// Each table in one order: two servers that lock the same rows in different orders deadlock.
	for _, key := range slices.SortedFunc(maps.Keys(clicks), compareClicks) {
		n := clicks[key]
		perLink[key.linkID] += n
		batch.Queue(`
			insert into link_clicks_daily(link_id, day, country, referrer, device, clicks)
			select $1, $2::date, $3, $4, $5, $6 where exists (select 1 from links where id=$1)
			on conflict (link_id, day, country, referrer, device)
			do update set clicks = link_clicks_daily.clicks + excluded.clicks`,
			key.linkID, key.day, key.country, key.referrer, key.device, n)
	}
	for _, id := range slices.Sorted(maps.Keys(perLink)) {
		batch.Queue(`update links set clicks = clicks + $2 where id=$1`, id, perLink[id])
	}
	if err := r.send(ctx, batch); err != nil {
		return err
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	for id, n := range perLink {
		if r.pending[id] -= n; r.pending[id] <= 0 {
			delete(r.pending, id)
		}
	}
	return nil
}

func (r *Recorder) storeImpressions(ctx context.Context, impressions map[impressionKey]int64) error {
	batch := &pgx.Batch{}
	hourly := make(map[hourKey]int64)
	for _, key := range slices.SortedFunc(maps.Keys(impressions), compareImpressions) {
		n := impressions[key]
		hourly[hourKey{key.siteID, key.hour, key.campaign}] += n
		batch.Queue(`
			insert into pixel_impressions_daily(site_id, day, campaign, country, city, source, impressions)
			select $1, $2::date, $3, $4, $5, $6, $7 where exists (
				select 1 from tracking_pixels where site_id=$1 and tag=$3
			)
			on conflict (site_id, day, campaign, country, city, source)
			do update set impressions = pixel_impressions_daily.impressions + excluded.impressions`,
			key.siteID, key.hour[:len(time.DateOnly)], key.campaign, key.place.Country, truncateRunes(key.place.City, 100), key.place.Source, n)
	}
	for _, key := range slices.SortedFunc(maps.Keys(hourly), compareHours) {
		batch.Queue(`
			insert into pixel_impressions_hourly(site_id, campaign, hour, impressions)
			select $1, $2, $3::timestamp, $4 where exists (
				select 1 from tracking_pixels where site_id=$1 and tag=$2
			)
			on conflict (site_id, campaign, hour)
			do update set impressions = pixel_impressions_hourly.impressions + excluded.impressions`,
			key.siteID, key.campaign, key.hour, hourly[key])
	}

	return r.send(ctx, batch)
}

func (r *Recorder) send(ctx context.Context, batch *pgx.Batch) error {
	return dbretry.Add(ctx, r.pool, func(tx pgx.Tx) error { return tx.SendBatch(ctx, batch).Close() })
}

func truncateRunes(s string, n int) string {
	if r := []rune(s); len(r) > n {
		return string(r[:n])
	}
	return s
}
