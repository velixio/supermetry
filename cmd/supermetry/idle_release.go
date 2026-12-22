package main

import (
	"context"
	"runtime"
	"runtime/debug"
	"runtime/metrics"
	"time"
)

const (
	idleCheckEvery = 15 * time.Second
	// A server that allocated less than this since the last check is quiet.
	idleQuietBytes = 2 << 20
	// Memory must have grown by this much since the last release to be worth another.
	idleGrowthBytes = 16 << 20
)

// idleReleaser decides when to hand unused heap back to the operating system.
//
// Startup and every sign-in hash a password with 64 MiB of memory, and a burst of
// events leaves its garbage behind. Go frees that at its next collection, which on a
// quiet server is up to two minutes away, and returns it to the system only at the
// one after. The releaser does it once when the server goes quiet. It never runs
// while there is traffic, and not again until the heap has grown back.
type idleReleaser struct {
	allocated uint64 // cumulative, at the last check
	floor     uint64 // heap size after the last release
}

// due reports whether to release now, from the bytes allocated since the process
// started and the heap's current resident size.
func (r *idleReleaser) due(allocated, heap uint64) bool {
	quiet := allocated-r.allocated < idleQuietBytes
	r.allocated = allocated
	return quiet && heap >= r.floor+idleGrowthBytes
}

// heapSizes reads both numbers without stopping the program.
func heapSizes() (allocated, heap uint64) {
	samples := []metrics.Sample{
		{Name: "/gc/heap/allocs:bytes"},
		{Name: "/memory/classes/heap/objects:bytes"},
		{Name: "/memory/classes/heap/unused:bytes"},
		{Name: "/memory/classes/heap/free:bytes"},
	}
	metrics.Read(samples)
	return samples[0].Value.Uint64(), samples[1].Value.Uint64() + samples[2].Value.Uint64() + samples[3].Value.Uint64()
}

func releaseIdleMemory(ctx context.Context) {
	ticker := time.NewTicker(idleCheckEvery)
	defer ticker.Stop()
	var releaser idleReleaser
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if releaser.due(heapSizes()) {
				// Pooled buffers and matchers survive one collection and go in the
				// second, which FreeOSMemory runs before it releases.
				runtime.GC()
				debug.FreeOSMemory()
				_, releaser.floor = heapSizes()
			}
		}
	}
}
