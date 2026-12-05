package notifications

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestMissingCredentialDoesNotStopStartupOrOtherTargets(t *testing.T) {
	s, db, _, dir := durableFixture(t)
	enableTestChannels(t, s)
	_, err := s.UpdateSettings(context.Background(), UpdateSettingsRequest{Events: EventToggles{JobFailed: true}, Channels: &ChannelsRequest{Ntfy: &NtfyRequest{Enabled: true, ServerURL: "https://ntfy.example.test", Topic: "lab", AccessToken: "ntfy-secret"}}})
	if err != nil {
		t.Fatal(err)
	}
	raw, _, _ := db.AppSetting(context.Background(), settingsKey)
	var stored Settings
	if err := json.Unmarshal([]byte(raw), &stored); err != nil {
		t.Fatal(err)
	}
	for _, ref := range []string{stored.Channels.Telegram.TokenRef, stored.Channels.Ntfy.TokenRef} {
		if err := os.Remove(filepath.Join(s.privateDir, ref)); err != nil {
			t.Fatal(err)
		}
	}
	restarted := NewService(db, nil)
	if err := restarted.ConfigureDelivery(context.Background(), dir, nil); err != nil {
		t.Fatalf("missing single-provider secrets prevented startup: %v", err)
	}
	raw, _, _ = db.AppSetting(context.Background(), settingsKey)
	if !strings.Contains(raw, stored.Channels.Ntfy.TokenRef) || !strings.Contains(raw, stored.Channels.Telegram.TokenRef) {
		t.Fatal("missing references were silently removed")
	}
	hookCalls := 0
	restarted.sendWebhook = func(context.Context, string, WebhookPayload) error { hookCalls++; return nil }
	restarted.sendTelegram = func(context.Context, string, string, string) error {
		t.Fatal("missing Telegram credential sent")
		return nil
	}
	restarted.sendNtfy = func(context.Context, NtfySettings, WebhookPayload) error {
		t.Fatal("ntfy was downgraded to anonymous publishing")
		return nil
	}
	queueTestJob(t, restarted, db, "missing_credentials")
	if err := restarted.DeliverPending(context.Background()); err != nil {
		t.Fatal(err)
	}
	history, err := restarted.History(context.Background(), 50, "")
	if err != nil {
		t.Fatal(err)
	}
	if hookCalls != 1 || history.Stats.Accepted != 1 || history.Stats.Failed != 2 {
		t.Fatalf("provider isolation failed: calls=%d history=%+v", hookCalls, history)
	}
	for _, d := range history.Items {
		if d.Channel != "webhook" && d.LastError != "credential_unavailable" {
			t.Fatalf("credential failure hidden: %+v", d)
		}
	}
	view, err := restarted.GetSettings(context.Background())
	if err != nil || view.Channels.Ntfy.Configured || view.Channels.Telegram.Configured {
		t.Fatalf("broken credentials presented configured: %+v %v", view, err)
	}
	if _, err := restarted.SendTest(context.Background(), TestRequest{Channel: "webhook", Channels: &ChannelsRequest{Webhook: &WebhookRequest{Enabled: true, URL: "https://hooks.example.test/test"}}}); err != nil {
		t.Fatalf("another provider blocked selected test: %v", err)
	}
	if _, err := restarted.SendTest(context.Background(), TestRequest{Channel: "ntfy", Channels: &ChannelsRequest{Ntfy: &NtfyRequest{Enabled: true, ServerURL: "https://ntfy.example.test", Topic: "lab"}}}); !errors.Is(err, ErrInvalidConfig) {
		t.Fatalf("missing credential test not rejected: %v", err)
	}
	if _, err := restarted.UpdateSettings(context.Background(), UpdateSettingsRequest{Channels: &ChannelsRequest{Ntfy: &NtfyRequest{Enabled: true, ServerURL: "https://ntfy.example.test", Topic: "lab", AccessToken: "replacement-secret"}}}); err != nil {
		t.Fatalf("credential replacement failed: %v", err)
	}
	loaded, err := restarted.loadSettings(context.Background())
	if err != nil || loaded.CredentialErrors["ntfy"] != "" || loaded.Channels.Ntfy.AccessToken != "replacement-secret" {
		t.Fatalf("replacement not effective: %v", err)
	}
}

func TestMalformedConfigurationIsQuarantinedAndDisabled(t *testing.T) {
	for _, raw := range []string{`{"channels": malformed-private-token`, `{"policy":{"privacy":"wrong","delivery_enabled":true}}`} {
		t.Run(raw, func(t *testing.T) {
			db := openNotificationTestStore(t)
			if err := db.SetAppSetting(context.Background(), settingsKey, raw, time.Now()); err != nil {
				t.Fatal(err)
			}
			dir := t.TempDir()
			service := NewService(db, nil)
			if err := service.ConfigureDelivery(context.Background(), dir, nil); err != nil {
				t.Fatalf("malformed settings prevented panel startup: %v", err)
			}
			settings, err := service.GetSettings(context.Background())
			if err != nil || settings.Policy.DeliveryEnabled || settings.Monitoring.Enabled || !settings.RecoveryReviewRequired {
				t.Fatalf("unsafe malformed settings recovery: %+v %v", settings, err)
			}
			files, err := filepath.Glob(filepath.Join(service.privateDir, "invalid-settings-*.json"))
			if err != nil || len(files) != 1 {
				t.Fatalf("missing private quarantine: %v %v", files, err)
			}
			info, err := os.Stat(files[0])
			if err != nil || info.Mode().Perm() != 0600 {
				t.Fatal("quarantine not private")
			}
			data, err := os.ReadFile(files[0])
			if err != nil {
				t.Fatal(err)
			}
			var preserved map[string]string
			if err := json.Unmarshal(data, &preserved); err != nil || preserved[settingsKey] != raw {
				t.Fatal("original config was not preserved")
			}
		})
	}
}

func TestPrivateCredentialMigrationRemovesLegacyShadows(t *testing.T) {
	db := openNotificationTestStore(t)
	raw := `{"channels":{"telegram":{"enabled":true,"bot_token":"legacy-private-secret","chat_id":"123"}}}`
	for _, key := range []string{v2SettingsKey, legacySettingsKey} {
		if err := db.SetAppSetting(context.Background(), key, raw, time.Now()); err != nil {
			t.Fatal(err)
		}
	}
	service := NewService(db, nil)
	if err := service.ConfigureDelivery(context.Background(), t.TempDir(), nil); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{v2SettingsKey, legacySettingsKey} {
		if _, found, err := db.AppSetting(context.Background(), key); err != nil || found {
			t.Fatalf("legacy shadow retained %s: %v", key, err)
		}
	}
	payload, _, err := db.AppSetting(context.Background(), settingsKey)
	if err != nil || strings.Contains(payload, "legacy-private-secret") {
		t.Fatal("new config stores token")
	}
	loaded, err := service.loadSettings(context.Background())
	if err != nil || loaded.Channels.Telegram.BotToken != "legacy-private-secret" {
		t.Fatalf("migration lost credential: %v", err)
	}
}

func TestSelectedChannelValidationAndTelegramProviderEnvelope(t *testing.T) {
	s, _, _, _ := durableFixture(t)
	s.sendWebhook = func(context.Context, string, WebhookPayload) error { t.Fatal("invalid URL sent"); return nil }
	if _, err := s.SendTest(context.Background(), TestRequest{Channel: "webhook", Channels: &ChannelsRequest{Webhook: &WebhookRequest{Enabled: true, URL: "file:///etc/passwd"}}}); !errors.Is(err, ErrInvalidConfig) {
		t.Fatalf("invalid URL test = %v", err)
	}
	for _, tc := range []struct {
		body   string
		status int
		retry  time.Duration
	}{{`{"ok":true}`, 0, 0}, {`{"ok":false,"error_code":403,"description":"private-secret"}`, 403, 0}, {`{"ok":false,"error_code":429,"parameters":{"retry_after":120}}`, 429, 2 * time.Minute}, {`not json`, 502, 0}, {strings.Repeat("x", 65<<10), 502, 0}} {
		response := &http.Response{StatusCode: 200, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(tc.body))}
		err := telegramResponseError(response)
		if tc.status == 0 {
			if err != nil {
				t.Fatal(err)
			}
			continue
		}
		var provider *providerError
		if !errors.As(err, &provider) || provider.Status != tc.status || provider.RetryAfter != tc.retry {
			t.Fatalf("body %q -> %v", tc.body[:min(len(tc.body), 60)], err)
		}
		if strings.Contains(err.Error(), "private-secret") {
			t.Fatal("provider description leaked")
		}
	}
}
