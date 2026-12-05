package notifications

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"stacklab/internal/push"
	"stacklab/internal/store"
)

// ConfigureDelivery is called once by the composition root before any workers
// or producer hooks start. Legacy adapter tests can still exercise direct sends.
func (s *Service) ConfigureDelivery(ctx context.Context, dataDir string, mobile *push.Service) error {
	db, ok := s.store.(*store.Store)
	if !ok {
		return errors.New("durable notifications require SQLite")
	}
	s.privateDir = filepath.Join(dataDir, "notifications", "credentials")
	if err := store.EnsureDataDirectory(s.privateDir); err != nil {
		return err
	}
	if info, err := os.Lstat(s.privateDir); err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		return errors.New("invalid notification credential directory")
	}
	s.durable = db
	s.push = mobile
	settings, err := s.loadSettings(ctx)
	if err != nil {
		if !errors.Is(err, errStoredSettings) {
			return err
		}
		if err := s.quarantineInvalidSettings(ctx); err != nil {
			return err
		}
		settings = defaultSettings()
		settings.Policy.DeliveryEnabled = false
		if s.logger != nil {
			s.logger.Warn("invalid notification configuration quarantined; delivery disabled until review")
		}
	}
	marker := filepath.Join(dataDir, "notification-restore-required")
	if info, markerErr := os.Lstat(marker); markerErr == nil {
		if !info.Mode().IsRegular() {
			return errors.New("invalid notification recovery marker")
		}
		settings.Policy.DeliveryEnabled = false
		settings.Monitoring.Enabled = false
		settings.Monitoring.TokenHash = ""
		encoded, err := s.encodeSettings(settings)
		if err != nil {
			return err
		}
		if err := db.ResetNotificationRecovery(ctx, string(encoded), s.now()); err != nil {
			return err
		}
		if err := s.saveSettings(ctx, settings); err != nil {
			return err
		}
		if err := os.Remove(marker); err != nil {
			return err
		}
		if s.logger != nil {
			s.logger.Warn("restored notification state requires channel review and device re-enrollment")
		}
		return nil
	} else if !errors.Is(markerErr, os.ErrNotExist) {
		return markerErr
	}
	if err = s.saveSettings(ctx, settings); err != nil {
		return err
	}
	return nil
}

func eventHash(value string) string {
	sum := sha256.Sum256([]byte(value))
	return hex.EncodeToString(sum[:16])
}
func (s *Service) signal() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

func (s *Service) enqueueJob(ctx context.Context, job store.Job, sourceID string) error {
	if sourceID == "" {
		sourceID = "job:" + job.ID
	}
	settings, err := s.loadSettings(ctx)
	if err != nil {
		return err
	}
	events, err := s.store.ListJobEvents(ctx, job.ID)
	if err != nil {
		return err
	}
	for _, event := range events {
		if event.Event == "job_started" {
			var meta struct {
				ParentID string `json:"parent_job_id"`
			}
			if json.Unmarshal([]byte(event.Data), &meta) == nil && meta.ParentID != "" {
				return s.durable.CompleteNotificationSource(ctx, sourceID)
			}
		}
	}
	payload, ok, err := s.buildJobPayload(ctx, job, settings)
	if err != nil {
		return err
	}
	if !ok {
		return s.durable.CompleteNotificationSource(ctx, sourceID)
	}
	payload.SourceKey = "job:" + job.ID + ":" + job.State
	if job.FinishedAt != nil {
		payload.SentAt = *job.FinishedAt
	}
	if err := s.enrichOutcome(ctx, job, &payload); err != nil {
		return err
	}
	return s.enqueuePayload(ctx, settings, payload, sourceID)
}

func describeEvent(p *WebhookPayload) {
	if p.Category == "" {
		p.Category = "jobs"
	}
	if p.Severity == "" {
		p.Severity = "info"
		if p.Event == "job_failed" || p.Event == "post_update_recovery_failed" {
			p.Severity = "error"
		}
		if p.Event == "job_succeeded_with_warnings" {
			p.Severity = "warning"
		}
	}
	if p.Job != nil {
		if p.ResourceID == "" {
			p.ResourceID = p.Job.Action
			if p.Job.StackID != nil {
				p.ResourceID = "stack:" + *p.Job.StackID
			}
		}
		if strings.HasPrefix(p.Job.Action, "backup_") {
			p.Category = "backups"
		}
		if p.Job.Action == "update_stacks" {
			p.Category = "updates"
		}
		if p.Job.Action == "self_update_stacklab" {
			p.Category = "stacklab"
		}
		p.DetailsURL = "/settings/notifications?job_id=" + url.QueryEscape(p.Job.ID)
	}
	switch {
	case strings.HasPrefix(p.Event, "backup_"):
		p.Category = "backups"
		p.Severity = "error"
		if strings.HasSuffix(p.Event, "resolved") || strings.HasSuffix(p.Event, "resumed") {
			p.Transition = "resolved"
			p.Severity = "info"
		} else {
			p.Transition = "firing"
		}
	case strings.HasPrefix(p.Event, "runtime_"):
		p.Category = "runtime"
		p.Severity = "error"
		if p.Event == "runtime_log_error_burst" {
			p.Severity = "warning"
		}
		if p.Event == "runtime_health_recovered" {
			p.Severity = "info"
			p.Transition = "resolved"
		}
	case p.Event == "stacklab_service_error":
		p.Category = "stacklab"
		p.Severity = "warning"
	case p.Event == "host_rebooted":
		p.Category = "host"
		p.Severity = "info"
	case p.Event == "schedule_failed":
		p.Category = "schedules"
		p.Severity = "error"
	}
	if p.DetailsURL == "" {
		p.DetailsURL = "/settings/notifications"
	}
}

func (s *Service) enqueuePayload(ctx context.Context, settings Settings, p WebhookPayload, sourceID string) error {
	describeEvent(&p)
	if p.SourceKey == "" {
		switch {
		case p.Job != nil:
			p.SourceKey = "job:" + p.Job.ID + ":" + p.Job.State
		case p.StacklabService != nil:
			p.SourceKey = "journal:" + eventHash(p.StacklabService.LatestCursor)
		case p.RuntimeLog != nil:
			p.SourceKey = "log:" + eventHash(p.RuntimeLog.WindowStart.Format(time.RFC3339Nano)+runtimeLogFingerprint(p.RuntimeLog.AffectedStacks))
		default:
			p.SourceKey = p.Event + ":" + eventHash(p.ResourceID+":"+p.SentAt.Format(time.RFC3339Nano))
		}
	}
	p.EventID = "notification_" + eventHash(p.SourceKey)
	p.Summary = boundedText(p.Summary, 1200)
	// Retain the compatible webhook shape, with sensitive raw errors/samples removed.
	if p.Job != nil {
		copy := *p.Job
		copy.ErrorMessage = ""
		p.Job = &copy
	}
	if p.StacklabService != nil {
		copy := *p.StacklabService
		copy.SampleMessages = nil
		p.StacklabService = &copy
	}
	if p.RuntimeLog != nil {
		copy := *p.RuntimeLog
		copy.AffectedStacks = append([]RuntimeLogFailure(nil), copy.AffectedStacks...)
		for i := range copy.AffectedStacks {
			copy.AffectedStacks[i].SampleMessages = nil
		}
		p.RuntimeLog = &copy
	}
	targets, err := s.notificationTargets(ctx, settings, p)
	if err != nil {
		return err
	}

	body, err := json.Marshal(p)
	if err != nil {
		return err
	}
	e := store.NotificationEvent{ID: p.EventID, SourceKey: p.SourceKey, Type: p.Event, Category: p.Category, Severity: p.Severity, Summary: p.Summary, ResourceID: p.ResourceID, IncidentID: p.IncidentID, Transition: p.Transition, PayloadJSON: string(body), OccurredAt: p.SentAt, CreatedAt: s.now()}
	if e.OccurredAt.IsZero() {
		e.OccurredAt = e.CreatedAt
	}
	if p.Job != nil {
		e.JobID = p.Job.ID
	}
	lifetime := 24 * time.Hour
	if p.Event == "host_rebooted" {
		lifetime = time.Hour
	}
	deadline := e.OccurredAt.Add(lifetime)
	if !deadline.After(e.CreatedAt) {
		targets = nil
		deadline = e.CreatedAt.Add(time.Second)
	}
	_, err = s.durable.EnqueueNotification(ctx, e, targets, deadline, sourceID)
	if err == nil {
		s.signal()
	}
	return err
}

func (s *Service) notificationTargets(ctx context.Context, settings Settings, p WebhookPayload) ([]store.NotificationTarget, error) {
	result := []store.NotificationTarget{}
	add := func(channel, key string) {
		if allowedByPolicy(settings, p, channel, s.now()) {
			result = append(result, store.NotificationTarget{ID: channel + ":" + eventHash(key), Channel: channel})
		}
	}
	if settings.Channels.Webhook.Enabled && settings.Channels.Webhook.URL != "" {
		add("webhook", settings.Channels.Webhook.URL)
	}
	if settings.Channels.Telegram.Enabled && (settings.Channels.Telegram.BotToken != "" || settings.Channels.Telegram.TokenRef != "") {
		add("telegram", settings.Channels.Telegram.ChatID)
	}
	if settings.Channels.Ntfy.Enabled {
		add("ntfy", settings.Channels.Ntfy.ServerURL+"/"+settings.Channels.Ntfy.Topic)
	}
	if s.push != nil && settings.Channels.WebPush.Enabled && allowedByPolicy(settings, p, "web_push", s.now()) {
		ids, err := s.push.ListActiveIDs(ctx)
		if err != nil {
			return nil, err
		}
		for _, id := range ids {
			result = append(result, store.NotificationTarget{ID: "web_push:" + id, Channel: "web_push"})
		}
	}
	return result, nil
}

func eventEnabled(events EventToggles, event string) bool {
	switch event {
	case "job_failed":
		return events.JobFailed
	case "job_succeeded_with_warnings":
		return events.JobSucceededWithWarnings
	case "maintenance_succeeded":
		return events.MaintenanceSucceeded
	case "post_update_recovery_failed":
		return events.PostUpdateRecoveryFailed
	case "stacklab_service_error":
		return events.StacklabServiceError
	case "runtime_health_degraded":
		return events.RuntimeHealthDegraded
	case "runtime_log_error_burst":
		return events.RuntimeLogErrorBurst
	case "runtime_health_recovered":
		return isEnabled(events.RuntimeHealthRecovered)
	case "host_rebooted":
		return isEnabled(events.HostRebooted)
	case "monitoring_alert":
		return isEnabled(events.MonitoringAlert)
	case "schedule_failed":
		return isEnabled(events.ScheduleFailed)
	case "backup_copy_overdue", "backup_copy_resolved", "backup_protection_paused", "backup_protection_resumed":
		return isEnabled(events.BackupProtection)
	}
	return false
}

func allowedByPolicy(settings Settings, p WebhookPayload, channel string, now time.Time) bool {
	policy := settings.Policy
	if !policy.DeliveryEnabled || !eventEnabled(settings.Events, p.Event) || (policy.MutedUntil != nil && now.Before(*policy.MutedUntil)) {
		return false
	}
	if strings.HasPrefix(p.ResourceID, "stack:") && slices.Contains(policy.ExcludedStackIDs, strings.TrimPrefix(p.ResourceID, "stack:")) {
		return false
	}
	if p.Job != nil && p.Job.StackID != nil && slices.Contains(policy.ExcludedStackIDs, *p.Job.StackID) {
		return false
	}
	if p.Transition != "resolved" && severityRank(p.Severity) < severityRank(policy.MinimumSeverity) {
		return false
	}
	for _, r := range policy.Routes {
		if r.Category == p.Category {
			return slices.Contains(r.Channels, channel) && ((p.Transition == "resolved" && r.Recovery) || (p.Transition != "resolved" && severityRank(p.Severity) >= severityRank(r.MinimumSeverity)))
		}
	}
	return true
}

func (s *Service) runDurableBackground(ctx context.Context) {
	var observers sync.WaitGroup
	observers.Add(1)
	go func() { defer observers.Done(); s.runObservers(ctx) }()
	defer observers.Wait()
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	lastCleanup := time.Time{}
	for {
		if ctx.Err() != nil {
			return
		}
		if err := s.ProjectPending(ctx); err != nil && s.logger != nil {
			s.logger.Warn("notification projection failed", "error", safeQueueError(err))
		}
		if err := s.DeliverPending(ctx); err != nil && s.logger != nil {
			s.logger.Warn("notification queue failed", "error", safeQueueError(err))
		}
		if s.now().Sub(lastCleanup) > 24*time.Hour {
			if _, err := s.durable.CleanupNotifications(ctx, s.now().Add(-90*24*time.Hour), s.now().Add(-30*24*time.Hour)); err == nil {
				lastCleanup = s.now()
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		case <-s.wake:
		}
	}
}
func safeQueueError(err error) string {
	if errors.Is(err, store.ErrNotificationQueueFull) {
		return "queue_full"
	}
	return "persistence_unavailable"
}

func (s *Service) ProjectPending(ctx context.Context) error {
	sources, err := s.durable.PendingNotificationSources(ctx, 32)
	if err != nil {
		return err
	}
	var errs []error
	for _, source := range sources {
		job, err := s.durable.JobByID(ctx, source.JobID)
		if err == nil {
			err = s.enqueueJob(ctx, job, source.ID)
		}
		if err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}
func (s *Service) DeliverPending(ctx context.Context) error {
	items, err := s.durable.ClaimNotificationDeliveries(ctx, s.now(), time.Minute, 16)
	if err != nil {
		return err
	}
	var wg sync.WaitGroup
	limit := make(chan struct{}, 4)
	for _, item := range items {
		limit <- struct{}{}
		wg.Add(1)
		go func(d store.NotificationDelivery) { defer wg.Done(); defer func() { <-limit }(); s.deliverOne(ctx, d) }(item)
	}
	wg.Wait()
	return nil
}
func (s *Service) deliverOne(ctx context.Context, d store.NotificationDelivery) {
	now := s.now()
	result := store.NotificationDeliveryResult{State: "failed", ErrorClass: "invalid_payload"}
	var payload WebhookPayload
	if json.Unmarshal([]byte(d.Event.PayloadJSON), &payload) == nil {
		settings, err := s.loadSettings(ctx)
		if err != nil {
			result = s.retryResult(d, 0, "settings_unavailable")
		} else {
			targets, err := s.notificationTargets(ctx, settings, payload)
			if err != nil {
				result = s.retryResult(d, 0, "devices_unavailable")
			} else if !slices.ContainsFunc(targets, func(t store.NotificationTarget) bool { return t.ID == d.TargetID }) {
				result = store.NotificationDeliveryResult{State: "suppressed", ErrorClass: "policy_or_target_disabled"}
			} else if code := settings.CredentialErrors[d.Channel]; code != "" {
				result = store.NotificationDeliveryResult{State: "failed", ErrorClass: code}
			} else if d.Channel != "web_push" && validateTestChannel(settings, d.Channel) != nil {
				result = store.NotificationDeliveryResult{State: "failed", ErrorClass: "invalid_channel_config"}
			} else if until := quietUntil(settings.Policy, payload.Severity, now); !until.IsZero() {
				result = store.NotificationDeliveryResult{State: "retry", ErrorClass: "quiet_hours", NextAttemptAt: until}
			} else {
				// A claimed item can wait behind other provider calls. Resolution,
				// revocation or another worker may invalidate that lease meanwhile.
				// Only a request already started after this check is irretrievable.
				current, err := s.durable.GetNotificationDelivery(ctx, d.ID)
				if err != nil {
					if s.logger != nil {
						s.logger.Warn("notification lease validation failed", "error", safeQueueError(err))
					}
					return // Leave the lease for durable retry instead of sending blind.
				}
				now = s.now()
				if current.State != "sending" || current.LeaseToken != d.LeaseToken || current.LeaseUntil == nil || !current.LeaseUntil.After(now) {
					return
				}
				if !current.Deadline.After(now) {
					result = store.NotificationDeliveryResult{State: "expired", ErrorClass: "deadline_elapsed"}
				} else {
					callCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
					mobile := safeMobilePayload(payload, settings)
					var sendErr error
					switch d.Channel {
					case "webhook":
						if settings.Policy.Privacy == "minimal" {
							payload = mobile
						}
						sendErr = s.sendWebhook(callCtx, settings.Channels.Webhook.URL, payload)
					case "telegram":
						sendErr = s.sendTelegram(callCtx, settings.Channels.Telegram.BotToken, settings.Channels.Telegram.ChatID, mobile.Summary+"\n"+mobile.DetailsURL)
					case "ntfy":
						sendErr = s.sendNtfy(callCtx, settings.Channels.Ntfy, mobile)
					case "web_push":
						if s.push == nil {
							sendErr = errors.New("push_unavailable")
							break
						}
						ttl := min(time.Hour, d.Deadline.Sub(now))
						out := s.push.Send(callCtx, strings.TrimPrefix(d.TargetID, "web_push:"), push.Message{Title: "Stacklab", Body: mobile.Summary, URL: payload.DetailsURL, Tag: payload.IncidentID, OccurredAt: &payload.SentAt}, ttl)
						result = store.NotificationDeliveryResult{State: "accepted"}
						if out.Status == "retry" {
							result = s.retryResult(d, time.Duration(out.RetryAfterSeconds)*time.Second, out.Code)
						} else if out.Status != "accepted" {
							result = store.NotificationDeliveryResult{State: "failed", ErrorClass: out.Code}
						}
					default:
						sendErr = errors.New("unsupported_channel")
					}
					cancel()
					if d.Channel != "web_push" || sendErr != nil {
						result = s.providerResult(d, sendErr)
					}
				}
			}
		}
	}
	finishCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 3*time.Second)
	defer cancel()
	if _, err := s.durable.FinishNotificationDelivery(finishCtx, d.ID, d.LeaseToken, result, s.now()); err != nil && s.logger != nil {
		s.logger.Warn("notification result persistence failed", "error", safeQueueError(err))
	}
}

func (s *Service) retryResult(d store.NotificationDelivery, after time.Duration, code string) store.NotificationDeliveryResult {
	steps := []time.Duration{10 * time.Second, 30 * time.Second, 2 * time.Minute, 10 * time.Minute, time.Hour}
	delay := steps[min(max(d.Attempts-1, 0), len(steps)-1)]
	// Deterministic bounded jitter remains stable through process restart.
	hash := sha256.Sum256([]byte(fmt.Sprintf("%s:%d", d.ID, d.Attempts)))
	delay += time.Duration(hash[0]) * delay / 1024
	if after > delay {
		delay = after
	}
	if delay > 24*time.Hour {
		delay = 24 * time.Hour
	}
	return store.NotificationDeliveryResult{State: "retry", ErrorClass: code, NextAttemptAt: s.now().Add(delay)}
}
func (s *Service) providerResult(d store.NotificationDelivery, err error) store.NotificationDeliveryResult {
	if err == nil {
		return store.NotificationDeliveryResult{State: "accepted"}
	}
	var provider *providerError
	if errors.As(err, &provider) {
		if provider.Status == 408 || provider.Status == 429 || provider.Status >= 500 {
			r := s.retryResult(d, provider.RetryAfter, "provider_temporarily_unavailable")
			r.HTTPStatus = provider.Status
			return r
		}
		return store.NotificationDeliveryResult{State: "failed", ErrorClass: "provider_rejected", HTTPStatus: provider.Status}
	}
	return s.retryResult(d, 0, "transport_failed")
}

type DeliveryView struct {
	ID            string    `json:"id"`
	EventID       string    `json:"event_id"`
	Event         string    `json:"event"`
	Category      string    `json:"category"`
	Severity      string    `json:"severity"`
	Summary       string    `json:"summary"`
	ResourceID    string    `json:"resource_id,omitempty"`
	JobID         string    `json:"job_id,omitempty"`
	Channel       string    `json:"channel"`
	TargetID      string    `json:"target_id"`
	State         string    `json:"state"`
	Attempts      int       `json:"attempts"`
	LastError     string    `json:"last_error,omitempty"`
	CreatedAt     time.Time `json:"created_at"`
	OccurredAt    time.Time `json:"occurred_at"`
	Deadline      time.Time `json:"deadline"`
	NextAttemptAt time.Time `json:"next_attempt_at"`
}
type DeliveryHistory struct {
	Items []DeliveryView               `json:"items"`
	Stats store.NotificationQueueStats `json:"stats"`
}

func (s *Service) History(ctx context.Context, limit int, state string) (DeliveryHistory, error) {
	db, ok := s.store.(*store.Store)
	if !ok {
		return DeliveryHistory{}, errors.New("history unavailable")
	}
	items, err := db.ListNotificationDeliveries(ctx, store.NotificationDeliveryQuery{Limit: limit, State: state})
	if err != nil {
		return DeliveryHistory{}, err
	}
	out := DeliveryHistory{Items: []DeliveryView{}}
	for _, d := range items {
		out.Items = append(out.Items, DeliveryView{ID: d.ID, EventID: d.EventID, Event: d.Event.Type, Category: d.Event.Category, Severity: d.Event.Severity, Summary: d.Event.Summary, ResourceID: d.Event.ResourceID, JobID: d.Event.JobID, Channel: d.Channel, TargetID: d.TargetID, State: d.State, Attempts: d.Attempts, LastError: d.LastError, CreatedAt: d.CreatedAt, OccurredAt: d.Event.OccurredAt, Deadline: d.Deadline, NextAttemptAt: d.NextAttemptAt})
	}
	out.Stats, err = db.NotificationQueueStats(ctx, s.now())
	return out, err
}
func (s *Service) RetryDelivery(ctx context.Context, id string) (bool, error) {
	if s.durable == nil {
		return false, nil
	}
	// Keep the original deadline. Accepted, suppressed and expired work cannot be replayed.
	d, err := s.durable.GetNotificationDelivery(ctx, id)
	if errors.Is(err, store.ErrNotFound) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if d.State != "failed" || !d.Deadline.After(s.now()) {
		return false, nil
	}
	settings, err := s.loadSettings(ctx)
	if err != nil {
		return false, err
	}
	var p WebhookPayload
	if json.Unmarshal([]byte(d.Event.PayloadJSON), &p) != nil {
		return false, nil
	}
	targets, err := s.notificationTargets(ctx, settings, p)
	if err != nil {
		return false, err
	}
	if !slices.ContainsFunc(targets, func(t store.NotificationTarget) bool { return t.ID == d.TargetID }) {
		return false, nil
	}
	ok, err := s.durable.RetryNotificationDelivery(ctx, id, s.now(), d.Deadline)
	if ok {
		s.signal()
	}
	return ok, err
}
