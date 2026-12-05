package notifications

import (
	"context"
	"testing"
	"time"

	"stacklab/internal/stacks"
	"stacklab/internal/store"
)

func TestPostUpdatePreservedInactiveTargetsDoNotCreateHealthFailures(t *testing.T) {
	s := NewService(openNotificationTestStore(t), nil)
	s.SetStackInspector(fakeStackInspector{items: map[string]stacks.StackDetailResponse{}})
	for _, steps := range [][]store.JobWorkflowStep{
		{{Action: "pull", State: "succeeded", TargetStackID: "inactive"}, {Action: "preserve_inactive", State: "succeeded", TargetStackID: "inactive"}},
		{{Action: "up", State: "skipped", TargetStackID: "inactive"}},
		{{Action: "verify_after", State: "skipped", TargetStackID: "inactive"}},
	} {
		failures, err := s.inspectPostUpdateFailures(context.Background(), store.Job{StackID: "inactive", Workflow: &store.JobWorkflow{Steps: steps}})
		if err != nil || len(failures) != 0 {
			t.Fatalf("intentionally inactive target produced false alarm: %+v %v", failures, err)
		}
	}
}

func TestSuccessfulPullRetryDoesNotHideRealJobWarnings(t *testing.T) {
	db := openNotificationTestStore(t)
	s := NewService(db, nil)
	now := time.Now()
	job := store.Job{ID: "recovered-pull", Action: "update_stacks", State: "succeeded", RequestedAt: now, FinishedAt: &now}
	if err := db.CreateJob(context.Background(), job); err != nil {
		t.Fatal(err)
	}
	if err := db.CreateJobEvent(context.Background(), store.JobEvent{JobID: job.ID, Sequence: 1, Event: "job_warning", Message: "temporary registry error; retrying in 1s", Step: &store.JobEventStep{Action: "pull"}, Timestamp: now}); err != nil {
		t.Fatal(err)
	}
	settings := defaultSettings()
	settings.Events = EventToggles{JobSucceededWithWarnings: true}
	if _, notify, err := s.buildJobPayload(context.Background(), job, settings); err != nil || notify {
		t.Fatalf("successful retry alone triggered warning: notify=%v err=%v", notify, err)
	}
	if err := db.CreateJobEvent(context.Background(), store.JobEvent{JobID: job.ID, Sequence: 2, Event: "job_warning", Message: "post-update check requires review", Step: &store.JobEventStep{Action: "verify_after"}, Timestamp: now}); err != nil {
		t.Fatal(err)
	}
	payload, notify, err := s.buildJobPayload(context.Background(), job, settings)
	if err != nil || !notify || payload.Event != "job_succeeded_with_warnings" || payload.WarningCount != 1 {
		t.Fatalf("genuine warning was hidden: %+v notify=%v err=%v", payload, notify, err)
	}
}
