package main

import "testing"

func TestIdleReleaserWaitsForQuietAndGrowth(t *testing.T) {
	const mib = 1 << 20
	var releaser idleReleaser
	steps := []struct {
		name            string
		allocated, heap uint64
		want            bool
	}{
		{"startup is not quiet", 110 * mib, 100 * mib, false},
		{"quiet after startup", 111 * mib, 100 * mib, true},
		{"quiet, nothing to gain", 112 * mib, 25 * mib, false},
		{"busy", 900 * mib, 60 * mib, false},
		{"still busy", 1800 * mib, 60 * mib, false},
		{"quiet after the burst", 1801 * mib, 60 * mib, true},
	}
	for _, step := range steps {
		if got := releaser.due(step.allocated, step.heap); got != step.want {
			t.Fatalf("%s: due = %v, want %v", step.name, got, step.want)
		} else if got {
			releaser.floor = 20 * mib
		}
	}
}

func TestHeapSizesAreReported(t *testing.T) {
	if allocated, heap := heapSizes(); allocated == 0 || heap == 0 {
		t.Fatalf("heapSizes() = %d, %d; a runtime metric was renamed", allocated, heap)
	}
}
