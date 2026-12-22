package proguard

import (
	"bytes"
	"io"
	"os"
	"runtime"
	"runtime/metrics"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

func FuzzParse(f *testing.F) {
	if b, err := os.ReadFile(fixtureMapping); err == nil {
		f.Add(b)
	}
	f.Add([]byte("a.A -> b:\n    1:2:void m():3:4 -> c\n"))
	f.Add([]byte("a -> b:\n    1:1:void x.y.z():1 -> c\n    -> \n:::\n"))
	f.Fuzz(func(t *testing.T, data []byte) {
		var out bytes.Buffer
		if err := BuildIndexIn(bytes.NewReader(data), &out, t.TempDir()); err != nil {
			t.Fatal(err)
		}
		ix, err := OpenIndex(bytes.NewReader(out.Bytes()), int64(out.Len()))
		if err != nil {
			t.Fatal(err)
		}
		ix.Remap("b", "c", 3)
		ix.Remap("a.b.c.e", "a", 17)
	})
}

func FuzzOpenIndex(f *testing.F) {
	var out bytes.Buffer
	_ = BuildIndexIn(strings.NewReader("a.A -> b:\n    1:2:void m():3:4 -> c\n"), &out, f.TempDir())
	f.Add(out.Bytes())
	f.Fuzz(func(t *testing.T, data []byte) {
		ix, err := OpenIndex(bytes.NewReader(data), int64(len(data)))
		if err != nil {
			return
		}
		ix.Remap("b", "c", 1)
		ix.Class("b")
	})
}

// genReader yields a synthetic mapping of n member lines without holding it.
type genReader struct {
	n, i    int
	pending []byte
}

func (g *genReader) Read(p []byte) (int, error) {
	for len(g.pending) == 0 {
		if g.i >= g.n {
			return 0, io.EOF
		}
		var sb strings.Builder
		for k := 0; k < 64 && g.i < g.n; k++ {
			if g.i%10 == 0 {
				c := strconv.Itoa(g.i / 10)
				sb.WriteString("com.example.pkg.Class" + c + " -> a.b" + c + ":\n")
			}
			m := strconv.Itoa(g.i % 10)
			sb.WriteString("    " + strconv.Itoa(g.i%97+1) + ":" + strconv.Itoa(g.i%97+3) + ":void method" + m + "(int):" + strconv.Itoa(g.i%500+10) + " -> m" + m + "\n")
			g.i++
		}
		g.pending = []byte(sb.String())
	}
	n := copy(p, g.pending)
	g.pending = g.pending[n:]
	return n, nil
}

// Bounds on the live heap while an index is built. The builder holds about 35 MiB:
// a 24 MiB member run and 10 MiB of recent strings. The median shows what it holds
// most of the time. The peak is higher because a collection during growth of the run
// buffer also counts the buffers it has just outgrown.
const (
	maxMedianLiveHeap = 50 << 20
	maxPeakLiveHeap   = 96 << 20
)

// The test reads the live heap found by each collection. Unlike HeapInuse this
// excludes most garbage, but objects allocated during a collection still count.
func TestBuildIndexHugeMappingBoundedHeap(t *testing.T) {
	if testing.Short() {
		t.Skip("10M-line mapping; skipped with -short")
	}
	runtime.GC()
	var before runtime.MemStats
	runtime.ReadMemStats(&before)
	var lives []uint64 // one per collection; owned by the sampler until done is closed
	stop := make(chan struct{})
	done := make(chan struct{})
	go func() {
		defer close(done)
		samples := []metrics.Sample{{Name: "/gc/heap/live:bytes"}, {Name: "/gc/cycles/total:gc-cycles"}}
		last := uint64(before.NumGC)
		for {
			metrics.Read(samples)
			if cycle := samples[1].Value.Uint64(); cycle != last {
				last = cycle
				lives = append(lives, samples[0].Value.Uint64())
			}
			select {
			case <-stop:
				return
			case <-time.After(10 * time.Millisecond):
			}
		}
	}()
	out, err := os.CreateTemp(t.TempDir(), "idx")
	if err != nil {
		t.Fatal(err)
	}
	defer out.Close()
	start := time.Now()
	err = BuildIndexIn(&genReader{n: 10_000_000}, out, t.TempDir())
	close(stop)
	<-done
	if err != nil {
		t.Fatal(err)
	}
	if len(lives) < 10 {
		t.Fatalf("saw only %d collections, too few to measure the live heap (is GOGC off?)", len(lives))
	}
	slices.Sort(lives)
	median, peak := lives[len(lives)/2], lives[len(lives)-1]
	st, _ := out.Stat()
	t.Logf("built %d byte index from 10M lines in %v, live heap median %.1f MiB, peak %.1f MiB over %d collections",
		st.Size(), time.Since(start), float64(median)/(1<<20), float64(peak)/(1<<20), len(lives))
	if median > maxMedianLiveHeap {
		t.Errorf("median live heap %d MiB exceeds %d MiB", median>>20, maxMedianLiveHeap>>20)
	}
	if peak > maxPeakLiveHeap {
		t.Errorf("peak live heap %d MiB exceeds %d MiB", peak>>20, maxPeakLiveHeap>>20)
	}
	ix, err := OpenIndex(out, st.Size())
	if err != nil {
		t.Fatal(err)
	}
	if fr := ix.Remap("a.b777", "m3", 40); len(fr) != 1 || fr[0].Class != "com.example.pkg.Class777" || fr[0].Method != "method3" {
		t.Fatalf("lookup in the big index: %+v", fr)
	}
}
