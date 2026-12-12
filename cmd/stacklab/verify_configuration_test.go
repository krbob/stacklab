package main

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

func TestVerifyDeployedConfigurationRequiresExplicitStacks(t *testing.T) {
	for _, args := range [][]string{nil, {"--check"}, {"../outside"}} {
		if got := verifyDeployedConfiguration(args); got != 2 {
			t.Fatalf("invalid invocation returned %d", got)
		}
	}
}

func TestVerifyDeployedConfigurationExcludesActiveJobs(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("STACKLAB_DATA_DIR", dir)
	t.Setenv("STACKLAB_DATABASE_PATH", filepath.Join(dir, "must-not-exist.db"))
	lock, err := os.OpenFile(filepath.Join(dir, "host-maintenance.lock"), os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		t.Fatal(err)
	}
	defer lock.Close()
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_SH|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	if got := verifyDeployedConfiguration([]string{"demo"}); got != 1 {
		t.Fatalf("active job did not block capture: %d", got)
	}
	if _, err := os.Stat(filepath.Join(dir, "must-not-exist.db")); !os.IsNotExist(err) {
		t.Fatal("database was opened before exclusive lease")
	}
}
