package notifications

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path"
	"regexp"
	"strings"
	"time"
)

var ErrMonitoringUnauthorized = errors.New("monitoring authorization required")

type monitoringWebhook struct {
	Version         string            `json:"version"`
	TruncatedAlerts int               `json:"truncatedAlerts"`
	Alerts          []monitoringAlert `json:"alerts"`
}
type monitoringAlert struct {
	Status      string            `json:"status"`
	Labels      map[string]string `json:"labels"`
	Annotations map[string]string `json:"annotations"`
	StartsAt    time.Time         `json:"startsAt"`
	EndsAt      time.Time         `json:"endsAt"`
	Fingerprint string            `json:"fingerprint"`
}

var monitoringDescriptions = map[string]string{
	"StacklabMonitoringTargetUnavailable": "Monitoring target is unavailable",
	"StacklabHostCPUHigh":                 "Sustained high CPU usage",
	"StacklabHostMemoryLow":               "Low available memory",
	"StacklabHostFilesystemSpaceLow":      "Low filesystem space",
	"StacklabHostFilesystemSpaceCritical": "Critically low filesystem space",
	"StacklabHostInodesLow":               "Low available filesystem inodes",
	"StacklabHostRootFilesystemReadOnly":  "Root filesystem is read-only",
	"StacklabHostTemperatureHigh":         "Sustained high host temperature",
	"StacklabContainerOOM":                "Container out-of-memory event",
	"StacklabNotReady":                    "Stacklab readiness checks failed",
	"StacklabHTTPServerErrors":            "Stacklab reported server errors",
	"StacklabHardwareCollectionStale":     "Hardware monitoring data is missing or stale",
	"StacklabHardwareCollectionFailed":    "Hardware monitoring could not read a source",
	"StacklabNodeCollectorFailed":         "Host metrics collection failed",
	"StacklabPCIeCorrectableErrors":       "Repeated corrected PCIe errors",
	"StacklabPCIeUncorrectableErrors":     "New uncorrected PCIe errors",
	"StacklabNVMeHealthCritical":          "NVMe health reports a critical warning",
	"StacklabNVMeMediaErrors":             "New NVMe media errors",
	"StacklabNVMeWearHigh":                "NVMe endurance warning",
	"StacklabNVMeSpareLow":                "Low NVMe spare capacity",
	"StacklabNVMeUnsafeShutdown":          "New unsafe NVMe shutdown",
	"StacklabBtrfsDeviceErrors":           "New Btrfs device errors",
	"StacklabBtrfsDeviceMissing":          "Btrfs device is missing",
	"StacklabHostOOM":                     "Host out-of-memory event",
	"StacklabHostECCErrors":               "New memory-controller errors",
	"StacklabHostMemoryStalls":            "Sustained memory pressure",
	"StacklabHostIOStalls":                "Sustained I/O pressure",
	"StacklabHostNetworkErrors":           "Repeated network errors",
}

// Only expose a short, plain mountpoint from filesystem rules. Other labels
// and free-form annotations stay out of notification text.
var plainMountpoint = regexp.MustCompile(`^/[-\p{L}\p{N}._/ ]*$`)

func monitoringSubject(description, host string, labels map[string]string) string {
	subject := description + " on " + host
	switch labels["alertname"] {
	case "StacklabHostFilesystemSpaceLow", "StacklabHostFilesystemSpaceCritical", "StacklabHostInodesLow":
		mount := labels["mountpoint"]
		if len(mount) <= 128 && plainMountpoint.MatchString(mount) && path.Clean(mount) == mount {
			subject += " (" + mount + ")"
		}
	}
	return subject
}

func (s *Service) IngestMonitoring(ctx context.Context, token string, body []byte) error {
	settings, err := s.loadSettings(ctx)
	if err != nil {
		return err
	}
	sum := sha256.Sum256([]byte(token))
	expected, err := hex.DecodeString(settings.Monitoring.TokenHash)
	if err != nil || len(token) < 32 || len(token) > 256 || !settings.Monitoring.Enabled || len(expected) != 32 || subtle.ConstantTimeCompare(sum[:], expected) != 1 {
		return ErrMonitoringUnauthorized
	}
	if len(body) > 256*1024 {
		return fmt.Errorf("%w: monitoring payload exceeds limit", ErrInvalidConfig)
	}
	var input monitoringWebhook
	if json.Unmarshal(body, &input) != nil || (input.Version != "" && input.Version != "4") || len(input.Alerts) == 0 || len(input.Alerts) > 100 || input.TruncatedAlerts > 0 {
		return fmt.Errorf("%w: invalid or truncated Alertmanager webhook", ErrInvalidConfig)
	}
	host := settings.Monitoring.Host
	if host == "" {
		host, _ = os.Hostname()
	}
	for _, alert := range input.Alerts {
		if alert.Labels["host"] != host || alert.Labels["stacklab_monitoring"] != "true" || (alert.Status != "firing" && alert.Status != "resolved") || alert.StartsAt.IsZero() || alert.StartsAt.After(s.now().Add(5*time.Minute)) || len(alert.Labels) > 40 || len(alert.Annotations) > 20 {
			return fmt.Errorf("%w: invalid monitoring host, status or labels", ErrInvalidConfig)
		}
		for key, value := range alert.Labels {
			if len(key) > 128 || len(value) > 1024 {
				return fmt.Errorf("%w: monitoring label exceeds limit", ErrInvalidConfig)
			}
		}
		for key, value := range alert.Annotations {
			if len(key) > 128 || len(value) > 8192 {
				return fmt.Errorf("%w: monitoring annotation exceeds limit", ErrInvalidConfig)
			}
		}
		if alert.Status == "resolved" && (alert.EndsAt.IsZero() || alert.EndsAt.Before(alert.StartsAt) || alert.EndsAt.After(s.now().Add(5*time.Minute))) {
			return fmt.Errorf("%w: invalid resolution time", ErrInvalidConfig)
		}
	}
	if s.durable == nil {
		return errors.New("durable monitoring receiver is unavailable")
	}
	s.observationMu.Lock()
	defer s.observationMu.Unlock()
	for _, alert := range input.Alerts {
		name := alert.Labels["alertname"]
		description, known := monitoringDescriptions[name]
		if !known {
			continue
		} // Native job delivery owns StacklabJobFailures.
		// Derive identity from validated labels rather than trusting an arbitrary URL
		// or caller-supplied fingerprint. JSON map encoding sorts its keys.
		labels, _ := json.Marshal(alert.Labels)
		condition := "monitoring:" + eventHash(string(labels)+":"+alert.StartsAt.UTC().Format(time.RFC3339Nano))
		resolved, err := s.durable.NotificationIncidentResolved(ctx, condition)
		if err != nil {
			return err
		}
		if resolved && alert.Status == "firing" {
			continue
		}
		severity := alert.Labels["severity"]
		if severityRank(severity) < 0 {
			severity = "warning"
		}
		occurred := alert.StartsAt
		subject := monitoringSubject(description, host, alert.Labels)
		summary := subject + ". Open monitoring diagnostics."
		if alert.Status == "resolved" {
			occurred = alert.EndsAt
			summary = "Monitoring rule stopped firing: " + subject + ". Check current evidence before treating the resource as healthy."
			severity = "info"
		}
		// Age describes the observation, not the webhook receipt. An ongoing fault
		// first forwarded late still deserves an attempt with a fresh queue deadline.
		p := WebhookPayload{Event: "monitoring_alert", Source: "stacklab", SourceKey: condition + ":" + alert.Status, SentAt: occurred, Category: "monitoring", Severity: severity, ResourceID: "monitoring:" + name, IncidentID: condition, Transition: alert.Status, Summary: summary}
		if alert.Status == "firing" && occurred.Before(s.now().Add(-23*time.Hour)) {
			p.SentAt = s.now()
			p.Summary += " The condition started earlier and is still firing."
		}
		if err := s.enqueuePayload(ctx, settings, p, ""); err != nil {
			return err
		}
	}
	return nil
}

// MonitoringTokenConfigured intentionally exposes only a capability flag; raw
// ingress credentials are returned only once by RotateMonitoringToken.
func validMonitoringBearer(value string) bool { return strings.HasPrefix(value, "Bearer ") }
