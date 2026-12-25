package scrub

import (
	"runtime"
	"syscall"
	"time"
)

// workTime is how long the processor worked on work. Time in which it did something else
// does not count, so a busy machine does not change the result much.
func workTime(work func()) time.Duration {
	const thisThread = 1 // RUSAGE_THREAD
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	used := func() time.Duration {
		var r syscall.Rusage
		if err := syscall.Getrusage(thisThread, &r); err != nil {
			panic(err)
		}
		return time.Duration(r.Utime.Nano() + r.Stime.Nano())
	}
	start := used()
	work()
	return used() - start
}
