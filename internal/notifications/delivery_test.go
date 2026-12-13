package notifications

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"stacklab/internal/store"
)

func durableFixture(t *testing.T) (*Service, *store.Store, *time.Time, string) {
	t.Helper()
	db := openNotificationTestStore(t)
	s := NewService(db, nil)
	now := time.Now().UTC()
	s.now = func() time.Time { return now }
	dir := t.TempDir()
	if err := s.ConfigureDelivery(context.Background(), dir, nil); err != nil {
		t.Fatal(err)
	}
	return s, db, &now, dir
}
func enableTestChannels(t *testing.T, s *Service) {
	t.Helper()
	_, err := s.UpdateSettings(context.Background(), UpdateSettingsRequest{Events: EventToggles{JobFailed: true, MonitoringAlert: boolPtr(true), BackupProtection: boolPtr(true)}, Channels: &ChannelsRequest{Webhook: &WebhookRequest{Enabled: true, URL: "https://hooks.example.test/stacklab"}, Telegram: &TelegramRequest{Enabled: true, BotToken: "test-private-token", ChatID: "test-chat"}}})
	if err != nil {
		t.Fatal(err)
	}
}
func queueTestJob(t *testing.T, s *Service, db *store.Store, id string) {
	t.Helper()
	now := s.now()
	job := store.Job{ID: id, Action: "up", State: "running", StackID: "demo", RequestedAt: now, StartedAt: &now}
	if err := db.CreateJob(context.Background(), job); err != nil {
		t.Fatal(err)
	}
	job.State = "failed"
	job.FinishedAt = &now
	job.ErrorMessage = "token=do-not-export"
	if err := db.UpdateJob(context.Background(), job); err != nil {
		t.Fatal(err)
	}
	if err := s.ProjectPending(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestDurableDeliveryIndependentRetriesAndRestart(t *testing.T) {
	s, db, now, dir := durableFixture(t)
	enableTestChannels(t, s)
	var hook, telegram atomic.Int32
	s.sendWebhook = func(context.Context, string, WebhookPayload) error {
		hook.Add(1)
		return &providerError{Status: 429, RetryAfter: time.Minute}
	}
	s.sendTelegram = func(context.Context, string, string, string) error { telegram.Add(1); return nil }
	queueTestJob(t, s, db, "job_durable")
	if hook.Load() != 0 || telegram.Load() != 0 {
		t.Fatal("projection performed network I/O")
	}
	if err := s.DeliverPending(context.Background()); err != nil {
		t.Fatal(err)
	}
	history, err := s.History(context.Background(), 50, "")
	if err != nil {
		t.Fatal(err)
	}
	if history.Stats.Accepted != 1 || history.Stats.Pending != 1 || hook.Load() != 1 || telegram.Load() != 1 {
		t.Fatalf("unexpected first attempt: %+v", history)
	}
	// A fresh service resumes persisted work without replaying the healthy target.
	*now = now.Add(2 * time.Minute)
	restart := NewService(db, nil)
	restart.now = func() time.Time { return *now }
	if err := restart.ConfigureDelivery(context.Background(), dir, nil); err != nil {
		t.Fatal(err)
	}
	restart.sendWebhook = func(context.Context, string, WebhookPayload) error { hook.Add(1); return nil }
	restart.sendTelegram = func(context.Context, string, string, string) error { telegram.Add(1); return nil }
	if err := restart.ProjectPending(context.Background()); err != nil {
		t.Fatal(err)
	}
	if err := restart.DeliverPending(context.Background()); err != nil {
		t.Fatal(err)
	}
	history, err = restart.History(context.Background(), 50, "")
	if err != nil {
		t.Fatal(err)
	}
	if history.Stats.Accepted != 2 || hook.Load() != 2 || telegram.Load() != 1 {
		t.Fatalf("independent retries lost: %+v", history)
	}
	job, err := db.JobByID(context.Background(), "job_durable")
	if err != nil || job.State != "failed" {
		t.Fatal("delivery changed source outcome")
	}
}

func TestQueuedDeliveryUsesCurrentMutePrivacyAndTarget(t *testing.T) {
	for _, mode := range []string{"mute", "privacy", "changed_target"} {
		t.Run(mode, func(t *testing.T) {
			s, db, _, _ := durableFixture(t)
			enableTestChannels(t, s)
			queueTestJob(t, s, db, "job_policy")
			cfg, err := s.loadSettings(context.Background())
			if err != nil {
				t.Fatal(err)
			}
			switch mode {
			case "mute":
				until := s.now().Add(time.Hour)
				cfg.Policy.MutedUntil = &until
			case "privacy":
				cfg.Policy.Privacy = "minimal"
			case "changed_target":
				cfg.Channels.Webhook.URL = "https://other.example.test/hook"
				cfg.Channels.Telegram.ChatID = "another-chat"
			}
			if err := s.saveSettings(context.Background(), cfg); err != nil {
				t.Fatal(err)
			}
			var calls atomic.Int32
			s.sendWebhook = func(_ context.Context, _ string, p WebhookPayload) error {
				calls.Add(1)
				if p.Summary != "Stacklab needs attention. Open notification history for details." || p.Job != nil {
					t.Error("queued payload bypassed privacy change")
				}
				return nil
			}
			s.sendTelegram = func(_ context.Context, _, _, body string) error {
				calls.Add(1)
				if strings.Contains(body, "demo") || strings.Contains(body, "do-not-export") {
					t.Error("unsafe mobile summary")
				}
				return nil
			}
			if err := s.DeliverPending(context.Background()); err != nil {
				t.Fatal(err)
			}
			want := int32(0)
			if mode == "privacy" {
				want = 2
			}
			if calls.Load() != want {
				t.Fatalf("calls=%d, want%d", calls.Load(), want)
			}
		})
	}
}

func TestNtfySettingsSecretsAndPublishing(t *testing.T) {
	var seen atomic.Int32
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seen.Add(1)
		if r.Header.Get("Authorization") != "Bearer test-ntfy-private" {
			t.Error("missing scoped token")
		}
		var body map[string]any
		if json.NewDecoder(r.Body).Decode(&body) != nil || body["topic"] != "lab-alerts" || body["message"] != "Stacklab test notification" {
			t.Error("wrong ntfy JSON")
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()
	s, db, _, _ := durableFixture(t)
	_, err := s.UpdateSettings(context.Background(), UpdateSettingsRequest{Events: EventToggles{JobFailed: true}, Channels: &ChannelsRequest{Ntfy: &NtfyRequest{Enabled: true, ServerURL: server.URL, Topic: "lab-alerts", AccessToken: "test-ntfy-private"}}})
	if err != nil {
		t.Fatal(err)
	}
	raw, _, err := db.AppSetting(context.Background(), settingsKey)
	if err != nil || strings.Contains(raw, "test-ntfy-private") {
		t.Fatal("secret persisted in ordinary settings")
	}
	settings, err := s.GetSettings(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	encoded, _ := json.Marshal(settings)
	if strings.Contains(string(encoded), "test-ntfy-private") || !settings.Channels.Ntfy.AccessTokenConfigured {
		t.Fatal("secret exposed or lost")
	}
	_, err = s.SendTest(context.Background(), TestRequest{Channel: "ntfy", Channels: &ChannelsRequest{Ntfy: &NtfyRequest{Enabled: true, ServerURL: server.URL, Topic: "lab-alerts"}}})
	if err != nil {
		t.Fatal(err)
	}
	if seen.Load() != 1 {
		t.Fatal("test not published")
	}
	files, err := os.ReadDir(s.privateDir)
	if err != nil {
		t.Fatal(err)
	}
	if len(files) == 0 {
		t.Fatal("missing private credentials")
	}
	info, err := files[0].Info()
	if err != nil || info.Mode().Perm() != 0600 {
		t.Fatal("credential mode")
	}
	_, err = s.UpdateSettings(context.Background(), UpdateSettingsRequest{Channels: &ChannelsRequest{Ntfy: &NtfyRequest{ServerURL: server.URL, Topic: "lab-alerts", ClearAccessToken: true}}})
	if err != nil {
		t.Fatal(err)
	}
	settings, err = s.GetSettings(context.Background())
	if err != nil || settings.Channels.Ntfy.AccessTokenConfigured {
		t.Fatal("clear token ignored")
	}
}

func TestLegacyUpdatePreservesNewPolicyAndRoutes(t *testing.T) {
	s, db, _, _ := durableFixture(t)
	legacy := `{"events":{"job_failed":false,"job_succeeded_with_warnings":true},"channels":{"webhook":{"enabled":false,"url":""},"telegram":{"enabled":false,"bot_token":"","chat_id":""}}}`
	// A separate fresh store exercises the migration precedence.
	_ = db
	db2 := openNotificationTestStore(t)
	if err := db2.SetAppSetting(context.Background(), v2SettingsKey, legacy, time.Now()); err != nil {
		t.Fatal(err)
	}
	migrated := NewService(db2, nil)
	cfg, err := migrated.GetSettings(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if isEnabled(cfg.Events.BackupProtection) || cfg.Enabled {
		t.Fatal("migration enabled disabled traffic")
	}
	policy := defaultPolicy()
	policy.Privacy = "minimal"
	policy.Routes = []Route{{Category: "backups", Channels: []string{"ntfy"}, MinimumSeverity: "critical", Recovery: true}}
	_, err = s.UpdateSettings(context.Background(), UpdateSettingsRequest{Events: EventToggles{BackupProtection: boolPtr(false)}, Policy: &policy})
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.UpdateSettings(context.Background(), UpdateSettingsRequest{Events: EventToggles{JobFailed: true}})
	if err != nil {
		t.Fatal(err)
	}
	cfg, err = s.GetSettings(context.Background())
	if err != nil || cfg.Policy.Privacy != "minimal" || len(cfg.Policy.Routes) != 1 || isEnabled(cfg.Events.BackupProtection) {
		t.Fatal("legacy PUT reset new fields")
	}
}

func TestQuietHoursAcrossDSTAndCriticalBypass(t *testing.T) {
	p := defaultPolicy()
	p.QuietHours = QuietHours{Enabled: true, Timezone: "Europe/Warsaw", Start: "22:00", End: "07:00", AllowCritical: true}
	now := time.Date(2026, 10, 24, 23, 30, 0, 0, time.UTC)
	until := quietUntil(p, "warning", now)
	loc, _ := time.LoadLocation("Europe/Warsaw")
	if until.In(loc).Format("15:04") != "07:00" || !until.After(now) {
		t.Fatalf("DST end=%s", until)
	}
	if !quietUntil(p, "critical", now).IsZero() {
		t.Fatal("critical bypass failed")
	}
	p.QuietHours.AllowCritical = false
	if quietUntil(p, "critical", now).IsZero() {
		t.Fatal("critical ignored explicit quiet hours")
	}
}

func TestMonitoringSubjectMountpoint(t *testing.T) {
	const low = "StacklabHostFilesystemSpaceLow"
	for _, tc := range []struct{ rule, mount, want string }{
		{low, "/mnt/storage", "Low filesystem space on lab (/mnt/storage)"},
		{"StacklabHostFilesystemSpaceCritical", "/", "Critically low filesystem space on lab (/)"},
		{"StacklabHostInodesLow", "/mnt/Dane Łódź", "Low available filesystem inodes on lab (/mnt/Dane Łódź)"},
		{"StacklabNVMeHealthCritical", "/mnt/storage", "NVMe health reports a critical warning on lab"},
		{low, "", "Low filesystem space on lab"},
		{low, "relative", "Low filesystem space on lab"},
		{low, "/mnt/../data", "Low filesystem space on lab"},
		{low, "/mnt/data\nforged", "Low filesystem space on lab"},
		{low, "/" + strings.Repeat("x", 128), "Low filesystem space on lab"},
	} {
		labels := map[string]string{"alertname": tc.rule, "mountpoint": tc.mount}
		if got := monitoringSubject(monitoringDescriptions[tc.rule], "lab", labels); got != tc.want {
			t.Errorf("%s mountpoint %q: got %q, want %q", tc.rule, tc.mount, got, tc.want)
		}
	}
}

func TestMonitoringAuthenticatedDeduplicatedAndSafe(t *testing.T) {
	s, db, _, _ := durableFixture(t)
	enableTestChannels(t, s)
	settings, err := s.loadSettings(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	settings.Monitoring.Enabled = true
	settings.Monitoring.Host = "lab"
	if err = s.saveSettings(context.Background(), settings); err != nil {
		t.Fatal(err)
	}
	token, err := s.RotateMonitoringToken(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	alert := map[string]any{
		"status": "firing",
		"labels": map[string]string{
			"host": "lab", "stacklab_monitoring": "true", "alertname": "StacklabHostFilesystemSpaceLow",
			"severity": "warning", "mountpoint": "/mnt/storage", "device": "SECRET device",
		},
		"annotations": map[string]string{"summary": "SECRET in annotation"},
		"startsAt":    s.now().Add(-time.Minute), "endsAt": time.Time{},
	}
	body, _ := json.Marshal(map[string]any{"version": "4", "alerts": []any{alert}})
	if err = s.IngestMonitoring(context.Background(), "wrong", body); !errors.Is(err, ErrMonitoringUnauthorized) {
		t.Fatal("unauthorized ingress accepted")
	}
	for range 2 {
		if err = s.IngestMonitoring(context.Background(), token, body); err != nil {
			t.Fatal(err)
		}
	}
	items, err := db.ListNotificationDeliveries(context.Background(), store.NotificationDeliveryQuery{Limit: 50})
	if err != nil || len(items) != 2 {
		t.Fatalf("dedup=%d,%v", len(items), err)
	}
	for _, d := range items {
		if strings.Contains(d.Event.PayloadJSON, "SECRET") {
			t.Fatal("untrusted annotations or device label leaked")
		}
	}
	s.sendWebhook = func(context.Context, string, WebhookPayload) error { return nil }
	s.sendTelegram = func(_ context.Context, _, _, message string) error {
		if !strings.HasPrefix(message, "Low filesystem space on lab (/mnt/storage).") {
			t.Errorf("unexpected Telegram message: %q", message)
		}
		return nil
	}
	if err = s.DeliverPending(context.Background()); err != nil {
		t.Fatal(err)
	}
	alert["status"] = "resolved"
	alert["endsAt"] = s.now()
	resolved, _ := json.Marshal(map[string]any{"version": "4", "alerts": []any{alert}})
	if err = s.IngestMonitoring(context.Background(), token, resolved); err != nil {
		t.Fatal(err)
	}
	if err = s.IngestMonitoring(context.Background(), token, body); err != nil {
		t.Fatal(err)
	}
	items, err = db.ListNotificationDeliveries(context.Background(), store.NotificationDeliveryQuery{Limit: 50})
	if err != nil || len(items) != 4 {
		t.Fatalf("lifecycle or late firing duplicated: %d %v", len(items), err)
	}
	for _, d := range items {
		if !strings.Contains(d.Event.Summary, "Low filesystem space on lab (/mnt/storage).") {
			t.Errorf("missing mountpoint in %s summary: %q", d.Event.Transition, d.Event.Summary)
		}
	}
}

func TestBackupRetentionOnlyOutcomeAndAllTimeouts(t *testing.T) {
	s, db, _, _ := durableFixture(t)
	enableTestChannels(t, s)
	now := s.now()
	job := store.Job{ID: "backup-summary", Action: "backup_run", State: "failed", RequestedAt: now, FinishedAt: &now}
	if err := db.CreateJob(context.Background(), job); err != nil {
		t.Fatal(err)
	}
	raw := fmtBackupFixture(now)
	if err := db.SetAppSetting(context.Background(), "backup.v1", raw, now); err != nil {
		t.Fatal(err)
	}
	if err := s.DispatchJob(context.Background(), job); err != nil {
		t.Fatal(err)
	}
	history, err := s.History(context.Background(), 50, "")
	if err != nil || len(history.Items) != 2 {
		t.Fatalf("history=%+v err=%v", history, err)
	}
	if history.Items[0].Severity != "warning" || !strings.Contains(history.Items[0].Summary, "copies verified; retention failed") {
		t.Fatalf("misleading backup summary: %+v", history.Items[0])
	}
	job.ID = "timeout-summary"
	job.Action = "check_image_updates"
	job.State = "timed_out"
	if err := db.CreateJob(context.Background(), job); err != nil {
		t.Fatal(err)
	}
	if err := s.DispatchJob(context.Background(), job); err != nil {
		t.Fatal(err)
	}
	history, err = s.History(context.Background(), 50, "")
	if err != nil || len(history.Items) != 4 {
		t.Fatal("non-backup timeout not notified")
	}
}
func fmtBackupFixture(now time.Time) string {
	value := map[string]any{"runs": map[string]any{"r": map[string]any{"job_id": "backup-summary", "plan_id": "plan", "plan_name": "Database", "copies": []any{map[string]any{"state": "succeeded", "verification": "recovery_objects_verified", "verified_at": now, "snapshot_id": "snapshot", "retention": "failed"}}}}}
	b, _ := json.Marshal(value)
	return string(b)
}
