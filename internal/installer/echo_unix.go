//go:build linux || darwin

package installer

import (
	"os"

	"golang.org/x/sys/unix"
)

// disableEcho stops the terminal from showing typed text until restore is
// called. It fails when file is not a terminal.
func disableEcho(file *os.File) (restore func(), err error) {
	fd := int(file.Fd())
	saved, err := unix.IoctlGetTermios(fd, getTermios)
	if err != nil {
		return nil, err
	}
	hidden := *saved
	hidden.Lflag &^= unix.ECHO
	if err := unix.IoctlSetTermios(fd, setTermios, &hidden); err != nil {
		return nil, err
	}
	return func() { _ = unix.IoctlSetTermios(fd, setTermios, saved) }, nil
}
