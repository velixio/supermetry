package crypto

import (
	"context"
	"errors"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// useGate replaces the process gate for one test. Tests that use it must not
// run in parallel.
func useGate(t *testing.T, g *passwordGate) {
	t.Helper()
	previous := activeGate.Swap(g)
	t.Cleanup(func() { activeGate.Store(previous) })
}

func TestPasswordWorkNeverExceedsTheCap(t *testing.T) {
	stored, err := HashPassword(t.Context(), "correct horse")
	if err != nil {
		t.Fatal(err)
	}
	const calls = 12
	for _, slots := range []int{maxConcurrentPasswordHashes, 3} {
		var active, peak, total atomic.Int32
		started, proceed := make(chan struct{}, calls), make(chan struct{})
		useGate(t, newPasswordGate(slots, func(_, _ []byte) []byte {
			now := active.Add(1)
			for old := peak.Load(); now > old && !peak.CompareAndSwap(old, now); old = peak.Load() {
			}
			total.Add(1)
			started <- struct{}{}
			<-proceed
			active.Add(-1)
			return make([]byte, argonHashBytes)
		}))

		var wg sync.WaitGroup
		errs := make(chan error, calls)
		for i := range calls {
			wg.Go(func() {
				var err error
				if i%2 == 0 {
					_, err = HashPassword(context.Background(), "password")
				} else {
					_, err = VerifyPassword(context.Background(), stored, "password")
				}
				errs <- err
			})
		}
		// The first wave fills every slot at once; each release admits one more.
		for range slots {
			<-started
		}
		for range calls {
			proceed <- struct{}{}
		}
		wg.Wait()
		close(errs)
		for err := range errs {
			if err != nil {
				t.Fatal(err)
			}
		}
		if peak.Load() != int32(slots) || total.Load() != calls {
			t.Fatalf("peak=%d total=%d, want %d and %d", peak.Load(), total.Load(), slots, calls)
		}
	}
}

func TestPasswordWaiters(t *testing.T) {
	g := newPasswordGate(1, func(_, _ []byte) []byte { return []byte("key") })
	g.wait = time.Hour
	g.slots <- struct{}{} // Another computation holds the only slot.

	ctx, cancel := context.WithCancel(context.Background())
	const waiters = 5
	errs := make(chan error, waiters)
	for range waiters {
		go func() {
			_, err := g.key(ctx, "password", nil)
			errs <- err
		}()
	}
	cancel()
	for range waiters {
		if err := <-errs; !errors.Is(err, ErrPasswordBusy) || !errors.Is(err, context.Canceled) {
			t.Fatalf("canceled waiter error = %v, want ErrPasswordBusy and context.Canceled", err)
		}
	}
	g.wait = time.Millisecond
	if _, err := g.key(context.Background(), "password", nil); !errors.Is(err, ErrPasswordBusy) {
		t.Fatalf("expired wait error = %v, want ErrPasswordBusy", err)
	}

	<-g.slots
	if _, err := g.key(ctx, "password", nil); !errors.Is(err, ErrPasswordBusy) {
		t.Fatalf("already canceled error = %v, want ErrPasswordBusy", err)
	}
	g.wait = time.Hour
	// Neither the canceled nor the expired waiters kept a slot.
	if _, err := g.key(context.Background(), "password", nil); err != nil {
		t.Fatalf("free slot error = %v", err)
	}
	if len(g.slots) != 0 {
		t.Fatalf("slots in use = %d, want 0", len(g.slots))
	}
}

func TestUnusablePasswordHashIsCheckedLikeARealOne(t *testing.T) {
	var derived int
	useGate(t, newPasswordGate(1, func(password, salt []byte) []byte {
		derived++
		return argon2Key(password, salt)
	}))
	hash := UnusablePasswordHash()
	if derived != 0 {
		t.Fatal("creating an unusable hash ran Argon2")
	}
	if ok, err := VerifyPassword(t.Context(), hash, "password"); ok || err != nil || derived != 1 {
		t.Fatalf("VerifyPassword() = %t, %v after %d derivations; want false, nil, 1", ok, err, derived)
	}
	if hash == UnusablePasswordHash() {
		t.Fatal("two unusable hashes are equal")
	}
}

func TestSaturatePasswordHashing(t *testing.T) {
	restore := SaturatePasswordHashing()
	if _, err := HashPassword(t.Context(), "password"); !errors.Is(err, ErrPasswordBusy) {
		t.Fatalf("HashPassword error = %v, want ErrPasswordBusy", err)
	}
	restore()
	if _, err := HashPassword(t.Context(), "password"); err != nil {
		t.Fatal(err)
	}
}
