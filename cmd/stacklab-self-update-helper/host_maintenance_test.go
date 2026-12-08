//go:build linux || darwin

package main

import (
	"errors"
	"os"
	"path/filepath"
	"testing"

	"golang.org/x/sys/unix"
	"stacklab/internal/jobs"
)

func helperHostMaintenanceLock(t *testing.T, dataDir string) (*os.File, string) {
	t.Helper()
	path := filepath.Join(dataDir, "host-maintenance.lock")
	// Only the application initializes the inode in production. A fixture stands
	// in for that startup here; the privileged helper must never create it.
	file, err := os.OpenFile(path, os.O_RDONLY|os.O_CREATE, 0600)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = file.Close() })
	return file, path
}

func TestSelfUpdateHelperKeepsOwnLeaseThroughParentRestartAndFinalization(t *testing.T) {
	for _, fail := range []bool{false, true} {
		t.Run(map[bool]string{false: "success", true: "failure"}[fail], func(t *testing.T) {
			dataDir := t.TempDir()
			updater, path := helperHostMaintenanceLock(t, dataDir)
			parent, err := jobs.AcquireHostMaintenanceLease(path)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = parent.Close() })
			var expected error
			if fail {
				expected = errors.New("test finalization failure")
			}
			called := false
			err = withHostMaintenanceLease(selfUpdatePolicy{DataDir: dataDir}, func() error {
				called = true
				if err := parent.Close(); err != nil {
					t.Fatal(err)
				}
				// The Stacklab process has restarted, but APT verification and
				// result persistence in its detached helper are still protected.
				if err := unix.Flock(int(updater.Fd()), unix.LOCK_EX|unix.LOCK_NB); !errors.Is(err, unix.EWOULDBLOCK) && !errors.Is(err, unix.EAGAIN) {
					t.Fatalf("host updater bypassed the detached helper after parent exit: %v", err)
				}
				return expected
			})
			if !called || !errors.Is(err, expected) {
				t.Fatalf("protected operation result = %v, want %v; called=%v", err, expected, called)
			}
			if err := unix.Flock(int(updater.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
				t.Fatalf("helper retained lease after finalization: %v", err)
			}
		})
	}
}

func TestSelfUpdateHelperRejectsHostMaintenanceBeforeRunningAPT(t *testing.T) {
	for _, kind := range []string{"exclusive", "missing", "malformed_marker"} {
		t.Run(kind, func(t *testing.T) {
			dataDir := t.TempDir()
			path := filepath.Join(dataDir, "host-maintenance.lock")
			if kind != "missing" {
				file, _ := helperHostMaintenanceLock(t, dataDir)
				if kind == "exclusive" {
					if err := unix.Flock(int(file.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
						t.Fatal(err)
					}
				} else if err := os.WriteFile(path+".reboot", []byte("unknown boot\n"), 0644); err != nil {
					t.Fatal(err)
				}
			}
			called := false
			err := withHostMaintenanceLease(selfUpdatePolicy{DataDir: dataDir}, func() error { called = true; return nil })
			if err == nil || called {
				t.Fatalf("helper ran without valid maintenance lease: err=%v, called=%v", err, called)
			}
			if kind == "exclusive" {
				var conflict *jobs.ResourceConflictError
				if !errors.As(err, &conflict) || conflict.Reason != jobs.ConflictReasonHostMaintenance || conflict.ConflictingJobID != "" {
					t.Fatalf("wrong host maintenance conflict: %v", err)
				}
			}
			if kind == "missing" {
				if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
					t.Fatalf("root helper created a missing lock inode: %v", err)
				}
			}
		})
	}
}

func TestSelfUpdateHostLeaseUsesTrustedDataDirRatherThanDatabaseOrEnvironment(t *testing.T) {
	dataDir, databaseDir, envDir := t.TempDir(), t.TempDir(), t.TempDir()
	withStacklabEnv(t, "STACKLAB_DATA_DIR="+dataDir+"\nSTACKLAB_DATABASE_PATH="+filepath.Join(databaseDir, "custom.db")+"\n")
	t.Setenv("STACKLAB_DATA_DIR", envDir)
	policy, err := loadSelfUpdatePolicy()
	if err != nil {
		t.Fatal(err)
	}
	if policy.DataDir != dataDir || policy.DBPath != filepath.Join(databaseDir, "custom.db") {
		t.Fatalf("helper ignored trusted configuration: %+v", policy)
	}
	for _, untrusted := range []string{databaseDir, envDir} {
		helperHostMaintenanceLock(t, untrusted)
	}
	if err := withHostMaintenanceLease(policy, func() error { t.Fatal("used another directory's lock"); return nil }); err == nil {
		t.Fatal("missing configured lock did not block the helper")
	}
	updater, _ := helperHostMaintenanceLock(t, dataDir)
	if err := withHostMaintenanceLease(policy, func() error {
		if err := unix.Flock(int(updater.Fd()), unix.LOCK_EX|unix.LOCK_NB); !errors.Is(err, unix.EWOULDBLOCK) && !errors.Is(err, unix.EAGAIN) {
			t.Fatalf("configured data directory was not protected: %v", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
}
