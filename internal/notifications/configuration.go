package notifications

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"
)

var errStoredSettings = errors.New("stored notification configuration is invalid")

type NtfySettings struct {
	Enabled     bool   `json:"enabled"`
	ServerURL   string `json:"server_url"`
	Topic       string `json:"topic"`
	AccessToken string `json:"access_token,omitempty"`
	TokenRef    string `json:"token_ref,omitempty"`
}
type NtfyRequest struct {
	Enabled          bool   `json:"enabled"`
	ServerURL        string `json:"server_url"`
	Topic            string `json:"topic"`
	AccessToken      string `json:"access_token,omitempty"`
	ClearAccessToken bool   `json:"clear_access_token,omitempty"`
}
type NtfyView struct {
	Enabled               bool   `json:"enabled"`
	Configured            bool   `json:"configured"`
	ServerURL             string `json:"server_url"`
	Topic                 string `json:"topic"`
	AccessTokenConfigured bool   `json:"access_token_configured"`
}
type WebPushSettings struct {
	Enabled bool `json:"enabled"`
}
type MonitoringSettings struct {
	Enabled   bool   `json:"enabled"`
	Host      string `json:"host"`
	TokenHash string `json:"token_hash,omitempty"`
}
type MonitoringRequest struct {
	Enabled bool   `json:"enabled"`
	Host    string `json:"host"`
}
type MonitoringView struct {
	Enabled         bool   `json:"enabled"`
	Host            string `json:"host"`
	TokenConfigured bool   `json:"token_configured"`
}

type Policy struct {
	DeliveryEnabled  bool       `json:"delivery_enabled"`
	ApplicationURL   string     `json:"application_url"`
	Privacy          string     `json:"privacy"`
	MinimumSeverity  string     `json:"minimum_severity"`
	ExcludedStackIDs []string   `json:"excluded_stack_ids"`
	MutedUntil       *time.Time `json:"muted_until,omitempty"`
	QuietHours       QuietHours `json:"quiet_hours"`
	Routes           []Route    `json:"routes"`
}
type QuietHours struct {
	Enabled       bool   `json:"enabled"`
	Timezone      string `json:"timezone"`
	Start         string `json:"start"`
	End           string `json:"end"`
	AllowCritical bool   `json:"allow_critical"`
}
type Route struct {
	Category        string   `json:"category"`
	Channels        []string `json:"channels"`
	MinimumSeverity string   `json:"minimum_severity"`
	Recovery        bool     `json:"recovery"`
}

func boolPtr(v bool) *bool   { return &v }
func isEnabled(v *bool) bool { return v != nil && *v }

func defaultPolicy() Policy {
	return Policy{DeliveryEnabled: true, Privacy: "summary", MinimumSeverity: "info", ExcludedStackIDs: []string{}, Routes: []Route{}, QuietHours: QuietHours{Timezone: "UTC", Start: "22:00", End: "07:00", AllowCritical: true}}
}
func normalizeNewEvents(events *EventToggles) {
	if events.BackupProtection == nil {
		events.BackupProtection = boolPtr(events.JobFailed)
	}
	if events.RuntimeHealthRecovered == nil {
		events.RuntimeHealthRecovered = boolPtr(false)
	}
	if events.HostRebooted == nil {
		events.HostRebooted = boolPtr(false)
	}
	if events.MonitoringAlert == nil {
		events.MonitoringAlert = boolPtr(false)
	}
	if events.ScheduleFailed == nil {
		events.ScheduleFailed = boolPtr(false)
	}
}
func mergeEvents(old, next EventToggles) EventToggles {
	if next.BackupProtection == nil {
		next.BackupProtection = old.BackupProtection
	}
	if next.RuntimeHealthRecovered == nil {
		next.RuntimeHealthRecovered = old.RuntimeHealthRecovered
	}
	if next.HostRebooted == nil {
		next.HostRebooted = old.HostRebooted
	}
	if next.MonitoringAlert == nil {
		next.MonitoringAlert = old.MonitoringAlert
	}
	if next.ScheduleFailed == nil {
		next.ScheduleFailed = old.ScheduleFailed
	}
	normalizeNewEvents(&next)
	return next
}

var topicPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

func validateNtfy(n NtfySettings, required bool) error {
	if !required && !n.Enabled && n.ServerURL == "" && n.Topic == "" && n.AccessToken == "" {
		return nil
	}
	u, err := url.Parse(n.ServerURL)
	if err != nil || u.Hostname() == "" || (u.Scheme != "https" && u.Scheme != "http") || u.User != nil || u.RawQuery != "" || u.Fragment != "" {
		return fmt.Errorf("%w: ntfy server_url must be an absolute HTTP(S) URL without credentials, query or fragment", ErrInvalidConfig)
	}
	if !topicPattern.MatchString(n.Topic) {
		return fmt.Errorf("%w: ntfy topic must contain 1–64 letters, digits, underscores or hyphens", ErrInvalidConfig)
	}
	if len(n.AccessToken) > 4096 || strings.ContainsAny(n.AccessToken, "\r\n") {
		return fmt.Errorf("%w: invalid ntfy access token", ErrInvalidConfig)
	}
	return nil
}

func severityRank(s string) int {
	switch s {
	case "info":
		return 0
	case "warning":
		return 1
	case "error":
		return 2
	case "critical":
		return 3
	}
	return -1
}

func validatePolicy(p Policy) error {
	if p.Privacy != "summary" && p.Privacy != "minimal" {
		return fmt.Errorf("%w: unsupported privacy mode", ErrInvalidConfig)
	}
	if severityRank(p.MinimumSeverity) < 0 {
		return fmt.Errorf("%w: unsupported minimum severity", ErrInvalidConfig)
	}
	if p.ApplicationURL != "" {
		u, err := url.Parse(p.ApplicationURL)
		if err != nil || u.Hostname() == "" || (u.Scheme != "https" && u.Scheme != "http") || u.User != nil || u.RawQuery != "" || u.Fragment != "" || (u.Path != "" && u.Path != "/") {
			return fmt.Errorf("%w: application_url must be an HTTP(S) origin", ErrInvalidConfig)
		}
	}
	if len(p.ExcludedStackIDs) > 200 || len(p.Routes) > 8 {
		return fmt.Errorf("%w: too many notification rules", ErrInvalidConfig)
	}
	for _, id := range p.ExcludedStackIDs {
		if len(id) > 200 || strings.TrimSpace(id) == "" {
			return fmt.Errorf("%w: invalid excluded stack", ErrInvalidConfig)
		}
	}
	if _, err := time.LoadLocation(p.QuietHours.Timezone); err != nil {
		return fmt.Errorf("%w: invalid quiet hours timezone", ErrInvalidConfig)
	}
	for _, clock := range []string{p.QuietHours.Start, p.QuietHours.End} {
		if _, err := time.Parse("15:04", clock); err != nil {
			return fmt.Errorf("%w: quiet hours use HH:MM", ErrInvalidConfig)
		}
	}
	if p.QuietHours.Enabled && p.QuietHours.Start == p.QuietHours.End {
		return fmt.Errorf("%w: quiet hours start and end must differ", ErrInvalidConfig)
	}
	seen := map[string]bool{}
	for _, r := range p.Routes {
		if !slices.Contains([]string{"jobs", "updates", "backups", "runtime", "host", "monitoring", "stacklab", "schedules"}, r.Category) || seen[r.Category] || severityRank(r.MinimumSeverity) < 0 {
			return fmt.Errorf("%w: invalid or duplicate category route", ErrInvalidConfig)
		}
		seen[r.Category] = true
		if len(r.Channels) > 4 {
			return fmt.Errorf("%w: too many route channels", ErrInvalidConfig)
		}
		channels := map[string]bool{}
		for _, ch := range r.Channels {
			if !slices.Contains([]string{"webhook", "telegram", "ntfy", "web_push"}, ch) || channels[ch] {
				return fmt.Errorf("%w: unsupported or duplicate channel", ErrInvalidConfig)
			}
			channels[ch] = true
		}
	}
	return nil
}

// Quiet-hours checks use local wall time; advancing in absolute minutes also
// handles a missing or repeated clock time at a daylight-saving transition.
func quietUntil(p Policy, severity string, now time.Time) time.Time {
	q := p.QuietHours
	if !q.Enabled || (severity == "critical" && q.AllowCritical) {
		return time.Time{}
	}
	loc, err := time.LoadLocation(q.Timezone)
	if err != nil {
		return now.Add(time.Hour)
	}
	inside := func(t time.Time) bool {
		clock := t.In(loc).Format("15:04")
		if q.Start < q.End {
			return clock >= q.Start && clock < q.End
		}
		return clock >= q.Start || clock < q.End
	}
	if !inside(now) {
		return time.Time{}
	}
	for t := now.Truncate(time.Minute).Add(time.Minute); t.Before(now.Add(26 * time.Hour)); t = t.Add(time.Minute) {
		if !inside(t) {
			return t
		}
	}
	return now.Add(26 * time.Hour)
}

func (s *Service) RotateMonitoringToken(ctx context.Context) (string, error) {
	s.settingsMu.Lock()
	defer s.settingsMu.Unlock()
	settings, err := s.loadSettings(ctx)
	if err != nil {
		return "", err
	}
	raw := make([]byte, 32)
	if _, err = rand.Read(raw); err != nil {
		return "", err
	}
	token := hex.EncodeToString(raw)
	sum := sha256.Sum256([]byte(token))
	settings.Monitoring.TokenHash = hex.EncodeToString(sum[:])
	if err = s.saveSettings(ctx, settings); err != nil {
		return "", err
	}
	return token, nil
}

func (s *Service) readSecret(ref string) (string, error) {
	if s.privateDir == "" || !strings.HasPrefix(ref, "secret-") || filepath.Base(ref) != ref {
		return "", errors.New("invalid notification secret reference")
	}
	path := filepath.Join(s.privateDir, ref)
	info, err := os.Lstat(path)
	if err != nil {
		return "", errors.New("notification credential is unavailable")
	}
	if !info.Mode().IsRegular() || info.Mode().Perm()&0077 != 0 || info.Size() > 8192 {
		return "", errors.New("notification credential permissions or size are invalid")
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return "", errors.New("notification credential is unavailable")
	}
	value := strings.TrimSpace(string(b))
	if value == "" {
		return "", errors.New("notification credential is empty")
	}
	return value, nil
}
func (s *Service) writeSecret(value, ref string) (string, error) {
	if value == "" {
		// Missing files are a per-channel fault, not permission to remove the
		// credential and send anonymously. Explicit clear removes the reference.
		return ref, nil
	}
	if ref != "" {
		if old, err := s.readSecret(ref); err == nil && old == value {
			return ref, nil
		}
	}
	f, err := os.CreateTemp(s.privateDir, "secret-")
	if err != nil {
		return "", err
	}
	name := f.Name()
	ok := false
	defer func() {
		_ = f.Close()
		if !ok {
			_ = os.Remove(name)
		}
	}()
	if _, err = f.WriteString(value); err != nil {
		return "", err
	}
	if err = f.Sync(); err != nil {
		return "", err
	}
	if err = f.Close(); err != nil {
		return "", err
	}
	d, err := os.Open(s.privateDir)
	if err != nil {
		return "", err
	}
	err = d.Sync()
	_ = d.Close()
	if err != nil {
		return "", err
	}
	ok = true
	return filepath.Base(name), nil
}

func validateTestChannel(settings Settings, channel string) error {
	if settings.CredentialErrors[channel] != "" {
		return fmt.Errorf("%w: %s credential is unavailable; replace or explicitly clear it", ErrInvalidConfig, channel)
	}
	selected := defaultSettings()
	switch channel {
	case "webhook":
		selected.Channels.Webhook = settings.Channels.Webhook
		selected.Channels.Webhook.Enabled = true
	case "telegram":
		selected.Channels.Telegram = settings.Channels.Telegram
		selected.Channels.Telegram.Enabled = true
	case "ntfy":
		selected.Channels.Ntfy = settings.Channels.Ntfy
		selected.Channels.Ntfy.Enabled = true
	default:
		return fmt.Errorf("%w: unsupported test channel", ErrInvalidConfig)
	}
	return validateSettings(selected)
}

func (s *Service) quarantineInvalidSettings(ctx context.Context) error {
	values := map[string]string{}
	for _, key := range []string{settingsKey, v2SettingsKey, legacySettingsKey} {
		raw, found, err := s.store.AppSetting(ctx, key)
		if err != nil {
			return err
		}
		if found {
			values[key] = raw
		}
	}
	data, err := json.Marshal(values)
	if err != nil {
		return err
	}
	file, err := os.CreateTemp(s.privateDir, "invalid-settings-*.json")
	if err != nil {
		return err
	}
	complete := false
	defer func() {
		_ = file.Close()
		if !complete {
			_ = os.Remove(file.Name())
		}
	}()
	if err := file.Chmod(0600); err != nil {
		return err
	}
	if _, err := file.Write(data); err != nil {
		return err
	}
	if err := file.Sync(); err != nil {
		return err
	}
	if err := file.Close(); err != nil {
		return err
	}
	directory, err := os.Open(s.privateDir)
	if err != nil {
		return err
	}
	err = directory.Sync()
	_ = directory.Close()
	if err != nil {
		return err
	}
	complete = true
	return s.store.SetAppSetting(ctx, "notification_restore_notice_v1", `{"review_required":true}`, s.now())
}
func (s *Service) encodeSettings(settings Settings) ([]byte, error) {
	if s.privateDir != "" {
		var err error
		settings.Channels.Telegram.TokenRef, err = s.writeSecret(settings.Channels.Telegram.BotToken, settings.Channels.Telegram.TokenRef)
		if err != nil {
			return nil, err
		}
		settings.Channels.Telegram.BotToken = ""
		settings.Channels.Ntfy.TokenRef, err = s.writeSecret(settings.Channels.Ntfy.AccessToken, settings.Channels.Ntfy.TokenRef)
		if err != nil {
			return nil, err
		}
		settings.Channels.Ntfy.AccessToken = ""
	}
	return json.Marshal(settings)
}
