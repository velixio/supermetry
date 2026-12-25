//go:build !linux

package scrub

import "time"

// workTime is how long work took. On Linux, where the releases are tested, it is more exact.
func workTime(work func()) time.Duration {
	start := time.Now()
	work()
	return time.Since(start)
}
