package main

import (
	"runtime"
	"testing"
)

func TestIdleReleaserWaitsForQuietAndSomethingToReclaim(t *testing.T) {
	const mib = 1 << 20
	var releaser idleReleaser
	steps := []struct {
		name                   string
		allocated, reclaimable uint64
		want                   bool
	}{
		{"startup is not quiet", 110 * mib, 70 * mib, false},
		{"quiet after startup", 110*mib + 1, 70 * mib, true}, // leaves 3 MiB
		{"quiet, little to gain", 110*mib + 2, 10 * mib, false},
		{"busy", 900 * mib, 40 * mib, false},
		{"still busy", 1800 * mib, 40 * mib, false},
		{"quiet after the burst", 1800*mib + 1, 40 * mib, true},
	}
	for _, step := range steps {
		if got := releaser.due(step.allocated, step.reclaimable); got != step.want {
			t.Fatalf("%s: due = %v, want %v", step.name, got, step.want)
		} else if got {
			releaser.leftover = 3 * mib
		}
	}
}

func TestHeapSizesAreReported(t *testing.T) {
	runtime.GC()
	if allocated, reclaimable := heapSizes(); allocated == 0 || reclaimable == 0 {
		t.Fatalf("heapSizes() = %d, %d; a runtime metric was renamed", allocated, reclaimable)
	}
}
