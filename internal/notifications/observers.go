package notifications

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"
	"time"

	"stacklab/internal/stacks"
	"stacklab/internal/store"
)

const runtimeIncidentKey = "notification_runtime_incidents_v1"
const bootObservationKey = "notification_boot_observation_v1"
const runtimeGrace = 2 * time.Minute

type runtimeIncident struct {
	Generation     string    `json:"generation,omitempty"`
	PendingSince   time.Time `json:"pending_since,omitempty"`
	LastObserved   time.Time `json:"last_observed,omitempty"`
	LastNotified   time.Time `json:"last_notified,omitempty"`
	Firing         bool      `json:"firing"`
	HealthySamples int       `json:"healthy_samples"`
}

type bootObservation struct {
	BootID     string    `json:"boot_id"`
	ObservedAt time.Time `json:"observed_at"`
	Pending    bool      `json:"pending"`
	LastSeenAt time.Time `json:"last_seen_at"`
}

func readLinuxBootID() (string, error) {
	data, err := os.ReadFile("/proc/sys/kernel/random/boot_id")
	if err != nil {
		return "", err
	}
	value := strings.TrimSpace(string(data))
	if len(value) != 36 {
		return "", errors.New("invalid Linux boot identity")
	}
	return value, nil
}

func (s *Service) runObservers(ctx context.Context) {
	interval := s.pollInterval
	if interval <= 0 {
		interval = 30 * time.Second
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		if ctx.Err() != nil {
			return
		}
		for _, observe := range []func(context.Context) error{s.observeRuntimeIncidents, s.observeBoot, s.pollStacklabServiceErrors, s.pollRuntimeLogAlerts} {
			if err := observe(ctx); err != nil && s.logger != nil {
				s.logger.Debug("notification observation unavailable", "error_class", "source_unavailable")
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}

func (s *Service) readObservation(ctx context.Context, key string, value any) error {
	raw, found, err := s.store.AppSetting(ctx, key)
	if err != nil || !found {
		return err
	}
	return json.Unmarshal([]byte(raw), value)
}
func (s *Service) saveObservation(ctx context.Context, key string, value any) error {
	data, err := json.Marshal(value)
	if err != nil {
		return err
	}
	return s.store.SetAppSetting(ctx, key, string(data), s.now())
}

func (s *Service) observeBoot(ctx context.Context) error {
	if s.readBootID == nil {
		return nil
	}
	id, err := s.readBootID()
	if err != nil {
		return err
	}
	s.observationMu.Lock()
	defer s.observationMu.Unlock()
	var state bootObservation
	if err := s.readObservation(ctx, bootObservationKey, &state); err != nil {
		return err
	}
	now := s.now()
	if state.BootID == "" {
		return s.saveObservation(ctx, bootObservationKey, bootObservation{BootID: id, ObservedAt: now, LastSeenAt: now})
	}
	if state.BootID != id {
		state = bootObservation{BootID: id, ObservedAt: now, Pending: true, LastSeenAt: now}
		return s.saveObservation(ctx, bootObservationKey, state)
	}
	if state.Pending && now.Sub(state.ObservedAt) >= runtimeGrace {
		settings, err := s.loadSettings(ctx)
		if err != nil {
			return err
		}
		payload := WebhookPayload{Event: "host_rebooted", Source: "stacklab", SourceKey: "boot:" + id, SentAt: state.ObservedAt, Summary: "Host restarted; Stacklab is available again.", ResourceID: "host"}
		if err := s.dispatchPayload(ctx, settings, payload); err != nil {
			return err
		}
		state.Pending = false
	}
	state.LastSeenAt = now
	return s.saveObservation(ctx, bootObservationKey, state)
}

// Runtime observations remain conservative until the stack read model exposes
// desired replicas and restart counters. Stopped/missing/unknown is not proof of
// recovery; a single restarting sample is never called a restart burst.
func (s *Service) observeRuntimeIncidents(ctx context.Context) error {
	if s.stackInspector == nil {
		return nil
	}
	s.observationMu.Lock()
	defer s.observationMu.Unlock()
	state := map[string]runtimeIncident{}
	if err := s.readObservation(ctx, runtimeIncidentKey, &state); err != nil {
		return err
	}
	if state == nil {
		state = map[string]runtimeIncident{}
	}
	now := s.now()
	unknown := func(id string) {
		item := state[id]
		item.HealthySamples = 0
		if !item.Firing {
			item.PendingSince = time.Time{}
		}
		state[id] = item
	}
	list, err := s.stackInspector.List(ctx, stacks.ListQuery{})
	if err != nil {
		for id := range state {
			unknown(id)
		}
		if saveErr := s.saveObservation(ctx, runtimeIncidentKey, state); saveErr != nil {
			return saveErr
		}
		return err
	}
	settings, err := s.loadSettings(ctx)
	if err != nil {
		return err
	}
	active := []store.Job{}
	if s.durable != nil {
		active, err = s.durable.ListActiveJobs(ctx)
		if err != nil {
			return err
		}
	}
	backupSuppressed, err := s.backupRuntimeSuppressions(ctx, active, now)
	if err != nil {
		return err
	}
	seen := map[string]bool{}
	for _, stack := range list.Items {
		id := stack.ID
		seen[id] = true
		detail, err := s.stackInspector.Get(ctx, id)
		if err != nil {
			unknown(id)
			continue
		}
		item := state[id]
		if backupSuppressed[id] || runtimeSuppressed(detail.Stack, active, now) {
			unknown(id)
			continue
		}
		failure, unhealthy, healthy := runtimeObservation(detail.Stack)
		item.LastObserved = now
		if !unhealthy && !healthy {
			unknown(id)
			continue
		}
		if unhealthy {
			item.HealthySamples = 0
			if item.PendingSince.IsZero() || item.PendingSince.After(now) {
				item.PendingSince = now
			}
			if item.Generation == "" {
				item.Generation = "runtime:" + eventHash(id+":"+item.PendingSince.Format(time.RFC3339Nano))
			}
			// Store generation and grace before queueing so a process crash can
			// replay the same immutable source occurrence.
			state[id] = item
			if err := s.saveObservation(ctx, runtimeIncidentKey, state); err != nil {
				return err
			}
			if !item.Firing && now.Sub(item.PendingSince) >= runtimeGrace {
				payload := WebhookPayload{Event: "runtime_health_degraded", Source: "stacklab", SourceKey: item.Generation + ":firing", IncidentID: item.Generation, Transition: "firing", SentAt: now, ResourceID: "stack:" + id, Summary: fmt.Sprintf("Stack %s has a sustained runtime health problem.", id), RuntimeHealth: &RuntimeHealthSummary{AffectedStacks: []RuntimeHealthFailure{failure}}}
				if err := s.dispatchPayload(ctx, settings, payload); err != nil {
					return err
				}
				item.Firing = true
				item.LastNotified = now
			}
		} else if item.Firing {
			item.HealthySamples++
			if item.HealthySamples >= 2 {
				payload := WebhookPayload{Event: "runtime_health_recovered", Source: "stacklab", SourceKey: item.Generation + ":resolved", IncidentID: item.Generation, Transition: "resolved", SentAt: now, ResourceID: "stack:" + id, Summary: fmt.Sprintf("Stack %s has recovered and passed two runtime observations.", id), RuntimeHealth: &RuntimeHealthSummary{AffectedStacks: []RuntimeHealthFailure{failure}}}
				if err := s.dispatchPayload(ctx, settings, payload); err != nil {
					return err
				}
				item = runtimeIncident{LastObserved: now}
			}
		} else {
			item = runtimeIncident{LastObserved: now}
		}
		state[id] = item
	}
	for id := range state {
		if !seen[id] {
			unknown(id)
		}
	}
	return s.saveObservation(ctx, runtimeIncidentKey, state)
}

func runtimeObservation(stack stacks.StackDetail) (RuntimeHealthFailure, bool, bool) {
	failure := RuntimeHealthFailure{StackID: stack.ID, RuntimeState: string(stack.RuntimeState), DisplayState: string(stack.DisplayState), UnhealthyContainerCount: stack.HealthSummary.UnhealthyContainerCount, TotalContainerCount: len(stack.Containers)}
	unknownHealth := false
	for _, container := range stack.Containers {
		if container.Status == "running" {
			failure.RunningContainerCount++
		}
		if container.Status == "restarting" {
			failure.RestartingContainerCount++
		}
		if container.HealthStatus != nil && *container.HealthStatus != "healthy" && *container.HealthStatus != "unhealthy" {
			unknownHealth = true
		}
	}
	if failure.UnhealthyContainerCount > 0 {
		failure.Reasons = append(failure.Reasons, "unhealthy_containers")
	}
	if failure.RestartingContainerCount > 0 {
		failure.Reasons = append(failure.Reasons, "sustained_restarting")
	}
	unhealthy := len(failure.Reasons) > 0
	healthy := !unhealthy && !unknownHealth && stack.RuntimeState == stacks.RuntimeStateRunning && failure.RunningContainerCount > 0
	return failure, unhealthy, healthy
}

func runtimeSuppressed(stack stacks.StackDetail, jobs []store.Job, now time.Time) bool {
	if stack.RuntimeState == stacks.RuntimeStateDefined || stack.RuntimeState == stacks.RuntimeStateOrphaned {
		return true
	}
	if stack.LastAction != nil && stack.LastAction.Result == "succeeded" && (stack.LastAction.Action == "stop" || stack.LastAction.Action == "down") && stack.RuntimeState != stacks.RuntimeStateRunning {
		return true
	}
	for _, job := range jobs {
		// Cap abandoned workflow suppression. A healthy terminal observation is
		// still required after the job; no monitor marks a planned stop healthy.
		started := job.RequestedAt
		if job.StartedAt != nil {
			started = *job.StartedAt
		}
		if now.Sub(started) > 30*time.Minute {
			continue
		}
		if job.Action == "apply_docker_daemon_config" {
			return true
		}
		if job.StackID == stack.ID {
			return true
		}
		if job.Workflow != nil {
			for _, step := range job.Workflow.Steps {
				if step.TargetStackID == stack.ID && (step.State == "running" || step.State == "queued") {
					return true
				}
			}
		}
	}
	return false
}

func (s *Service) backupRuntimeSuppressions(ctx context.Context, active []store.Job, now time.Time) (map[string]bool, error) {
	suppressed := map[string]bool{}
	eligible := map[string]bool{}
	for _, job := range active {
		if !strings.HasPrefix(job.Action, "backup_") {
			continue
		}
		started := job.RequestedAt
		if job.StartedAt != nil {
			started = *job.StartedAt
		}
		if now.Sub(started) <= 30*time.Minute {
			eligible[job.ID] = true
		}
	}
	if len(eligible) == 0 {
		return suppressed, nil
	}
	var saved struct {
		Runs map[string]struct {
			JobID        string `json:"job_id"`
			CaptureState string `json:"capture_state"`
			Plan         struct {
				Consistency string `json:"consistency"`
				Sources     []struct {
					StackID string `json:"stack_id"`
				} `json:"sources"`
			} `json:"plan_snapshot"`
		} `json:"runs"`
	}
	if err := s.readObservation(ctx, "backup.v1", &saved); err != nil {
		return nil, err
	}
	for _, run := range saved.Runs {
		if !eligible[run.JobID] || run.Plan.Consistency != "stop" || run.CaptureState != "running" {
			continue
		}
		for _, source := range run.Plan.Sources {
			if source.StackID != "" {
				suppressed[source.StackID] = true
			}
		}
	}
	return suppressed, nil
}

// DispatchScheduleFailure accepts a safe reason code and stable scheduled slot,
// never a raw subprocess/credential error. Producers persist pending handoff.
func (s *Service) DispatchScheduleFailure(ctx context.Context, key string, due time.Time, reason string) error {
	settings, err := s.loadSettings(ctx)
	if err != nil {
		return err
	}
	return s.dispatchPayload(ctx, settings, WebhookPayload{Event: "schedule_failed", Source: "stacklab", SourceKey: "schedule:" + key + ":" + due.UTC().Format(time.RFC3339Nano), SentAt: s.now(), ResourceID: "schedule:" + key, Summary: fmt.Sprintf("Scheduled %s could not start (%s). Review the schedule and running operations.", key, reason)})
}

func sortedReasons(reasons []string) string {
	cloned := append([]string(nil), reasons...)
	sort.Strings(cloned)
	return strings.Join(cloned, ",")
}
