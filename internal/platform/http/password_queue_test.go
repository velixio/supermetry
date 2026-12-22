package platformhttp_test

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	platformcrypto "supermetry/internal/platform/crypto"
	"supermetry/internal/platform/users"
)

// sharedAddresses are the ways many people can appear to be one sender.
var sharedAddresses = []struct {
	name   string
	remote func(i int) string
	places int // in the process-wide queue
}{
	{"one IPv4 address", func(int) string { return "192.0.2.1:1234" }, 3},
	{"one IPv6 64", func(i int) string { return fmt.Sprintf("[2001:db8:1:1::%x]:1234", i+1) }, 3},
	{"several IPv6 64 in one 48", func(i int) string { return fmt.Sprintf("[2001:db8:1:%x::1]:1234", i%7+1) }, 4},
}

func (e *authLimitsEnv) addUsers(t *testing.T, n int) {
	t.Helper()
	for i := range n {
		if _, err := users.New(e.data).Create(context.Background(), officeUser(i), "User", limitsPassword); err != nil {
			t.Fatal(err)
		}
	}
}

func officeUser(i int) string { return fmt.Sprintf("office-%d@example.test", i) }

// signIn sends the logins of the given users at once and returns the responses.
func (e *authLimitsEnv) signIn(people []int, remote func(i int) string) []*httptest.ResponseRecorder {
	responses := make([]*httptest.ResponseRecorder, len(people))
	done := make(chan struct{})
	for at, person := range people {
		go func() {
			responses[at] = e.from(remote(person), http.MethodPost, "/api/private/auth/login", loginBody(officeUser(person), limitsPassword))
			done <- struct{}{}
		}()
	}
	for range people {
		<-done
	}
	return responses
}

func countStatuses(responses []*httptest.ResponseRecorder) map[int]int {
	counts := map[int]int{}
	for _, response := range responses {
		counts[response.Code]++
	}
	return counts
}

func firstPeople(n int) []int {
	people := make([]int, n)
	for i := range people {
		people[i] = i
	}
	return people
}

// Callers wait as long as they need here, however slow the machine, so the
// outcome depends on the limits alone. The timing is tested in package crypto.
func TestUsersBehindOneAddressSignInTogether(t *testing.T) {
	defer platformcrypto.SimulatePasswordHashing(time.Minute, func(string) { time.Sleep(20 * time.Millisecond) })()
	for _, address := range sharedAddresses {
		for _, n := range []int{5, 10, 20} {
			t.Run(fmt.Sprintf("%d from %s", n, address.name), func(t *testing.T) {
				e := newAuthLimitsEnv(t)
				e.addUsers(t, n)
				if got := countStatuses(e.signIn(firstPeople(n), address.remote)); got[http.StatusOK] != n {
					t.Errorf("statuses = %v, want %d times 200", got, n)
				}
			})
		}
	}
}

// While one sender's requests pile up behind a slow computation, another client
// waits for no more than that sender's places.
func TestOneSenderCannotFillThePasswordQueue(t *testing.T) {
	for _, address := range sharedAddresses {
		t.Run(address.name, func(t *testing.T) {
			var block atomic.Bool
			var order []string // Written while holding the only slot.
			started, proceed := make(chan struct{}, 40), make(chan struct{})
			defer platformcrypto.SimulatePasswordHashing(time.Minute, func(password string) {
				if block.Load() {
					order = append(order, password)
					started <- struct{}{}
					<-proceed
				}
			})()
			e := newAuthLimitsEnv(t)
			block.Store(true)

			const requests = 20
			statuses := make(chan int, requests)
			for i := range requests {
				go func() {
					statuses <- e.from(address.remote(i), http.MethodPost, "/api/private/auth/login", loginBody(officeUser(i), "sender")).Code
				}()
			}
			<-started
			time.Sleep(200 * time.Millisecond) // Let the rest pile up. Fewer only make this easier.
			other := make(chan int, 1)
			go func() {
				other <- e.from("198.51.100.7:1", http.MethodPost, "/api/private/auth/login", loginBody(limitsOwner, limitsPassword)).Code
			}()
			time.Sleep(200 * time.Millisecond) // Let it join the queue.
			close(proceed)
			if got := <-other; got != http.StatusOK {
				t.Errorf("another client status = %d, want 200", got)
			}
			for range requests {
				if got := <-statuses; got != http.StatusUnauthorized {
					t.Errorf("sender status = %d, want 401", got)
				}
			}
			if at := slices.Index(order, limitsPassword); at > address.places {
				t.Errorf("computations ahead of the other client = %d, want at most %d", at, address.places)
			}
		})
	}
}

// When the server is too slow for a crowd, those refused are told to come back
// and get in once their address may try again.
func TestRefusedUsersCanRetry(t *testing.T) {
	var block atomic.Bool
	started, proceed := make(chan struct{}, 40), make(chan struct{})
	run := func(string) {
		if block.Load() {
			started <- struct{}{}
			<-proceed
		}
	}
	// Everyone who has to wait is refused, after a short time.
	restore := platformcrypto.SimulatePasswordHashing(300*time.Millisecond, run)
	defer func() { restore() }()
	const n = 20
	e := newAuthLimitsEnv(t)
	e.addUsers(t, n)
	block.Store(true)
	everyone := make(chan []*httptest.ResponseRecorder, 1)
	go func() { everyone <- e.signIn(firstPeople(n), sharedAddresses[0].remote) }()
	<-started
	time.Sleep(time.Second)
	block.Store(false)
	close(proceed)

	var refused []int
	for person, response := range <-everyone {
		switch {
		case response.Code == http.StatusOK:
		case response.Code == http.StatusServiceUnavailable && response.Header().Get("Retry-After") == "5":
			refused = append(refused, person)
		default:
			t.Fatalf("status=%d headers=%v body=%s, want 200, or 503 with Retry-After: 5", response.Code, response.Header(), response.Body)
		}
	}
	if len(refused) != n-1 {
		t.Fatalf("refused = %d, want all but the first", len(refused))
	}
	restore()
	restore = platformcrypto.SimulatePasswordHashing(time.Minute, run)

	// The address used its 20 login attempts, one of which returns every 3 s.
	e.clock.now = e.clock.now.Add(5 * time.Second)
	retries := e.signIn(refused, sharedAddresses[0].remote)
	if got := countStatuses(retries); got[http.StatusOK] != 1 || got[http.StatusTooManyRequests] != len(refused)-1 {
		t.Fatalf("statuses after 5 s = %v, want one 200 and the rest 429", got)
	}
	var left []int
	for i, response := range retries {
		if response.Code == http.StatusTooManyRequests {
			if response.Header().Get("Retry-After") != "60" {
				t.Fatalf("429 with Retry-After %q, want 60", response.Header().Get("Retry-After"))
			}
			left = append(left, refused[i])
		}
	}
	e.clock.now = e.clock.now.Add(time.Minute)
	if got := countStatuses(e.signIn(left, sharedAddresses[0].remote)); got[http.StatusOK] != len(left) {
		t.Fatalf("statuses after another minute = %v, want %d times 200", got, len(left))
	}
}
