package testpg

import (
	"context"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// OutageOptions are for one case of Outages.
type OutageOptions struct {
	Size      int           // of the queue in rows; 0 for the default
	StopLimit time.Duration // how long Stop may take
	Lost      func()        // to be called for each row that is given up
}

// OutageWriter is a running writer of received data.
type OutageWriter struct {
	Add  func(i int, refused bool) bool // sends row i, or one that the database refuses
	Stop func()                         // asks for the end and waits for it
}

// Outages checks what a writer does with accepted rows when the database is away, refuses
// one, does not answer a commit, or falls silent. prepare returns a database for one case;
// start runs a writer. sql returns how many rows are stored, and how many different ones.
func Outages(t *testing.T, sql string, prepare func(*testing.T) *pgxpool.Pool, start func(*testing.T, *pgxpool.Pool, OutageOptions) OutageWriter) {
	type state struct {
		OutageWriter
		link  *Link
		pool  *pgxpool.Pool
		await func(t *testing.T, stored, lost int)
	}
	beginWith := func(t *testing.T, size int, stopLimit time.Duration) *state {
		t.Helper()
		direct := prepare(t)
		pool, link := Linked(t, direct)
		var mu sync.Mutex
		lost := 0
		w := start(t, pool, OutageOptions{Size: size, StopLimit: stopLimit, Lost: func() { mu.Lock(); lost++; mu.Unlock() }})
		var once sync.Once
		stop := w.Stop
		w.Stop = func() { once.Do(stop) }
		t.Cleanup(w.Stop)
		return &state{w, link, pool, func(t *testing.T, stored, given int) {
			t.Helper()
			var got string
			want := fmt.Sprintf("%d stored, %d different, %d lost", stored, stored, given)
			for end := time.Now().Add(40 * time.Second); time.Now().Before(end); time.Sleep(20 * time.Millisecond) {
				var rows, different int
				if err := direct.QueryRow(context.Background(), sql).Scan(&rows, &different); err != nil {
					t.Fatal(err)
				}
				mu.Lock()
				got = fmt.Sprintf("%d stored, %d different, %d lost", rows, different, lost)
				mu.Unlock()
				if got == want {
					return
				}
			}
			t.Errorf("%s; want %s", got, want)
		}}
	}
	begin := func(t *testing.T, size int) *state { t.Helper(); return beginWith(t, size, 4*time.Second) }
	add := func(t *testing.T, s *state, from, to int) {
		t.Helper()
		for i := from; i < to; i++ {
			if !s.Add(i, false) {
				t.Fatalf("row %d is not accepted", i)
			}
		}
	}

	t.Run("the database is away", func(t *testing.T) {
		s := begin(t, 0)
		add(t, s, 0, 1)
		s.await(t, 1, 0)
		s.link.Set(true)
		add(t, s, 1, 50)
		time.Sleep(2 * time.Second)
		s.link.Set(false)
		s.await(t, 50, 0)
	})
	t.Run("away from the start", func(t *testing.T) {
		s := begin(t, 0)
		s.link.Set(true)
		add(t, s, 0, 5)
		time.Sleep(2 * time.Second)
		s.link.Set(false)
		s.await(t, 5, 0)
	})
	t.Run("kept rows count against the queue", func(t *testing.T) {
		s := begin(t, 10)
		s.link.Set(true)
		accepted := 0
		for i := range 30 {
			if s.Add(i, false) {
				accepted++
			}
			time.Sleep(5 * time.Millisecond) // the writer takes some of them
		}
		if accepted != 10 {
			t.Errorf("accepted %d, want 10", accepted)
		}
		s.link.Set(false)
		s.await(t, 10, 0)
		for end := time.Now().Add(5 * time.Second); !s.Add(30, false); time.Sleep(10 * time.Millisecond) {
			if time.Now().After(end) {
				t.Fatal("the places are not given back")
			}
		}
		s.await(t, 11, 0)
	})
	t.Run("the answer to a commit is lost", func(t *testing.T) {
		s := begin(t, 0)
		s.link.Cut(Commit)
		add(t, s, 0, 20)
		s.await(t, 20, 0)
		add(t, s, 20, 21)
		s.await(t, 21, 0) // nothing was stored again meanwhile
		if n := s.link.Cuts(); n != 1 {
			t.Errorf("%d commits lost their answer", n)
		}
	})
	// The old transaction keeps its rows and locks until the database gives it up.
	t.Run("a connection falls silent at the commit", func(t *testing.T) {
		s := begin(t, 0)
		s.link.SilenceAt(Commit)
		add(t, s, 0, 20)
		s.await(t, 20, 0)
	})
	// The rows of a writer without a COPY are stored at once.
	t.Run("a connection falls silent during a COPY", func(t *testing.T) {
		s := begin(t, 0)
		s.link.SilenceDuringCopy()
		add(t, s, 0, 20)
		s.await(t, 20, 0)
	})
	t.Run("a connection falls silent and the writer stops", func(t *testing.T) {
		s := beginWith(t, 0, 15*time.Second)
		s.link.SilenceAt(Commit)
		add(t, s, 0, 20)
		time.Sleep(100 * time.Millisecond)
		s.Stop()
		s.await(t, 20, 0)
	})
	t.Run("all connections are silent and the writer stops", func(t *testing.T) {
		s := beginWith(t, 0, 15*time.Second)
		add(t, s, 0, 1)
		s.await(t, 1, 0)
		var idle []*pgxpool.Conn // some more, which are found dead one after another
		for range 3 {
			c, err := s.pool.Acquire(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			idle = append(idle, c)
		}
		for _, c := range idle {
			c.Release()
		}
		s.link.Silence()
		time.Sleep(1200 * time.Millisecond) // the pool asks connections that were idle for a second
		add(t, s, 1, 20)
		s.Stop()
		s.await(t, 20, 0)
	})
	t.Run("a row is refused", func(t *testing.T) {
		s := begin(t, 0)
		s.link.Set(true) // so that they are in one batch
		add(t, s, 0, 1)
		time.Sleep(50 * time.Millisecond)
		add(t, s, 1, 10)
		if !s.Add(10, true) {
			t.Fatal("not accepted")
		}
		add(t, s, 11, 20)
		s.link.Set(false)
		s.await(t, 19, 1)
	})
	for name, back := range map[string]bool{"stop, and it comes back": true, "stop, and it stays away": false} {
		t.Run(name, func(t *testing.T) {
			s := begin(t, 0)
			s.link.Set(true)
			add(t, s, 0, 5)
			if back {
				time.AfterFunc(2*time.Second, func() { s.link.Set(false) })
			}
			began := time.Now()
			s.Stop()
			if back {
				s.await(t, 5, 0)
			} else {
				s.await(t, 0, 5)
			}
			if took := time.Since(began); took > 6*time.Second {
				t.Errorf("stopped after %s", took)
			}
		})
	}
}

// Counter is a writer that adds counts to rows it has stored before.
type Counter struct {
	Add   func() // counts one
	Start func()
	Stop  func()
	Count string // the query for the sum of what is stored
}

// Running returns the functions of a Counter that has a Run method. stop cancels its context
// with a cause and waits for the end.
func Running(t *testing.T, run func(context.Context) error) (start func(), stop func(cause error)) {
	ctx, cancel := context.WithCancelCause(context.Background())
	done := make(chan error, 1)
	return func() { go func() { done <- run(ctx) }() }, func(cause error) {
		cancel(cause)
		if err := <-done; err != nil {
			t.Error(err)
		}
	}
}

// SilentCommit takes the connection of a Counter away between its statement and the commit.
// The database keeps the rows locked until it ends that transaction, and the next try waits
// for them. In the end everything is counted once.
func SilentCommit(t *testing.T, begin func(t *testing.T, direct, linked *pgxpool.Pool) Counter) {
	for name, stop := range map[string]bool{"in normal running": false, "at a stop": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pool, _ := New(t)
			linked, link := Linked(t, pool)
			c := begin(t, pool, linked)
			silent := make(chan struct{})
			link.WhenSilent(func() { close(silent) })
			link.SilenceAt(Commit)
			c.Add()
			c.Start()
			stopped := false
			defer func() {
				if !stopped {
					c.Stop()
				}
			}()
			select {
			case <-silent:
			case <-time.After(10 * time.Second):
				t.Fatal("no commit")
			}
			c.Add()
			began := time.Now()
			if stop {
				c.Stop()
				stopped = true
			}
			for {
				var n int64
				if err := pool.QueryRow(context.Background(), c.Count).Scan(&n); err != nil {
					t.Fatal(err)
				}
				if n == 2 {
					return
				}
				if n > 2 || stop || time.Since(began) > 45*time.Second {
					t.Fatalf("%d of 2 are counted after %s", n, time.Since(began).Round(time.Second))
				}
				time.Sleep(50 * time.Millisecond)
			}
		})
	}
}
