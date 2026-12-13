package main

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
	"stacklab/internal/atomicfile"
	"stacklab/internal/hosts"
	"stacklab/internal/limitedio"
)

const stateDir = "/var/lib/stacklab-hosts"

type backup struct {
	After  string `json:"after"`
	Before string `json:"before"`
}

func main() {
	if len(os.Args) != 2 || os.Geteuid() != 0 {
		os.Exit(2)
	}
	status, err := run(os.Args[1], os.Stdin, hosts.Path, stateDir)
	if errors.Is(err, hosts.ErrConflict) {
		status.Conflict = true
	} else if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	if err := json.NewEncoder(os.Stdout).Encode(status); err != nil {
		os.Exit(1)
	}
}

func run(action string, input io.Reader, path, dir string) (hosts.Status, error) {
	var status hosts.Status
	var change hosts.Change
	switch action {
	case "apply":
		data, err := io.ReadAll(io.LimitReader(input, 2<<20))
		if err != nil || len(data) >= 2<<20 || json.Unmarshal(data, &change) != nil {
			return status, hosts.ErrInvalid
		}
	case "status":
	default:
		return status, hosts.ErrInvalid
	}
	if err := os.Mkdir(dir, 0700); err != nil && !os.IsExist(err) {
		return status, err
	}
	info, err := os.Lstat(dir)
	if err != nil || !info.IsDir() || info.Mode().Perm() != 0700 {
		return status, errors.New("invalid hosts backup directory")
	}
	var stat unix.Stat_t
	if err := unix.Stat(dir, &stat); err != nil || int(stat.Uid) != os.Geteuid() {
		return status, errors.New("unexpected hosts backup directory owner")
	}
	lock, err := os.Open(dir)
	if err != nil {
		return status, err
	}
	defer lock.Close()
	if err := unix.Flock(int(lock.Fd()), unix.LOCK_EX); err != nil {
		return status, err
	}
	current, err := hosts.Read(path)
	if err != nil {
		return status, err
	}
	revision := hosts.Hash(current.Current)
	backupPath := filepath.Join(dir, "previous.json")
	pendingPath := filepath.Join(dir, "pending.json")
	// A crash can leave a durable backup pending between the two renames.
	// Promote it only if the corresponding hosts update actually landed.
	if b, err := readBackup(pendingPath); err != nil {
		return status, err
	} else if b != nil && b.After == revision {
		if err := os.Rename(pendingPath, backupPath); err != nil {
			return status, err
		}
		if err := atomicfile.SyncDir(dir); err != nil {
			return status, err
		}
	}
	if action == "status" || change.Restore {
		b, err := readBackup(backupPath)
		if err != nil {
			return status, err
		}
		if b != nil && b.After == revision {
			status.Previous = &b.Before
		}
	}
	if action == "status" {
		return status, nil
	}
	if revision != change.Expected {
		return status, hosts.ErrConflict
	}
	next, err := current.Plan(change.Edit, status.Previous)
	if err != nil {
		return status, err
	}
	if hosts.Hash(next.Current) != change.Target || current.Current == next.Current {
		return status, hosts.ErrConflict
	}
	data, err := json.Marshal(backup{After: change.Target, Before: current.Current})
	if err != nil {
		return status, err
	}
	staged, err := atomicfile.StageString(path, next.Current, ".stacklab-hosts-*")
	if err != nil {
		return status, err
	}
	defer os.Remove(staged)
	if err := atomicfile.WriteBytesMode(pendingPath, data, ".backup-*", 0600); err != nil {
		return status, err
	}
	latest, err := hosts.Read(path)
	if err != nil || latest.Current != current.Current {
		_ = os.Remove(pendingPath)
		return status, hosts.ErrConflict
	}
	if err := os.Rename(staged, path); err != nil {
		_ = os.Remove(pendingPath)
		return status, err
	}
	if err := atomicfile.SyncDir(filepath.Dir(path)); err != nil {
		return status, err
	}
	if err := os.Rename(pendingPath, backupPath); err != nil {
		return status, err
	}
	return hosts.Status{}, atomicfile.SyncDir(dir)
}

func readBackup(path string) (*backup, error) {
	data, err := limitedio.ReadFile(path, 2<<20)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var b backup
	if err := json.Unmarshal(data, &b); err != nil {
		return nil, err
	}
	return &b, nil
}
