package notifications

import (
	"context"
	"fmt"
	"sync/atomic"
	"testing"
	"time"

	"stacklab/internal/store"
)

func TestQueuedFiringDoesNotSendAfterLeaseIsSuperseded(t *testing.T) {
	s, db, now, _ := durableFixture(t)
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	_, err := s.UpdateSettings(ctx, UpdateSettingsRequest{
		Events:   EventToggles{MonitoringAlert: boolPtr(true)},
		Channels: &ChannelsRequest{Webhook: &WebhookRequest{Enabled: true, URL: "https://hooks.example.test/stacklab"}},
	})
	if err != nil {
		t.Fatal(err)
	}
	settings, err := s.loadSettings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var last WebhookPayload
	for i := 0; i < 5; i++ {
		*now = now.Add(time.Millisecond)
		last = WebhookPayload{Event: "monitoring_alert", SourceKey: fmt.Sprintf("leased-firing-%d", i),
			SentAt: *now, Category: "monitoring", Severity: "error", Summary: "Monitoring fault",
			IncidentID: fmt.Sprintf("leased-incident-%d", i), Transition: "firing"}
		if err := s.enqueuePayload(ctx, settings, last, ""); err != nil {
			t.Fatal(err)
		}
	}
	started := make(chan struct{}, 4)
	release := make(chan struct{})
	defer close(release)
	var staleCalls atomic.Int32
	s.sendWebhook = func(ctx context.Context, _ string, p WebhookPayload) error {
		if p.SourceKey == last.SourceKey {
			staleCalls.Add(1)
			return nil
		}
		started <- struct{}{}
		select {
		case <-release:
			return nil
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	done := make(chan error, 1)
	go func() { done <- s.DeliverPending(ctx) }()
	for i := 0; i < 4; i++ {
		select {
		case <-started:
		case <-ctx.Done():
			t.Fatal("first four provider calls did not start")
		}
	}
	rows, err := db.ListNotificationDeliveries(ctx, store.NotificationDeliveryQuery{EventID: "notification_" + eventHash(last.SourceKey)})
	if err != nil || len(rows) != 1 || rows[0].State != "sending" {
		t.Fatalf("fifth delivery was not leased: %+v %v", rows, err)
	}
	recovery := last
	recovery.SourceKey += ":resolved"
	recovery.Transition, recovery.Severity = "resolved", "info"
	if err := s.enqueuePayload(ctx, settings, recovery, ""); err != nil {
		t.Fatal(err)
	}
	// Unblock without closing, leaving the deferred close safe on every failure.
	for i := 0; i < 4; i++ {
		select {
		case release <- struct{}{}:
		case <-ctx.Done():
			t.Fatal("blocked deliveries did not resume")
		}
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-ctx.Done():
		t.Fatal("delivery batch did not finish")
	}
	if staleCalls.Load() != 0 {
		t.Fatal("superseded fifth firing reached provider")
	}
	current, err := db.GetNotificationDelivery(ctx, rows[0].ID)
	if err != nil || current.State != "suppressed" {
		t.Fatalf("superseded state changed: %+v %v", current, err)
	}
	recoveries, err := db.ListNotificationDeliveries(ctx, store.NotificationDeliveryQuery{EventID: "notification_" + eventHash(recovery.SourceKey)})
	if err != nil || len(recoveries) != 1 || recoveries[0].State != "pending" {
		t.Fatalf("resolution handoff lost: %+v %v", recoveries, err)
	}
}

func TestDeliveryDoesNotStartAfterDeadlineOrLeaseExpires(t *testing.T) {
	for _, expires := range []string{"deadline", "lease"} {
		t.Run(expires, func(t *testing.T) {
			s, db, now, _ := durableFixture(t)
			enableTestChannels(t, s)
			queueTestJob(t, s, db, "job_expiry")
			claimed, err := db.ClaimNotificationDeliveries(context.Background(), *now, time.Hour, 1)
			if err != nil || len(claimed) != 1 {
				t.Fatalf("claim: %+v %v", claimed, err)
			}
			// Expired deadlines are checked with a still-current lease; an expired
			// lease alone cannot authorize an otherwise timely provider request.
			if expires == "deadline" {
				*now = claimed[0].Deadline
				claimed, err = db.ClaimNotificationDeliveries(context.Background(), now.Add(-time.Millisecond), time.Hour, 1)
				if err != nil || len(claimed) != 1 {
					t.Fatalf("reclaim before deadline: %+v %v", claimed, err)
				}
			} else {
				*now = now.Add(time.Hour)
			}
			var calls atomic.Int32
			s.sendWebhook = func(context.Context, string, WebhookPayload) error { calls.Add(1); return nil }
			s.sendTelegram = func(context.Context, string, string, string) error { calls.Add(1); return nil }
			s.deliverOne(context.Background(), claimed[0])
			if calls.Load() != 0 {
				t.Fatalf("provider call started after %s expired", expires)
			}
			if expires == "deadline" {
				current, err := db.GetNotificationDelivery(context.Background(), claimed[0].ID)
				if err != nil || current.State != "expired" {
					t.Fatalf("deadline expiry not persisted: %+v %v", current, err)
				}
			}
		})
	}
}
