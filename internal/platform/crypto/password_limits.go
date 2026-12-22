package crypto

import (
	"context"
	"fmt"
	"slices"
	"sync"
	"time"
)

// Limits on password work requested over HTTP. The per-minute budgets span all
// endpoints and sit above each endpoint's own, stricter budget.
//
// Only a request with a place joins the process-wide queue for a slot, so one
// sender can put no more than its places ahead of everyone else. A place is held
// until the computation ends, also when the client has gone. Further requests of
// the same sender wait for one of its places, because many people can sit behind
// one address. They are charged on arrival, so the per-minute budget also bounds
// how many can wait.
//
// With one slot, places do not limit how fast a crowd is served, only how long
// everyone else waits behind it. A network's places must run well within
// passwordHashWait on a slow host (about 400 ms each), and one client must not
// be able to hold all of its network's places.
const (
	clientQueuePlaces  = 3
	networkQueuePlaces = 4

	clientHashesPerMinute = 40
	// The network budget is loose: many subscribers can share one network.
	networkHashesPerMinute = 120
)

// ErrPasswordLimited means the client used up its budget of password work. It
// is an ErrPasswordBusy, since the password was not checked either.
var ErrPasswordLimited = fmt.Errorf("%w: too many requests from one client", ErrPasswordBusy)

const maxBudgetKeys = 4096

// Budget is an in-memory allowance per key: a burst of perMinute, refilled
// evenly at perMinute. What Take spends is never given back, so abandoning a
// request does not avoid its cost.
type Budget struct {
	perMinute float64

	mu      sync.Mutex
	entries map[string]budgetEntry
}

type budgetEntry struct {
	tokens float64
	last   time.Time
}

func NewBudget(perMinute int) *Budget {
	return &Budget{perMinute: float64(perMinute), entries: make(map[string]budgetEntry)}
}

// Take spends one unit of key's allowance and reports whether there was one.
func (b *Budget) Take(key string, now time.Time) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	entry, known := b.entries[key]
	if !known {
		b.makeRoom(now)
		entry = budgetEntry{tokens: b.perMinute, last: now}
	} else if now.After(entry.last) {
		entry.tokens = min(b.perMinute, entry.tokens+now.Sub(entry.last).Minutes()*b.perMinute)
		entry.last = now
	}
	allowed := entry.tokens >= 1
	if allowed {
		entry.tokens--
	}
	b.entries[key] = entry
	return allowed
}

// makeRoom keeps the map bounded. An entry idle for a minute is full again, so
// dropping it changes nothing; failing that the least recently used one goes.
func (b *Budget) makeRoom(now time.Time) {
	if len(b.entries) < maxBudgetKeys {
		return
	}
	var oldest string
	var oldestAt time.Time
	for key, entry := range b.entries {
		if now.Sub(entry.last) >= time.Minute {
			delete(b.entries, key)
		} else if oldestAt.IsZero() || entry.last.Before(oldestAt) {
			oldest, oldestAt = key, entry.last
		}
	}
	if len(b.entries) >= maxBudgetKeys {
		delete(b.entries, oldest)
	}
}

// ClientLimits bounds the password work each client, and each wider network,
// can request.
type ClientLimits struct {
	now               func() time.Time
	clients, networks *Budget

	mu     sync.Mutex
	queued map[string]int // places held, by client and by network
	// waiting holds requests without a place in order of arrival, by network or,
	// without one, by client. None of them could be given a place right now.
	waiting map[string][]*placeRequest
}

type placeRequest struct {
	client, network string
	granted         chan struct{}
}

func NewClientLimits(now func() time.Time) *ClientLimits {
	return &ClientLimits{
		now: now, clients: NewBudget(clientHashesPerMinute), networks: NewBudget(networkHashesPerMinute),
		queued: make(map[string]int), waiting: make(map[string][]*placeRequest),
	}
}

type clientContextKey struct{}

type limitedClient struct {
	limits          *ClientLimits
	client, network string
}

// WithClientLimits makes password work done with the returned context count
// against client and, unless it is empty, network. Work without it, such as a
// command-line tool's, is bounded only by the process-wide gate.
func WithClientLimits(ctx context.Context, limits *ClientLimits, client, network string) context.Context {
	if network != "" {
		network = "network:" + network
	}
	return context.WithValue(ctx, clientContextKey{}, limitedClient{limits: limits, client: "client:" + client, network: network})
}

// enterQueue charges the client of ctx and waits until ctx ends for one of its
// places in the queue. The caller must call leave to give the place up.
func enterQueue(ctx context.Context) (leave func(), err error) {
	c, ok := ctx.Value(clientContextKey{}).(limitedClient)
	if !ok {
		return func() {}, nil
	}
	l, r := c.limits, &placeRequest{client: c.client, network: c.network, granted: make(chan struct{})}
	now := l.now()
	if !l.clients.Take(r.client, now) || r.network != "" && !l.networks.Take(r.network, now) {
		return nil, ErrPasswordLimited
	}
	l.request(r)
	select {
	case <-r.granted:
	case <-ctx.Done():
		if !l.withdraw(r) {
			// The place was granted at the same moment; pass it on.
			l.release(r)
		}
		return nil, ctx.Err()
	}
	return func() { l.release(r) }, nil
}

func (r *placeRequest) group() string {
	if r.network != "" {
		return r.network
	}
	return r.client
}

// request grants r a place or, when there is none, lets it wait.
func (l *ClientLimits) request(r *placeRequest) {
	l.mu.Lock()
	defer l.mu.Unlock()
	// This overtakes nobody: whatever keeps an earlier request of this client
	// waiting keeps r waiting too.
	if !l.grant(r) {
		l.waiting[r.group()] = append(l.waiting[r.group()], r)
	}
}

// grant gives r a place if its client and network both have one. l.mu is held.
func (l *ClientLimits) grant(r *placeRequest) bool {
	if l.queued[r.client] >= clientQueuePlaces || r.network != "" && l.queued[r.network] >= networkQueuePlaces {
		return false
	}
	l.queued[r.client]++
	if r.network != "" {
		l.queued[r.network]++
	}
	close(r.granted)
	return true
}

// release gives up r's place and grants it to the request that waited longest
// among those that can use it.
func (l *ClientLimits) release(r *placeRequest) {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, holder := range []string{r.client, r.network} {
		if holder == "" {
			continue
		}
		if l.queued[holder]--; l.queued[holder] == 0 {
			delete(l.queued, holder)
		}
	}
	for i, next := range l.waiting[r.group()] {
		if l.grant(next) {
			l.removeWaiting(r.group(), i)
			return
		}
	}
}

// withdraw stops r from waiting. It reports false when r already has a place.
func (l *ClientLimits) withdraw(r *placeRequest) bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	i := slices.Index(l.waiting[r.group()], r)
	if i < 0 {
		return false
	}
	l.removeWaiting(r.group(), i)
	return true
}

func (l *ClientLimits) removeWaiting(group string, i int) {
	if left := slices.Delete(l.waiting[group], i, i+1); len(left) > 0 {
		l.waiting[group] = left
	} else {
		delete(l.waiting, group)
	}
}
