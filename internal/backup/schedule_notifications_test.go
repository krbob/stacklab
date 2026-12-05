package backup

import (
	"context"
	"errors"
	"testing"
	"time"

	"stacklab/internal/jobs"
)

func TestMaintenanceAdmissionGracePersistsAndHandoffRetries(t *testing.T) {
	s, _, _ := newTestService(t)
	ctx := context.Background()
	now := time.Now().UTC()
	s.now = func() time.Time { return now }
	due := now.Add(-time.Hour)
	s.observeMaintenanceAdmissionFailure(ctx, "repo", "backup_check", due, jobs.ErrResourceConflict)
	// Recreate the service to prove neither the original deadline nor grace resets.
	s = NewService(s.cfg, s.jobs, s.capture)
	s.now = func() time.Time { return now }
	calls := 0
	s.SetScheduleFailureNotifier(func(_ context.Context, key string, slot time.Time, reason string) error {
		calls++
		if key != "backup_check:repo" || !slot.Equal(due) || reason != "repository_busy" {
			t.Fatalf("wrong failure %s %v %s", key, slot, reason)
		}
		return errors.New("queue unavailable")
	})
	now = now.Add(59 * time.Minute)
	s.observeMaintenanceAdmissionFailure(ctx, "repo", "backup_check", due.Add(time.Hour), jobs.ErrResourceConflict)
	if calls != 0 {
		t.Fatal("temporary reservation conflict paged")
	}
	now = now.Add(time.Minute)
	s.observeMaintenanceAdmissionFailure(ctx, "repo", "backup_check", due.Add(time.Hour), jobs.ErrResourceConflict)
	if calls != 1 {
		t.Fatal("overdue repository check not reported")
	}
	s.SetScheduleFailureNotifier(func(context.Context, string, time.Time, string) error { calls++; return nil })
	s.observeMaintenanceAdmissionFailure(ctx, "repo", "backup_check", due.Add(time.Hour), jobs.ErrResourceConflict)
	s.observeMaintenanceAdmissionFailure(ctx, "repo", "backup_check", due.Add(time.Hour), jobs.ErrResourceConflict)
	if calls != 2 {
		t.Fatalf("handoff retries=%d", calls)
	}
}
