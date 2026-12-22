package installer

import (
	"os"

	"golang.org/x/sys/windows"
)

// disableEcho stops the console from showing typed text until restore is
// called. It fails when file is not a console.
func disableEcho(file *os.File) (restore func(), err error) {
	handle := windows.Handle(file.Fd())
	var saved uint32
	if err := windows.GetConsoleMode(handle, &saved); err != nil {
		return nil, err
	}
	if err := windows.SetConsoleMode(handle, saved&^windows.ENABLE_ECHO_INPUT); err != nil {
		return nil, err
	}
	return func() { _ = windows.SetConsoleMode(handle, saved) }, nil
}
