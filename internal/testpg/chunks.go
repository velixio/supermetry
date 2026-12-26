package testpg

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// ManyCounts is a writer that holds many counts and stores them in several writes.
type ManyCounts struct {
	Add   func(i int) // counts one under key i
	Flush func(context.Context) error
	Start func()
	Stop  func()
	Count string // the query for the sum of what is stored
}

// ChunksOfCounts checks a writer that has more counts than one of its writes takes, when the
// second one goes wrong: the counts of the first are stored, and in the end all of them once.
func ChunksOfCounts(t *testing.T, keys int, begin func(t *testing.T, direct, linked *pgxpool.Pool) ManyCounts) {
	prepare := func(t *testing.T) (c ManyCounts, link *Link, stored func() int) {
		t.Helper()
		t.Parallel()
		pool, _ := New(t)
		linked, link := Linked(t, pool)
		c = begin(t, pool, linked)
		for i := range keys {
			c.Add(i)
		}
		link.Skip(1)
		return c, link, func() (n int) {
			t.Helper()
			if err := pool.QueryRow(context.Background(), c.Count).Scan(&n); err != nil {
				t.Fatal(err)
			}
			return n
		}
	}
	t.Run("the database goes away before the second write", func(t *testing.T) {
		c, link, stored := prepare(t)
		link.CutOff(Begin)
		for range 2 {
			if err := c.Flush(t.Context()); err == nil {
				t.Fatal("no error")
			}
			if n := stored(); n <= 0 || n >= keys {
				t.Fatalf("%d of %d are stored, want a part", n, keys)
			}
			c.Add(0)
			c.Add(keys - 1)
		}
		link.Set(false)
		for range 2 {
			if err := c.Flush(t.Context()); err != nil {
				t.Fatal(err)
			}
			if n := stored(); n != keys+4 {
				t.Fatalf("%d are stored, want %d", n, keys+4)
			}
		}
	})
	for name, stop := range map[string]bool{"the second write falls silent": false, "it falls silent and the writer stops": true} {
		t.Run(name, func(t *testing.T) {
			c, link, stored := prepare(t)
			silent := make(chan struct{})
			link.WhenSilent(func() { close(silent) })
			link.SilenceAt(Commit)
			c.Start()
			stopped := false
			defer func() {
				if !stopped {
					c.Stop()
				}
			}()
			select {
			case <-silent:
			case <-time.After(30 * time.Second):
				t.Fatal("no second write")
			}
			if n := stored(); n <= 0 || n >= keys {
				t.Fatalf("%d of %d are stored, want a part", n, keys)
			}
			c.Add(0)
			c.Add(keys - 1)
			began := time.Now()
			if stop {
				c.Stop()
				stopped = true
			}
			for n := stored(); n != keys+2; n = stored() {
				if n > keys+2 || stop || time.Since(began) > 60*time.Second {
					t.Fatalf("%d of %d are stored after %s", n, keys+2, time.Since(began).Round(time.Second))
				}
				time.Sleep(50 * time.Millisecond)
			}
		})
	}
}
