//go:build linux || darwin

package main

import (
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/sys/unix"
	"stacklab/internal/config"
)

func TestApplicationStartsWhilePackageUpdaterOwnsHostMaintenanceLock(t *testing.T) {
	dir := t.TempDir()
	dataDir := filepath.Join(dir, "var")
	if err := os.Mkdir(dataDir, 0700); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dataDir, "host-maintenance.lock")
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDONLY, 0600)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if err := unix.Flock(int(file.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	// Even unavailable reboot evidence must gate jobs, not application startup:
	// postinst restarts the application before the updater releases its lease.
	if err := os.WriteFile(path+".reboot", []byte("not valid boot evidence\n"), 0644); err != nil {
		t.Fatal(err)
	}
	before, err := file.Stat()
	if err != nil {
		t.Fatal(err)
	}
	cfg := config.Config{
		RootDir: filepath.Join(dir, "root"), DataDir: dataDir,
		DatabasePath: filepath.Join(dataDir, "stacklab.db"), FrontendDistDir: filepath.Join(dir, "frontend"),
		BootstrapPassword: "test-password", SessionCookieName: "stacklab_session",
		SessionIdleTimeout: 30 * time.Minute, SessionAbsoluteLifetime: 24 * time.Hour,
	}
	app, err := newApplication(context.Background(), cfg, slog.New(slog.NewTextHandler(io.Discard, nil)))
	if err != nil {
		t.Fatalf("package maintenance prevented application startup: %v", err)
	}
	t.Cleanup(func() { _ = app.Shutdown(context.Background()) })
	after, err := os.Stat(path)
	if err != nil || !os.SameFile(before, after) {
		t.Fatal("application startup replaced the host updater's locked inode")
	}
}
