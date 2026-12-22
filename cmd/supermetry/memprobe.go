//go:build memprobe

package main

import (
	"encoding/json"
	"log/slog"
	"os"
	"os/signal"
	"path/filepath"
	"runtime"
	"runtime/debug"
	"runtime/pprof"
	"syscall"
)

// This file exists only in the idle-memory benchmark's second binary
// (tools/bench/idle). Release builds carry no profiling code. On SIGUSR1 it
// writes the Go runtime's memory accounting to $SUPERMETRY_MEMPROBE_DIR, and with
// SUPERMETRY_MEMPROBE_PROFILE=1 also heap and goroutine profiles. Reading the
// numbers does not run the garbage collector, so they show the idle state.
func init() {
	dir := os.Getenv("SUPERMETRY_MEMPROBE_DIR")
	if dir == "" {
		return
	}
	profile := os.Getenv("SUPERMETRY_MEMPROBE_PROFILE") == "1"
	signals := make(chan os.Signal, 1)
	signal.Notify(signals, syscall.SIGUSR1)
	go func() {
		for range signals {
			if err := writeMemProbe(dir, profile); err != nil {
				slog.Error("memory probe failed", "error", err)
			}
		}
	}()
}

func writeMemProbe(dir string, profile bool) error {
	var stats runtime.MemStats
	runtime.ReadMemStats(&stats)
	if profile {
		runtime.GC() // the heap profile describes the last completed collection
		for _, name := range []string{"heap", "goroutine"} {
			file, err := os.Create(filepath.Join(dir, name+".pprof"))
			if err != nil {
				return err
			}
			if err := pprof.Lookup(name).WriteTo(file, 0); err != nil {
				_ = file.Close()
				return err
			}
			if err := file.Close(); err != nil {
				return err
			}
		}
	}
	gc := debug.GCStats{}
	debug.ReadGCStats(&gc)
	raw, err := json.Marshal(map[string]any{
		"heap_objects": stats.HeapAlloc, "heap_inuse": stats.HeapInuse, "heap_idle": stats.HeapIdle,
		"heap_released": stats.HeapReleased, "heap_goal": stats.NextGC, "stacks": stats.StackInuse,
		"runtime_overhead": stats.MSpanSys + stats.MCacheSys + stats.BuckHashSys + stats.GCSys + stats.OtherSys + stats.StackSys - stats.StackInuse,
		"go_sys":           stats.Sys, "gc_count": gc.NumGC, "goroutines": runtime.NumGoroutine(),
	})
	if err != nil {
		return err
	}
	temporary := filepath.Join(dir, "memstats.tmp")
	if err := os.WriteFile(temporary, raw, 0o600); err != nil {
		return err
	}
	return os.Rename(temporary, filepath.Join(dir, "memstats.json"))
}
