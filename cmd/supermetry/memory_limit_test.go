package main

import (
	"math"
	"os"
	"runtime/debug"
	"testing"
	"testing/fstest"
)

func TestAvailableMemory(t *testing.T) {
	const mib = 1 << 20
	meminfo := "MemTotal:        2097152 kB\nMemFree:          100000 kB\n" // 2 GiB
	for name, tt := range map[string]struct {
		files map[string]string
		want  int64
	}{
		"no Linux files":     {nil, 0},
		"machine only":       {map[string]string{"proc/meminfo": meminfo}, 2048 * mib},
		"container, v2":      {map[string]string{"proc/meminfo": meminfo, "proc/self/cgroup": "0::/\n", "sys/fs/cgroup/memory.max": "536870912\n"}, 512 * mib},
		"unlimited, v2":      {map[string]string{"proc/meminfo": meminfo, "proc/self/cgroup": "0::/\n", "sys/fs/cgroup/memory.max": "max\n"}, 2048 * mib},
		"limit above memory": {map[string]string{"proc/meminfo": meminfo, "proc/self/cgroup": "0::/\n", "sys/fs/cgroup/memory.max": "8589934592\n"}, 2048 * mib},
		"systemd service with a smaller parent": {map[string]string{
			"proc/meminfo": meminfo, "proc/self/cgroup": "0::/apps.slice/supermetry.service\n",
			"sys/fs/cgroup/apps.slice/supermetry.service/memory.max": "1073741824\n", "sys/fs/cgroup/apps.slice/memory.max": "268435456\n",
		}, 256 * mib},
		"container, v1, path of the host": {map[string]string{
			"proc/meminfo": meminfo, "proc/self/cgroup": "5:cpu,cpuacct:/docker/ab\n4:memory:/docker/ab\n",
			"sys/fs/cgroup/memory/memory.limit_in_bytes": "536870912\n",
		}, 512 * mib},
		"unlimited, v1": {map[string]string{
			"proc/meminfo": meminfo, "proc/self/cgroup": "4:memory:/\n", "sys/fs/cgroup/memory/memory.limit_in_bytes": "9223372036854771712\n",
		}, 2048 * mib},
	} {
		t.Run(name, func(t *testing.T) {
			root := fstest.MapFS{}
			for path, content := range tt.files {
				root[path] = &fstest.MapFile{Data: []byte(content)}
			}
			got, ok := availableMemory(root)
			if ok != (tt.want != 0) || (ok && got != tt.want) {
				t.Fatalf("availableMemory() = %d, %t; want %d", got, ok, tt.want)
			}
		})
	}
}

func TestLimitMemory(t *testing.T) {
	available, ok := availableMemory(os.DirFS("/"))
	if !ok {
		t.Skip("no Linux memory information")
	}
	before := debug.SetMemoryLimit(-1)
	t.Cleanup(func() { debug.SetMemoryLimit(before) })
	for name, tt := range map[string]struct {
		env           string
		runtime, want int64
	}{
		"automatic":                      {"", math.MaxInt64, available / 4 * 3},
		"set by the operator":            {"700MiB", 700 << 20, 700 << 20},
		"switched off":                   {"off", math.MaxInt64, math.MaxInt64},
		"from a file, too late to apply": {"700MiB", math.MaxInt64, available / 4 * 3},
	} {
		t.Run(name, func(t *testing.T) {
			t.Setenv("GOMEMLIMIT", tt.env)
			debug.SetMemoryLimit(tt.runtime)
			limitMemory()
			if got := debug.SetMemoryLimit(-1); got != tt.want {
				t.Fatalf("memory limit = %d, want %d", got, tt.want)
			}
		})
	}
}
