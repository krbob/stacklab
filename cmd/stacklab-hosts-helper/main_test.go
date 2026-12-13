package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"stacklab/internal/hosts"
)

func TestApplyAndRestore(t *testing.T) {
	dir := t.TempDir()
	path, backupDir := filepath.Join(dir, "hosts"), filepath.Join(dir, "state")
	original := "127.0.0.1 localhost\n192.0.2.1 s3.example.org # OVH"
	if err := os.WriteFile(path, []byte(original), 0640); err != nil {
		t.Fatal(err)
	}
	apply := func(c hosts.Change) error {
		data, _ := json.Marshal(c)
		_, err := run("apply", bytes.NewReader(data), path, backupDir)
		return err
	}
	change := hosts.Change{Expected: hosts.Hash(original), Edit: hosts.Edit{Move: []int{2}}}
	if err := apply(change); !errors.Is(err, hosts.ErrConflict) {
		t.Fatal("missing target", err)
	}
	f, _ := hosts.Parse(original)
	next, _ := f.Plan(change.Edit, nil)
	change.Target = hosts.Hash(next.Current)
	if err := apply(change); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0640 {
		t.Fatal("metadata", err)
	}
	// Simulate interrupted backup promotion after the hosts rename.
	if err := os.Rename(filepath.Join(backupDir, "previous.json"), filepath.Join(backupDir, "pending.json")); err != nil {
		t.Fatal(err)
	}
	status, err := run("status", nil, path, backupDir)
	if err != nil || status.Previous == nil || *status.Previous != original {
		t.Fatal("backup", err)
	}
	if err := apply(change); !errors.Is(err, hosts.ErrConflict) {
		t.Fatal("stale request", err)
	}
	restore := hosts.Change{Expected: change.Target, Target: change.Expected, Edit: hosts.Edit{Restore: true}}
	if err := apply(restore); err != nil {
		t.Fatal("restore", err)
	}
	restored, _ := os.ReadFile(path)
	if string(restored) != original {
		t.Fatalf("restore = %q", restored)
	}
	if err := os.WriteFile(path, []byte("# external\n"), 0640); err != nil {
		t.Fatal(err)
	}
	status, err = run("status", nil, path, backupDir)
	if err != nil || status.Previous != nil {
		t.Fatal("stale backup", err)
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(path, link); err != nil {
		t.Fatal(err)
	}
	if _, err := run("status", nil, link, backupDir); err == nil {
		t.Fatal("followed symlink")
	}
}
