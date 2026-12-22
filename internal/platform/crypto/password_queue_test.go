package crypto

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"testing/synctest"
	"time"
)

// queueTest runs in a synctest bubble: computations take exactly cost of fake
// time, whatever the machine is doing.
type queueTest struct {
	limits *ClientLimits
	gate   *passwordGate
	order  []string // passwords, as their computations start
}

func newQueueTest(t *testing.T, cost time.Duration) *queueTest {
	q := &queueTest{limits: NewClientLimits(time.Now)}
	q.gate = newPasswordGate(maxConcurrentPasswordHashes, func(password, _ []byte) []byte {
		q.order = append(q.order, string(password))
		time.Sleep(cost)
		if string(password) == "panic" {
			panic("computation failed")
		}
		return make([]byte, argonHashBytes)
	})
	useGate(t, q.gate)
	return q
}

type queueResult struct {
	name string
	err  error
	took time.Duration
}

func (q *queueTest) start(ctx context.Context, results chan<- queueResult, client, network, name string) {
	ctx = WithClientLimits(ctx, q.limits, client, network)
	begin := time.Now()
	go func() {
		result := queueResult{name: name}
		defer func() {
			if recovered := recover(); recovered != nil {
				result.err = fmt.Errorf("recovered: %v", recovered)
			}
			result.took = time.Since(begin)
			results <- result
		}()
		_, result.err = HashPassword(ctx, name)
	}()
	synctest.Wait() // Requests arrive in a known order.
}

func (q *queueTest) wantEmpty(t *testing.T) {
	t.Helper()
	synctest.Wait()
	q.limits.mu.Lock()
	defer q.limits.mu.Unlock()
	if len(q.limits.queued) != 0 || len(q.limits.waiting) != 0 || len(q.gate.slots) != 0 {
		t.Errorf("left behind: places=%v waiting=%v slots=%d", q.limits.queued, q.limits.waiting, len(q.gate.slots))
	}
}

// senders are the ways many people can share a client or network, with the
// number of places they share.
var senders = []struct {
	name    string
	client  func(i int) string
	network string
	places  int
}{
	{"one client", func(int) string { return "client" }, "", clientQueuePlaces},
	{"one client in a network", func(int) string { return "client" }, "network", clientQueuePlaces},
	{"seven clients in a network", func(i int) string { return fmt.Sprint(i % 7) }, "network", networkQueuePlaces},
}

func TestWaitingBehindOneAddress(t *testing.T) {
	for _, sender := range senders {
		for _, tt := range []struct {
			cost                time.Duration
			requests, succeeded int
		}{
			{55 * time.Millisecond, 5, 5},
			{55 * time.Millisecond, 10, 10},
			{55 * time.Millisecond, 20, 20},
			// Slow host: computations start at 0, 0.41, ... 1.64 s; the next
			// would start after the 2 s limit.
			{410 * time.Millisecond, 5, 5},
			{410 * time.Millisecond, 10, 5},
			{410 * time.Millisecond, 20, 5},
		} {
			t.Run(fmt.Sprintf("%d from %s at %v", tt.requests, sender.name, tt.cost), func(t *testing.T) {
				synctest.Test(t, func(t *testing.T) {
					q := newQueueTest(t, tt.cost)
					results := make(chan queueResult, tt.requests)
					for i := range tt.requests {
						q.start(t.Context(), results, sender.client(i), sender.network, fmt.Sprint(i))
					}
					succeeded := 0
					for range tt.requests {
						result := <-results
						if result.err == nil {
							succeeded++
						} else if !errors.Is(result.err, ErrPasswordBusy) || errors.Is(result.err, ErrPasswordLimited) || result.took != passwordHashWait {
							// One deadline covers the wait for a place and for a slot.
							t.Errorf("refused with %v after %v, want ErrPasswordBusy after %v", result.err, result.took, passwordHashWait)
						}
					}
					if succeeded != tt.succeeded {
						t.Errorf("succeeded = %d, want %d", succeeded, tt.succeeded)
					}
					q.wantEmpty(t)
				})
			})
		}
	}
}

func TestPlacesAreFairAndProtectOtherClients(t *testing.T) {
	for _, sender := range senders {
		t.Run(sender.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				q := newQueueTest(t, 55*time.Millisecond)
				const requests = 20
				results := make(chan queueResult, requests+1)
				for i := range requests {
					q.start(t.Context(), results, sender.client(i), sender.network, fmt.Sprint(i))
				}
				holder := "client:client"
				if sender.places == networkQueuePlaces {
					holder = "network:network"
				}
				q.limits.mu.Lock()
				held := q.limits.queued[holder]
				q.limits.mu.Unlock()
				if held != sender.places {
					t.Errorf("places held = %d, want %d", held, sender.places)
				}
				q.start(t.Context(), results, "other", "", "other")
				for range requests + 1 {
					if result := <-results; result.err != nil {
						t.Errorf("%s: %v", result.name, result.err)
					}
				}
				if at := slices.Index(q.order, "other"); at != sender.places {
					t.Errorf("computations ahead of the other client = %d, want %d", at, sender.places)
				}
				// Each client's own requests ran in order of arrival.
				last := map[string]int{}
				for _, name := range q.order {
					var i int
					if _, err := fmt.Sscan(name, &i); err != nil {
						continue
					}
					client := sender.client(i)
					if before, seen := last[client]; seen && before > i {
						t.Errorf("request %d of client %s ran after %d", i, client, before)
					}
					last[client] = i
				}
				q.wantEmpty(t)
			})
		})
	}
}

// A client at its limit must not hold up a neighbour that waits behind it.
func TestFreePlaceSkipsClientAtItsLimit(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		q := newQueueTest(t, 100*time.Millisecond)
		results := make(chan queueResult, 6)
		// b1 and a1 to a3 fill the network; a4 waits first, then b2.
		for _, name := range []string{"b1", "a1", "a2", "a3", "a4", "b2"} {
			q.start(t.Context(), results, name[:1], "network", name)
		}
		for range cap(results) {
			if result := <-results; result.err != nil {
				t.Errorf("%s: %v", result.name, result.err)
			}
		}
		// The place b1 gives up is no use to a4, so b2 gets it.
		if want := []string{"b1", "a1", "a2", "a3", "b2", "a4"}; !slices.Equal(q.order, want) {
			t.Errorf("order = %v, want %v", q.order, want)
		}
		q.wantEmpty(t)
	})
}

func TestPlacesAndWaitersAreReleased(t *testing.T) {
	for _, sender := range senders {
		t.Run(sender.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				q := newQueueTest(t, 100*time.Millisecond)
				results := make(chan queueResult, 20)
				ctx, cancel := context.WithCancel(t.Context())
				q.start(ctx, results, sender.client(0), sender.network, "panic")
				// Both requests with a place and waiting ones go away.
				for i := range 12 {
					q.start(ctx, results, sender.client(i), sender.network, "gone")
				}
				q.start(t.Context(), results, sender.client(1), sender.network, "stays")
				cancel()
				synctest.Wait()
				for range 12 {
					if result := <-results; !errors.Is(result.err, context.Canceled) || !errors.Is(result.err, ErrPasswordBusy) || result.took != 0 {
						t.Errorf("canceled request: %v after %v", result.err, result.took)
					}
				}
				if result := <-results; result.name != "panic" || result.err == nil || errors.Is(result.err, ErrPasswordBusy) {
					t.Errorf("got %+v, want the panic", result)
				}
				if result := <-results; result.name != "stays" || result.err != nil {
					t.Errorf("got %+v, want success after the others left", result)
				}
				q.wantEmpty(t)
			})
		})
	}
}

func TestWaitersPerClientAreBounded(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		q := newQueueTest(t, time.Hour)
		results := make(chan queueResult, 100)
		for i := range 100 {
			q.start(t.Context(), results, "client", "", fmt.Sprint(i))
		}
		q.limits.mu.Lock()
		got := len(q.limits.waiting["client:client"])
		q.limits.mu.Unlock()
		if got != clientHashesPerMinute-clientQueuePlaces {
			t.Errorf("waiting = %d, want %d", got, clientHashesPerMinute-clientQueuePlaces)
		}
		for range 100 - clientHashesPerMinute {
			if result := <-results; !errors.Is(result.err, ErrPasswordLimited) || result.took != 0 {
				t.Errorf("request over the budget: %v after %v", result.err, result.took)
			}
		}
		for range clientHashesPerMinute {
			<-results
		}
		q.wantEmpty(t)
	})
}
