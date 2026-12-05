package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func notificationTestEvent(id string, at time.Time) NotificationEvent {
	return NotificationEvent{ID: id, SourceKey: id, Type: "job.failed", Category: "jobs", Severity: "error", Summary: "Operation needs attention", PayloadJSON: `{"event":"job_failed"}`, OccurredAt: at, CreatedAt: at}
}

func TestNotificationTerminalSourceIsAtomicAndCoversDirectUpdate(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openTestStore(t)
	at := time.Now().UTC()
	job := Job{ID: "terminal", State: "running", Action: "update_stacks", RequestedAt: at, RequestedBy: "test"}
	insertJob(t, s, job)
	if _, err := s.db.ExecContext(ctx, `CREATE TRIGGER reject_notification BEFORE INSERT ON notification_sources BEGIN SELECT RAISE(ABORT,'injected outbox failure'); END;`); err != nil {
		t.Fatal(err)
	}
	job.State = "failed"
	job.FinishedAt = &at
	events := []JobEvent{{JobID: job.ID, State: job.State, Event: "job_finished", Timestamp: at}}
	if updated, _, err := s.TransitionJobWithEvents(ctx, job, []string{"running"}, events); err == nil || updated {
		t.Fatalf("terminal transition bypassed source failure: %v %v", updated, err)
	}
	stored, err := s.JobByID(ctx, job.ID)
	if err != nil || stored.State != "running" {
		t.Fatalf("terminal transition not rolled back: %+v %v", stored, err)
	}
	if _, err := s.db.ExecContext(ctx, `DROP TRIGGER reject_notification`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db.ExecContext(ctx, `CREATE TRIGGER reject_finished BEFORE INSERT ON job_events WHEN NEW.event='job_finished' BEGIN SELECT RAISE(FAIL,'injected terminal event failure'); END;`); err != nil {
		t.Fatal(err)
	}
	if updated, _, err := s.TransitionJobWithEvents(ctx, job, []string{"running"}, events); err == nil || updated {
		t.Fatalf("expected terminal event failure: %v %v", updated, err)
	}
	if sources, err := s.PendingNotificationSources(ctx, 10); err != nil || len(sources) != 0 {
		t.Fatalf("rolled-back job left a source marker: %+v %v", sources, err)
	}
	if _, err := s.db.ExecContext(ctx, `DROP TRIGGER reject_finished`); err != nil {
		t.Fatal(err)
	}
	if updated, _, err := s.TransitionJobWithEvents(ctx, job, []string{"running"}, events); err != nil || !updated {
		t.Fatalf("transition: %v %v", updated, err)
	}
	if err := s.UpdateJob(ctx, job); err != nil {
		t.Fatal(err)
	}
	helper := Job{ID: "helper", State: "running", Action: "self_update_stacklab", RequestedAt: at, RequestedBy: "test"}
	insertJob(t, s, helper)
	helper.State = "succeeded"
	helper.FinishedAt = &at
	if err := s.UpdateJob(ctx, helper); err != nil {
		t.Fatal(err)
	}
	sources, err := s.PendingNotificationSources(ctx, 10)
	if err != nil || len(sources) != 2 {
		t.Fatalf("sources=%+v err=%v", sources, err)
	}
}

func TestNotificationMigrationDoesNotReplayHistoricalJobs(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "stacklab.db")
	db, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	if err := ensureSchemaMigrationsTable(ctx, db); err != nil {
		t.Fatal(err)
	}
	for _, migration := range schemaMigrations[:6] {
		if err := applySchemaMigration(ctx, db, migration); err != nil {
			t.Fatal(err)
		}
	}
	old := &Store{db: db}
	at := time.Now().UTC()
	insertJob(t, old, Job{ID: "old-failure", State: "failed", Action: "up", RequestedAt: at, FinishedAt: &at})
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	sources, err := s.PendingNotificationSources(ctx, 100)
	if err != nil || len(sources) != 0 {
		t.Fatalf("historical jobs replayed: %+v %v", sources, err)
	}
}

func TestNotificationEnqueueReplayDoesNotAddRecipients(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openTestStore(t)
	at := time.Now().UTC()
	job := Job{ID: "source", State: "running", Action: "up", RequestedAt: at}
	insertJob(t, s, job)
	job.State = "failed"
	job.FinishedAt = &at
	if err := s.UpdateJob(ctx, job); err != nil {
		t.Fatal(err)
	}
	event := notificationTestEvent("evt", at)
	if inserted, err := s.EnqueueNotification(ctx, event, []NotificationTarget{{ID: "webhook", Channel: "webhook"}}, at.Add(time.Hour), "job:source"); err != nil || !inserted {
		t.Fatalf("enqueue: %v %v", inserted, err)
	}
	event.ID = "different-id"
	event.Summary = "must not rewrite history"
	if inserted, err := s.EnqueueNotification(ctx, event, []NotificationTarget{{ID: "new-target", Channel: "telegram"}}, at.Add(time.Hour), "job:source"); err != nil || inserted {
		t.Fatalf("replay: %v %v", inserted, err)
	}
	rows, err := s.ListNotificationDeliveries(ctx, NotificationDeliveryQuery{})
	if err != nil || len(rows) != 1 || rows[0].TargetID != "webhook" || rows[0].Event.Summary == event.Summary || rows[0].Event.PayloadJSON == "" {
		t.Fatalf("history changed: %+v %v", rows, err)
	}
	sources, err := s.PendingNotificationSources(ctx, 10)
	if err != nil || len(sources) != 0 {
		t.Fatalf("source not acknowledged: %+v %v", sources, err)
	}
}

func TestNotificationRestartLeaseRecoveryAndIndependentRetry(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "stacklab.db")
	at := time.Now().UTC().Truncate(time.Millisecond)
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.EnqueueNotification(ctx, notificationTestEvent("evt", at), []NotificationTarget{{ID: "a", Channel: "webhook"}, {ID: "b", Channel: "telegram"}}, at.Add(time.Hour), ""); err != nil {
		t.Fatal(err)
	}
	claimed, err := s.ClaimNotificationDeliveries(ctx, at, time.Minute, 10)
	if err != nil || len(claimed) != 2 {
		t.Fatalf("claim: %+v %v", claimed, err)
	}
	accepted, crashed := claimed[0], claimed[1]
	if ok, err := s.FinishNotificationDelivery(ctx, accepted.ID, accepted.LeaseToken, NotificationDeliveryResult{State: "accepted", HTTPStatus: 200}, at.Add(time.Second)); err != nil || !ok {
		t.Fatalf("accept: %v %v", ok, err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	s, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if next, err := s.ClaimNotificationDeliveries(ctx, at.Add(30*time.Second), time.Minute, 10); err != nil || len(next) != 0 {
		t.Fatalf("stole live lease: %+v %v", next, err)
	}
	next, err := s.ClaimNotificationDeliveries(ctx, at.Add(time.Minute), time.Minute, 10)
	if err != nil || len(next) != 1 || next[0].ID != crashed.ID || next[0].Attempts != 2 {
		t.Fatalf("reclaim: %+v %v", next, err)
	}
	if ok, err := s.FinishNotificationDelivery(ctx, crashed.ID, crashed.LeaseToken, NotificationDeliveryResult{State: "accepted"}, at.Add(61*time.Second)); err != nil || ok {
		t.Fatalf("stale worker completed: %v %v", ok, err)
	}
	if ok, err := s.FinishNotificationDelivery(ctx, next[0].ID, next[0].LeaseToken, NotificationDeliveryResult{State: "retry", ErrorClass: "rate_limited", HTTPStatus: 429, NextAttemptAt: at.Add(10 * time.Minute)}, at.Add(62*time.Second)); err != nil || !ok {
		t.Fatalf("retry: %v %v", ok, err)
	}
	if next, err := s.ClaimNotificationDeliveries(ctx, at.Add(9*time.Minute), time.Minute, 10); err != nil || len(next) != 0 {
		t.Fatalf("ignored retry deadline: %+v %v", next, err)
	}
	next, err = s.ClaimNotificationDeliveries(ctx, at.Add(10*time.Minute), time.Minute, 10)
	if err != nil || len(next) != 1 || next[0].ID != crashed.ID {
		t.Fatalf("retried accepted target: %+v %v", next, err)
	}
	attempts, err := s.ListNotificationAttempts(ctx, crashed.ID, 10)
	if err != nil || len(attempts) != 3 || attempts[2].State != "interrupted" || attempts[1].HTTPStatus != 429 {
		t.Fatalf("attempt history: %+v %v", attempts, err)
	}
}

func TestNotificationConcurrentClaimsSerializePerIncidentTarget(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	path := filepath.Join(t.TempDir(), "stacklab.db")
	at := time.Now().UTC().Truncate(time.Millisecond)
	s, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	other, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer other.Close()
	for i := 0; i < 4; i++ {
		event := notificationTestEvent(fmt.Sprintf("evt-%d", i), at)
		event.IncidentID = "same-generation"
		event.Transition = "firing"
		if _, err := s.EnqueueNotification(ctx, event, []NotificationTarget{{ID: "phone", Channel: "push"}}, at.Add(time.Hour), ""); err != nil {
			t.Fatal(err)
		}
	}
	var wg sync.WaitGroup
	results := make(chan []NotificationDelivery, 8)
	errs := make(chan error, 8)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func(index int) {
			defer wg.Done()
			db := s
			if index%2 != 0 {
				db = other
			}
			rows, err := db.ClaimNotificationDeliveries(ctx, at, time.Minute, 10)
			results <- rows
			errs <- err
		}(i)
	}
	wg.Wait()
	close(results)
	close(errs)
	total := 0
	for err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	for rows := range results {
		total += len(rows)
	}
	if total != 1 {
		t.Fatalf("concurrent deliveries for one incident/target: %d", total)
	}
}

func TestNotificationSupersessionRecoveryRecipientsAndRevocation(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openTestStore(t)
	at := time.Now().UTC().Truncate(time.Millisecond)
	event := notificationTestEvent("firing", at)
	event.IncidentID = "disk:1"
	event.Transition = "firing"
	if _, err := s.EnqueueNotification(ctx, event, []NotificationTarget{{ID: "a", Channel: "webhook"}, {ID: "b", Channel: "telegram"}}, at.Add(time.Hour), ""); err != nil {
		t.Fatal(err)
	}
	claimed, err := s.ClaimNotificationDeliveries(ctx, at, time.Minute, 10)
	if err != nil || len(claimed) != 2 {
		t.Fatalf("claim: %+v %v", claimed, err)
	}
	if _, err := s.FinishNotificationDelivery(ctx, claimed[0].ID, claimed[0].LeaseToken, NotificationDeliveryResult{State: "accepted"}, at.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	if n, err := s.SupersedeNotificationIncident(ctx, "disk:1", at.Add(2*time.Second)); err != nil || n != 1 {
		t.Fatalf("supersede: %d %v", n, err)
	}
	if ok, err := s.FinishNotificationDelivery(ctx, claimed[1].ID, claimed[1].LeaseToken, NotificationDeliveryResult{State: "accepted"}, at.Add(3*time.Second)); err != nil || ok {
		t.Fatalf("superseded lease accepted: %v %v", ok, err)
	}
	targets, err := s.AcceptedNotificationTargets(ctx, "disk:1")
	if err != nil || len(targets) != 1 || targets[0].ID != claimed[0].TargetID {
		t.Fatalf("recovery recipients: %+v %v", targets, err)
	}
	recovery := notificationTestEvent("resolved", at.Add(4*time.Second))
	recovery.IncidentID = "disk:1"
	recovery.Transition = "resolved"
	if _, err := s.EnqueueNotification(ctx, recovery, targets, at.Add(time.Hour), ""); err != nil {
		t.Fatal(err)
	}
	if n, err := s.CancelNotificationTarget(ctx, targets[0].ID, at.Add(5*time.Second)); err != nil || n != 1 {
		t.Fatalf("revoke: %d %v", n, err)
	}
	if pending, err := s.ClaimNotificationDeliveries(ctx, at.Add(6*time.Second), time.Minute, 10); err != nil || len(pending) != 0 {
		t.Fatalf("revoked target retried: %+v %v", pending, err)
	}
}

func TestNotificationDeadlinesAndRetentionPreserveOpenIncidents(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openTestStore(t)
	at := time.Now().UTC().Truncate(time.Millisecond)
	for _, id := range []string{"ordinary", "open-incident", "expire"} {
		event := notificationTestEvent(id, at)
		if id == "open-incident" {
			event.IncidentID = "incident"
			event.Transition = "firing"
		}
		if _, err := s.EnqueueNotification(ctx, event, []NotificationTarget{{ID: id, Channel: "webhook"}}, at.Add(time.Hour), ""); err != nil {
			t.Fatal(err)
		}
	}
	claimed, err := s.ClaimNotificationDeliveries(ctx, at, time.Minute, 10)
	if err != nil {
		t.Fatal(err)
	}
	for _, item := range claimed {
		if item.TargetID != "expire" {
			if _, err := s.FinishNotificationDelivery(ctx, item.ID, item.LeaseToken, NotificationDeliveryResult{State: "accepted"}, at.Add(time.Second)); err != nil {
				t.Fatal(err)
			}
		}
	}
	if _, err := s.ClaimNotificationDeliveries(ctx, at.Add(2*time.Hour), time.Minute, 10); err != nil {
		t.Fatal(err)
	}
	stats, err := s.NotificationQueueStats(ctx, at.Add(2*time.Hour))
	if err != nil || stats.Expired != 1 || stats.Accepted != 2 {
		t.Fatalf("stats: %+v %v", stats, err)
	}
	if _, err := s.CleanupNotifications(ctx, at.Add(24*time.Hour), at.Add(24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	targets, err := s.AcceptedNotificationTargets(ctx, "incident")
	if err != nil || len(targets) != 1 {
		t.Fatalf("open incident lost recovery target: %+v %v", targets, err)
	}
	rows, err := s.ListNotificationDeliveries(ctx, NotificationDeliveryQuery{})
	if err != nil || len(rows) != 1 {
		t.Fatalf("retention: %+v %v", rows, err)
	}
	resolved := notificationTestEvent("resolved", at)
	resolved.IncidentID = "incident"
	resolved.Transition = "resolved"
	if _, err := s.EnqueueNotification(ctx, resolved, nil, at.Add(time.Hour), ""); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CleanupNotifications(ctx, at.Add(24*time.Hour), at.Add(24*time.Hour)); err != nil {
		t.Fatal(err)
	}
	rows, err = s.ListNotificationDeliveries(ctx, NotificationDeliveryQuery{})
	if err != nil || len(rows) != 0 {
		t.Fatalf("closed incident not collected: %+v %v", rows, err)
	}
}

func TestNotificationQueueCapacityRollsBackEventAndAcknowledgement(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openTestStore(t)
	at := time.Now().UTC()
	// Fill with SQL so this exercises transactional admission without thousands
	// of unrelated envelope serializations.
	_, err := s.db.ExecContext(ctx, `WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i<?) INSERT INTO notification_deliveries(id,event_id,target_id,channel,state,created_at,updated_at,deadline,next_attempt_at) SELECT 'full-'||i,'existing','target-'||i,'webhook','pending',0,0,?,0 FROM n`, NotificationQueueLimit-NotificationCriticalReserve, at.Add(time.Hour).UnixMilli())
	if err != nil {
		t.Fatal(err)
	}
	event := notificationTestEvent("overflow", at)
	job := Job{ID: "overflow-source", State: "running", Action: "up", RequestedAt: at}
	insertJob(t, s, job)
	job.State, job.FinishedAt = "failed", &at
	if err := s.UpdateJob(ctx, job); err != nil {
		t.Fatal(err)
	}
	if _, err := s.EnqueueNotification(ctx, event, []NotificationTarget{{ID: "phone", Channel: "push"}}, at.Add(time.Hour), "job:overflow-source"); !errors.Is(err, ErrNotificationQueueFull) {
		t.Fatalf("overflow: %v", err)
	}
	if sources, err := s.PendingNotificationSources(ctx, 10); err != nil || len(sources) != 1 {
		t.Fatalf("full queue acknowledged source: %+v %v", sources, err)
	}
	var count int
	if err := s.db.QueryRowContext(ctx, `SELECT COUNT(*) FROM notification_events WHERE id='overflow'`).Scan(&count); err != nil || count != 0 {
		t.Fatalf("failed admission left event: %d %v", count, err)
	}
	event.Severity = "critical"
	if ok, err := s.EnqueueNotification(ctx, event, []NotificationTarget{{ID: "phone", Channel: "push"}}, at.Add(time.Hour), ""); err != nil || !ok {
		t.Fatalf("critical reserve unavailable: %v %v", ok, err)
	}
}

func TestNotificationPendingProjectionProtectsSourceRetention(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openTestStore(t)
	at := time.Now().UTC().Add(-48 * time.Hour)
	job := Job{ID: "pending-source", State: "running", Action: "backup_run", RequestedAt: at}
	insertJob(t, s, job)
	job.State, job.FinishedAt = "failed", &at
	if _, _, err := s.TransitionJobWithEvents(ctx, job, []string{"running"}, []JobEvent{{JobID: job.ID, State: job.State, Event: "job_finished", Timestamp: at}}); err != nil {
		t.Fatal(err)
	}
	policy := OperationalRetentionPolicy{AuditEntryRetention: time.Hour, JobRetention: time.Hour, JobEventRetention: time.Hour, ExpiredSessionRetention: time.Hour}
	if _, err := s.PruneOperationalData(ctx, time.Now(), policy); err != nil {
		t.Fatal(err)
	}
	if _, err := s.JobByID(ctx, job.ID); err != nil {
		t.Fatalf("pending projection lost job: %v", err)
	}
	if events, err := s.ListJobEvents(ctx, job.ID); err != nil || len(events) != 1 {
		t.Fatalf("pending projection lost evidence: %+v %v", events, err)
	}
	if err := s.CompleteNotificationSource(ctx, "job:"+job.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.PruneOperationalData(ctx, time.Now(), policy); err != nil {
		t.Fatal(err)
	}
	if _, err := s.JobByID(ctx, job.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("acknowledged source held obsolete job: %v", err)
	}
}

func TestNotificationRecoveryHandoffIsAtomicAndSelectsAcceptedOrInflightRecipients(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := openTestStore(t)
	at := time.Now().UTC().Truncate(time.Millisecond)
	firing := notificationTestEvent("firing-atomic", at)
	firing.IncidentID = "incident-atomic"
	firing.Transition = "firing"
	targets := []NotificationTarget{{ID: "a", Channel: "webhook"}, {ID: "b", Channel: "telegram"}, {ID: "c", Channel: "ntfy"}}
	if _, err := s.EnqueueNotification(ctx, firing, targets, at.Add(time.Hour), ""); err != nil {
		t.Fatal(err)
	}
	claimed, err := s.ClaimNotificationDeliveries(ctx, at, time.Minute, 2)
	if err != nil || len(claimed) != 2 {
		t.Fatalf("claim: %+v %v", claimed, err)
	}
	if _, err := s.FinishNotificationDelivery(ctx, claimed[0].ID, claimed[0].LeaseToken, NotificationDeliveryResult{State: "accepted"}, at); err != nil {
		t.Fatal(err)
	}
	recovery := notificationTestEvent("resolved-atomic", at.Add(time.Second))
	recovery.IncidentID = firing.IncidentID
	recovery.Transition = "resolved"
	if _, err := s.db.ExecContext(ctx, `CREATE TRIGGER reject_recovery BEFORE INSERT ON notification_deliveries WHEN NEW.event_id='resolved-atomic' BEGIN SELECT RAISE(FAIL,'injected recovery failure'); END;`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.EnqueueNotification(ctx, recovery, targets, at.Add(time.Hour), ""); err == nil {
		t.Fatal("expected injected failure")
	}
	if resolved, err := s.NotificationIncidentResolved(ctx, firing.IncidentID); err != nil || resolved {
		t.Fatalf("failed handoff persisted recovery: %v %v", resolved, err)
	}
	if pending, err := s.GetNotificationDelivery(ctx, claimed[1].ID); err != nil || pending.State != "sending" {
		t.Fatalf("failed handoff suppressed firing: %+v %v", pending, err)
	}
	if _, err := s.db.ExecContext(ctx, `DROP TRIGGER reject_recovery`); err != nil {
		t.Fatal(err)
	}
	if _, err := s.EnqueueNotification(ctx, recovery, targets, at.Add(time.Hour), ""); err != nil {
		t.Fatal(err)
	}
	rows, err := s.ListNotificationDeliveries(ctx, NotificationDeliveryQuery{EventID: recovery.ID})
	if err != nil || len(rows) != 2 {
		t.Fatalf("recovery did not include accepted/in-flight targets: %+v %v", rows, err)
	}
	for _, row := range rows {
		if row.TargetID != claimed[0].TargetID && row.TargetID != claimed[1].TargetID {
			t.Fatalf("recovery enrolled pending target: %+v", row)
		}
	}
	if ok, err := s.FinishNotificationDelivery(ctx, claimed[1].ID, claimed[1].LeaseToken, NotificationDeliveryResult{State: "accepted"}, at.Add(2*time.Second)); err != nil || ok {
		t.Fatalf("superseded in-flight receipt changed state: %v %v", ok, err)
	}
	if pending, err := s.GetNotificationDelivery(ctx, claimed[1].ID); err != nil || pending.State != "suppressed" {
		t.Fatalf("successful handoff did not supersede firing: %+v %v", pending, err)
	}
}
