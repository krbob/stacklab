//go:build linux || darwin

package jobs

import (
	"errors"
	"fmt"
	"io"
	"os"

	"golang.org/x/sys/unix"
)

// Ensure the shared inode exists even before the first job. Do not flock or
// inspect the reboot marker here: package installation can restart Stacklab
// while the host updater still owns its exclusive lease.
func prepareHostMaintenanceLock(path string) error {
	if path == "" {
		return nil
	}
	file, err := openHostMaintenanceFile(path, true)
	if err != nil {
		return fmt.Errorf("prepare host maintenance lock: %w", err)
	}
	return file.Close()
}

func acquireHostMaintenanceLease(path string) (_ *os.File, resultErr error) {
	if path == "" {
		return nil, nil
	}
	// Startup establishes the inode. Never recreate it during admission: an
	// accidentally unlinked file could still carry the updater's exclusive lock.
	lease, err := openHostMaintenanceFile(path, false)
	if err != nil {
		return nil, fmt.Errorf("open host maintenance lock: %w", err)
	}
	defer func() {
		if resultErr != nil {
			_ = lease.Close()
		}
	}()
	if err := unix.Flock(int(lease.Fd()), unix.LOCK_SH|unix.LOCK_NB); err != nil {
		if errors.Is(err, unix.EWOULDBLOCK) || errors.Is(err, unix.EAGAIN) {
			return nil, errHostMaintenanceActive
		}
		return nil, fmt.Errorf("acquire host maintenance lock: %w", err)
	}
	if err := checkHostRebootMarker(path + ".reboot"); err != nil {
		return nil, err
	}
	return lease, nil
}

func openHostMaintenanceFile(path string, create bool) (*os.File, error) {
	// Non-blocking open prevents an unexpected FIFO from hanging admission;
	// the descriptor must still pass the regular-file check below.
	flags := unix.O_RDONLY | unix.O_NOFOLLOW | unix.O_CLOEXEC | unix.O_NONBLOCK
	if create {
		flags |= unix.O_CREAT
	}
	fd, err := unix.Open(path, flags, 0600)
	if err != nil {
		return nil, err
	}
	file := os.NewFile(uintptr(fd), path)
	info, err := file.Stat()
	if err != nil || !info.Mode().IsRegular() {
		_ = file.Close()
		if err != nil {
			return nil, err
		}
		return nil, errors.New("host maintenance path must be a regular file")
	}
	return file, nil
}

func checkHostRebootMarker(path string) error {
	marker, err := openHostMaintenanceFile(path, false)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read host maintenance reboot marker: %w", err)
	}
	defer marker.Close()
	value, err := io.ReadAll(io.LimitReader(marker, 38))
	if err != nil {
		return fmt.Errorf("read host maintenance reboot marker: %w", err)
	}
	bootID, err := parseHostBootID(value)
	if err != nil {
		return err
	}
	current, err := currentHostBootID()
	if err != nil {
		return fmt.Errorf("read current host boot identity: %w", err)
	}
	if bootID == current {
		return errHostMaintenanceActive
	}
	return nil
}
