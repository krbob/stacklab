package notifications

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"stacklab/internal/store"
)

// BackupSummary contains identities and names, never repository addresses or credentials.
type BackupSummary struct {
	PauseReasons    []string   `json:"pause_reasons,omitempty"`
	PlanID          string     `json:"plan_id,omitempty"`
	PlanName        string     `json:"plan_name,omitempty"`
	DestinationID   string     `json:"destination_id,omitempty"`
	DestinationName string     `json:"destination_name,omitempty"`
	Destinations    []string   `json:"destinations,omitempty"`
	DueAt           *time.Time `json:"due_at,omitempty"`
}

func (s *Service) DispatchBackupAlert(ctx context.Context, planID, planName, destinationID, destinationName string, due time.Time) error {
	return s.DispatchBackupProtection(ctx, "backup_copy_overdue", BackupSummary{PlanID: planID, PlanName: planName, DestinationID: destinationID, DestinationName: destinationName, DueAt: &due})
}

// Protection transitions have independent controls, migrated from job_failed.
// Only stable reason codes and display identities are sent, never raw errors,
// heartbeat URLs, helper tokens or repository credentials.
func (s *Service) DispatchBackupProtection(ctx context.Context, event string, backup BackupSummary) error {
	settings, err := s.loadSettings(ctx)
	if err != nil {
		return err
	}
	if s.durable == nil && (!isEnabled(settings.Events.BackupProtection) || !hasConfiguredNotificationChannel(settings)) {
		return errors.New("backup protection notifications are not enabled")
	}
	var summary string
	switch event {
	case "backup_copy_overdue":
		if backup.DueAt == nil {
			return errors.New("backup overdue notification requires a due time")
		}
		summary = fmt.Sprintf("Backup copy overdue: %s → %s (due %s)", backup.PlanName, backup.DestinationName, backup.DueAt.Format(time.RFC3339))
	case "backup_copy_resolved":
		summary = fmt.Sprintf("Backup protection restored: %s → %s has a fresh, usable copy.", backup.PlanName, backup.DestinationName)
	case "backup_protection_paused":
		summary = "Automatic backup and retention are paused: " + strings.Join(backup.PauseReasons, ", ") + ". Review Backup settings and Service recovery; protection monitoring continues."
	case "backup_protection_resumed":
		summary = "Automatic backup and retention have resumed. Copy freshness is monitored separately."
	default:
		return errors.New("unsupported backup protection notification")
	}
	payload := WebhookPayload{Event: event, SentAt: s.now(), Source: "stacklab", Summary: summary, Backup: &backup}
	if s.durable == nil {
		return s.dispatchPayload(ctx, settings, payload)
	}
	return s.enqueueProtectionTransition(ctx, settings, payload)
}

type protectionIncident struct {
	Generation string `json:"generation"`
	Active     bool   `json:"active"`
	Manual     bool   `json:"manual"`
}

// The backup observer acknowledges this durable handoff, independently from
// provider delivery. Stable generation IDs survive a crash between enqueue and
// the observer's own acknowledgement; each channel retries independently.
func (s *Service) enqueueProtectionTransition(ctx context.Context, settings Settings, payload WebhookPayload) error {
	s.observationMu.Lock()
	defer s.observationMu.Unlock()
	const key = "notification_backup_incidents_v1"
	state := map[string]protectionIncident{}
	if err := s.readObservation(ctx, key, &state); err != nil {
		return err
	}
	if state == nil {
		state = map[string]protectionIncident{}
	}
	backup := payload.Backup
	resource := "backup:" + backup.PlanID + ":" + backup.DestinationID
	firing := payload.Event == "backup_copy_overdue" || payload.Event == "backup_protection_paused"
	if strings.HasPrefix(payload.Event, "backup_protection_") {
		resource = "backup:protection"
	}
	current := state[resource]
	if firing {
		if payload.Event == "backup_copy_overdue" && backup.DueAt != nil {
			current.Generation = "backup:" + eventHash(resource+":"+backup.DueAt.UTC().Format(time.RFC3339Nano))
		} else if !current.Active || current.Generation == "" {
			current.Generation = "backup:" + eventHash(resource+":"+s.now().Format(time.RFC3339Nano))
		}
		current.Active = true
		current.Manual = payload.Event == "backup_protection_paused" && len(backup.PauseReasons) == 1 && backup.PauseReasons[0] == "user_paused"
		state[resource] = current
		if err := s.saveObservation(ctx, key, state); err != nil {
			return err
		}
	} else if current.Generation == "" {
		if backup.DueAt != nil {
			current.Generation = "backup:" + eventHash(resource+":"+backup.DueAt.UTC().Format(time.RFC3339Nano))
		} else {
			current.Generation = "backup:" + eventHash(resource+":legacy-resolution")
		}
	}
	payload.ResourceID = resource
	payload.IncidentID = current.Generation
	payload.Transition = "resolved"
	if firing {
		payload.Transition = "firing"
	}
	payload.SourceKey = current.Generation + ":" + payload.Transition
	if firing && payload.Event == "backup_protection_paused" {
		payload.SourceKey += ":" + eventHash(sortedReasons(backup.PauseReasons))
	}
	if current.Manual {
		settings.Events.BackupProtection = boolPtr(false)
	}
	if err := s.enqueuePayload(ctx, settings, payload, ""); err != nil {
		return err
	}
	if !firing {
		current.Active = false
		state[resource] = current
		return s.saveObservation(ctx, key, state)
	}
	return nil
}
func (s *Service) backupJobSummary(ctx context.Context, job store.Job) *BackupSummary {
	raw, found, err := s.store.AppSetting(ctx, "backup.v1")
	if err != nil || !found {
		return nil
	}
	var state struct {
		Runs map[string]struct {
			JobID    string `json:"job_id"`
			PlanID   string `json:"plan_id"`
			PlanName string `json:"plan_name"`
			Copies   []struct {
				DestinationID string `json:"destination_id"`
			} `json:"copies"`
		} `json:"runs"`
		Destinations map[string]struct {
			Name string `json:"name"`
		} `json:"destinations"`
	}
	if json.Unmarshal([]byte(raw), &state) != nil {
		return nil
	}
	for _, run := range state.Runs {
		if run.JobID != job.ID {
			continue
		}
		result := &BackupSummary{PlanID: run.PlanID, PlanName: run.PlanName}
		for _, copy := range run.Copies {
			if d, ok := state.Destinations[copy.DestinationID]; ok {
				result.Destinations = append(result.Destinations, d.Name)
			}
		}
		return result
	}
	return nil
}
