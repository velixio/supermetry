//go:build !windows

package installer

import (
	"os"
	"syscall"
)

// copyOwner gives file the owner and group recorded in info.
func copyOwner(file *os.File, info os.FileInfo) error {
	want, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return nil
	}
	current, err := file.Stat()
	if err != nil {
		return err
	}
	if have, ok := current.Sys().(*syscall.Stat_t); ok && have.Uid == want.Uid && have.Gid == want.Gid {
		return nil
	}
	return file.Chown(int(want.Uid), int(want.Gid))
}
