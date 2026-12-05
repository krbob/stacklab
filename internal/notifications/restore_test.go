package notifications

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"stacklab/internal/store"
)

func TestRestoredStateDisablesDeliveryAndInvalidatesDevicesBeforeWorkers(t *testing.T) {
	ctx := context.Background()
	s, db, now, dir := durableFixture(t)
	enableTestChannels(t, s)
	if err := db.SetPasswordHash(ctx, "test-hash", *now); err != nil {
		t.Fatal(err)
	}
	if err := db.CreateSessionAtPasswordVersion(ctx, store.Session{ID: "restore-session", UserID: "local", CreatedAt: *now, LastSeenAt: *now, ExpiresAt: now.Add(time.Hour), PasswordVersion: 1}, 1); err != nil {
		t.Fatal(err)
	}
	device, err := db.EnrollPushDevice(ctx, store.PushDeviceRecord{ID: "phone", EndpointHash: "endpoint", Endpoint: "https://web.push.apple.com/test", P256dh: "test-key", Auth: "test-auth", Name: "Phone", BindingHash: "binding", SessionID: "restore-session", VAPIDGeneration: "vapid"}, false, 10, *now)
	if err != nil || !device.Authorized {
		t.Fatalf("enrollment: %+v %v", device, err)
	}
	settings, err := s.loadSettings(ctx)
	if err != nil {
		t.Fatal(err)
	}
	settings.Monitoring.Enabled = true
	settings.Monitoring.TokenHash = "old-token-hash"
	if err := s.saveSettings(ctx, settings); err != nil {
		t.Fatal(err)
	}
	queueTestJob(t, s, db, "queued-before-restore")
	job := store.Job{ID: "unprojected-before-restore", Action: "up", State: "running", RequestedAt: *now}
	if err := db.CreateJob(ctx, job); err != nil {
		t.Fatal(err)
	}
	job.State, job.FinishedAt = "failed", now
	if err := db.UpdateJob(ctx, job); err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(dir, "notification-restore-required")
	if err := os.WriteFile(marker, nil, 0600); err != nil {
		t.Fatal(err)
	}
	restored := NewService(db, nil)
	if err := restored.ConfigureDelivery(ctx, dir, nil); err != nil {
		t.Fatal(err)
	}
	view, err := restored.GetSettings(ctx)
	if err != nil || view.Policy.DeliveryEnabled || view.Monitoring.Enabled || view.Monitoring.TokenConfigured || !view.RecoveryReviewRequired {
		t.Fatalf("restored settings unsafe: %+v %v", view, err)
	}
	history, err := restored.History(ctx, 50, "")
	if err != nil || history.Stats.Suppressed != 2 || history.Stats.PendingSources != 0 || history.Stats.Pending != 0 {
		t.Fatalf("restored backlog is live: %+v %v", history, err)
	}
	for _, item := range history.Items {
		if item.LastError != "state_restored" {
			t.Fatalf("missing restoration explanation: %+v", item)
		}
	}
	current, err := db.PushDevice(ctx, device.ID)
	if err != nil || current.Authorized {
		t.Fatalf("restored phone retained authorization: %+v %v", current, err)
	}
	if _, err := db.EnrollPushDevice(ctx, device, true, 10, *now); !errors.Is(err, store.ErrPushDeviceRevoked) {
		t.Fatalf("silent refresh resurrected restored phone: %v", err)
	}
	if _, err := os.Stat(marker); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("restore marker not consumed: %v", err)
	}
	// An explicit review and enrollment restore service; an ordinary restart
	// must not repeat the restore invalidation or replay historical sources.
	view.Policy.DeliveryEnabled = true
	view, err = restored.UpdateSettings(ctx, UpdateSettingsRequest{Policy: &view.Policy})
	if err != nil || view.RecoveryReviewRequired {
		t.Fatalf("explicit review not recorded: %+v %v", view, err)
	}
	if _, err := db.EnrollPushDevice(ctx, device, false, 10, *now); err != nil {
		t.Fatal(err)
	}
	restarted := NewService(db, nil)
	if err := restarted.ConfigureDelivery(ctx, dir, nil); err != nil {
		t.Fatal(err)
	}
	if err := restarted.ProjectPending(ctx); err != nil {
		t.Fatal(err)
	}
	current, err = db.PushDevice(ctx, device.ID)
	if err != nil || !current.Authorized {
		t.Fatalf("ordinary restart revoked reviewed phone: %+v %v", current, err)
	}
	history, err = restarted.History(ctx, 50, "")
	if err != nil || history.Stats.Pending != 0 || len(history.Items) != 2 {
		t.Fatalf("restore replayed historical events: %+v %v", history, err)
	}
}
