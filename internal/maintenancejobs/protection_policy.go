package maintenancejobs

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"stacklab/internal/backup"
	"stacklab/internal/stacks"
	"stacklab/internal/store"
)

var ErrInvalidUpdateProtection = errors.New("invalid update protection policy")
var ErrUpdateProtectionChanged = errors.New("update protection changed; reload and review the current settings before saving")

const (
	initialProtectionRevision   = "new"
	updateProtectionDefaultsKey = "maintenance.protection_defaults"
	ProtectionInherit           = "inherit"
	ProtectionOff               = "off"
	ProtectionImage             = "image"
	ProtectionImageAndData      = "image_and_data"
)

// The legacy fields remain writable. Mode is authoritative when present;
// AutoRollback on responses is a compatibility projection of effective modes.
type UpdateProtectionPolicy struct {
	reconciliation        string
	driftOnly             bool
	policyBlocked         bool
	Revision              string                         `json:"revision,omitempty"`
	AutoRollback          bool                           `json:"auto_rollback"`
	BackupPlanID          string                         `json:"backup_plan_id,omitempty"`
	BackupPlanFingerprint string                         `json:"backup_plan_fingerprint,omitempty"`
	BackupSourceIDs       []string                       `json:"backup_source_ids,omitempty"`
	Mode                  string                         `json:"mode,omitempty"`
	ServiceModes          map[string]string              `json:"service_modes,omitempty"`
	RestoreSourceIDs      []string                       `json:"restore_source_ids,omitempty"`
	DataLossConsent       bool                           `json:"data_loss_consent"`
	DefaultsRevision      string                         `json:"defaults_revision,omitempty"`
	DefaultsMode          string                         `json:"defaults_mode,omitempty"`
	EffectiveMode         string                         `json:"effective_mode,omitempty"`
	EffectiveServices     []UpdateProtectionService      `json:"effective_services,omitempty"`
	RecoveryGroup         *UpdateProtectionRecoveryGroup `json:"recovery_group,omitempty"`
	BlockedReasons        []string                       `json:"blocked_reasons,omitempty"`
}

type UpdateProtectionService struct {
	configurationDrift bool
	Name               string   `json:"name"`
	Mode               string   `json:"mode"`
	Readiness          string   `json:"readiness"`
	BlockedReasons     []string `json:"blocked_reasons"`
}

type UpdateProtectionRecoveryGroup struct {
	Services         []string `json:"services"`
	BackupPlanID     string   `json:"backup_plan_id"`
	BackupSourceIDs  []string `json:"backup_source_ids"`
	RestoreSourceIDs []string `json:"restore_source_ids"`
}

type UpdateProtectionDefaults struct {
	Reconciliation string `json:"reconciliation,omitempty"`
	Revision       string `json:"revision,omitempty"`
	Mode           string `json:"mode"`
}

type updateRecoveryValidator interface {
	ValidateUpdateRecoveryRequest(context.Context, backup.UpdateRecoveryRequest) error
}

type updateImageRecoveryReviewer interface {
	ReviewMaintenanceRollbackEligibility(context.Context, string, []string) (map[string]stacks.MaintenanceRollbackEligibility, error)
}

func validProtectionMode(mode string, inherit bool) bool {
	return mode == ProtectionOff || mode == ProtectionImage || mode == ProtectionImageAndData || (inherit && mode == ProtectionInherit)
}

func visibleProtectionRevision(revision string) string {
	if revision == "" {
		return initialProtectionRevision
	}
	return revision
}

func (s *Service) protectionDefinition(ctx context.Context, stackID string) (stacks.StackDetail, error) {
	detail, err := s.stackReader.Get(ctx, stackID)
	if err != nil {
		return stacks.StackDetail{}, err
	}
	if detail.Stack.RuntimeState == stacks.RuntimeStateOrphaned {
		return stacks.StackDetail{}, stacks.ErrNotFound
	}
	return detail.Stack, nil
}

func (s *Service) requireProtectionDefinition(ctx context.Context, stackID string) error {
	_, err := s.protectionDefinition(ctx, stackID)
	return err
}

func (s *Service) GetUpdateProtectionDefaults(ctx context.Context) (UpdateProtectionDefaults, error) {
	value, revision, err := s.jobs.Store().AppSettingWithRevision(ctx, updateProtectionDefaultsKey)
	defaults := UpdateProtectionDefaults{Revision: visibleProtectionRevision(revision), Mode: ProtectionOff, Reconciliation: ReconciliationReview}
	if err != nil {
		return defaults, err
	}
	if revision != "" {
		if err := json.Unmarshal([]byte(value), &defaults); err != nil {
			return defaults, fmt.Errorf("read update protection defaults: %w", err)
		}
		defaults.Revision = visibleProtectionRevision(revision)
	}
	if !validProtectionMode(defaults.Mode, false) || !validReconciliation(defaults.Reconciliation) {
		return defaults, fmt.Errorf("%w: unsupported default mode", ErrInvalidUpdateProtection)
	}
	return defaults, nil
}

func (s *Service) SetUpdateProtectionDefaults(ctx context.Context, defaults UpdateProtectionDefaults) (UpdateProtectionDefaults, error) {
	if !validProtectionMode(defaults.Mode, false) {
		return defaults, fmt.Errorf("%w: unsupported default mode", ErrInvalidUpdateProtection)
	}
	if defaults.Revision == "" {
		return defaults, fmt.Errorf("%w: review the current defaults revision", ErrInvalidUpdateProtection)
	}
	current, err := s.GetUpdateProtectionDefaults(ctx)
	if err != nil {
		return defaults, err
	}
	if defaults.Reconciliation == "" {
		defaults.Reconciliation = current.Reconciliation
	}
	if !validReconciliation(defaults.Reconciliation) {
		return defaults, fmt.Errorf("%w: unsupported reconciliation mode", ErrInvalidUpdateProtection)
	}
	revision := rawRevision(current.Revision)
	if defaults.Revision != visibleProtectionRevision(revision) {
		return defaults, ErrUpdateProtectionChanged
	}
	stored := defaults
	stored.Revision = ""
	data, err := json.Marshal(stored)
	if err != nil {
		return defaults, err
	}
	now := nextProtectionTime(revision)
	changed, err := s.jobs.Store().CompareAndSetAppSetting(ctx, updateProtectionDefaultsKey, string(data), revision, now)
	if err != nil {
		return defaults, err
	}
	if !changed {
		return defaults, ErrUpdateProtectionChanged
	}
	defaults.Revision = now.Format(time.RFC3339Nano)
	return defaults, nil
}

func (s *Service) GetUpdateProtection(ctx context.Context, stackID string) (UpdateProtectionPolicy, error) {
	return s.loadUpdateProtection(ctx, stackID)
}

func (s *Service) loadUpdateProtection(ctx context.Context, stackID string) (UpdateProtectionPolicy, error) {
	detail, err := s.protectionDefinition(ctx, stackID)
	if err != nil {
		return UpdateProtectionPolicy{}, err
	}
	policy, _, err := s.readUpdateProtection(ctx, stackID)
	if err != nil {
		return policy, err
	}
	defaults, err := s.GetUpdateProtectionDefaults(ctx)
	if err != nil {
		return policy, err
	}
	return s.resolveUpdateProtection(ctx, detail, policy, defaults), nil
}

func (s *Service) readUpdateProtection(ctx context.Context, stackID string) (UpdateProtectionPolicy, string, error) {
	value, revision, err := s.jobs.Store().AppSettingWithRevision(ctx, store.StackUpdateProtectionKey(stackID))
	policy := UpdateProtectionPolicy{Mode: ProtectionInherit, Revision: visibleProtectionRevision(revision)}
	if err != nil {
		return policy, revision, err
	}
	if revision != "" {
		// Existing explicit legacy choices must not change when a global default changes.
		policy.Mode = ""
		if err := json.Unmarshal([]byte(value), &policy); err != nil {
			return policy, revision, fmt.Errorf("read update protection for %s: %w", stackID, err)
		}
		if policy.Mode == "" {
			policy.Mode = legacyProtectionMode(policy.AutoRollback)
		}
		policy.Revision = visibleProtectionRevision(revision)
	}
	return policy, revision, nil
}

func legacyProtectionMode(enabled bool) string {
	if enabled {
		return ProtectionImage
	}
	return ProtectionOff
}

func clearEffectiveProtection(policy UpdateProtectionPolicy) UpdateProtectionPolicy {
	policy.Revision, policy.DefaultsRevision, policy.DefaultsMode, policy.EffectiveMode = "", "", "", ""
	policy.EffectiveServices, policy.RecoveryGroup, policy.BlockedReasons = nil, nil, nil
	policy.BackupSourceIDs = slices.Clone(policy.BackupSourceIDs)
	policy.RestoreSourceIDs = slices.Clone(policy.RestoreSourceIDs)
	if policy.ServiceModes != nil {
		copy := make(map[string]string, len(policy.ServiceModes))
		for name, mode := range policy.ServiceModes {
			copy[name] = mode
		}
		policy.ServiceModes = copy
	}
	return policy
}

func (s *Service) resolveUpdateProtection(ctx context.Context, detail stacks.StackDetail, policy UpdateProtectionPolicy, defaults UpdateProtectionDefaults) UpdateProtectionPolicy {
	policy.driftOnly = false
	policy.reconciliation = defaults.Reconciliation
	policy.DefaultsRevision = defaults.Revision
	policy.DefaultsMode = defaults.Mode
	policy.EffectiveMode = policy.Mode
	if policy.EffectiveMode == ProtectionInherit {
		policy.EffectiveMode = defaults.Mode
	}
	policy.EffectiveServices = []UpdateProtectionService{}
	policy.BlockedReasons = []string{}
	policy.RecoveryGroup = nil
	policy.AutoRollback = false
	if !validProtectionMode(policy.EffectiveMode, false) {
		policy.BlockedReasons = append(policy.BlockedReasons, "Unsupported saved recovery mode.")
	}
	services := slices.Clone(detail.Services)
	slices.SortFunc(services, func(a, b stacks.Service) int { return strings.Compare(a.Name, b.Name) })
	dataServices := []string{}
	protectedServices := []string{}
	known := map[string]bool{}
	for _, service := range services {
		known[service.Name] = true
		mode := policy.EffectiveMode
		if override := policy.ServiceModes[service.Name]; override != "" && override != ProtectionInherit {
			mode = override
		}
		item := UpdateProtectionService{Name: service.Name, Mode: mode, Readiness: serviceReadiness(detail, service.Name), BlockedReasons: []string{}}
		if !validProtectionMode(mode, false) {
			item.BlockedReasons = append(item.BlockedReasons, "Unsupported saved service recovery mode.")
		}
		if mode == ProtectionImage || mode == ProtectionImageAndData {
			policy.AutoRollback = true
			protectedServices = append(protectedServices, service.Name)
		}
		if mode == ProtectionImageAndData {
			dataServices = append(dataServices, service.Name)
		}
		policy.EffectiveServices = append(policy.EffectiveServices, item)
	}
	// An empty service list may reflect an unreadable definition; still expose the stack choice.
	if len(services) == 0 {
		policy.AutoRollback = policy.EffectiveMode == ProtectionImage || policy.EffectiveMode == ProtectionImageAndData
	}
	for name := range policy.ServiceModes {
		if !known[name] {
			policy.BlockedReasons = append(policy.BlockedReasons, "Configured recovery service no longer exists: "+name)
		}
	}
	if len(dataServices) > 0 || (len(services) == 0 && policy.EffectiveMode == ProtectionImageAndData) {
		policy.RecoveryGroup = &UpdateProtectionRecoveryGroup{Services: dataServices, BackupPlanID: policy.BackupPlanID, BackupSourceIDs: slices.Clone(policy.BackupSourceIDs), RestoreSourceIDs: slices.Clone(policy.RestoreSourceIDs)}
		reasons := s.dataProtectionReasons(ctx, detail.ID, policy, protectedServices)
		policy.BlockedReasons = append(policy.BlockedReasons, reasons...)
		for i := range policy.EffectiveServices {
			if policy.EffectiveServices[i].Mode == ProtectionImageAndData {
				policy.EffectiveServices[i].BlockedReasons = append(policy.EffectiveServices[i].BlockedReasons, reasons...)
			}
		}
	}
	policy.policyBlocked = len(policy.BlockedReasons) > 0
	s.reviewProtectionOriginals(ctx, detail.ID, &policy, protectedServices)
	slices.Sort(policy.BlockedReasons)
	return policy
}

func (s *Service) reviewProtectionOriginals(ctx context.Context, stackID string, policy *UpdateProtectionPolicy, names []string) {
	reviewer, ok := s.stackReader.(updateImageRecoveryReviewer)
	if !ok || len(names) == 0 {
		return
	}
	review, err := reviewer.ReviewMaintenanceRollbackEligibility(ctx, stackID, names)
	drift, other := false, err != nil || policy.policyBlocked
	for i := range policy.EffectiveServices {
		service := &policy.EffectiveServices[i]
		if service.Mode != ProtectionImage && service.Mode != ProtectionImageAndData {
			continue
		}
		observation, found := review[service.Name]
		service.configurationDrift = observation.ConfigurationDriftOnly
		if observation.ConfigurationDriftOnly {
			drift = true
		} else if !found || !observation.Eligible {
			other = true
		}
		reasons := slices.Clone(observation.Reasons)
		if err != nil || !found {
			reasons = []string{"Current image recovery eligibility could not be verified; review readiness and the deployed Compose configuration."}
		} else if observation.Eligible {
			// An HTTP readiness label can confirm a service with no Docker healthcheck.
			service.Readiness = "healthy"
		} else if len(reasons) == 0 {
			reasons = []string{"The original image is currently ineligible for automatic recovery."}
		}
		service.BlockedReasons = append(service.BlockedReasons, reasons...)
		if policy.RecoveryGroup != nil {
			for _, reason := range reasons {
				policy.BlockedReasons = append(policy.BlockedReasons, fmt.Sprintf("Service %s: %s", service.Name, reason))
			}
		}
	}
	policy.driftOnly = drift && !other
}

func serviceReadiness(detail stacks.StackDetail, name string) string {
	found, running, healthy := 0, 0, 0
	for _, container := range detail.Containers {
		if container.ServiceName != name {
			continue
		}
		found++
		if container.Status != "running" {
			continue
		}
		running++
		if container.HealthStatus != nil {
			if *container.HealthStatus == "unhealthy" {
				return "unhealthy"
			}
			if *container.HealthStatus == "healthy" {
				healthy++
			}
		}
	}
	if found == 0 {
		return "missing"
	}
	if running == 0 {
		return "inactive"
	}
	if healthy == found {
		return "healthy"
	}
	return "unknown"
}

func (s *Service) dataProtectionReasons(ctx context.Context, stackID string, policy UpdateProtectionPolicy, services []string) []string {
	var reasons []string
	if !policy.DataLossConsent {
		reasons = append(reasons, "Approve discarding writes made after the pre-update snapshot before enabling data recovery.")
	}
	if policy.BackupPlanID == "" || len(policy.BackupSourceIDs) == 0 || policy.BackupPlanFingerprint == "" {
		reasons = append(reasons, "Select and review a dedicated backup plan; a global default never selects one automatically.")
	}
	if len(policy.RestoreSourceIDs) == 0 {
		reasons = append(reasons, "Select the backup sources approved for automatic data restore.")
	}
	if len(services) == 0 {
		reasons = append(reasons, "No defined services are available for the data recovery group.")
	}
	if len(reasons) > 0 {
		return reasons
	}
	validator, ok := s.backups.(updateRecoveryValidator)
	if !ok {
		return []string{"Automatic data recovery is unavailable."}
	}
	if err := validator.ValidateUpdateRecoveryRequest(ctx, backup.UpdateRecoveryRequest{StackID: stackID, PlanID: policy.BackupPlanID, ExpectedFingerprint: policy.BackupPlanFingerprint, SourceIDs: policy.BackupSourceIDs, RestoreSourceIDs: policy.RestoreSourceIDs, ExpectedServices: services, AllowDataLoss: policy.DataLossConsent}); err != nil {
		return []string{err.Error()}
	}
	return nil
}

func (s *Service) SetUpdateProtection(ctx context.Context, stackID string, policy UpdateProtectionPolicy) (UpdateProtectionPolicy, error) {
	return s.SetUpdateProtectionIfCurrent(ctx, stackID, policy, nil)
}

func nextProtectionTime(revision string) time.Time {
	now := time.Now().UTC()
	if now.Format(time.RFC3339Nano) == revision {
		now = now.Add(time.Nanosecond)
	}
	return now
}

func (s *Service) validateProtectionPolicy(ctx context.Context, detail stacks.StackDetail, policy UpdateProtectionPolicy) (UpdateProtectionPolicy, error) {
	policy = clearEffectiveProtection(policy)
	if policy.Mode == "" {
		policy.Mode = legacyProtectionMode(policy.AutoRollback)
	}
	if !validProtectionMode(policy.Mode, true) {
		return policy, fmt.Errorf("%w: unsupported recovery mode", ErrInvalidUpdateProtection)
	}
	known := map[string]bool{}
	for _, service := range detail.Services {
		known[service.Name] = true
	}
	if len(policy.ServiceModes) > 200 {
		return policy, fmt.Errorf("%w: too many service recovery overrides", ErrInvalidUpdateProtection)
	}
	for name, mode := range policy.ServiceModes {
		if !known[name] || !validProtectionMode(mode, true) {
			return policy, fmt.Errorf("%w: unknown service or recovery mode: %s", ErrInvalidUpdateProtection, name)
		}
	}
	policy.BackupPlanID = strings.TrimSpace(policy.BackupPlanID)
	if (policy.BackupPlanID == "") != (len(policy.BackupSourceIDs) == 0) {
		return policy, fmt.Errorf("%w: select both a backup plan and its sources", ErrInvalidUpdateProtection)
	}
	if policy.BackupPlanID == "" && policy.BackupPlanFingerprint != "" {
		return policy, fmt.Errorf("%w: a fingerprint requires a backup plan", ErrInvalidUpdateProtection)
	}
	if len(policy.BackupSourceIDs) > 1000 {
		return policy, fmt.Errorf("%w: select at most 1000 backup sources", ErrInvalidUpdateProtection)
	}
	approved := make(map[string]bool, len(policy.BackupSourceIDs))
	for _, id := range policy.BackupSourceIDs {
		if id == "" || approved[id] {
			return policy, fmt.Errorf("%w: backup sources must have unique nonempty IDs", ErrInvalidUpdateProtection)
		}
		approved[id] = true
	}
	if len(policy.RestoreSourceIDs) > len(policy.BackupSourceIDs) {
		return policy, fmt.Errorf("%w: restore sources must be a subset of the approved backup sources", ErrInvalidUpdateProtection)
	}
	seen := map[string]bool{}
	for _, id := range policy.RestoreSourceIDs {
		if seen[id] || !approved[id] {
			return policy, fmt.Errorf("%w: restore sources must be a unique subset of the approved backup sources", ErrInvalidUpdateProtection)
		}
		seen[id] = true
	}
	if policy.BackupPlanID != "" {
		if s.backups == nil {
			return policy, errors.New("pre-update backups are unavailable")
		}
		fingerprint, err := s.backups.ValidateUpdateBackup(ctx, detail.ID, policy.BackupPlanID, policy.BackupSourceIDs)
		if err != nil {
			return policy, fmt.Errorf("%w: %w", ErrInvalidUpdateProtection, err)
		}
		if fingerprint == "" || policy.BackupPlanFingerprint != fingerprint {
			return policy, fmt.Errorf("%w: the backup plan changed or its fingerprint is missing; review the current sources and destinations", ErrInvalidUpdateProtection)
		}
		policy.BackupPlanFingerprint = fingerprint
	}
	slices.Sort(policy.BackupSourceIDs)
	slices.Sort(policy.RestoreSourceIDs)
	return policy, nil
}

func (s *Service) SetUpdateProtectionIfCurrent(ctx context.Context, stackID string, input UpdateProtectionPolicy, expectedRevision *string) (UpdateProtectionPolicy, error) {
	key := store.StackUpdateProtectionKey(stackID)
	_, revision, err := s.jobs.Store().AppSettingWithRevision(ctx, key)
	if err != nil {
		return UpdateProtectionPolicy{}, err
	}
	if expectedRevision != nil && *expectedRevision != visibleProtectionRevision(revision) {
		return UpdateProtectionPolicy{}, ErrUpdateProtectionChanged
	}
	detail, err := s.protectionDefinition(ctx, stackID)
	if err != nil {
		return UpdateProtectionPolicy{}, err
	}
	defaults, err := s.GetUpdateProtectionDefaults(ctx)
	if err != nil {
		return UpdateProtectionPolicy{}, err
	}
	if input.DefaultsRevision != "" && input.DefaultsRevision != defaults.Revision {
		return UpdateProtectionPolicy{}, ErrUpdateProtectionChanged
	}
	policy, err := s.validateProtectionPolicy(ctx, detail, input)
	if err != nil {
		return policy, err
	}
	resolved := s.resolveUpdateProtection(ctx, detail, policy, defaults)
	explicitData := policy.Mode == ProtectionImageAndData
	for _, mode := range policy.ServiceModes {
		explicitData = explicitData || mode == ProtectionImageAndData
	}
	if explicitData && len(resolved.BlockedReasons) > 0 {
		return resolved, fmt.Errorf("%w: %s", ErrInvalidUpdateProtection, strings.Join(resolved.BlockedReasons, " "))
	}
	policy.AutoRollback = resolved.AutoRollback
	data, err := json.Marshal(policy)
	if err != nil {
		return policy, err
	}
	now := nextProtectionTime(revision)
	defaultsRevision := defaults.Revision
	if defaultsRevision == initialProtectionRevision {
		defaultsRevision = ""
	}
	changed, err := s.jobs.Store().CompareAndSetAppSettingWithGuard(ctx, key, string(data), revision, updateProtectionDefaultsKey, defaultsRevision, now)
	if err != nil {
		return policy, err
	}
	if !changed {
		return policy, ErrUpdateProtectionChanged
	}
	resolved.Revision = now.Format(time.RFC3339Nano)
	return resolved, nil
}
