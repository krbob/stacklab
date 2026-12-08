package jobs

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
)

var errHostMaintenanceActive = errors.New("host maintenance is active or awaiting reboot")

// AcquireHostMaintenanceLease takes an independent shared lease on an existing
// lock inode, including the reboot-marker admission check. Privileged helpers
// must derive path from trusted configuration and close the lease only after
// their operation and finalization finish. This never creates the lock file.
func AcquireHostMaintenanceLease(path string) (*os.File, error) {
	if !filepath.IsAbs(path) {
		return nil, errors.New("absolute host maintenance lock path is required")
	}
	lease, err := acquireHostMaintenanceLease(path)
	if errors.Is(err, errHostMaintenanceActive) {
		return nil, &ResourceConflictError{Reason: ConflictReasonHostMaintenance, Requested: GlobalResource()}
	}
	return lease, err
}

// SetHostMaintenanceLock opts job admission into the host package-maintenance
// protocol. Each admitted job holds a separate shared flock until its resource
// leases are released. A host updater holds an exclusive flock on the same inode.
// Configure this before starting jobs; an empty path disables the gate.
func (s *Service) SetHostMaintenanceLock(path string) error {
	if path != "" {
		var err error
		path, err = filepath.Abs(path)
		if err != nil {
			return err
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.hostMaintenancePath == path {
		return nil
	}
	if len(s.resourcesByJob) != 0 {
		return errors.New("cannot change the host maintenance lock while jobs are active")
	}
	if err := prepareHostMaintenanceLock(path); err != nil {
		return err
	}
	s.hostMaintenancePath = path
	return nil
}

// The root-owned reboot marker is exactly a boot UUID followed by a newline.
// Treat malformed contents as unavailable evidence, never as an old boot.
func parseHostBootID(value []byte) (string, error) {
	if len(value) != 37 || value[36] != '\n' {
		return "", errors.New("invalid host maintenance boot marker")
	}
	for i, char := range value[:36] {
		if i == 8 || i == 13 || i == 18 || i == 23 {
			if char != '-' {
				return "", errors.New("invalid host maintenance boot marker")
			}
			continue
		}
		if !(char >= '0' && char <= '9' || char >= 'a' && char <= 'f' || char >= 'A' && char <= 'F') {
			return "", errors.New("invalid host maintenance boot marker")
		}
	}
	return strings.ToLower(string(value[:36])), nil
}
