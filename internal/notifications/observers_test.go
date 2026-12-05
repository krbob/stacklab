package notifications

import (
	"context"
	"errors"
	"testing"
	"time"

	"stacklab/internal/stacks"
	"stacklab/internal/store"
)

type observerInspector struct {
	detail      stacks.StackDetailResponse
	unavailable bool
}

func (f *observerInspector) List(context.Context, stacks.ListQuery) (stacks.StackListResponse, error) {
	return stacks.StackListResponse{Items: []stacks.StackListItem{{StackHeader: stacks.StackHeader{ID: "app"}}}}, nil
}
func (f *observerInspector) Get(context.Context, string) (stacks.StackDetailResponse, error) {
	if f.unavailable {
		return stacks.StackDetailResponse{}, errors.New("offline")
	}
	return f.detail, nil
}

func newObserverService(t *testing.T, now *time.Time) (*Service, *store.Store) {
	t.Helper()
	db := openNotificationTestStore(t)
	s := NewService(db, nil)
	s.durable = db
	s.now = func() time.Time { return *now }
	settings := defaultSettings()
	settings.Channels.Webhook = WebhookSettings{Enabled: true, URL: "https://hooks.example.test/stacklab"}
	settings.Events.RuntimeHealthDegraded = true
	settings.Events.RuntimeHealthRecovered = boolPtr(true)
	settings.Events.HostRebooted = boolPtr(true)
	settings.Events.BackupProtection = boolPtr(true)
	if err := s.saveSettings(context.Background(), settings); err != nil {
		t.Fatal(err)
	}
	return s, db
}

func TestRuntimeIncidentPersistsGraceAndRequiresPositiveRecovery(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	now := time.Now().UTC().Truncate(time.Millisecond)
	s, db := newObserverService(t, &now)
	reader := &observerInspector{detail: runtimeHealthStack("app", 1, 0)}
	s.SetStackInspector(reader)
	if err := s.observeRuntimeIncidents(ctx); err != nil {
		t.Fatal(err)
	}
	now = now.Add(90 * time.Second)
	// Process restart must preserve the initial grace timestamp/generation.
	s = NewService(db, nil)
	s.durable = db
	s.now = func() time.Time { return now }
	s.SetStackInspector(reader)
	if err := s.observeRuntimeIncidents(ctx); err != nil {
		t.Fatal(err)
	}
	if rows, err := db.ListNotificationDeliveries(ctx, store.NotificationDeliveryQuery{}); err != nil || len(rows) != 0 {
		t.Fatalf("fired before grace: %+v %v", rows, err)
	}
	now = now.Add(30 * time.Second)
	if err := s.observeRuntimeIncidents(ctx); err != nil {
		t.Fatal(err)
	}
	claimed, err := db.ClaimNotificationDeliveries(ctx, now, time.Minute, 10)
	if err != nil || len(claimed) != 1 {
		t.Fatalf("missing firing: %+v %v", claimed, err)
	}
	if _, err := db.FinishNotificationDelivery(ctx, claimed[0].ID, claimed[0].LeaseToken, store.NotificationDeliveryResult{State: "accepted"}, now); err != nil {
		t.Fatal(err)
	}
	reader.detail = runtimeHealthHealthyStack("app")
	now = now.Add(30 * time.Second)
	if err := s.observeRuntimeIncidents(ctx); err != nil {
		t.Fatal(err)
	}
	reader.unavailable = true
	now = now.Add(30 * time.Second)
	if err := s.observeRuntimeIncidents(ctx); err != nil {
		t.Fatal(err)
	}
	reader.unavailable = false
	now = now.Add(30 * time.Second)
	if err := s.observeRuntimeIncidents(ctx); err != nil {
		t.Fatal(err)
	}
	if rows, err := db.ListNotificationDeliveries(ctx, store.NotificationDeliveryQuery{}); err != nil || len(rows) != 1 {
		t.Fatalf("unknown counted as healthy: %+v %v", rows, err)
	}
	now = now.Add(30 * time.Second)
	if err := s.observeRuntimeIncidents(ctx); err != nil {
		t.Fatal(err)
	}
	rows, err := db.ListNotificationDeliveries(ctx, store.NotificationDeliveryQuery{})
	if err != nil || len(rows) != 2 || rows[0].Event.Transition != "resolved" || rows[0].Event.IncidentID != claimed[0].Event.IncidentID {
		t.Fatalf("recovery pairing: %+v %v", rows, err)
	}
	// The next recurrence must have a fresh generation, despite identical counts.
	reader.detail = runtimeHealthStack("app", 1, 0)
	now = now.Add(30 * time.Second)
	if err := s.observeRuntimeIncidents(ctx); err != nil {
		t.Fatal(err)
	}
	now = now.Add(2 * time.Minute)
	if err := s.observeRuntimeIncidents(ctx); err != nil {
		t.Fatal(err)
	}
	rows, err = db.ListNotificationDeliveries(ctx, store.NotificationDeliveryQuery{})
	if err != nil || len(rows) != 3 || rows[0].Event.IncidentID == claimed[0].Event.IncidentID {
		t.Fatalf("recurrence lost: %+v %v", rows, err)
	}
}

func TestRuntimeMaintenanceAndInactiveTargetsDoNotCreateIncidents(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	now := time.Now().UTC()
	s, db := newObserverService(t, &now)
	reader := &observerInspector{detail: runtimeHealthStack("app", 1, 0)}
	s.SetStackInspector(reader)
	job := store.Job{ID: "update", Action: "update_stacks", State: "running", RequestedAt: now, Workflow: &store.JobWorkflow{Steps: []store.JobWorkflowStep{{TargetStackID: "app", Action: "up", State: "running"}}}}
	if err := db.CreateJob(ctx, job); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < 3; i++ {
		if err := s.observeRuntimeIncidents(ctx); err != nil {
			t.Fatal(err)
		}
		now = now.Add(time.Minute)
	}
	if rows, err := db.ListNotificationDeliveries(ctx, store.NotificationDeliveryQuery{}); err != nil || len(rows) != 0 {
		t.Fatalf("planned update paged: %+v %v", rows, err)
	}
	reader.detail.Stack.RuntimeState = stacks.RuntimeStateStopped
	reader.detail.Stack.LastAction = &stacks.LastAction{Action: "stop", Result: "succeeded"}
	now = now.Add(time.Hour)
	for i := 0; i < 3; i++ {
		if err := s.observeRuntimeIncidents(ctx); err != nil {
			t.Fatal(err)
		}
		now = now.Add(time.Minute)
	}
	if rows, err := db.ListNotificationDeliveries(ctx, store.NotificationDeliveryQuery{}); err != nil || len(rows) != 0 {
		t.Fatalf("inactive stack paged: %+v %v", rows, err)
	}
}

func TestBootObservationFirstStartProcessRestartAndGrace(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	now := time.Now().UTC()
	s, db := newObserverService(t, &now)
	boot := "first"
	s.readBootID = func() (string, error) { return boot, nil }
	if err := s.observeBoot(ctx); err != nil {
		t.Fatal(err)
	}
	boot = "second"
	now = now.Add(time.Minute)
	if err := s.observeBoot(ctx); err != nil {
		t.Fatal(err)
	}
	s = NewService(db, nil)
	s.durable = db
	s.now = func() time.Time { return now }
	s.readBootID = func() (string, error) { return boot, nil }
	now = now.Add(119 * time.Second)
	if err := s.observeBoot(ctx); err != nil {
		t.Fatal(err)
	}
	if rows, err := db.ListNotificationDeliveries(ctx, store.NotificationDeliveryQuery{}); err != nil || len(rows) != 0 {
		t.Fatalf("boot before grace: %+v %v", rows, err)
	}
	now = now.Add(time.Second)
	if err := s.observeBoot(ctx); err != nil {
		t.Fatal(err)
	}
	if err := s.observeBoot(ctx); err != nil {
		t.Fatal(err)
	}
	rows, err := db.ListNotificationDeliveries(ctx, store.NotificationDeliveryQuery{})
	if err != nil || len(rows) != 1 || rows[0].Event.Type != "host_rebooted" {
		t.Fatalf("boot dedup: %+v %v", rows, err)
	}
}

func TestBackupProtectionIndependentToggleDurablePairingAndPauseRecurrence(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	now := time.Now().UTC()
	s, db := newObserverService(t, &now)
	settings, err := s.loadSettings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	settings.Events.JobFailed = false
	if err := s.saveSettings(ctx, settings); err != nil {
		t.Fatal(err)
	}
	due := now.Add(-time.Hour)
	backup := BackupSummary{PlanID: "p", PlanName: "Data", DestinationID: "d", DestinationName: "NAS", DueAt: &due}
	for i := 0; i < 2; i++ {
		if err := s.DispatchBackupProtection(ctx, "backup_copy_overdue", backup); err != nil {
			t.Fatal(err)
		}
	}
	claimed, err := db.ClaimNotificationDeliveries(ctx, now, time.Minute, 10)
	if err != nil || len(claimed) != 1 {
		t.Fatalf("toggle/dedup: %+v %v", claimed, err)
	}
	if _, err := db.FinishNotificationDelivery(ctx, claimed[0].ID, claimed[0].LeaseToken, store.NotificationDeliveryResult{State: "accepted"}, now); err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Second)
	if err := s.DispatchBackupProtection(ctx, "backup_copy_resolved", backup); err != nil {
		t.Fatal(err)
	}
	rows, err := db.ListNotificationDeliveries(ctx, store.NotificationDeliveryQuery{})
	if err != nil || len(rows) != 2 || rows[0].Event.IncidentID != claimed[0].Event.IncidentID {
		t.Fatalf("backup recovery: %+v %v", rows, err)
	}
	pause := BackupSummary{PauseReasons: []string{"service_recovery_required"}}
	if err := s.DispatchBackupProtection(ctx, "backup_protection_paused", pause); err != nil {
		t.Fatal(err)
	}
	if err := s.DispatchBackupProtection(ctx, "backup_protection_resumed", pause); err != nil {
		t.Fatal(err)
	}
	now = now.Add(time.Minute)
	if err := s.DispatchBackupProtection(ctx, "backup_protection_paused", pause); err != nil {
		t.Fatal(err)
	}
	rows, err = db.ListNotificationDeliveries(ctx, store.NotificationDeliveryQuery{})
	if err != nil {
		t.Fatal(err)
	}
	ids := map[string]bool{}
	for _, row := range rows {
		if row.Event.Type == "backup_protection_paused" {
			ids[row.Event.IncidentID] = true
		}
	}
	if len(ids) != 2 {
		t.Fatalf("pause recurrence lost: %+v", rows)
	}
}
