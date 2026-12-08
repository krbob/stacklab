//go:build linux || darwin

package jobs

import (
	"context"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/sys/unix"
	"stacklab/internal/store"
)

// TestHostMaintenanceLockProcess is also the external updater used by these
// tests. Distinct processes ensure flock behavior is tested beyond Go's mutexes.
func TestHostMaintenanceLockProcess(t *testing.T) {
	path := os.Getenv("STACKLAB_TEST_HOST_LOCK")
	if path == "" {
		return
	}
	file, err := openHostMaintenanceFile(path, true)
	if err != nil {
		os.Exit(1)
	}
	if err = unix.Flock(int(file.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		if errors.Is(err, unix.EWOULDBLOCK) || errors.Is(err, unix.EAGAIN) {
			os.Exit(75)
		}
		os.Exit(2)
	}
	if os.Getenv("STACKLAB_TEST_HOST_LOCK_HOLD") == "1" {
		_, _ = os.Stdout.Write([]byte("L"))
		_, _ = io.Copy(io.Discard, os.Stdin)
	}
	_ = file.Close()
	os.Exit(0)
}

func hostMaintenanceProcess(t *testing.T, path string, hold bool) *exec.Cmd {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	t.Cleanup(cancel)
	command := exec.CommandContext(ctx, os.Args[0], "-test.run=^TestHostMaintenanceLockProcess$")
	command.Env = append(os.Environ(), "STACKLAB_TEST_HOST_LOCK="+path)
	if hold {
		command.Env = append(command.Env, "STACKLAB_TEST_HOST_LOCK_HOLD=1")
	}
	return command
}

func assertExternalHostLock(t *testing.T, path string, wantAvailable bool) {
	t.Helper()
	err := hostMaintenanceProcess(t, path, false).Run()
	if wantAvailable {
		if err != nil {
			t.Fatalf("external exclusive lock unavailable: %v", err)
		}
		return
	}
	var exit *exec.ExitError
	if !errors.As(err, &exit) || exit.ExitCode() != 75 {
		t.Fatalf("external exclusive lock error = %v, want contention (75)", err)
	}
}

func hostMaintenanceService(t *testing.T) (*Service, string) {
	t.Helper()
	s := NewService(openJobsTestStore(t))
	path := filepath.Join(t.TempDir(), "host-maintenance.lock")
	if err := s.SetHostMaintenanceLock(path); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		for id := range s.hostMaintenanceLeases {
			s.unlockAll(id)
		}
	})
	return s, path
}

func assertHostMaintenanceConflict(t *testing.T, err error) {
	t.Helper()
	var conflict *ResourceConflictError
	if !errors.As(err, &conflict) || !errors.Is(err, ErrResourceConflict) || conflict.Reason != ConflictReasonHostMaintenance {
		t.Fatalf("admission error = %v, want host maintenance resource conflict", err)
	}
	if conflict.ConflictingJobID != "" || strings.Contains(conflict.Error(), "held by job") {
		t.Fatalf("external maintenance has a fictitious job owner: %#v", conflict)
	}
}

func TestHostMaintenanceExclusiveLockBlocksAdmissionBeforePersistence(t *testing.T) {
	s, path := hostMaintenanceService(t)
	command := hostMaintenanceProcess(t, path, true)
	input, err := command.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	output, err := command.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = input.Close(); _ = command.Wait() })
	ready := make([]byte, 1)
	if _, err := io.ReadFull(output, ready); err != nil || ready[0] != 'L' {
		t.Fatalf("external updater did not acquire its lock: %q, %v", ready, err)
	}
	_, err = s.Start(context.Background(), "demo", "up", "test")
	assertHostMaintenanceConflict(t, err)
	if jobs, err := s.ListActive(context.Background()); err != nil || len(jobs.Items) != 0 {
		t.Fatalf("blocked job was persisted: %+v, %v", jobs, err)
	}
	if len(s.resourcesByJob) != 0 || len(s.hostMaintenanceLeases) != 0 {
		t.Fatal("blocked admission retained resources")
	}
	_ = input.Close()
	if err := command.Wait(); err != nil {
		t.Fatal(err)
	}
	job, err := s.Start(context.Background(), "demo", "up", "test")
	if err != nil {
		t.Fatalf("admission after host maintenance: %v", err)
	}
	if _, err := s.FinishSucceeded(context.Background(), job); err != nil {
		t.Fatal(err)
	}
}

func TestHostMaintenanceLeaseLifetimeAndTerminalStates(t *testing.T) {
	finishes := map[string]func(*Service, store.Job) error{
		"succeeded": func(s *Service, job store.Job) error {
			_, err := s.FinishSucceeded(context.Background(), job)
			return err
		},
		"failed": func(s *Service, job store.Job) error {
			_, err := s.FinishFailed(context.Background(), job, "test", "test")
			return err
		},
		"cancelled": func(s *Service, job store.Job) error {
			_, err := s.FinishCancelled(context.Background(), job, "test", "test")
			return err
		},
		"timed_out": func(s *Service, job store.Job) error {
			_, err := s.FinishTimedOut(context.Background(), job, "test", "test")
			return err
		},
	}
	for name, finish := range finishes {
		t.Run(name, func(t *testing.T) {
			s, path := hostMaintenanceService(t)
			job, err := s.Start(context.Background(), "demo", "up", "test")
			if err != nil {
				t.Fatal(err)
			}
			before, err := os.Stat(path)
			if err != nil {
				t.Fatal(err)
			}
			flags, err := unix.FcntlInt(s.hostMaintenanceLeases[job.ID].Fd(), unix.F_GETFD, 0)
			if err != nil || flags&unix.FD_CLOEXEC == 0 {
				t.Fatalf("job lock could leak into child processes: flags=%d, %v", flags, err)
			}
			assertExternalHostLock(t, path, false)
			if err := finish(s, job); err != nil {
				t.Fatal(err)
			}
			assertExternalHostLock(t, path, true)
			if err := finish(s, job); err != nil {
				t.Fatalf("repeated terminal transition: %v", err)
			}
			s.unlockAll(job.ID)
			after, err := os.Stat(path)
			if err != nil || !os.SameFile(before, after) {
				t.Fatal("releasing jobs removed or replaced the shared lock inode")
			}
		})
	}
}

func TestHostMaintenanceCreateFailureReleasesLease(t *testing.T) {
	s, path := hostMaintenanceService(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := s.Start(ctx, "demo", "up", "test"); err == nil {
		t.Fatal("cancelled CreateJob unexpectedly succeeded")
	}
	assertExternalHostLock(t, path, true)
	if len(s.resourcesByJob) != 0 || len(s.hostMaintenanceLeases) != 0 {
		t.Fatal("failed CreateJob leaked resource or host locks")
	}
	job, err := s.Start(context.Background(), "demo", "up", "test")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.FinishSucceeded(ctx, job); err == nil {
		t.Fatal("cancelled terminal persistence unexpectedly succeeded")
	}
	assertExternalHostLock(t, path, false)
	if _, err := s.FinishSucceeded(context.Background(), job); err != nil {
		t.Fatal(err)
	}
	assertExternalHostLock(t, path, true)
}

func TestHostMaintenanceParentChildAndPhaseLeasesAreIndependent(t *testing.T) {
	for _, finishParentFirst := range []bool{false, true} {
		t.Run(map[bool]string{false: "child_first", true: "parent_first"}[finishParentFirst], func(t *testing.T) {
			s, path := hostMaintenanceService(t)
			ctx := context.Background()
			parent, err := s.StartWithResources(ctx, "", "update_stacks", "test", GlobalResource())
			if err != nil {
				t.Fatal(err)
			}
			repository := BackupRepositoryResource("repo")
			child, err := s.StartBackupForUpdate(ctx, parent.ID, "demo", repository)
			if err != nil {
				t.Fatal(err)
			}
			if s.hostMaintenanceLeases[parent.ID].Fd() == s.hostMaintenanceLeases[child.ID].Fd() {
				t.Fatal("parent and child share a descriptor")
			}
			if err := s.ReplaceResources(child.ID, repository); err != nil {
				t.Fatal(err)
			}
			assertExternalHostLock(t, path, false)
			first, last := child, parent
			if finishParentFirst {
				first, last = parent, child
			}
			if _, err := s.FinishSucceeded(ctx, first); err != nil {
				t.Fatal(err)
			}
			s.unlockAll(first.ID)
			assertExternalHostLock(t, path, false)
			if _, err := s.FinishSucceeded(ctx, last); err != nil {
				t.Fatal(err)
			}
			assertExternalHostLock(t, path, true)
		})
	}
}

func TestHostMaintenanceRebootMarker(t *testing.T) {
	bootID, err := currentHostBootID()
	if err != nil {
		t.Fatal(err)
	}
	stale := "00000000-0000-0000-0000-000000000000"
	if stale == bootID {
		stale = "11111111-1111-1111-1111-111111111111"
	}
	for _, test := range []struct {
		name, value     string
		allow, conflict bool
	}{
		{name: "current", value: bootID + "\n", conflict: true},
		{name: "current uppercase", value: strings.ToUpper(bootID) + "\n", conflict: true},
		{name: "stale", value: stale + "\n", allow: true},
		{name: "empty"},
		{name: "malformed", value: "broken\n"},
		{name: "missing newline", value: stale},
		{name: "trailing garbage", value: stale + "\nignored"},
		{name: "extra newline", value: stale + "\n\n"},
	} {
		t.Run(test.name, func(t *testing.T) {
			s, path := hostMaintenanceService(t)
			if err := os.WriteFile(path+".reboot", []byte(test.value), 0600); err != nil {
				t.Fatal(err)
			}
			job, err := s.Start(context.Background(), "demo", "up", "test")
			if test.allow {
				if err != nil {
					t.Fatal(err)
				}
				if _, err := s.FinishSucceeded(context.Background(), job); err != nil {
					t.Fatal(err)
				}
			} else if err == nil {
				t.Fatal("unsafe reboot marker allowed admission")
			} else if test.conflict {
				assertHostMaintenanceConflict(t, err)
			}
			assertExternalHostLock(t, path, true)
			value, err := os.ReadFile(path + ".reboot")
			if err != nil || string(value) != test.value {
				t.Fatal("job admission changed the root-owned marker")
			}
		})
	}
}

func TestHostMaintenanceRefusesUnsafePaths(t *testing.T) {
	for _, marker := range []bool{false, true} {
		for _, kind := range []string{"directory", "symlink", "fifo"} {
			t.Run(map[bool]string{false: "lock_", true: "marker_"}[marker]+kind, func(t *testing.T) {
				s, path := hostMaintenanceService(t)
				unsafePath := path
				if marker {
					unsafePath += ".reboot"
				} else if err := os.Remove(path); err != nil {
					t.Fatal(err)
				}
				var err error
				switch kind {
				case "directory":
					err = os.Mkdir(unsafePath, 0700)
				case "symlink":
					target := filepath.Join(t.TempDir(), "target")
					err = os.WriteFile(target, []byte("00000000-0000-0000-0000-000000000000\n"), 0600)
					if err == nil {
						err = os.Symlink(target, unsafePath)
					}
				case "fifo":
					err = unix.Mkfifo(unsafePath, 0600)
				}
				if err != nil {
					t.Fatal(err)
				}
				if _, err := s.Start(context.Background(), "demo", "up", "test"); err == nil {
					t.Fatal("unsafe path admitted a job")
				}
				if len(s.hostMaintenanceLeases) != 0 || len(s.resourcesByJob) != 0 {
					t.Fatal("unsafe path leaked job resources")
				}
				if marker {
					assertExternalHostLock(t, path, true)
				}
			})
		}
	}
}

func TestHostMaintenanceConfigurationCannotBypassActiveJobs(t *testing.T) {
	s, path := hostMaintenanceService(t)
	job, err := s.Start(context.Background(), "demo", "up", "test")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.SetHostMaintenanceLock(path); err != nil {
		t.Fatal(err)
	}
	if err := s.SetHostMaintenanceLock(""); err == nil {
		t.Fatal("active host gate was disabled")
	}
	if err := s.SetHostMaintenanceLock(path + ".other"); err == nil {
		t.Fatal("active jobs were moved to another lock inode")
	}
	assertExternalHostLock(t, path, false)
	if _, err := s.FinishSucceeded(context.Background(), job); err != nil {
		t.Fatal(err)
	}
	if err := s.SetHostMaintenanceLock(""); err != nil {
		t.Fatal(err)
	}
}

func TestHostMaintenanceInitializesBeforeJobsWithoutBlockingApplicationStartup(t *testing.T) {
	s, path := hostMaintenanceService(t)
	info, err := os.Stat(path)
	if err != nil || !info.Mode().IsRegular() {
		t.Fatalf("initial configuration did not create a regular lock file: %v", err)
	}
	file, err := openHostMaintenanceFile(path, false)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if err := unix.Flock(int(file.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	other := NewService(openJobsTestStore(t))
	if err := other.SetHostMaintenanceLock(path); err != nil {
		t.Fatalf("app initialization blocked while its package updater owns EX: %v", err)
	}
	_, err = s.Start(context.Background(), "demo", "up", "test")
	assertHostMaintenanceConflict(t, err)
	after, err := os.Stat(path)
	if err != nil || !os.SameFile(info, after) {
		t.Fatal("application initialization replaced the updater's locked inode")
	}
}

func TestHostMaintenanceMissingLockDoesNotBypassLockedInode(t *testing.T) {
	s, path := hostMaintenanceService(t)
	file, err := openHostMaintenanceFile(path, false)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if err := unix.Flock(int(file.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	// Simulate accidental external cleanup while an updater owns the inode.
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Start(context.Background(), "demo", "up", "test"); err == nil {
		t.Fatal("missing lock allowed admission alongside the exclusive owner")
	}
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("admission recreated the locked inode: %v", err)
	}
	if active, err := s.ListActive(context.Background()); err != nil || len(active.Items) != 0 {
		t.Fatalf("missing lock persisted a job: %+v, %v", active, err)
	}
}

func TestHostMaintenanceDetachedLeaseRequiresExplicitAbsolutePath(t *testing.T) {
	for _, path := range []string{"", "host-maintenance.lock"} {
		if lease, err := AcquireHostMaintenanceLease(path); err == nil || lease != nil {
			t.Fatalf("detached helper accepted implicit lock path %q: %v", path, err)
		}
	}
}
