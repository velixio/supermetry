package intakeshare

import (
	"context"
	"net/http"
	"net/netip"
	"sync"
	"testing"
	"time"
)

// client returns a client with its own address for each one-letter name.
func client(name string) Client {
	ip := netip.AddrFrom4([4]byte{192, 0, 2, name[0]})
	return Client{network: netip.PrefixFrom(ip, 32), key: "k"}
}

func fill(s *Shares, c Client) (n int) {
	for s.Take(c, 1) {
		n++
	}
	return n
}

func TestSharesShrinkAsClientsArrive(t *testing.T) {
	s := New(64)
	left := 64
	for i, want := range []int{32, 16, 8, 4, 2, 1, 1} {
		n := fill(s, client(string(rune('a'+i))))
		if left -= n; n != want {
			t.Errorf("client %d got %d, want %d", i, n, want)
		}
	}
	if left != 0 {
		t.Errorf("%d left", left)
	}
	if one := New(1); fill(one, client("a")) != 1 {
		t.Error("a total of one is not usable")
	}
}

func TestSharesOfBytes(t *testing.T) {
	s := New(100)
	if s.Take(client("a"), 101) || !s.Take(client("a"), 40) || s.Take(client("a"), 21) || !s.Take(client("a"), 20) {
		t.Fatal("wrong share")
	}
	if !s.Take(client("b"), 40) || s.Take(client("c"), 1) {
		t.Fatal("a client that holds nothing gets all that is left")
	}
	s.Give(client("a"), 60)
	s.Give(client("b"), 40)
	if now, peak := s.Used(); now != 0 || peak != 100 || len(s.held) != 0 {
		t.Fatalf("now %d peak %d held %v", now, peak, s.held)
	}
}

func TestWait(t *testing.T) {
	s := New(4)
	ctx, cancel := context.WithCancel(context.Background())
	fill(s, client("a")) // 2 of 4
	if s.Wait(ctx, client("a"), 1, time.Millisecond) {
		t.Fatal("waited past its share")
	}
	got := make(chan bool)
	go func() { got <- s.Wait(ctx, client("a"), 1, time.Minute) }()
	for waiting := 0; waiting == 0; time.Sleep(time.Millisecond) {
		s.mu.Lock()
		waiting = len(s.waiting)
		s.mu.Unlock()
	}
	// A client over its share does not hold up one that is not.
	if !s.Wait(ctx, client("b"), 1, 0) {
		t.Fatal("the other client had to wait")
	}
	s.Give(client("a"), 1)
	if !<-got {
		t.Fatal("no share after one came free")
	}
	go func() { got <- s.Wait(ctx, client("a"), 1, time.Minute) }()
	cancel()
	if <-got {
		t.Fatal("a share after the request ended")
	}
	if len(s.waiting) != 0 {
		t.Fatal("still waiting")
	}
}

func TestSharesConcurrently(t *testing.T) {
	s := New(8)
	var wg sync.WaitGroup
	for i := range 40 {
		c := client(string(rune('a' + i%5)))
		wg.Go(func() {
			for range 200 {
				if s.Wait(context.Background(), c, 1, time.Duration(i)*10*time.Microsecond) {
					time.Sleep(time.Microsecond)
					s.Give(c, 1)
				}
			}
		})
	}
	wg.Wait()
	if now, peak := s.Used(); now != 0 || peak > 8 || len(s.held) != 0 || len(s.waiting) != 0 {
		t.Fatalf("now %d peak %d held %v waiting %d", now, peak, s.held, len(s.waiting))
	}
}

func TestClientOf(t *testing.T) {
	proxies := []netip.Prefix{netip.MustParsePrefix("127.0.0.0/8")}
	of := func(ip, key string) Client {
		return ClientOf(&http.Request{RemoteAddr: "127.0.0.1:1", Header: http.Header{"X-Forwarded-For": {ip}}}, proxies, key)
	}
	a := of("2001:db8::1", "k")
	if a != of("2001:db8::ffff:1", "k") || a == of("2001:db8:0:1::1", "k") || a == of("2001:db8::1", "other") {
		t.Error("an IPv6 client is a /64 and a key")
	}
	if of("192.0.2.1", "k") == of("192.0.2.2", "k") || of("192.0.2.1", "k") != of("::ffff:192.0.2.1", "k") {
		t.Error("an IPv4 client is an address and a key")
	}
}

// Many keys at one address, or many networks of one IPv6 customer, leave a
// quarter for others.
func TestOriginsHoldThreeQuarters(t *testing.T) {
	for name, of := range map[string]func(i int) Client{
		"keys": func(i int) Client { return Client{client("a").network, string(rune('a' + i))} },
		"networks": func(i int) Client {
			ip := netip.AddrFrom16([16]byte{0x20, 1, 0xd, 0xb8, 0, 1, byte(i)})
			return Client{netip.PrefixFrom(ip, 64), "k"}
		},
	} {
		t.Run(name, func(t *testing.T) {
			s, n := New(128), 0
			for i := range 26 {
				n += fill(s, of(i))
			}
			if n != 96 {
				t.Errorf("one origin holds %d, want 96", n)
			}
			if n := fill(s, client("b")); n != 16 {
				t.Errorf("another one gets %d, want 16", n)
			}
		})
	}
}

// One client, and one origin, can fill only a part of the waiting places.
func TestWaitingIsLimited(t *testing.T) {
	s := New(1)
	s.Take(client("z"), 1)
	ctx, cancel := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	defer wg.Wait()
	defer cancel()
	waiting := func() int { s.mu.Lock(); defer s.mu.Unlock(); return len(s.waiting) }
	wait := func(c Client, n, want int) {
		t.Helper()
		for range n {
			wg.Go(func() { s.Wait(ctx, c, 1, time.Minute) })
		}
		for end := time.Now().Add(5 * time.Second); waiting() < want && time.Now().Before(end); {
			time.Sleep(time.Millisecond)
		}
		time.Sleep(20 * time.Millisecond)
		if got := waiting(); got != want {
			t.Fatalf("%d waiting, want %d", got, want)
		}
	}
	wait(client("a"), 200, 128)
	for i := range 5 {
		wait(Client{client("a").network, string(rune('a' + i))}, 200, min(128*(i+2), 512))
	}
	wait(client("b"), 10, 522)
}

// Requests that take turns wait for one another's room, whatever each needs, and
// the origins that wait get equal amounts.
func TestTurns(t *testing.T) {
	s := NewTurns(100)
	if !s.Take(client("c"), 100) || s.Take(client("b"), 1) {
		t.Fatal("one client may take everything that is left, and no more")
	}
	order := make(chan string, 20)
	ctx, giveUp := context.WithCancel(context.Background())
	var wg sync.WaitGroup
	defer wg.Wait()
	wait := func(ctx context.Context, name string, n int64) {
		s.mu.Lock()
		before := len(s.waiting)
		s.mu.Unlock()
		wg.Go(func() {
			if s.Wait(ctx, client(name), n, time.Minute) {
				order <- name
			} else {
				order <- "-"
			}
		})
		for after := before; after == before; time.Sleep(time.Millisecond) {
			s.mu.Lock()
			after = len(s.waiting)
			s.mu.Unlock()
		}
	}
	next := func(want string) {
		t.Helper()
		if got := <-order; got != want {
			t.Fatalf("%s is next, want %s", got, want)
		}
	}
	wait(context.Background(), "a", 80)
	wait(context.Background(), "a", 80)
	wait(context.Background(), "b", 40)
	wait(context.Background(), "b", 40)
	wait(context.Background(), "b", 40)
	s.Give(client("c"), 70) // the first needs more than that, and nobody passes it
	select {
	case name := <-order:
		t.Fatalf("%s did not wait for its turn", name)
	case <-time.After(20 * time.Millisecond):
	}
	s.Give(client("c"), 30)
	next("a")
	s.Give(client("a"), 80)
	next("b")
	next("b")
	s.Give(client("b"), 80) // 80 were given to each
	next("a")
	s.Give(client("a"), 80)
	next("b")
	wait(ctx, "a", 80)
	wait(context.Background(), "b", 50)
	giveUp()
	if one, two := <-order, <-order; one+two != "-b" && one+two != "b-" {
		t.Fatalf("%s and %s, want the first to give up and the next one to fit", one, two)
	}
	s.Give(client("b"), 90)

	// One that holds something does not hold up one that does not.
	if !s.Take(client("a"), 90) || s.Take(client("a"), 8) {
		t.Fatal("a small part is for others")
	}
	wait(context.Background(), "a", 8)
	if !s.Wait(context.Background(), client("b"), 10, time.Minute) {
		t.Fatal("no room for the other one")
	}
	s.Give(client("a"), 90)
	next("a")
	s.Give(client("a"), 8)
	s.Give(client("b"), 10)
	if len(s.waiting) != 0 || len(s.due) != 0 || s.used != 0 {
		t.Fatalf("%d waiting, due %v, %d used", len(s.waiting), s.due, s.used)
	}
}

// Small requests of one origin must not keep a large one of the same origin
// waiting for good, whatever keys they use. Other origins may still go first.
func TestTurnsWithinOneOrigin(t *testing.T) {
	s := NewTurns(100)
	at := func(ip, key string) Client {
		return Client{network: netip.PrefixFrom(netip.MustParseAddr(ip), 32), key: key}
	}
	wait := func(c Client, n int64) chan bool {
		s.mu.Lock()
		before := len(s.waiting)
		s.mu.Unlock()
		done := make(chan bool, 1)
		go func() { done <- s.Wait(context.Background(), c, n, time.Minute) }()
		for {
			s.mu.Lock()
			now := len(s.waiting)
			s.mu.Unlock()
			if now > before || len(done) > 0 {
				return done
			}
			time.Sleep(time.Millisecond)
		}
	}
	small := at("192.0.2.1", "small")
	for range 3 {
		if !s.Take(small, 30) {
			t.Fatal("no room at the start")
		}
	}
	large := wait(at("192.0.2.1", "large"), 80)
	later := wait(at("192.0.2.1", "other"), 30)
	s.Give(small, 30)
	if len(large) > 0 || len(later) > 0 {
		t.Fatal("a later request of the same origin passed the large one")
	}
	if other := wait(at("192.0.2.2", "small"), 5); !<-other {
		t.Fatal("another origin was held up")
	}
	s.Give(at("192.0.2.2", "small"), 5)
	s.Give(small, 30)
	s.Give(small, 30)
	if !<-large {
		t.Fatal("the large request was refused")
	}
	s.Give(at("192.0.2.1", "large"), 80)
	if !<-later {
		t.Fatal("the later request was refused")
	}
}
