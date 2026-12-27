//go:build !windows

package main

import "golang.org/x/sys/unix"

// diskSpace is the space for unprivileged writers on the filesystem of path, and its size.
func diskSpace(path string) (free, total uint64, err error) {
	var stat unix.Statfs_t
	if err := unix.Statfs(path, &stat); err != nil {
		return 0, 0, err
	}
	return stat.Bavail * uint64(stat.Bsize), stat.Blocks * uint64(stat.Bsize), nil
}
