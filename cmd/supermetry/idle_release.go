package main

import (
	"context"
	"runtime"
	"runtime/debug"
	"runtime/metrics"
	"time"
)

const (
	idleCheckEvery = 5 * time.Second
	// A server that allocated less than this since the last check is quiet.
	idleQuietBytes = 1 << 20
	// There must be this much more to reclaim than the last release left behind.
	idleReclaimBytes = 8 << 20
)

// idleReleaser decides when to hand unused heap back to the operating system.
//
// Startup and every sign-in hash a password with 64 MiB of memory, and a burst of
// events leaves its garbage behind. Go frees that at its next collection, which on a
// quiet server is up to two minutes away, and returns it to the system only at the
// one after. The releaser does both once the server is quiet and that much is known
// to be unused. Memory from a sign-in on a quiet server still waits for the next
// collection, which finds it unused. Under steady load it does not run; light traffic
// counts as quiet, and then it runs at most once for each idleReclaimBytes of garbage.
type idleReleaser struct {
	allocated uint64 // cumulative, at the last check
	leftover  uint64 // resident heap beyond the live data after the last release
}

// due reports whether to release now, from the bytes allocated since the process
// started and the resident heap that the last collection did not find in use.
func (r *idleReleaser) due(allocated, reclaimable uint64) bool {
	quiet := allocated-r.allocated < idleQuietBytes
	r.allocated = allocated
	return quiet && reclaimable >= r.leftover+idleReclaimBytes
}

// heapSizes reads both numbers without stopping the program.
func heapSizes() (allocated, reclaimable uint64) {
	samples := []metrics.Sample{
		{Name: "/gc/heap/allocs:bytes"},
		{Name: "/memory/classes/heap/objects:bytes"},
		{Name: "/memory/classes/heap/unused:bytes"},
		{Name: "/memory/classes/heap/free:bytes"},
		{Name: "/gc/heap/live:bytes"},
	}
	metrics.Read(samples)
	resident := samples[1].Value.Uint64() + samples[2].Value.Uint64() + samples[3].Value.Uint64()
	return samples[0].Value.Uint64(), resident - min(resident, samples[4].Value.Uint64())
}

func releaseIdleMemory(ctx context.Context) {
	ticker := time.NewTicker(idleCheckEvery)
	defer ticker.Stop()
	var releaser idleReleaser
	releaser.allocated, _ = heapSizes()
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
				_, releaser.leftover = heapSizes()
			}
		}
	}
}
