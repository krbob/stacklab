package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"syscall"
	"time"

	"stacklab/internal/config"
	"stacklab/internal/jobs"
	"stacklab/internal/stacks"
	"stacklab/internal/store"
)

// Run before upgrading Compose, while its hashes still verify the deployment.
// This acquires the same exclusion lease as host package maintenance and jobs.
func verifyDeployedConfiguration(ids []string) int {
	checkOnly := len(ids) > 0 && ids[0] == "--check"
	if checkOnly {
		ids = ids[1:]
	}
	if len(ids) == 0 {
		fmt.Fprintln(os.Stderr, "usage: stacklab verify-deployed-config [--check] STACK [STACK...]")
		return 2
	}
	for _, id := range ids {
		if !stacks.IsValidStackID(id) {
			fmt.Fprintln(os.Stderr, "invalid stack ID")
			return 2
		}
	}
	cfg := config.Load()
	lease, err := jobs.AcquireHostMaintenanceLease(filepath.Join(cfg.DataDir, "host-maintenance.lock"))
	if err != nil {
		fmt.Fprintln(os.Stderr, "cannot acquire host maintenance lease:", err)
		return 1
	}
	defer lease.Close()
	// Jobs hold shared leases; upgrade to an exclusive lease before observing
	// and persisting evidence. Never race a deployment or package replacement.
	if err := syscall.Flock(int(lease.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		fmt.Fprintln(os.Stderr, "another job or host maintenance operation is active")
		return 1
	}
	db, err := store.Open(cfg.DatabasePath)
	if err != nil {
		fmt.Fprintln(os.Stderr, "cannot open Stacklab database")
		return 1
	}
	defer db.Close()
	reader := stacks.NewServiceReader(cfg, nil)
	reader.AttachStore(db)
	result := 0
	for _, id := range ids {
		ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
		if checkOnly {
			eligibility, err := reader.ReviewMaintenanceRollbackEligibility(ctx, id, nil)
			cancel()
			if err != nil {
				fmt.Fprintf(os.Stderr, "%s: could not check recovery eligibility\n", id)
				result = 1
				continue
			}
			var names []string
			for name := range eligibility {
				names = append(names, name)
			}
			slices.Sort(names)
			for _, name := range names {
				fmt.Printf("%s/%s: eligible=%t reasons=%v\n", id, name, eligibility[name].Eligible, eligibility[name].Reasons)
			}
			continue
		}
		names, err := reader.RecordMaintenanceConfiguration(ctx, id, nil)
		cancel()
		if err != nil {
			fmt.Fprintf(os.Stderr, "%s: could not verify deployed configuration\n", id)
			result = 1
			continue
		}
		fmt.Printf("%s: recorded %d verified services: %v\n", id, len(names), names)
	}
	return result
}
