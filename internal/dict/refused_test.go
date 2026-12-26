package dict_test

import (
	"context"
	"fmt"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"supermetry/internal/dict"
	"supermetry/internal/testpg"
)

// statements counts what a pool asks the database.
type statements struct{ atomic.Int64 }

func (s *statements) TraceQueryStart(ctx context.Context, _ *pgx.Conn, _ pgx.TraceQueryStartData) context.Context {
	s.Add(1)
	return ctx
}

func (s *statements) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func countedPool(t *testing.T, pool *pgxpool.Pool) (*pgxpool.Pool, *statements) {
	t.Helper()
	asked := &statements{}
	config := pool.Config()
	config.ConnConfig.Tracer = asked
	counted, err := pgxpool.NewWithConfig(context.Background(), config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(counted.Close)
	return counted, asked
}

func insertNames(t *testing.T, pool *pgxpool.Pool, site int32, prefix string, n int) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), `INSERT INTO dict(kind, value, first_site_id) SELECT $1, $2 || i, $3 FROM generate_series(1, $4) i`,
		dict.Path, prefix, site, n); err != nil {
		t.Fatal(err)
	}
}

// resolve returns what a name of the site is stored as.
func resolve(t *testing.T, d *dict.Dict, site int32, name string) string {
	t.Helper()
	ids, err := d.IDsForSite(context.Background(), site, dict.Path, []string{name})
	if err != nil {
		t.Fatal(err)
	}
	value, ok := d.Value(dict.Path, ids[0])
	if !ok {
		t.Fatalf("%s has the unknown ID %d", name, ids[0])
	}
	return value
}

func load(t *testing.T, d *dict.Dict) {
	t.Helper()
	if err := d.Load(context.Background()); err != nil {
		t.Fatal(err)
	}
}

// A name that was not admitted does not ask the database again until the next Load.
func TestRefusedNameAsksOnce(t *testing.T) {
	const limit = 4002 // half of it is more than the share of a site
	for _, tt := range []struct {
		name  string
		names int
	}{
		{"kind full", limit - 1},
		{"site at its share", limit / 2},
	} {
		t.Run(tt.name, func(t *testing.T) {
			pool, _ := testpg.New(t)
			insertNames(t, pool, 7, "/kept/", tt.names)
			counted, asked := countedPool(t, pool)
			d := dict.New(counted, dict.WithMaxEntriesPerKind(limit))
			load(t, d)
			for _, name := range []string{"/new", "/other", "/new"} {
				if got := resolve(t, d, 7, name); got != dict.OtherValue {
					t.Fatalf("%s is stored as %q", name, got)
				}
			}
			before := asked.Load()
			for range 50 {
				for _, name := range []string{"/new", "/other", "/kept/3"} {
					want := dict.OtherValue
					if name == "/kept/3" {
						want = name
					}
					if got := resolve(t, d, 7, name); got != want {
						t.Fatalf("%s is stored as %q, want %q", name, got, want)
					}
				}
			}
			if n := asked.Load() - before; n != 0 {
				t.Errorf("%d statements for known and refused names, want none", n)
			}
			// Each different name costs one statement at most: no lock and no count.
			before = asked.Load()
			for i := range 20 {
				resolve(t, d, 7, fmt.Sprint("/different/", i))
			}
			if n := asked.Load() - before; n > 20 {
				t.Errorf("%d statements for 20 different names, want at most 20", n)
			}
		})
	}
}

// What one site may not add, another can.
func TestRefusedNameIsRefusedForItsSiteOnly(t *testing.T) {
	const limit = 4002
	pool, _ := testpg.New(t)
	insertNames(t, pool, 7, "/kept/", limit/2)
	d := dict.New(pool, dict.WithMaxEntriesPerKind(limit))
	load(t, d)
	if got := resolve(t, d, 7, "/new"); got != dict.OtherValue {
		t.Fatalf("site 7 stored %q", got)
	}
	if got := resolve(t, d, 8, "/new"); got != "/new" {
		t.Fatalf("site 8 stored %q", got)
	}
	if got := resolve(t, d, 7, "/new"); got != "/new" {
		t.Fatalf("site 7 stored a known name as %q", got)
	}
}

// Another server, or a name that waits for its deletion: the database knows it.
func TestRefusingServerFindsNamesOfTheDatabase(t *testing.T) {
	const limit = 4002
	pool, _ := testpg.New(t)
	insertNames(t, pool, 7, "/kept/", limit/2)
	if _, err := pool.Exec(context.Background(), `UPDATE dict SET gc_marked_at=now() WHERE value='/kept/9'`); err != nil {
		t.Fatal(err)
	}
	d := dict.New(pool, dict.WithMaxEntriesPerKind(limit))
	load(t, d)
	if got := resolve(t, d, 7, "/new"); got != dict.OtherValue {
		t.Fatalf("stored %q", got)
	}
	insertNames(t, pool, 8, "/elsewhere/", 1)
	for _, name := range []string{"/elsewhere/1", "/kept/9"} {
		if got := resolve(t, d, 7, name); got != name {
			t.Errorf("%s is stored as %q", name, got)
		}
	}
	var marked bool
	if err := pool.QueryRow(context.Background(), `SELECT gc_marked_at IS NOT NULL FROM dict WHERE value='/kept/9'`).Scan(&marked); err != nil || marked {
		t.Errorf("a used name still waits for its deletion: %v, %v", marked, err)
	}
}

// After room is made, a refused name is admitted from the next Load on, also when the
// room was made by a cleanup of this server.
func TestRefusedNameIsAdmittedAgain(t *testing.T) {
	const limit = 4002
	for _, names := range []int{limit - 1, limit / 2} {
		for _, own := range []bool{false, true} {
			t.Run(fmt.Sprintf("%d names, own cleanup %v", names, own), func(t *testing.T) {
				ctx := context.Background()
				pool, _ := testpg.New(t)
				insertNames(t, pool, 7, "/kept/", names)
				d := dict.New(pool, dict.WithMaxEntriesPerKind(limit))
				load(t, d)
				for _, name := range []string{"/new", "/more"} {
					if got := resolve(t, d, 7, name); got != dict.OtherValue {
						t.Fatalf("stored %q", got)
					}
				}
				if own {
					if _, err := pool.Exec(ctx, `UPDATE dict SET created_at=now()-interval '9 days', gc_marked_at=now()-interval '2 days' WHERE kind=0 AND value<>'Other'`); err != nil {
						t.Fatal(err)
					}
					if _, err := d.GarbageCollect(ctx, limit); err != nil {
						t.Fatal(err)
					}
				} else {
					if _, err := pool.Exec(ctx, `DELETE FROM dict WHERE kind=0 AND value<>'Other'`); err != nil {
						t.Fatal(err)
					}
					load(t, d)
				}
				for _, name := range []string{"/new", "/more", "/third"} {
					if got := resolve(t, d, 7, name); got != name {
						t.Errorf("%s is stored as %q after there is room", name, got)
					}
				}
			})
		}
	}
}

// However many and however long the names are, the memory for them is bounded.
func TestRefusedNamesKeepLittleMemory(t *testing.T) {
	const limit = 4002
	pool, _ := testpg.New(t)
	insertNames(t, pool, 7, "/kept/", limit/2)
	d := dict.New(pool, dict.WithMaxEntriesPerKind(limit))
	load(t, d)
	resolve(t, d, 7, "/new")
	used := func() uint64 {
		var m runtime.MemStats
		runtime.GC()
		runtime.GC()
		runtime.ReadMemStats(&m)
		return m.HeapAlloc
	}
	before := used()
	long := strings.Repeat("x", 1900)
	for batch := range 60 {
		names := make([]string, 500)
		for i := range names {
			names[i] = fmt.Sprintf("/%d/%d/%s", batch, i, long)
		}
		if _, err := d.IDsForSite(context.Background(), 7, dict.Path, names); err != nil {
			t.Fatal(err)
		}
	}
	after := used()
	runtime.KeepAlive(d)
	t.Logf("%d KB before, %d KB after 30,000 names", before>>10, after>>10)
	if after > before+2<<20 {
		t.Errorf("%d KB kept for refused names", (after-before)>>10)
	}
}

func TestRefusedNamesWhileOthersLoad(t *testing.T) {
	const limit = 4002
	pool, _ := testpg.New(t)
	insertNames(t, pool, 7, "/kept/", limit/2)
	d := dict.New(pool, dict.WithMaxEntriesPerKind(limit))
	load(t, d)
	var wg sync.WaitGroup
	for worker := range 8 {
		wg.Go(func() {
			for i := range 100 {
				site := int32(7 + worker%2)
				name := fmt.Sprint("/new/", worker, "/", i%10)
				ids, err := d.IDsForSite(context.Background(), site, dict.Path, []string{name})
				if err != nil {
					t.Error(err)
					return
				}
				want := dict.OtherValue
				if site == 8 {
					want = name
				}
				if got, _ := d.Value(dict.Path, ids[0]); got != want {
					t.Errorf("%s of site %d is stored as %q", name, site, got)
				}
			}
		})
	}
	wg.Go(func() {
		for range 20 {
			if err := d.Load(context.Background()); err != nil {
				t.Error(err)
			}
		}
	})
	wg.Wait()
}
