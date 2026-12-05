package selfupdate

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"

	"stacklab/internal/config"
	"stacklab/internal/jobs"
	"stacklab/internal/notifications"
	"stacklab/internal/store"
)

func TestPendingSelfUpdateNotificationIsNotClearedOnHandoffFailure(t *testing.T) {
	ctx := context.Background()
	db, err := store.Open(filepath.Join(t.TempDir(), "stacklab.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	jobService := jobs.NewService(db)
	job, err := jobService.StartWithResources(ctx, "", "self_update_stacklab", "operator", jobs.SelfUpdateResource())
	if err != nil {
		t.Fatal(err)
	}
	job, err = jobService.FinishFailed(ctx, job, "self_update_failed", "Update requires attention")
	if err != nil {
		t.Fatal(err)
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusServiceUnavailable) }))
	defer server.Close()
	notifier := notifications.NewService(db, nil)
	if _, err := notifier.UpdateSettings(ctx, notifications.UpdateSettingsRequest{Enabled: true, WebhookURL: server.URL, Events: notifications.EventToggles{JobFailed: true}}); err != nil {
		t.Fatal(err)
	}
	s := NewService(config.Config{}, db, jobService, nil, notifier, nil)
	if err := s.saveRuntimeState(ctx, runtimeState{JobID: job.ID, PendingFinalize: true, Result: "failed"}); err != nil {
		t.Fatal(err)
	}
	s.reconcilePendingResult(ctx)
	state, err := s.loadRuntimeState(ctx)
	if err != nil || !state.PendingFinalize {
		t.Fatalf("failed handoff cleared pending result: %+v %v", state, err)
	}
	// Durable handoff succeeds while the provider remains unavailable.
	if err := notifier.ConfigureDelivery(ctx, t.TempDir(), nil); err != nil {
		t.Fatal(err)
	}
	s.reconcilePendingResult(ctx)
	state, err = s.loadRuntimeState(ctx)
	if err != nil || state.PendingFinalize {
		t.Fatalf("durable handoff was not acknowledged: %+v %v", state, err)
	}
}
