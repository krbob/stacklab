package scheduler

import (
	"context"
	"errors"
	"testing"
	"time"

	"stacklab/internal/jobs"
	"stacklab/internal/store"
)

func TestScheduleFailureHandoffSurvivesRestartAndDoesNotDuplicateJobs(t *testing.T) {
	ctx := context.Background()
	db := openSchedulerTestStore(t)
	at := time.Now().UTC()
	clock := newManualClock(at)
	s := newServiceWithClock(db, &fakeRunner{}, &fakeStackLister{}, clock, time.UTC)
	calls := 0
	s.SetFailureNotifier(func(context.Context, string, time.Time, string) error {
		calls++
		return errors.New("queue unavailable")
	})
	s.finalizeScheduledRun(ctx, "update", at, store.Job{}, errors.New("admission failed"))
	state, err := s.loadRuntimeState(ctx)
	if err != nil || !state.Update.NotificationPending || calls != 1 {
		t.Fatalf("pending: %+v %d %v", state, calls, err)
	}
	s = newServiceWithClock(db, &fakeRunner{}, &fakeStackLister{}, clock, time.UTC)
	s.SetFailureNotifier(func(_ context.Context, key string, due time.Time, reason string) error {
		calls++
		if key != "maintenance_update" || !due.Equal(at) || reason != "admission_failed" {
			t.Fatalf("wrong scope %s %v %s", key, due, reason)
		}
		return nil
	})
	s.deliverPendingFailures(ctx)
	s.deliverPendingFailures(ctx)
	if calls != 2 {
		t.Fatalf("replay count=%d", calls)
	}
	s.finalizeScheduledRun(ctx, "update", at.Add(time.Hour), store.Job{ID: "existing", State: "failed"}, errors.New("job already owns failure"))
	if calls != 2 {
		t.Fatal("job failure generated duplicate schedule failure")
	}
}

func TestScheduleSingleResourceConflictStaysQuiet(t *testing.T) {
	ctx := context.Background()
	db := openSchedulerTestStore(t)
	at := time.Now().UTC()
	s := newServiceWithClock(db, &fakeRunner{}, &fakeStackLister{}, newManualClock(at), time.UTC)
	calls := 0
	s.SetFailureNotifier(func(_ context.Context, _ string, _ time.Time, reason string) error {
		calls++
		if reason != "repeated_resource_conflict" {
			t.Fatal(reason)
		}
		return nil
	})
	s.finalizeScheduledRun(ctx, "update", at, store.Job{}, jobs.ErrResourceConflict)
	if calls != 0 {
		t.Fatal("single ordinary conflict paged")
	}
	s.finalizeScheduledRun(ctx, "update", at.Add(24*time.Hour), store.Job{}, jobs.ErrResourceConflict)
	if calls != 1 {
		t.Fatalf("repeated conflict count=%d", calls)
	}
}
