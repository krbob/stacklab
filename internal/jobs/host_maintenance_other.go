//go:build !linux && !darwin

package jobs

import (
	"errors"
	"os"
)

func acquireHostMaintenanceLease(path string) (*os.File, error) {
	return nil, prepareHostMaintenanceLock(path)
}

func prepareHostMaintenanceLock(path string) error {
	if path == "" {
		return nil
	}
	return errors.New("host maintenance flock is unsupported on this platform")
}
