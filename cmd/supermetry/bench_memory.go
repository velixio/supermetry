//go:build realtimebench

package main

import (
	"fmt"
	"os"
	"os/signal"
	"runtime"
	"syscall"
)

// In the server that tools/bench/realtime builds, SIGUSR1 collects garbage and
// logs the memory still in use. Release builds do not contain this file.
func init() {
	requests := make(chan os.Signal, 1)
	signal.Notify(requests, syscall.SIGUSR1)
	go func() {
		for range requests {
			// Objects in a sync.Pool survive one collection.
			runtime.GC()
			runtime.GC()
			var stats runtime.MemStats
			runtime.ReadMemStats(&stats)
			fmt.Fprintf(os.Stderr, "bench memory: %d heap bytes, %d stack bytes\n", stats.HeapAlloc, stats.StackInuse)
		}
	}()
}
