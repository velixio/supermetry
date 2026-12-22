//go:build !linux && !darwin && !windows

package installer

import (
	"errors"
	"os"
)

func disableEcho(*os.File) (restore func(), err error) {
	return nil, errors.New("hidden input is not supported on this system")
}
