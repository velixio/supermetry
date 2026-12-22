package main

import (
	"bufio"
	"bytes"
	"io/fs"
	"log/slog"
	"math"
	"os"
	"path"
	"runtime/debug"
	"strconv"
	"strings"
)

// limitMemory makes the garbage collector work harder as memory use nears what
// the container, service or machine has. Without it Go lets the heap grow to
// about twice the live data, whatever the limit, and the kernel then kills the
// process. The limit is soft and has no cost far below it.
//
// An operator's GOMEMLIMIT wins. Go reads it only when the process starts, so a
// value from an env file that Supermetry loads itself comes too late to apply; it
// must not switch off this limit too.
func limitMemory() {
	if os.Getenv("GOMEMLIMIT") == "off" || debug.SetMemoryLimit(-1) != math.MaxInt64 {
		return
	}
	available, ok := availableMemory(os.DirFS("/"))
	if !ok {
		return
	}
	limit := available / 4 * 3 // the rest is for stacks, the runtime and page cache
	debug.SetMemoryLimit(limit)
	slog.Info("memory limit set", "available_mib", available>>20, "limit_mib", limit>>20)
}

// availableMemory returns the smallest limit that applies to this process: the
// machine's memory or that of a control group (version 1 or 2) it runs in.
func availableMemory(root fs.FS) (int64, bool) {
	smallest := int64(math.MaxInt64)
	if raw, err := fs.ReadFile(root, "proc/meminfo"); err == nil {
		for line := range strings.Lines(string(raw)) {
			if fields := strings.Fields(line); len(fields) == 3 && fields[0] == "MemTotal:" {
				if kib, err := strconv.ParseInt(fields[1], 10, 64); err == nil && kib > 0 {
					smallest = kib << 10
				}
			}
		}
	}
	groups, _ := fs.ReadFile(root, "proc/self/cgroup")
	lines := bufio.NewScanner(bytes.NewReader(groups))
	for lines.Scan() {
		// hierarchy:controllers:path, with no controllers for version 2.
		parts := strings.SplitN(lines.Text(), ":", 3)
		if len(parts) != 3 {
			continue
		}
		base, file := "sys/fs/cgroup", "memory.max"
		if parts[1] != "" {
			if !strings.Contains(","+parts[1]+",", ",memory,") {
				continue
			}
			base, file = "sys/fs/cgroup/memory", "memory.limit_in_bytes"
		}
		// A parent's limit applies too. Inside a container the path can name a group
		// that is not visible there; its own group is then the root.
		for group := path.Clean("/" + parts[2]); ; group = path.Dir(group) {
			raw, err := fs.ReadFile(root, path.Join(base, group, file))
			if value, parseErr := strconv.ParseInt(strings.TrimSpace(string(raw)), 10, 64); err == nil && parseErr == nil && value > 0 {
				smallest = min(smallest, value)
			}
			if group == "/" {
				break
			}
		}
	}
	return smallest, smallest != math.MaxInt64
}
