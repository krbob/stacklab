package notifications

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"os/exec"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"stacklab/internal/hostinfo"
	"stacklab/internal/push"
	"stacklab/internal/stacks"
	"stacklab/internal/store"
)

const (
	settingsKey                  = "notifications_v3"
	v2SettingsKey                = "notifications_v2"
	legacySettingsKey            = "notifications_webhook_v1"
	stacklabJournalStateKey      = "notifications_stacklab_journal_state_v1"
	runtimeHealthStateKey        = "notifications_runtime_health_state_v1"
	runtimeLogStateKey           = "notifications_runtime_log_state_v1"
	stacklabJournalPollLimit     = 200
	stacklabJournalMaxBatchFetch = 5
	runtimeLogTailLimit          = 200
	runtimeLogErrorThreshold     = 3
	runtimeLogReadTimeout        = 3 * time.Second
)

var ErrInvalidConfig = errors.New("invalid notification config")
var runtimeLogErrorPattern = regexp.MustCompile(`(?i)\b(error|fatal|panic|exception|traceback|critical)\b`)

type Store interface {
	AppSetting(ctx context.Context, key string) (string, bool, error)
	SetAppSetting(ctx context.Context, key, valueJSON string, updatedAt time.Time) error
	ListJobEvents(ctx context.Context, jobID string) ([]store.JobEvent, error)
}

type StackInspector interface {
	List(ctx context.Context, query stacks.ListQuery) (stacks.StackListResponse, error)
	Get(ctx context.Context, stackID string) (stacks.StackDetailResponse, error)
}

type StacklabLogReader interface {
	StacklabLogs(ctx context.Context, query hostinfo.LogsQuery) (hostinfo.StacklabLogsResponse, error)
}

type webhookSender func(ctx context.Context, target string, payload WebhookPayload) error
type telegramSender func(ctx context.Context, botToken, chatID, text string) error

type EventToggles struct {
	JobFailed                bool  `json:"job_failed"`
	JobSucceededWithWarnings bool  `json:"job_succeeded_with_warnings"`
	MaintenanceSucceeded     bool  `json:"maintenance_succeeded"`
	PostUpdateRecoveryFailed bool  `json:"post_update_recovery_failed"`
	StacklabServiceError     bool  `json:"stacklab_service_error"`
	RuntimeHealthDegraded    bool  `json:"runtime_health_degraded"`
	RuntimeLogErrorBurst     bool  `json:"runtime_log_error_burst"`
	BackupProtection         *bool `json:"backup_protection,omitempty"`
	RuntimeHealthRecovered   *bool `json:"runtime_health_recovered,omitempty"`
	HostRebooted             *bool `json:"host_rebooted,omitempty"`
	MonitoringAlert          *bool `json:"monitoring_alert,omitempty"`
	ScheduleFailed           *bool `json:"schedule_failed,omitempty"`
}

type Settings struct {
	Events           EventToggles       `json:"events"`
	Channels         Channels           `json:"channels"`
	Policy           Policy             `json:"policy"`
	Monitoring       MonitoringSettings `json:"monitoring"`
	CredentialErrors map[string]string  `json:"-"`
}

type Channels struct {
	Webhook  WebhookSettings  `json:"webhook"`
	Telegram TelegramSettings `json:"telegram"`
	Ntfy     NtfySettings     `json:"ntfy"`
	WebPush  WebPushSettings  `json:"web_push"`
}

type WebhookSettings struct {
	Enabled bool   `json:"enabled"`
	URL     string `json:"url"`
}

type TelegramSettings struct {
	Enabled  bool   `json:"enabled"`
	BotToken string `json:"bot_token"`
	ChatID   string `json:"chat_id"`
	TokenRef string `json:"token_ref,omitempty"`
}

type SettingsResponse struct {
	// Legacy v1 webhook fields kept for backward compatibility with the current UI.
	Enabled                bool           `json:"enabled"`
	Configured             bool           `json:"configured"`
	WebhookURL             string         `json:"webhook_url"`
	Events                 EventToggles   `json:"events"`
	Channels               ChannelsView   `json:"channels"`
	Policy                 Policy         `json:"policy"`
	Monitoring             MonitoringView `json:"monitoring"`
	RecoveryReviewRequired bool           `json:"recovery_review_required"`
}

type ChannelsView struct {
	Webhook  WebhookView     `json:"webhook"`
	Telegram TelegramView    `json:"telegram"`
	Ntfy     NtfyView        `json:"ntfy"`
	WebPush  WebPushSettings `json:"web_push"`
}

type WebhookView struct {
	Enabled    bool   `json:"enabled"`
	Configured bool   `json:"configured"`
	URL        string `json:"url"`
}

type TelegramView struct {
	Enabled            bool   `json:"enabled"`
	Configured         bool   `json:"configured"`
	BotTokenConfigured bool   `json:"bot_token_configured"`
	ChatID             string `json:"chat_id"`
}

type UpdateSettingsRequest struct {
	// Legacy v1 webhook fields kept for backward compatibility with the current UI.
	Enabled    bool               `json:"enabled"`
	WebhookURL string             `json:"webhook_url"`
	Events     EventToggles       `json:"events"`
	Channels   *ChannelsRequest   `json:"channels,omitempty"`
	Policy     *Policy            `json:"policy,omitempty"`
	Monitoring *MonitoringRequest `json:"monitoring,omitempty"`
}

type ChannelsRequest struct {
	Webhook  *WebhookRequest  `json:"webhook,omitempty"`
	Telegram *TelegramRequest `json:"telegram,omitempty"`
	Ntfy     *NtfyRequest     `json:"ntfy,omitempty"`
	WebPush  *WebPushSettings `json:"web_push,omitempty"`
}

type WebhookRequest struct {
	Enabled bool   `json:"enabled"`
	URL     string `json:"url"`
}

type TelegramRequest struct {
	Enabled       bool   `json:"enabled"`
	BotToken      string `json:"bot_token"`
	ChatID        string `json:"chat_id"`
	ClearBotToken bool   `json:"clear_bot_token,omitempty"`
}

type TestRequest struct {
	Channel    string           `json:"channel,omitempty"`
	Enabled    bool             `json:"enabled"`
	WebhookURL string           `json:"webhook_url"`
	Events     EventToggles     `json:"events"`
	Channels   *ChannelsRequest `json:"channels,omitempty"`
}

type TestResponse struct {
	Sent    bool   `json:"sent"`
	Channel string `json:"channel"`
}

type WebhookPayload struct {
	EventID         string                `json:"event_id,omitempty"`
	Category        string                `json:"category,omitempty"`
	Severity        string                `json:"severity,omitempty"`
	ResourceID      string                `json:"resource_id,omitempty"`
	IncidentID      string                `json:"incident_id,omitempty"`
	Transition      string                `json:"transition,omitempty"`
	DetailsURL      string                `json:"details_url,omitempty"`
	SourceKey       string                `json:"-"`
	Backup          *BackupSummary        `json:"backup,omitempty"`
	Event           string                `json:"event"`
	SentAt          time.Time             `json:"sent_at"`
	Source          string                `json:"source"`
	Summary         string                `json:"summary"`
	Job             *WebhookJob           `json:"job,omitempty"`
	WarningCount    int                   `json:"warning_count,omitempty"`
	PostUpdate      *PostUpdateSummary    `json:"post_update,omitempty"`
	StacklabService *StacklabServiceAlert `json:"stacklab_service,omitempty"`
	RuntimeHealth   *RuntimeHealthSummary `json:"runtime_health,omitempty"`
	RuntimeLog      *RuntimeLogSummary    `json:"runtime_log,omitempty"`
}

type WebhookJob struct {
	ID           string     `json:"id"`
	Action       string     `json:"action"`
	State        string     `json:"state"`
	StackID      *string    `json:"stack_id,omitempty"`
	RequestedAt  time.Time  `json:"requested_at"`
	StartedAt    *time.Time `json:"started_at,omitempty"`
	FinishedAt   *time.Time `json:"finished_at,omitempty"`
	ErrorCode    string     `json:"error_code,omitempty"`
	ErrorMessage string     `json:"error_message,omitempty"`
	DurationMS   *int       `json:"duration_ms,omitempty"`
}

type PostUpdateSummary struct {
	FailedStacks []PostUpdateFailure `json:"failed_stacks"`
}

type PostUpdateFailure struct {
	StackID                 string `json:"stack_id"`
	RuntimeState            string `json:"runtime_state,omitempty"`
	DisplayState            string `json:"display_state,omitempty"`
	UnhealthyContainerCount int    `json:"unhealthy_container_count,omitempty"`
	RunningContainerCount   int    `json:"running_container_count,omitempty"`
	TotalContainerCount     int    `json:"total_container_count,omitempty"`
	Reason                  string `json:"reason,omitempty"`
}

type StacklabServiceAlert struct {
	EntryCount      int       `json:"entry_count"`
	FirstTimestamp  time.Time `json:"first_timestamp,omitempty"`
	LastTimestamp   time.Time `json:"last_timestamp,omitempty"`
	SampleMessages  []string  `json:"sample_messages,omitempty"`
	LatestCursor    string    `json:"latest_cursor,omitempty"`
	CooldownSeconds int       `json:"cooldown_seconds,omitempty"`
}

type stacklabJournalState struct {
	Cursor          string    `json:"cursor"`
	LastFingerprint string    `json:"last_fingerprint,omitempty"`
	LastNotifiedAt  time.Time `json:"last_notified_at,omitempty"`
}

type runtimeHealthState struct {
	Fingerprint    string    `json:"fingerprint,omitempty"`
	LastNotifiedAt time.Time `json:"last_notified_at,omitempty"`
}

type runtimeLogState struct {
	LastCheckedAt  time.Time `json:"last_checked_at,omitempty"`
	Fingerprint    string    `json:"fingerprint,omitempty"`
	LastNotifiedAt time.Time `json:"last_notified_at,omitempty"`
}

type runtimeContainerLogEntry struct {
	Timestamp time.Time
	Message   string
}

type RuntimeHealthSummary struct {
	AffectedStacks []RuntimeHealthFailure `json:"affected_stacks"`
}

type RuntimeLogSummary struct {
	WindowStart    time.Time           `json:"window_start,omitempty"`
	WindowEnd      time.Time           `json:"window_end,omitempty"`
	AffectedStacks []RuntimeLogFailure `json:"affected_stacks"`
}

type RuntimeLogFailure struct {
	StackID            string   `json:"stack_id"`
	MatchingEntryCount int      `json:"matching_entry_count"`
	ContainerCount     int      `json:"container_count,omitempty"`
	Containers         []string `json:"containers,omitempty"`
	SampleMessages     []string `json:"sample_messages,omitempty"`
}

type RuntimeHealthFailure struct {
	StackID                  string   `json:"stack_id"`
	RuntimeState             string   `json:"runtime_state,omitempty"`
	DisplayState             string   `json:"display_state,omitempty"`
	UnhealthyContainerCount  int      `json:"unhealthy_container_count,omitempty"`
	RestartingContainerCount int      `json:"restarting_container_count,omitempty"`
	RunningContainerCount    int      `json:"running_container_count,omitempty"`
	TotalContainerCount      int      `json:"total_container_count,omitempty"`
	Reasons                  []string `json:"reasons,omitempty"`
}

type Service struct {
	store          Store
	logger         *slog.Logger
	stackInspector StackInspector
	stacklabLogs   StacklabLogReader
	durable        *store.Store
	push           *push.Service
	privateDir     string
	settingsMu     sync.Mutex
	observationMu  sync.Mutex
	wake           chan struct{}
	readBootID     func() (string, error)
	sendWebhook    webhookSender
	sendTelegram   telegramSender
	sendNtfy       func(context.Context, NtfySettings, WebhookPayload) error
	readLogs       func(ctx context.Context, containerID string, since time.Time) ([]runtimeContainerLogEntry, error)
	now            func() time.Time
	pollInterval   time.Duration
	alertCooldown  time.Duration
	logReadTimeout time.Duration
}

func NewService(settingStore Store, logger *slog.Logger) *Service {
	client := &http.Client{Timeout: 5 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	return &Service{
		store:      settingStore,
		logger:     logger,
		wake:       make(chan struct{}, 1),
		readBootID: readLinuxBootID,
		sendNtfy: func(ctx context.Context, settings NtfySettings, payload WebhookPayload) error {
			return sendNtfyMessage(ctx, client, settings, payload)
		},
		sendWebhook: func(ctx context.Context, target string, payload WebhookPayload) error {
			return sendWebhookMessage(ctx, client, target, payload)
		},
		sendTelegram: func(ctx context.Context, botToken, chatID, text string) error {
			return sendTelegramMessage(ctx, client, botToken, chatID, text)
		},
		readLogs: func(ctx context.Context, containerID string, since time.Time) ([]runtimeContainerLogEntry, error) {
			args := []string{
				"logs",
				"--timestamps",
				"--since", since.UTC().Format(time.RFC3339),
				"--tail", strconv.Itoa(runtimeLogTailLimit),
				containerID,
			}
			cmd := exec.CommandContext(ctx, "docker", args...)
			output, err := cmd.CombinedOutput()
			if err != nil {
				return nil, fmt.Errorf("docker logs %s: %w", containerID, err)
			}
			return parseRuntimeContainerLogOutput(output, since), nil
		},
		now:            func() time.Time { return time.Now().UTC() },
		pollInterval:   30 * time.Second,
		alertCooldown:  15 * time.Minute,
		logReadTimeout: runtimeLogReadTimeout,
	}
}

func sendWebhookMessage(ctx context.Context, client *http.Client, target string, payload WebhookPayload) error {
	body, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("marshal webhook payload: %w", err)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, target, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("build webhook request: %w", redactWebhookError(err, target))
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "Stacklab-Notifications/1")
	req.Header.Set("X-Stacklab-Event", payload.Event)
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("send webhook request: %w", redactWebhookError(err, target))
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return responseError(resp)
	}
	return nil
}

func redactWebhookError(err error, target string) error {
	if err == nil {
		return nil
	}
	if target == "" {
		return err
	}
	redacted := redactWebhookTarget(target)
	message := strings.ReplaceAll(err.Error(), target, redacted)
	if parsed, parseErr := url.Parse(target); parseErr == nil && parsed.String() != "" {
		message = strings.ReplaceAll(message, parsed.String(), redacted)
	}
	return errors.New(message)
}

func redactWebhookTarget(target string) string {
	parsed, err := url.Parse(target)
	if err != nil || parsed.Scheme == "" || parsed.Host == "" {
		return "<redacted-webhook-url>"
	}
	return parsed.Scheme + "://" + parsed.Host + "/<redacted>"
}

func sendTelegramMessage(ctx context.Context, client *http.Client, botToken, chatID, text string) error {
	body, err := json.Marshal(map[string]any{
		"chat_id":                  chatID,
		"text":                     text,
		"disable_web_page_preview": true,
	})
	if err != nil {
		return fmt.Errorf("marshal telegram payload: %w", err)
	}
	endpoint := fmt.Sprintf("https://api.telegram.org/bot%s/sendMessage", botToken)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return fmt.Errorf("build telegram request: %w", redactTelegramError(err, botToken))
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", "Stacklab-Notifications/1")
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("send telegram request: %w", redactTelegramError(err, botToken))
	}
	defer resp.Body.Close()
	return telegramResponseError(resp)
}

func redactTelegramError(err error, botToken string) error {
	if err == nil || botToken == "" {
		return err
	}
	return errors.New(strings.ReplaceAll(err.Error(), botToken, "<redacted>"))
}

func (s *Service) SetStackInspector(inspector StackInspector) {
	s.stackInspector = inspector
}

func (s *Service) SetStacklabLogReader(reader StacklabLogReader) {
	s.stacklabLogs = reader
}

func (s *Service) StartBackground(ctx context.Context) {
	go s.RunBackground(ctx)
}

func (s *Service) RunBackground(ctx context.Context) {
	if s.durable != nil {
		s.runDurableBackground(ctx)
		return
	}
	if s.stacklabLogs == nil && s.stackInspector == nil {
		return
	}
	s.runStacklabSelfHealthLoop(ctx)
}

func (s *Service) GetSettings(ctx context.Context) (SettingsResponse, error) {
	settings, err := s.loadSettings(ctx)
	if err != nil {
		return SettingsResponse{}, err
	}
	response := settingsResponse(settings)
	raw, found, err := s.store.AppSetting(ctx, "notification_restore_notice_v1")
	if err != nil {
		return SettingsResponse{}, err
	}
	if found {
		var notice struct {
			ReviewRequired bool `json:"review_required"`
		}
		if err := json.Unmarshal([]byte(raw), &notice); err != nil {
			return SettingsResponse{}, err
		}
		response.RecoveryReviewRequired = notice.ReviewRequired
	}
	return response, nil
}

func (s *Service) UpdateSettings(ctx context.Context, request UpdateSettingsRequest) (SettingsResponse, error) {
	s.settingsMu.Lock()
	defer s.settingsMu.Unlock()
	settings, err := s.settingsFromUpdateRequest(ctx, request)
	if err != nil {
		return SettingsResponse{}, err
	}
	if err := validateSettings(settings); err != nil {
		return SettingsResponse{}, err
	}
	if err := s.saveSettings(ctx, settings); err != nil {
		return SettingsResponse{}, err
	}
	if request.Policy != nil && request.Policy.DeliveryEnabled {
		if err := s.store.SetAppSetting(ctx, "notification_restore_notice_v1", `{"review_required":false}`, s.now()); err != nil {
			return SettingsResponse{}, err
		}
	}
	s.signal()
	return s.GetSettings(ctx)
}

func (s *Service) SendTest(ctx context.Context, request TestRequest) (TestResponse, error) {
	settings, err := s.settingsFromTestRequest(ctx, request)
	if err != nil {
		return TestResponse{}, err
	}
	payload := WebhookPayload{
		Event:   "test_notification",
		SentAt:  s.now(),
		Source:  "stacklab",
		Summary: "Stacklab test notification",
	}
	channel := strings.TrimSpace(request.Channel)
	if channel == "" {
		channel = "webhook"
	}
	if err := validateTestChannel(settings, channel); err != nil {
		return TestResponse{}, err
	}
	switch channel {
	case "webhook":
		if err := s.sendWebhook(ctx, settings.Channels.Webhook.URL, payload); err != nil {
			return TestResponse{}, err
		}
	case "telegram":
		if err := s.sendTelegram(ctx, settings.Channels.Telegram.BotToken, settings.Channels.Telegram.ChatID, buildTelegramText(payload)); err != nil {
			return TestResponse{}, err
		}
	case "ntfy":
		if err := validateNtfy(settings.Channels.Ntfy, true); err != nil {
			return TestResponse{}, err
		}
		if err := s.sendNtfy(ctx, settings.Channels.Ntfy, payload); err != nil {
			return TestResponse{}, err
		}
	default:
		return TestResponse{}, fmt.Errorf("%w: unsupported channel", ErrInvalidConfig)
	}
	return TestResponse{Sent: true, Channel: channel}, nil
}

func (s *Service) DispatchJobAsync(job store.Job) {
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if err := s.DispatchJob(ctx, job); err != nil && s.logger != nil {
			s.logger.Warn("dispatch notification failed", slog.String("job_id", job.ID), slog.String("err", err.Error()))
		}
	}()
}

func (s *Service) DispatchJob(ctx context.Context, job store.Job) error {
	if s.durable != nil {
		return s.enqueueJob(ctx, job, "")
	}
	settings, err := s.loadSettings(ctx)
	if err != nil {
		return err
	}

	payload, ok, err := s.buildJobPayload(ctx, job, settings)
	if err != nil {
		return err
	}
	if !ok {
		return nil
	}

	return s.dispatchPayload(ctx, settings, payload)
}

func (s *Service) dispatchPayload(ctx context.Context, settings Settings, payload WebhookPayload) error {
	if s.durable != nil {
		return s.enqueuePayload(ctx, settings, payload, "")
	}
	var errs []error

	if settings.Channels.Webhook.Enabled && settings.Channels.Webhook.URL != "" {
		if err := s.sendWebhook(ctx, settings.Channels.Webhook.URL, payload); err != nil {
			errs = append(errs, err)
		}
	}
	if settings.Channels.Telegram.Enabled && settings.Channels.Telegram.BotToken != "" && settings.Channels.Telegram.ChatID != "" {
		if err := s.sendTelegram(ctx, settings.Channels.Telegram.BotToken, settings.Channels.Telegram.ChatID, buildTelegramText(payload)); err != nil {
			errs = append(errs, err)
		}
	}
	if settings.Channels.Ntfy.Enabled {
		if err := s.sendNtfy(ctx, settings.Channels.Ntfy, payload); err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func (s *Service) buildJobPayload(ctx context.Context, job store.Job, settings Settings) (WebhookPayload, bool, error) {
	events, err := s.store.ListJobEvents(ctx, job.ID)
	if err != nil {
		return WebhookPayload{}, false, err
	}
	warningCount := 0
	for _, event := range events {
		if event.Event == "job_warning" {
			if job.State == "succeeded" && event.Step != nil && (event.Step.Action == "pull" || event.Step.Action == "build") && strings.Contains(event.Message, "; retrying in ") {
				// Successful bounded retries are diagnostic progress, not an
				// unresolved warning requiring a separate phone notification.
				continue
			}
			warningCount++
		}
	}

	eventType := ""
	var postUpdate *PostUpdateSummary
	switch {
	case (job.State == "failed" || job.State == "timed_out") && settings.Events.JobFailed:
		eventType = "job_failed"
	case job.State == "succeeded":
		if job.Action == "update_stacks" && settings.Events.PostUpdateRecoveryFailed {
			failures, err := s.inspectPostUpdateFailures(ctx, job)
			if err != nil {
				return WebhookPayload{}, false, err
			}
			if len(failures) > 0 {
				eventType = "post_update_recovery_failed"
				postUpdate = &PostUpdateSummary{FailedStacks: failures}
				break
			}
		}
		if warningCount > 0 && settings.Events.JobSucceededWithWarnings {
			eventType = "job_succeeded_with_warnings"
			break
		}
		if isMaintenanceAction(job.Action) && settings.Events.MaintenanceSucceeded {
			eventType = "maintenance_succeeded"
			break
		}
		return WebhookPayload{}, false, nil
	default:
		return WebhookPayload{}, false, nil
	}

	var durationMS *int
	if job.StartedAt != nil && job.FinishedAt != nil {
		duration := int(job.FinishedAt.Sub(*job.StartedAt).Milliseconds())
		durationMS = &duration
	}

	var stackID *string
	if job.StackID != "" {
		stackID = &job.StackID
	}

	summary := buildSummary(eventType, job, warningCount)
	var backupSummary *BackupSummary
	if strings.HasPrefix(job.Action, "backup_") {
		backupSummary = s.backupJobSummary(ctx, job)
		if backupSummary != nil {
			summary += ": " + backupSummary.PlanName + " (" + strings.Join(backupSummary.Destinations, ", ") + ")"
		}
	}
	payload := WebhookPayload{
		Event:        eventType,
		SentAt:       s.now(),
		Source:       "stacklab",
		Summary:      summary,
		Backup:       backupSummary,
		WarningCount: warningCount,
		PostUpdate:   postUpdate,
		Job: &WebhookJob{
			ID:           job.ID,
			Action:       job.Action,
			State:        job.State,
			StackID:      stackID,
			RequestedAt:  job.RequestedAt,
			StartedAt:    job.StartedAt,
			FinishedAt:   job.FinishedAt,
			ErrorCode:    job.ErrorCode,
			ErrorMessage: job.ErrorMessage,
			DurationMS:   durationMS,
		},
	}
	return payload, true, nil
}

func (s *Service) loadSettings(ctx context.Context) (Settings, error) {
	raw, ok, err := s.store.AppSetting(ctx, settingsKey)
	if err != nil {
		return Settings{}, err
	}
	if !ok {
		raw, ok, err = s.store.AppSetting(ctx, v2SettingsKey)
		if err != nil {
			return Settings{}, err
		}
	}
	if !ok {
		raw, ok, err = s.store.AppSetting(ctx, legacySettingsKey)
		if err != nil {
			return Settings{}, err
		}
	}
	if !ok {
		return defaultSettings(), nil
	}

	type persistedCompat struct {
		Enabled    *bool              `json:"enabled"`
		WebhookURL string             `json:"webhook_url"`
		Events     EventToggles       `json:"events"`
		Channels   Channels           `json:"channels"`
		Policy     *Policy            `json:"policy"`
		Monitoring MonitoringSettings `json:"monitoring"`
	}

	compat := persistedCompat{
		Events:   defaultSettings().Events,
		Channels: defaultSettings().Channels,
	}
	compat.Events.BackupProtection = nil
	if err := json.Unmarshal([]byte(raw), &compat); err != nil {
		return Settings{}, fmt.Errorf("%w: malformed JSON", errStoredSettings)
	}

	settings := defaultSettings()
	settings.Events = compat.Events
	settings.Channels = compat.Channels
	settings.Monitoring = compat.Monitoring
	if compat.Policy != nil {
		settings.Policy = *compat.Policy
	}
	normalizeNewEvents(&settings.Events)
	if compat.Enabled != nil {
		settings.Channels.Webhook.Enabled = *compat.Enabled
	}
	if strings.TrimSpace(compat.WebhookURL) != "" {
		settings.Channels.Webhook.URL = strings.TrimSpace(compat.WebhookURL)
	}
	settings.Channels.Webhook.URL = strings.TrimSpace(settings.Channels.Webhook.URL)
	settings.Channels.Telegram.BotToken = strings.TrimSpace(settings.Channels.Telegram.BotToken)
	settings.Channels.Telegram.ChatID = strings.TrimSpace(settings.Channels.Telegram.ChatID)
	settings.CredentialErrors = map[string]string{}
	if settings.Channels.Telegram.TokenRef != "" {
		settings.Channels.Telegram.BotToken, err = s.readSecret(settings.Channels.Telegram.TokenRef)
		if err != nil {
			settings.Channels.Telegram.BotToken = ""
			settings.CredentialErrors["telegram"] = "credential_unavailable"
		}
	}
	if settings.Channels.Ntfy.TokenRef != "" {
		settings.Channels.Ntfy.AccessToken, err = s.readSecret(settings.Channels.Ntfy.TokenRef)
		if err != nil {
			settings.Channels.Ntfy.AccessToken = ""
			settings.CredentialErrors["ntfy"] = "credential_unavailable"
		}
	}
	if err := validatePolicy(settings.Policy); err != nil {
		return Settings{}, fmt.Errorf("%w: invalid policy", errStoredSettings)
	}
	return settings, nil
}

func (s *Service) saveSettings(ctx context.Context, settings Settings) error {
	payload, err := s.encodeSettings(settings)
	if err != nil {
		return fmt.Errorf("marshal notification settings: %w", err)
	}
	if durable, ok := s.store.(interface {
		SaveNotificationSettings(context.Context, string, time.Time) error
	}); ok && s.privateDir != "" {
		return durable.SaveNotificationSettings(ctx, string(payload), s.now())
	}
	return s.store.SetAppSetting(ctx, settingsKey, string(payload), s.now())
}

func defaultSettings() Settings {
	return Settings{
		Policy: defaultPolicy(),
		Events: EventToggles{
			JobFailed:                true,
			JobSucceededWithWarnings: true,
			MaintenanceSucceeded:     false,
			PostUpdateRecoveryFailed: false,
			StacklabServiceError:     false,
			RuntimeHealthDegraded:    false,
			RuntimeLogErrorBurst:     false,
			BackupProtection:         boolPtr(true),
			RuntimeHealthRecovered:   boolPtr(false),
			HostRebooted:             boolPtr(false),
			MonitoringAlert:          boolPtr(false),
			ScheduleFailed:           boolPtr(false),
		},
		Channels: Channels{
			Webhook: WebhookSettings{
				Enabled: false,
				URL:     "",
			},
			Telegram: TelegramSettings{
				Enabled:  false,
				BotToken: "",
				ChatID:   "",
			},
		},
	}
}

func settingsResponse(settings Settings) SettingsResponse {
	return SettingsResponse{
		Enabled:    settings.Channels.Webhook.Enabled,
		Configured: settings.Channels.Webhook.URL != "",
		WebhookURL: settings.Channels.Webhook.URL,
		Events:     settings.Events,
		Policy:     settings.Policy,
		Monitoring: MonitoringView{Enabled: settings.Monitoring.Enabled, Host: settings.Monitoring.Host, TokenConfigured: settings.Monitoring.TokenHash != ""},
		Channels: ChannelsView{
			Ntfy:    NtfyView{Enabled: settings.Channels.Ntfy.Enabled, Configured: settings.Channels.Ntfy.ServerURL != "" && settings.Channels.Ntfy.Topic != "" && settings.CredentialErrors["ntfy"] == "", ServerURL: settings.Channels.Ntfy.ServerURL, Topic: settings.Channels.Ntfy.Topic, AccessTokenConfigured: settings.Channels.Ntfy.AccessToken != ""},
			WebPush: settings.Channels.WebPush,
			Webhook: WebhookView{
				Enabled:    settings.Channels.Webhook.Enabled,
				Configured: settings.Channels.Webhook.URL != "",
				URL:        settings.Channels.Webhook.URL,
			},
			Telegram: TelegramView{
				Enabled:            settings.Channels.Telegram.Enabled,
				Configured:         settings.Channels.Telegram.BotToken != "" && settings.Channels.Telegram.ChatID != "",
				BotTokenConfigured: settings.Channels.Telegram.BotToken != "",
				ChatID:             settings.Channels.Telegram.ChatID,
			},
		},
	}
}

func validateSettings(settings Settings) error {
	if err := validatePolicy(settings.Policy); err != nil {
		return err
	}
	if err := validateNtfy(settings.Channels.Ntfy, false); err != nil {
		return err
	}
	if len(settings.Monitoring.Host) > 255 || strings.ContainsAny(settings.Monitoring.Host, "\r\n") {
		return fmt.Errorf("%w: invalid monitoring host", ErrInvalidConfig)
	}
	webhook := settings.Channels.Webhook
	if webhook.Enabled || strings.TrimSpace(webhook.URL) != "" {
		if strings.TrimSpace(webhook.URL) == "" {
			return fmt.Errorf("%w: webhook_url is required", ErrInvalidConfig)
		}
		parsed, err := url.Parse(webhook.URL)
		if err != nil || parsed.Scheme == "" || parsed.Host == "" {
			return fmt.Errorf("%w: webhook_url must be a valid absolute URL", ErrInvalidConfig)
		}
		if parsed.Scheme != "http" && parsed.Scheme != "https" {
			return fmt.Errorf("%w: webhook_url must use http or https", ErrInvalidConfig)
		}
	}

	telegram := settings.Channels.Telegram
	if telegram.Enabled || telegram.BotToken != "" || telegram.ChatID != "" {
		if telegram.BotToken == "" && telegram.TokenRef == "" {
			return fmt.Errorf("%w: telegram bot_token is required", ErrInvalidConfig)
		}
		if telegram.ChatID == "" {
			return fmt.Errorf("%w: telegram chat_id is required", ErrInvalidConfig)
		}
	}
	return nil
}

func isMaintenanceAction(action string) bool {
	switch action {
	case "update_stacks", "prune", "backup_restore":
		return true
	default:
		return false
	}
}

func buildSummary(eventType string, job store.Job, warningCount int) string {
	target := job.Action
	if job.StackID != "" {
		target += " · " + job.StackID
	}
	switch eventType {
	case "job_failed":
		return "Stacklab job failed: " + target
	case "job_succeeded_with_warnings":
		return fmt.Sprintf("Stacklab job succeeded with warnings: %s (%d warnings)", target, warningCount)
	case "maintenance_succeeded":
		return "Stacklab maintenance completed: " + target
	case "post_update_recovery_failed":
		return "Stacklab post-update recovery failed: " + target
	case "stacklab_service_error":
		return "Stacklab service logged new errors"
	case "runtime_health_degraded":
		return "One or more stacks became unhealthy"
	case "runtime_log_error_burst":
		return "One or more stacks started logging repeated errors"
	default:
		return "Stacklab notification"
	}
}

func (s *Service) settingsFromUpdateRequest(ctx context.Context, request UpdateSettingsRequest) (Settings, error) {
	settings, err := s.loadSettings(ctx)
	if err != nil {
		return Settings{}, err
	}
	settings.Events = mergeEvents(settings.Events, request.Events)
	if request.Policy != nil {
		settings.Policy = *request.Policy
	}
	if request.Monitoring != nil {
		settings.Monitoring.Enabled = request.Monitoring.Enabled
		settings.Monitoring.Host = strings.TrimSpace(request.Monitoring.Host)
	}
	if request.Channels == nil {
		settings.Channels.Webhook = WebhookSettings{
			Enabled: request.Enabled,
			URL:     strings.TrimSpace(request.WebhookURL),
		}
		return settings, nil
	}
	if request.Channels.Webhook != nil {
		settings.Channels.Webhook = WebhookSettings{
			Enabled: request.Channels.Webhook.Enabled,
			URL:     strings.TrimSpace(request.Channels.Webhook.URL),
		}
	}
	if request.Channels.Telegram != nil {
		r := request.Channels.Telegram
		settings.Channels.Telegram.Enabled = r.Enabled
		settings.Channels.Telegram.ChatID = strings.TrimSpace(r.ChatID)
		if r.ClearBotToken {
			settings.Channels.Telegram.BotToken = ""
			settings.Channels.Telegram.TokenRef = ""
			delete(settings.CredentialErrors, "telegram")
		} else if strings.TrimSpace(r.BotToken) != "" {
			settings.Channels.Telegram.BotToken = strings.TrimSpace(r.BotToken)
			delete(settings.CredentialErrors, "telegram")
		}
	}
	if request.Channels.Ntfy != nil {
		r := request.Channels.Ntfy
		settings.Channels.Ntfy.Enabled = r.Enabled
		settings.Channels.Ntfy.ServerURL = strings.TrimRight(strings.TrimSpace(r.ServerURL), "/")
		settings.Channels.Ntfy.Topic = strings.TrimSpace(r.Topic)
		if r.ClearAccessToken {
			settings.Channels.Ntfy.AccessToken = ""
			settings.Channels.Ntfy.TokenRef = ""
			delete(settings.CredentialErrors, "ntfy")
		} else if strings.TrimSpace(r.AccessToken) != "" {
			settings.Channels.Ntfy.AccessToken = strings.TrimSpace(r.AccessToken)
			delete(settings.CredentialErrors, "ntfy")
		}
	}
	if request.Channels.WebPush != nil {
		settings.Channels.WebPush = *request.Channels.WebPush
	}
	return settings, nil
}

func (s *Service) settingsFromTestRequest(ctx context.Context, request TestRequest) (Settings, error) {
	return s.settingsFromUpdateRequest(ctx, UpdateSettingsRequest{
		Enabled:    request.Enabled,
		WebhookURL: request.WebhookURL,
		Events:     request.Events,
		Channels:   request.Channels,
	})
}

func (s *Service) inspectPostUpdateFailures(ctx context.Context, job store.Job) ([]PostUpdateFailure, error) {
	if s.stackInspector == nil {
		return nil, nil
	}

	targets := map[string]struct{}{}
	inactive := map[string]bool{}
	if job.Workflow != nil {
		for _, step := range job.Workflow.Steps {
			if step.Action == "preserve_inactive" || step.Action == "skip" {
				inactive[step.TargetStackID] = true
			}
			if step.TargetStackID != "" && (step.Action == "up" || step.Action == "verify_after") && step.State != "skipped" {
				targets[step.TargetStackID] = struct{}{}
			}
		}
	}
	for id := range inactive {
		delete(targets, id)
	}
	if len(targets) == 0 && job.StackID != "" && !inactive[job.StackID] && job.Workflow == nil {
		targets[job.StackID] = struct{}{}
	}
	if len(targets) == 0 {
		return nil, nil
	}

	stackIDs := make([]string, 0, len(targets))
	for stackID := range targets {
		stackIDs = append(stackIDs, stackID)
	}
	sort.Strings(stackIDs)

	failures := make([]PostUpdateFailure, 0)
	for _, stackID := range stackIDs {
		response, err := s.stackInspector.Get(ctx, stackID)
		if err != nil {
			failures = append(failures, PostUpdateFailure{
				StackID: stackID,
				Reason:  "stack_lookup_failed",
			})
			continue
		}

		runningCount := 0
		for _, container := range response.Stack.Containers {
			if container.Status == "running" {
				runningCount++
			}
		}

		if response.Stack.RuntimeState == stacks.RuntimeStateRunning && response.Stack.HealthSummary.UnhealthyContainerCount == 0 {
			continue
		}

		failures = append(failures, PostUpdateFailure{
			StackID:                 response.Stack.ID,
			RuntimeState:            string(response.Stack.RuntimeState),
			DisplayState:            string(response.Stack.DisplayState),
			UnhealthyContainerCount: response.Stack.HealthSummary.UnhealthyContainerCount,
			RunningContainerCount:   runningCount,
			TotalContainerCount:     len(response.Stack.Containers),
			Reason:                  "stack_not_healthy_after_update",
		})
	}

	return failures, nil
}

func buildTelegramText(payload WebhookPayload) string {
	lines := []string{payload.Summary}
	if payload.Job != nil {
		lines = append(lines, fmt.Sprintf("Action: %s", payload.Job.Action))
		if payload.Job.StackID != nil {
			lines = append(lines, fmt.Sprintf("Stack: %s", *payload.Job.StackID))
		}
		lines = append(lines, fmt.Sprintf("State: %s", payload.Job.State))
		if payload.Job.ErrorMessage != "" {
			lines = append(lines, fmt.Sprintf("Error: %s", payload.Job.ErrorMessage))
		}
	}
	if payload.WarningCount > 0 {
		lines = append(lines, fmt.Sprintf("Warnings: %d", payload.WarningCount))
	}
	if payload.PostUpdate != nil && len(payload.PostUpdate.FailedStacks) > 0 {
		lines = append(lines, "Failed stacks:")
		for _, failed := range payload.PostUpdate.FailedStacks {
			reason := failed.RuntimeState
			if reason == "" {
				reason = failed.Reason
			}
			lines = append(lines, fmt.Sprintf("- %s (%s)", failed.StackID, reason))
		}
	}
	if payload.StacklabService != nil {
		lines = append(lines, fmt.Sprintf("Entries: %d", payload.StacklabService.EntryCount))
		if len(payload.StacklabService.SampleMessages) > 0 {
			lines = append(lines, "Samples:")
			for _, message := range payload.StacklabService.SampleMessages {
				lines = append(lines, fmt.Sprintf("- %s", message))
			}
		}
	}
	if payload.RuntimeHealth != nil && len(payload.RuntimeHealth.AffectedStacks) > 0 {
		lines = append(lines, "Affected stacks:")
		for _, affected := range payload.RuntimeHealth.AffectedStacks {
			reason := strings.Join(affected.Reasons, ", ")
			if reason == "" {
				reason = affected.RuntimeState
			}
			lines = append(lines, fmt.Sprintf("- %s (%s)", affected.StackID, reason))
		}
	}
	if payload.RuntimeLog != nil && len(payload.RuntimeLog.AffectedStacks) > 0 {
		lines = append(lines, "Affected stacks:")
		for _, affected := range payload.RuntimeLog.AffectedStacks {
			lines = append(lines, fmt.Sprintf("- %s (%d matching log lines)", affected.StackID, affected.MatchingEntryCount))
			for _, message := range affected.SampleMessages {
				lines = append(lines, fmt.Sprintf("  • %s", message))
			}
		}
	}
	return strings.Join(lines, "\n")
}

func hasConfiguredNotificationChannel(settings Settings) bool {
	if settings.Channels.WebPush.Enabled || settings.Channels.Ntfy.Enabled {
		return true
	}
	if settings.Channels.Webhook.Enabled && settings.Channels.Webhook.URL != "" {
		return true
	}
	if settings.Channels.Telegram.Enabled && settings.Channels.Telegram.BotToken != "" && settings.Channels.Telegram.ChatID != "" {
		return true
	}
	return false
}

func (s *Service) runStacklabSelfHealthLoop(ctx context.Context) {
	if err := s.pollStacklabServiceErrors(ctx); err != nil && s.logger != nil {
		s.logger.Debug("stacklab self-health poll failed", slog.String("err", err.Error()))
	}
	if err := s.pollRuntimeHealthAlerts(ctx); err != nil && s.logger != nil {
		s.logger.Debug("runtime health poll failed", slog.String("err", err.Error()))
	}
	if err := s.pollRuntimeLogAlerts(ctx); err != nil && s.logger != nil {
		s.logger.Debug("runtime log alert poll failed", slog.String("err", err.Error()))
	}

	ticker := time.NewTicker(s.pollInterval)
	defer ticker.Stop()

	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			if err := s.pollStacklabServiceErrors(ctx); err != nil && s.logger != nil {
				s.logger.Debug("stacklab self-health poll failed", slog.String("err", err.Error()))
			}
			if err := s.pollRuntimeHealthAlerts(ctx); err != nil && s.logger != nil {
				s.logger.Debug("runtime health poll failed", slog.String("err", err.Error()))
			}
			if err := s.pollRuntimeLogAlerts(ctx); err != nil && s.logger != nil {
				s.logger.Debug("runtime log alert poll failed", slog.String("err", err.Error()))
			}
		}
	}
}

func (s *Service) pollStacklabServiceErrors(ctx context.Context) error {
	if s.stacklabLogs == nil {
		return nil
	}

	state, err := s.loadStacklabJournalState(ctx)
	if err != nil {
		return err
	}

	if state.Cursor == "" {
		latest, err := s.stacklabLogs.StacklabLogs(ctx, hostinfo.LogsQuery{Limit: 1})
		if err != nil {
			if errors.Is(err, hostinfo.ErrLogsUnavailable) {
				return nil
			}
			return err
		}
		if len(latest.Items) == 0 {
			return nil
		}
		state.Cursor = latest.Items[len(latest.Items)-1].Cursor
		return s.saveStacklabJournalState(ctx, state)
	}

	entries, nextCursor, err := s.fetchNewStacklabLogEntries(ctx, state.Cursor)
	if err != nil {
		if errors.Is(err, hostinfo.ErrLogsUnavailable) {
			return nil
		}
		return err
	}
	if nextCursor != "" {
		state.Cursor = nextCursor
	}
	if len(entries) == 0 {
		return s.saveStacklabJournalState(ctx, state)
	}

	errorEntries := filterStacklabErrorEntries(entries)
	if len(errorEntries) == 0 {
		return s.saveStacklabJournalState(ctx, state)
	}

	settings, err := s.loadSettings(ctx)
	if err != nil {
		return err
	}
	if !settings.Events.StacklabServiceError {
		return s.saveStacklabJournalState(ctx, state)
	}
	if !hasConfiguredNotificationChannel(settings) {
		return s.saveStacklabJournalState(ctx, state)
	}

	fingerprint := stacklabErrorFingerprint(errorEntries)
	now := s.now()
	if state.LastFingerprint == fingerprint && !state.LastNotifiedAt.IsZero() && now.Sub(state.LastNotifiedAt) < s.alertCooldown {
		return s.saveStacklabJournalState(ctx, state)
	}

	payload := buildStacklabServiceErrorPayload(errorEntries, nextCursor, int(s.alertCooldown.Seconds()), now)
	if err := s.dispatchPayload(ctx, settings, payload); err != nil {
		if s.logger != nil {
			s.logger.Warn("dispatch stacklab self-health notification failed", slog.String("err", err.Error()))
		}
		return err
	}

	state.LastFingerprint = fingerprint
	state.LastNotifiedAt = now
	return s.saveStacklabJournalState(ctx, state)
}

func (s *Service) fetchNewStacklabLogEntries(ctx context.Context, cursor string) ([]hostinfo.StacklabLogEntry, string, error) {
	currentCursor := cursor
	entries := make([]hostinfo.StacklabLogEntry, 0)

	for range stacklabJournalMaxBatchFetch {
		response, err := s.stacklabLogs.StacklabLogs(ctx, hostinfo.LogsQuery{
			Limit:  stacklabJournalPollLimit,
			Cursor: currentCursor,
		})
		if err != nil {
			return nil, currentCursor, err
		}
		if len(response.Items) == 0 {
			break
		}
		entries = append(entries, response.Items...)
		currentCursor = response.Items[len(response.Items)-1].Cursor
		if !response.HasMore {
			break
		}
	}

	return entries, currentCursor, nil
}

func filterStacklabErrorEntries(entries []hostinfo.StacklabLogEntry) []hostinfo.StacklabLogEntry {
	filtered := make([]hostinfo.StacklabLogEntry, 0, len(entries))
	for _, entry := range entries {
		if entry.Level == "error" {
			filtered = append(filtered, entry)
		}
	}
	return filtered
}

func stacklabErrorFingerprint(entries []hostinfo.StacklabLogEntry) string {
	counts := map[string]int{}
	for _, entry := range entries {
		message := normalizeStacklabErrorMessage(entry.Message)
		if message == "" {
			continue
		}
		counts[message]++
	}
	keys := make([]string, 0, len(counts))
	for message, count := range counts {
		keys = append(keys, fmt.Sprintf("%s#%d", message, count))
	}
	sort.Strings(keys)
	return strings.Join(keys, "|")
}

func normalizeStacklabErrorMessage(message string) string {
	normalized := strings.TrimSpace(strings.ToLower(message))
	normalized = strings.Join(strings.Fields(normalized), " ")
	return normalized
}

func buildStacklabServiceErrorPayload(entries []hostinfo.StacklabLogEntry, nextCursor string, cooldownSeconds int, sentAt time.Time) WebhookPayload {
	samples := summarizeStacklabErrorMessages(entries)
	firstTimestamp := entries[0].Timestamp
	lastTimestamp := entries[len(entries)-1].Timestamp
	return WebhookPayload{
		Event:   "stacklab_service_error",
		SentAt:  sentAt,
		Source:  "stacklab",
		Summary: fmt.Sprintf("Stacklab service logged %d new errors", len(entries)),
		StacklabService: &StacklabServiceAlert{
			EntryCount:      len(entries),
			FirstTimestamp:  firstTimestamp,
			LastTimestamp:   lastTimestamp,
			SampleMessages:  samples,
			LatestCursor:    nextCursor,
			CooldownSeconds: cooldownSeconds,
		},
	}
}

func summarizeStacklabErrorMessages(entries []hostinfo.StacklabLogEntry) []string {
	counts := map[string]int{}
	for _, entry := range entries {
		message := strings.TrimSpace(entry.Message)
		if message == "" {
			continue
		}
		counts[message]++
	}
	type messageCount struct {
		message string
		count   int
	}
	summary := make([]messageCount, 0, len(counts))
	for message, count := range counts {
		summary = append(summary, messageCount{message: message, count: count})
	}
	sort.Slice(summary, func(i, j int) bool {
		if summary[i].count == summary[j].count {
			return summary[i].message < summary[j].message
		}
		return summary[i].count > summary[j].count
	})
	limit := 3
	if len(summary) < limit {
		limit = len(summary)
	}
	out := make([]string, 0, limit)
	for _, item := range summary[:limit] {
		if item.count > 1 {
			out = append(out, fmt.Sprintf("%s (x%d)", item.message, item.count))
			continue
		}
		out = append(out, item.message)
	}
	return out
}

func (s *Service) loadStacklabJournalState(ctx context.Context) (stacklabJournalState, error) {
	raw, ok, err := s.store.AppSetting(ctx, stacklabJournalStateKey)
	if err != nil {
		return stacklabJournalState{}, err
	}
	if !ok {
		return stacklabJournalState{}, nil
	}
	var state stacklabJournalState
	if err := json.Unmarshal([]byte(raw), &state); err != nil {
		return stacklabJournalState{}, fmt.Errorf("parse stacklab journal state: %w", err)
	}
	return state, nil
}

func (s *Service) saveStacklabJournalState(ctx context.Context, state stacklabJournalState) error {
	payload, err := json.Marshal(state)
	if err != nil {
		return fmt.Errorf("marshal stacklab journal state: %w", err)
	}
	return s.store.SetAppSetting(ctx, stacklabJournalStateKey, string(payload), s.now())
}

func (s *Service) pollRuntimeHealthAlerts(ctx context.Context) error {
	if s.stackInspector == nil {
		return nil
	}

	current, err := s.inspectRuntimeHealth(ctx)
	if err != nil {
		return err
	}

	state, err := s.loadRuntimeHealthState(ctx)
	if err != nil {
		return err
	}

	fingerprint := runtimeHealthFingerprint(current)
	if fingerprint == "" {
		if state.Fingerprint == "" && state.LastNotifiedAt.IsZero() {
			return nil
		}
		return s.saveRuntimeHealthState(ctx, runtimeHealthState{})
	}

	if state.Fingerprint == "" && state.LastNotifiedAt.IsZero() {
		return s.saveRuntimeHealthState(ctx, runtimeHealthState{Fingerprint: fingerprint})
	}

	settings, err := s.loadSettings(ctx)
	if err != nil {
		return err
	}
	if !settings.Events.RuntimeHealthDegraded {
		return s.saveRuntimeHealthState(ctx, runtimeHealthState{Fingerprint: fingerprint, LastNotifiedAt: state.LastNotifiedAt})
	}
	if !hasConfiguredNotificationChannel(settings) {
		return s.saveRuntimeHealthState(ctx, runtimeHealthState{Fingerprint: fingerprint, LastNotifiedAt: state.LastNotifiedAt})
	}

	now := s.now()
	if state.Fingerprint == fingerprint && !state.LastNotifiedAt.IsZero() && now.Sub(state.LastNotifiedAt) < s.alertCooldown {
		return s.saveRuntimeHealthState(ctx, runtimeHealthState{Fingerprint: fingerprint, LastNotifiedAt: state.LastNotifiedAt})
	}

	payload := WebhookPayload{
		Event:         "runtime_health_degraded",
		SentAt:        now,
		Source:        "stacklab",
		Summary:       fmt.Sprintf("%d stack(s) became unhealthy", len(current)),
		RuntimeHealth: &RuntimeHealthSummary{AffectedStacks: current},
	}
	if err := s.dispatchPayload(ctx, settings, payload); err != nil {
		if s.logger != nil {
			s.logger.Warn("dispatch runtime health notification failed", slog.String("err", err.Error()))
		}
		return err
	}

	return s.saveRuntimeHealthState(ctx, runtimeHealthState{
		Fingerprint:    fingerprint,
		LastNotifiedAt: now,
	})
}

func (s *Service) inspectRuntimeHealth(ctx context.Context) ([]RuntimeHealthFailure, error) {
	list, err := s.stackInspector.List(ctx, stacks.ListQuery{})
	if err != nil {
		return nil, err
	}

	failures := make([]RuntimeHealthFailure, 0)
	for _, item := range list.Items {
		detail, err := s.stackInspector.Get(ctx, item.ID)
		if err != nil {
			continue
		}

		restartingCount := 0
		runningCount := 0
		for _, container := range detail.Stack.Containers {
			if container.Status == "restarting" {
				restartingCount++
			}
			if container.Status == "running" {
				runningCount++
			}
		}

		reasons := make([]string, 0, 2)
		if detail.Stack.HealthSummary.UnhealthyContainerCount > 0 {
			reasons = append(reasons, "unhealthy_containers")
		}
		if restartingCount > 0 {
			reasons = append(reasons, "restart_loop")
		}
		if len(reasons) == 0 {
			continue
		}

		failures = append(failures, RuntimeHealthFailure{
			StackID:                  detail.Stack.ID,
			RuntimeState:             string(detail.Stack.RuntimeState),
			DisplayState:             string(detail.Stack.DisplayState),
			UnhealthyContainerCount:  detail.Stack.HealthSummary.UnhealthyContainerCount,
			RestartingContainerCount: restartingCount,
			RunningContainerCount:    runningCount,
			TotalContainerCount:      len(detail.Stack.Containers),
			Reasons:                  reasons,
		})
	}

	sort.Slice(failures, func(i, j int) bool {
		return failures[i].StackID < failures[j].StackID
	})
	return failures, nil
}

func runtimeHealthFingerprint(failures []RuntimeHealthFailure) string {
	if len(failures) == 0 {
		return ""
	}
	parts := make([]string, 0, len(failures))
	for _, failure := range failures {
		reasons := append([]string(nil), failure.Reasons...)
		sort.Strings(reasons)
		parts = append(parts, fmt.Sprintf("%s|%s|%d|%d", failure.StackID, strings.Join(reasons, ","), failure.UnhealthyContainerCount, failure.RestartingContainerCount))
	}
	sort.Strings(parts)
	return strings.Join(parts, ";")
}

func (s *Service) loadRuntimeHealthState(ctx context.Context) (runtimeHealthState, error) {
	raw, ok, err := s.store.AppSetting(ctx, runtimeHealthStateKey)
	if err != nil {
		return runtimeHealthState{}, err
	}
	if !ok {
		return runtimeHealthState{}, nil
	}
	var state runtimeHealthState
	if err := json.Unmarshal([]byte(raw), &state); err != nil {
		return runtimeHealthState{}, fmt.Errorf("parse runtime health state: %w", err)
	}
	return state, nil
}

func (s *Service) saveRuntimeHealthState(ctx context.Context, state runtimeHealthState) error {
	payload, err := json.Marshal(state)
	if err != nil {
		return fmt.Errorf("marshal runtime health state: %w", err)
	}
	return s.store.SetAppSetting(ctx, runtimeHealthStateKey, string(payload), s.now())
}

func (s *Service) pollRuntimeLogAlerts(ctx context.Context) error {
	if s.stackInspector == nil || s.readLogs == nil {
		return nil
	}

	state, err := s.loadRuntimeLogState(ctx)
	if err != nil {
		return err
	}

	now := s.now()
	if state.LastCheckedAt.IsZero() {
		state.LastCheckedAt = now
		return s.saveRuntimeLogState(ctx, state)
	}

	failures, err := s.inspectRuntimeLogFailures(ctx, state.LastCheckedAt)
	if err != nil {
		return err
	}
	if len(failures) == 0 {
		state.LastCheckedAt = now
		state.Fingerprint = ""
		return s.saveRuntimeLogState(ctx, state)
	}

	fingerprint := runtimeLogFingerprint(failures)
	settings, err := s.loadSettings(ctx)
	if err != nil {
		return err
	}
	if !settings.Events.RuntimeLogErrorBurst {
		state.LastCheckedAt = now
		state.Fingerprint = fingerprint
		return s.saveRuntimeLogState(ctx, state)
	}
	if !hasConfiguredNotificationChannel(settings) {
		state.LastCheckedAt = now
		state.Fingerprint = fingerprint
		return s.saveRuntimeLogState(ctx, state)
	}
	if state.Fingerprint == fingerprint && !state.LastNotifiedAt.IsZero() && now.Sub(state.LastNotifiedAt) < s.alertCooldown {
		state.LastCheckedAt = now
		return s.saveRuntimeLogState(ctx, state)
	}

	payload := WebhookPayload{
		Event:   "runtime_log_error_burst",
		SentAt:  now,
		Source:  "stacklab",
		Summary: fmt.Sprintf("%d stack(s) started logging repeated errors", len(failures)),
		RuntimeLog: &RuntimeLogSummary{
			WindowStart:    state.LastCheckedAt,
			WindowEnd:      now,
			AffectedStacks: failures,
		},
	}
	if err := s.dispatchPayload(ctx, settings, payload); err != nil {
		if s.logger != nil {
			s.logger.Warn("dispatch runtime log notification failed", slog.String("err", err.Error()))
		}
		return err
	}

	state.LastCheckedAt = now
	state.Fingerprint = fingerprint
	state.LastNotifiedAt = now
	return s.saveRuntimeLogState(ctx, state)
}

func (s *Service) inspectRuntimeLogFailures(ctx context.Context, since time.Time) ([]RuntimeLogFailure, error) {
	list, err := s.stackInspector.List(ctx, stacks.ListQuery{})
	if err != nil {
		return nil, err
	}

	failures := make([]RuntimeLogFailure, 0)
	for _, item := range list.Items {
		detail, err := s.stackInspector.Get(ctx, item.ID)
		if err != nil {
			continue
		}

		samples := map[string]int{}
		containerNames := map[string]struct{}{}
		matchCount := 0

		for _, container := range detail.Stack.Containers {
			if container.Status == "exited" || container.Status == "dead" {
				continue
			}
			logCtx, cancel := context.WithTimeout(ctx, s.runtimeLogReadTimeout())
			entries, err := s.readLogs(logCtx, container.ID, since)
			cancel()
			if err != nil {
				continue
			}
			for _, entry := range entries {
				if !isRuntimeLogErrorMessage(entry.Message) {
					continue
				}
				matchCount++
				containerNames[container.Name] = struct{}{}
				message := strings.TrimSpace(entry.Message)
				if message != "" {
					samples[message]++
				}
			}
		}

		if matchCount < runtimeLogErrorThreshold {
			continue
		}

		failures = append(failures, RuntimeLogFailure{
			StackID:            detail.Stack.ID,
			MatchingEntryCount: matchCount,
			ContainerCount:     len(containerNames),
			Containers:         sortedKeys(containerNames),
			SampleMessages:     summarizeRuntimeLogMessages(samples),
		})
	}

	sort.Slice(failures, func(i, j int) bool { return failures[i].StackID < failures[j].StackID })
	return failures, nil
}

func (s *Service) runtimeLogReadTimeout() time.Duration {
	if s.logReadTimeout <= 0 {
		return runtimeLogReadTimeout
	}
	return s.logReadTimeout
}

func isRuntimeLogErrorMessage(message string) bool {
	normalized := strings.TrimSpace(message)
	if normalized == "" {
		return false
	}
	return runtimeLogErrorPattern.MatchString(normalized)
}

func parseRuntimeContainerLogOutput(output []byte, fallback time.Time) []runtimeContainerLogEntry {
	scanner := bufio.NewScanner(bytes.NewReader(output))
	entries := make([]runtimeContainerLogEntry, 0)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line == "" {
			continue
		}
		timestamp, message := splitRuntimeLogLine(line, fallback)
		entries = append(entries, runtimeContainerLogEntry{
			Timestamp: timestamp,
			Message:   message,
		})
	}
	return entries
}

func splitRuntimeLogLine(line string, fallback time.Time) (time.Time, string) {
	parts := strings.SplitN(line, " ", 2)
	if len(parts) != 2 {
		return fallback, line
	}
	timestamp, err := time.Parse(time.RFC3339Nano, parts[0])
	if err != nil {
		return fallback, line
	}
	return timestamp.UTC(), strings.TrimSpace(parts[1])
}

func summarizeRuntimeLogMessages(counts map[string]int) []string {
	type messageCount struct {
		message string
		count   int
	}
	summary := make([]messageCount, 0, len(counts))
	for message, count := range counts {
		summary = append(summary, messageCount{message: message, count: count})
	}
	sort.Slice(summary, func(i, j int) bool {
		if summary[i].count == summary[j].count {
			return summary[i].message < summary[j].message
		}
		return summary[i].count > summary[j].count
	})
	limit := 3
	if len(summary) < limit {
		limit = len(summary)
	}
	out := make([]string, 0, limit)
	for _, item := range summary[:limit] {
		if item.count > 1 {
			out = append(out, fmt.Sprintf("%s (x%d)", item.message, item.count))
		} else {
			out = append(out, item.message)
		}
	}
	return out
}

func runtimeLogFingerprint(failures []RuntimeLogFailure) string {
	if len(failures) == 0 {
		return ""
	}
	parts := make([]string, 0, len(failures))
	for _, failure := range failures {
		parts = append(parts, fmt.Sprintf("%s|runtime_log_error_burst", failure.StackID))
	}
	sort.Strings(parts)
	return strings.Join(parts, ";")
}

func sortedKeys(values map[string]struct{}) []string {
	keys := make([]string, 0, len(values))
	for value := range values {
		keys = append(keys, value)
	}
	sort.Strings(keys)
	return keys
}

func (s *Service) loadRuntimeLogState(ctx context.Context) (runtimeLogState, error) {
	raw, ok, err := s.store.AppSetting(ctx, runtimeLogStateKey)
	if err != nil {
		return runtimeLogState{}, err
	}
	if !ok {
		return runtimeLogState{}, nil
	}
	var state runtimeLogState
	if err := json.Unmarshal([]byte(raw), &state); err != nil {
		return runtimeLogState{}, fmt.Errorf("parse runtime log state: %w", err)
	}
	return state, nil
}

func (s *Service) saveRuntimeLogState(ctx context.Context, state runtimeLogState) error {
	payload, err := json.Marshal(state)
	if err != nil {
		return fmt.Errorf("marshal runtime log state: %w", err)
	}
	return s.store.SetAppSetting(ctx, runtimeLogStateKey, string(payload), s.now())
}
