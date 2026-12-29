package refusedhosts

import (
	"context"
	"fmt"
	"runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unsafe"
)

var start = time.Date(2026, 12, 24, 12, 0, 0, 0, time.UTC)

func names(r *Recorder, siteID int32, now time.Time) []string {
	result := []string{}
	for _, host := range r.List(siteID, now) {
		result = append(result, host.Name)
	}
	return result
}

func TestKeepsTheMostFrequentNames(t *testing.T) {
	r := New()
	for i := range 8 {
		for range i + 1 {
			r.Record(1, fmt.Sprintf("host%d.example", i), start)
		}
	}
	if got, want := names(r, 1, start), []string{"host7.example", "host6.example", "host5.example", "host4.example", "host3.example"}; !slices.Equal(got, want) {
		t.Fatalf("names = %v, want %v", got, want)
	}
	if got := names(r, 2, start); len(got) != 0 {
		t.Fatalf("another project has %v", got)
	}
}

func TestCounterRowsUseSeparateBits(t *testing.T) {
	for active := range rows {
		var p project
		p.add(1 << (active * columnBits))
		for row := range rows {
			column := 0
			if row == active {
				column = 1
			}
			if got := p.counters[row][column]; got != 1 {
				t.Fatalf("input row %d: counter[%d][%d] = %d, want 1", active, row, column, got)
			}
		}
	}
}

func TestAFloodOfRandomNamesDoesNotHideAFrequentOne(t *testing.T) {
	const flood = 200_000
	t.Run("the frequent name comes first", func(t *testing.T) {
		r := New()
		for range 2_000 {
			r.Record(1, "www.mysite.example", start)
		}
		for i := range flood {
			r.Record(1, fmt.Sprintf("random-%d.example", i), start)
		}
		if got := names(r, 1, start); !slices.Contains(got, "www.mysite.example") || len(got) != MaxNames {
			t.Fatalf("names = %v", got)
		}
	})
	t.Run("one event in a hundred is from it", func(t *testing.T) {
		r := New()
		for i := range flood {
			r.Record(1, fmt.Sprintf("random-%d.example", i), start)
			if i%100 == 0 {
				r.Record(1, "www.mysite.example", start)
			}
		}
		if got := names(r, 1, start); got[0] != "www.mysite.example" {
			t.Fatalf("names = %v", got)
		}
	})
	t.Run("the counters do not overflow", func(t *testing.T) {
		r := New()
		for range 200_000 {
			r.Record(1, "www.mysite.example", start)
		}
		r.Record(1, "other.example", start)
		if got := names(r, 1, start); !slices.Equal(got, []string{"www.mysite.example", "other.example"}) {
			t.Fatalf("names = %v", got)
		}
	})
}

func TestMemoryIsBounded(t *testing.T) {
	r := New()
	long := strings.Repeat("a", 60) + "." + strings.Repeat("b", 60) + "." + strings.Repeat("c", 60) + "."
	var before, after runtime.MemStats
	runtime.GC()
	runtime.ReadMemStats(&before)
	for site := range int32(3 * maxProjects) {
		for i := range 20 {
			r.Record(site+1, fmt.Sprintf("%s%d.example", long, i), start)
		}
	}
	runtime.GC()
	runtime.ReadMemStats(&after)
	if len(r.projects) != maxProjects {
		t.Fatalf("projects = %d, want %d", len(r.projects), maxProjects)
	}
	if used := int64(after.HeapAlloc) - int64(before.HeapAlloc); used > 12<<20 {
		t.Fatalf("memory = %d bytes", used)
	}
	runtime.KeepAlive(r)
}

func TestTheRequestIsNotKept(t *testing.T) {
	r := New()
	body := strings.Repeat("x", 1<<20) + "www.mysite.example"
	r.Record(1, body[1<<20:], start)
	if name := r.projects[1].entries[0].name; unsafe.StringData(name) == unsafe.StringData(body[1<<20:]) {
		t.Fatalf("%q still points into the request", name)
	}
	allocated := testing.AllocsPerRun(100, func() { r.Record(1, body[1<<20:], start) })
	if allocated != 0 {
		t.Fatalf("a known name costs %v allocations", allocated)
	}
}

func TestNamesAreGoneAfterADay(t *testing.T) {
	r := New()
	r.Record(1, "old.example", start)
	r.Record(1, "new.example", start.Add(time.Hour))
	later := start.Add(Lifetime)
	if got := names(r, 1, later); !slices.Equal(got, []string{"new.example"}) {
		t.Fatalf("names = %v", got)
	}
	r.Sweep(later)
	if got := len(r.projects); got != 1 {
		t.Fatalf("projects = %d, want 1", got)
	}
	for _, e := range r.projects[1].entries {
		if e.name == "old.example" {
			t.Fatal("the old name is still in memory")
		}
	}
	r.Sweep(later.Add(time.Hour))
	if got := len(r.projects); got != 0 {
		t.Fatalf("projects = %d, want none", got)
	}
}

func TestValid(t *testing.T) {
	for _, host := range []string{"example.com", "www.my-site.example", "xn--bcher-kva.example", "1.example.com", "a.b.c.d.example", "x." + strings.Repeat("a", 63) + ".example"} {
		if !Valid(host) {
			t.Errorf("%q is refused", host)
		}
	}
	for _, host := range []string{
		"", "localhost", "intranet", "app.localhost", "printer.local", "db.internal", "127.0.0.1", "10.1", "0x7f.1", "1.0x7f", "192.168.1.300", "::1", "[::1]", "fe80::1",
		"Example.com", ".example.com", "example.com.", "a..example.com", "-a.example.com", "a-.example.com", "example.com-", "a_b.example.com", "example.com:80",
		"example.com/path", "user@example.com", "bücher.example", "exa mple.com", "<b>.example.com", "javascript:alert.com", "x\x00.example.com",
		strings.Repeat("a", 64) + ".example", strings.Repeat("a.", 126) + "example",
	} {
		if Valid(host) {
			t.Errorf("%q is accepted", host)
		}
	}
}

func TestUseFromManyRequests(t *testing.T) {
	r := New()
	var group sync.WaitGroup
	for worker := range 8 {
		group.Add(1)
		go func() {
			defer group.Done()
			for i := range 5_000 {
				r.Record(int32(i%20+1), fmt.Sprintf("w%d-%d.example", worker, i%50), start.Add(time.Duration(i)*time.Minute))
				if i%100 == 0 {
					if got := r.List(int32(i%20+1), start); len(got) > MaxNames {
						t.Errorf("%d names", len(got))
					}
					r.Sweep(start.Add(time.Duration(i) * time.Minute))
				}
			}
		}()
	}
	group.Wait()
}

func TestRunEnds(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := New().Run(ctx, time.Now); err != nil {
		t.Fatal(err)
	}
	var none *Recorder
	none.Record(1, "example.com", start)
	if got := none.List(1, start); got == nil || len(got) != 0 {
		t.Fatalf("names = %v", got)
	}
}

func BenchmarkRecord(b *testing.B) {
	for _, kind := range []string{"same", "random"} {
		b.Run(kind, func(b *testing.B) {
			r := New()
			hosts := make([]string, 4096)
			for i := range hosts {
				hosts[i] = "www.mysite.example"
				if kind == "random" {
					hosts[i] = fmt.Sprintf("random-%d.example", i)
				}
			}
			b.ReportAllocs()
			b.RunParallel(func(pb *testing.PB) {
				for i := 0; pb.Next(); i++ {
					r.Record(1, hosts[i%len(hosts)], start)
				}
			})
		})
	}
}
