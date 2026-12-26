package realtime

import (
	"context"
	"errors"
	"log/slog"
	"math/rand/v2"
	"sync"
	"sync/atomic"
	"time"

	"supermetry/internal/health"
	"supermetry/internal/session"
)

const (
	// TickInterval coalesces activity: a site gets at most one update per tick,
	// however many events it received.
	TickInterval = time.Second
	// SnapshotInterval is how often a watched site is rebuilt and sent in full
	// even without activity, because live counts also fall as time passes.
	SnapshotInterval = 30 * time.Second
	// DetailsInterval is how often a site at most gets the lists that change with
	// nearly every event but matter less than the counts, see detailLists.
	DetailsInterval = 5 * time.Second
	// HeartbeatInterval keeps proxies from closing an idle stream.
	HeartbeatInterval = 15 * time.Second
	// RecheckInterval is the longest a stream runs on one access decision.
	RecheckInterval = 15 * time.Second

	minutesInterval = 30 * time.Second
	minutesTimeout  = 5 * time.Second
	// freshFor is how old a built view may be and still greet a new subscriber;
	// an older one is rebuilt on the next tick first.
	freshFor = 1500 * time.Millisecond
	// queuedTicks is how many ticks of frames a client may fall behind before
	// its queue is replaced by the latest snapshot. A tick yields at most two
	// frames per site.
	queuedTicks = 4
)

var (
	// ErrClosed reports that the hub is shutting down or the subscriber was closed.
	ErrClosed = errors.New("realtime: stream closed")
	// ErrOwnerLimit reports that the user already has the maximum number of streams.
	ErrOwnerLimit = errors.New("realtime: too many streams for this user")
	// ErrOrgLimit reports that the organization already has its share of the instance's streams.
	ErrOrgLimit = errors.New("realtime: too many streams for this organization")
	// ErrInstanceLimit reports that the process already serves the maximum number of streams.
	ErrInstanceLimit = errors.New("realtime: too many streams on this instance")
)

// HubOptions configures a Hub. Source is required.
type HubOptions struct {
	Source session.LiveSource
	Labels Labels
	// Minutes supplies durable closed-minute counts. The hub reads it in the
	// background, at most every 30 seconds per watched site. Optional.
	Minutes MinuteSource
	// CountsOnly limits frames to the two visitor counts of the realtime
	// summary, the only realtime data anonymous tracking mode exposes.
	CountsOnly bool
	// MaxStreams and MaxStreamsPerOwner bound open streams; zero means no limit.
	// One organization gets at most half of MaxStreams, rounded up, so the
	// others always find room.
	MaxStreams         int
	MaxStreamsPerOwner int
	Now                func() time.Time
	// Ticks replaces the one-second ticker in tests.
	Ticks <-chan time.Time
}

// Hub turns session-store activity into frames for subscribed streams. Intake
// never calls it: one goroutine polls a per-site sequence number each tick and
// builds one view per watched site that changed, shared by all its subscribers.
type Hub struct {
	opts    HubOptions
	ctx     context.Context
	cancel  context.CancelFunc
	wg      sync.WaitGroup
	frameID atomic.Uint64

	// refreshing is set while a background minutes refresh runs.
	refreshing atomic.Bool

	mu       sync.Mutex
	closed   bool
	sites    map[int32]*siteStream
	subs     map[*Subscriber]struct{}
	owners   map[string]int
	orgs     map[int64]int
	nextBeat time.Time
}

// siteStream is the state of one watched site, guarded by Hub.mu. Only the hub
// goroutine replaces view, so that goroutine may read it without the lock.
type siteStream struct {
	subs     map[*Subscriber]struct{}
	view     *siteView
	seq      uint64
	dueAt    time.Time // when activity ahead of view starts to count; zero for none
	fullAt   time.Time // when the last full snapshot was published
	refresh  bool      // rebuild on the next tick even without activity
	stale    bool      // do not greet subscribers with view until it is rebuilt
	detailAt time.Time // when the lists of view.details were built
	detailed bool      // they are as new as the rest of view
	snapshot []byte    // view encoded in full, on demand

	minutes   []session.MinuteVisitors
	minutesAt time.Time
}

// Subscriber is one open stream.
type Subscriber struct {
	hub    *Hub
	owner  string
	orgID  int64
	sites  []int32
	limit  int
	signal chan struct{}

	// Guarded by Hub.mu.
	closed    bool
	need      map[int32]bool // sites whose latest full snapshot is due
	behind    bool           // the queue overflowed since the client last read
	queue     [][]byte
	recheck   bool
	recheckAt time.Time
}

// NewHub starts a hub. Call Close to stop it.
func NewHub(opts HubOptions) *Hub {
	h := newHub(opts)
	h.wg.Add(1)
	go h.run()
	return h
}

func newHub(opts HubOptions) *Hub {
	if opts.Now == nil {
		opts.Now = time.Now
	}
	ctx, cancel := context.WithCancel(context.Background())
	return &Hub{
		opts: opts, ctx: ctx, cancel: cancel,
		sites: make(map[int32]*siteStream), subs: make(map[*Subscriber]struct{}), owners: make(map[string]int), orgs: make(map[int64]int),
	}
}

// Close ends every stream, stops the hub and waits for its goroutines.
func (h *Hub) Close() {
	h.mu.Lock()
	h.closed = true
	for sub := range h.subs {
		sub.wake()
	}
	h.mu.Unlock()
	h.cancel()
	h.wg.Wait()
}

// Context ends when the hub closes.
func (h *Hub) Context() context.Context { return h.ctx }

func (h *Hub) run() {
	defer h.wg.Done()
	ticks := h.opts.Ticks
	if ticks == nil {
		ticker := time.NewTicker(TickInterval)
		defer ticker.Stop()
		ticks = ticker.C
	}
	for {
		select {
		case <-h.ctx.Done():
			return
		case <-ticks:
			h.tick(h.opts.Now())
		}
	}
}

// Subscribe opens a stream for owner over siteIDs of one organization, which
// must be unique and already authorized. orgID zero is exempt from the
// organization's share. The first frames are one snapshot per site.
func (h *Hub) Subscribe(owner string, orgID int64, siteIDs []int32) (*Subscriber, error) {
	now := h.opts.Now()
	h.mu.Lock()
	defer h.mu.Unlock()
	switch {
	case h.closed:
		return nil, ErrClosed
	case h.opts.MaxStreamsPerOwner > 0 && h.owners[owner] >= h.opts.MaxStreamsPerOwner:
		return nil, ErrOwnerLimit
	case h.opts.MaxStreams > 0 && len(h.subs) >= h.opts.MaxStreams:
		return nil, ErrInstanceLimit
	case h.opts.MaxStreams > 0 && orgID != 0 && h.orgs[orgID] >= (h.opts.MaxStreams+1)/2:
		return nil, ErrOrgLimit
	}
	sub := &Subscriber{
		hub: h, owner: owner, orgID: orgID, sites: siteIDs, limit: 2 * queuedTicks * len(siteIDs),
		signal: make(chan struct{}, 1), need: make(map[int32]bool, len(siteIDs)), recheckAt: nextRecheck(now),
	}
	for _, id := range siteIDs {
		site := h.sites[id]
		if site == nil {
			site = &siteStream{subs: make(map[*Subscriber]struct{})}
			h.sites[id] = site
		} else if site.view != nil && now.Sub(site.view.at) > freshFor {
			site.refresh, site.stale = true, true
		}
		site.subs[sub] = struct{}{}
		sub.need[id] = true
	}
	h.subs[sub] = struct{}{}
	h.owners[owner]++
	h.orgs[orgID]++
	health.RealtimeStreamsOpen.Store(float64(len(h.subs)))
	return sub, nil
}

// nextRecheck spreads re-checks over the last fifth of the interval, so streams
// that connected together do not query the database together.
func nextRecheck(now time.Time) time.Time {
	return now.Add(RecheckInterval - rand.N(RecheckInterval/5))
}

// tick publishes one round of updates.
func (h *Hub) tick(now time.Time) {
	started := time.Now()
	type build struct {
		site *siteStream
		full bool
	}
	var queries []session.LiveQuery
	builds := make(map[int32]build)
	var staleMinutes []int32

	h.mu.Lock()
	if len(h.subs) == 0 {
		h.mu.Unlock()
		return
	}
	beat := !now.Before(h.nextBeat)
	if beat {
		h.nextBeat = now.Add(HeartbeatInterval)
	}
	for sub := range h.subs {
		if !sub.recheck && !now.Before(sub.recheckAt) {
			sub.recheck = true
			sub.wake()
		}
	}
	for id, site := range h.sites {
		full := site.view == nil || now.Sub(site.fullAt) >= SnapshotInterval
		due := !site.dueAt.IsZero() && !now.Before(site.dueAt)
		// Half a tick less, because ticks are not exact.
		details := !h.opts.CountsOnly && (full || now.Sub(site.detailAt) >= DetailsInterval-TickInterval/2)
		if full || due || site.refresh || details && !site.detailed || h.opts.Source.ActivitySequence(id) != site.seq {
			queries = append(queries, session.LiveQuery{SiteID: id, After: site.seq, Details: details})
			builds[id] = build{site: site, full: full}
			site.refresh = false
		}
		if h.opts.Minutes != nil && !h.opts.CountsOnly && now.Sub(site.minutesAt) >= minutesInterval {
			staleMinutes = append(staleMinutes, id)
		}
	}
	h.mu.Unlock()

	for _, live := range h.opts.Source.LiveSnapshots(queries, LiveWindow, now) {
		target := builds[live.SiteID]
		h.publish(live, target.site, target.full, now)
	}
	if beat {
		h.heartbeat(now)
	}
	health.RealtimeTickSeconds.Store(time.Since(started).Seconds())
	if len(staleMinutes) > 0 && h.refreshing.CompareAndSwap(false, true) {
		h.wg.Add(1)
		go h.refreshMinutes(staleMinutes, now)
	}
}

// publish stores a new view of a site and queues its frames. A subscriber that
// waits for a snapshot is only woken, since the snapshot covers these frames.
func (h *Hub) publish(live session.LiveSnapshot, site *siteStream, full bool, now time.Time) {
	h.mu.Lock()
	closed := site.minutes
	h.mu.Unlock()
	view := newSiteView(live, closed, h.opts.Labels, now.UTC().Truncate(time.Millisecond))

	var frames [][]byte
	var snapshot []byte
	if previous := site.view; previous != nil {
		if live.Details == nil {
			view.details = previous.details
		}
		if len(live.New)+live.Missed > 0 && !h.opts.CountsOnly {
			items := feedItems(live.New[:min(len(live.New), eventItems)], h.opts.Labels, now)
			frames = append(frames, encodeFrame(h.frameID.Add(1), frameEvent, eventFrame{
				Version: StreamVersion, SiteID: live.SiteID, At: view.at, Items: items, Skipped: live.Missed + len(live.New) - len(items),
			}))
		}
		if full {
			snapshot = h.encodeSnapshot(live.SiteID, &view)
			frames = append(frames, snapshot)
		} else if delta, changed := view.delta(*previous, live.SiteID, h.opts.CountsOnly); changed {
			frames = append(frames, encodeFrame(h.frameID.Add(1), frameDelta, delta))
		}
	}

	h.mu.Lock()
	defer h.mu.Unlock()
	site.view, site.seq, site.dueAt, site.stale, site.snapshot = &view, live.Sequence, live.DueAt, false, snapshot
	if full {
		site.fullAt = now
	}
	if site.detailed = live.Details != nil; site.detailed {
		site.detailAt = now
	}
	for sub := range site.subs {
		if sub.need[live.SiteID] {
			if sub.behind {
				health.RealtimeFramesDropped.Add(uint64(len(frames)))
			}
			sub.wake()
			continue
		}
		for i, frame := range frames {
			if !sub.push(frame) {
				health.RealtimeFramesDropped.Add(uint64(len(frames) - i - 1))
				break
			}
		}
	}
}

func (h *Hub) encodeSnapshot(siteID int32, view *siteView) []byte {
	return encodeFrame(h.frameID.Add(1), frameSnapshot, view.snapshot(siteID, h.opts.CountsOnly))
}

func (h *Hub) heartbeat(now time.Time) {
	frame := encodeFrame(h.frameID.Add(1), frameHeartbeat, heartbeatFrame{Version: StreamVersion, At: now.UTC().Truncate(time.Millisecond)})
	h.mu.Lock()
	defer h.mu.Unlock()
	for sub := range h.subs {
		sub.push(frame)
	}
}

// refreshMinutes reloads durable minute counts, which fill the per-minute chart
// after a restart. A slow database delays only this, never a tick.
func (h *Hub) refreshMinutes(siteIDs []int32, now time.Time) {
	defer h.wg.Done()
	defer h.refreshing.Store(false)
	current := now.UTC().Truncate(time.Minute)
	for _, id := range siteIDs {
		ctx, cancel := context.WithTimeout(h.ctx, minutesTimeout)
		stored, err := h.opts.Minutes.Minutes(ctx, id, current.Add(-29*time.Minute), current)
		cancel()
		if h.ctx.Err() != nil {
			return
		}
		if err != nil {
			slog.Warn("load durable realtime minutes", "site_id", id, "error", err)
		}
		h.mu.Lock()
		if site := h.sites[id]; site != nil {
			if err == nil {
				site.refresh = site.refresh || site.minutesAt.IsZero()
				site.minutes = stored
			}
			site.minutesAt = now
		}
		h.mu.Unlock()
	}
}

// push queues a frame and reports whether it fit. When the queue is full the
// client is too slow: everything queued is dropped and the client gets the
// latest snapshot of each site when it reads again. Callers hold Hub.mu.
func (s *Subscriber) push(frame []byte) bool {
	if len(s.queue) >= s.limit {
		health.RealtimeFramesDropped.Add(uint64(len(s.queue) + 1))
		s.queue = nil
		s.behind = true
		for _, id := range s.sites {
			s.need[id] = true
		}
		s.wake()
		return false
	}
	s.queue = append(s.queue, frame)
	s.wake()
	return true
}

func (s *Subscriber) wake() {
	select {
	case s.signal <- struct{}{}:
	default:
	}
}

// Next blocks until frames are ready or an access re-check is due. With recheck
// set there are no frames: the caller must confirm access before calling Next
// again, so nothing is delivered on an expired access decision.
func (s *Subscriber) Next(ctx context.Context) (frames [][]byte, recheck bool, err error) {
	for {
		frames, recheck, err = s.take()
		if err != nil || recheck || len(frames) > 0 {
			return frames, recheck, err
		}
		select {
		case <-ctx.Done():
			return nil, false, ctx.Err()
		case <-s.signal:
		}
	}
}

func (s *Subscriber) take() (frames [][]byte, recheck bool, err error) {
	h := s.hub
	now := h.opts.Now()
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.closed || s.closed {
		return nil, false, ErrClosed
	}
	if s.recheck {
		s.recheck = false
		s.recheckAt = nextRecheck(now)
		return nil, true, nil
	}
	for _, id := range s.sites {
		site := h.sites[id]
		if !s.need[id] || site.view == nil || site.stale {
			continue
		}
		if site.snapshot == nil {
			site.snapshot = h.encodeSnapshot(id, site.view)
		}
		frames = append(frames, site.snapshot)
		delete(s.need, id)
	}
	s.behind = s.behind && len(s.need) > 0
	frames = append(frames, s.queue...)
	s.queue = nil
	return frames, false, nil
}

// Close removes the stream from the hub. It is safe to call more than once.
func (s *Subscriber) Close() {
	h := s.hub
	h.mu.Lock()
	defer h.mu.Unlock()
	if s.closed {
		return
	}
	s.closed = true
	s.wake()
	for _, id := range s.sites {
		site := h.sites[id]
		delete(site.subs, s)
		if len(site.subs) == 0 {
			delete(h.sites, id)
		}
	}
	delete(h.subs, s)
	if h.owners[s.owner]--; h.owners[s.owner] == 0 {
		delete(h.owners, s.owner)
	}
	if h.orgs[s.orgID]--; h.orgs[s.orgID] == 0 {
		delete(h.orgs, s.orgID)
	}
	health.RealtimeStreamsOpen.Store(float64(len(h.subs)))
}
