//go:build windows

package main

import "golang.org/x/sys/windows"

// diskSpace is the space for unprivileged writers on the filesystem of path, and its size.
func diskSpace(path string) (free, total uint64, err error) {
	pointer, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return 0, 0, err
	}
	err = windows.GetDiskFreeSpaceEx(pointer, &free, &total, nil)
	return free, total, err
}
