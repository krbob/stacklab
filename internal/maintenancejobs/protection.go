package maintenancejobs

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"

	"stacklab/internal/backup"
	"stacklab/internal/stacks"
	"stacklab/internal/store"
)

type preUpdateBackups interface {
	ValidateUpdateBackup(context.Context, string, string, []string) (string, error)
	CreateUpdateBackup(context.Context, store.Job, string, string, []string, string) (backup.UpdateBackupResult, error)
}

type preUpdateRecovery interface {
	PrepareUpdateRecovery(context.Context, store.Job, backup.UpdateRecoveryRequest) (backup.UpdateRecovery, error)
	RestoreUpdateRecovery(context.Context, store.Job, string) error
	ReleaseUpdateRecovery(context.Context, store.Job, string) error
}

type selectedRollbackReader interface {
	PrepareMaintenanceRollbackForServices(context.Context, string, stacks.MaintenanceHealthBaseline, []string, []string) (stacks.MaintenanceRollback, string, error)
	RollbackMaintenanceImagesAndData(context.Context, stacks.MaintenanceRollback, stacks.MaintenanceHealthReport, bool, []string, func(context.Context) error) (stacks.MaintenanceImageRecovery, error)
}

// ConfigureUpdateProtection connects the backup service at application startup.
func (s *Service) ConfigureUpdateProtection(backups preUpdateBackups) {
	s.backups = backups
}

// The stored workflow freezes the selected plan, sources, and image policy
// for this job. A subsequent policy edit applies to the next update.
func (s *Service) protectUpdateWorkflow(ctx context.Context, steps []store.JobWorkflowStep, reconciliations map[string]map[string]string) ([]store.JobWorkflowStep, error) {
	var policy UpdateProtectionPolicy
	var selection store.JobWorkflowStep
	var rollbackEnabled, backupEnabled bool
	protected := make([]store.JobWorkflowStep, 0, len(steps))
	for _, step := range steps {
		switch step.Action {
		case "verify_before":
			var err error
			policy, err = s.loadUpdateProtection(ctx, step.TargetStackID)
			if err != nil {
				return nil, err
			}
			// Only configuration drift may be deferred to the locked verify_before
			// step. Selection-specific constraints are still evaluated below.
			automatic := policy.reconciliation == ReconciliationAutomatic && policy.driftOnly && step.TargetServiceNames == nil && policy.AutoRollback
			if automatic {
				reconciliations[step.TargetStackID] = policy.reconciliationGuards(step.TargetStackID)
				policy.BlockedReasons = nil
			}
			selection, rollbackEnabled, backupEnabled = selectUpdateProtection(policy, step)
			if !automatic && policy.reconciliation != ReconciliationStrict && selection.ProtectionBlockedReason == "" {
				// Do not silently skip a selected image-only service with drift.
				for _, svc := range policy.EffectiveServices {
					if svc.configurationDrift && slices.Contains(selection.RollbackServiceNames, svc.Name) {
						selection.ProtectionBlockedReason = "Review the external deployment in Backups before updating " + svc.Name + "."
						break
					}
				}
			}
			step.ProtectionBlockedReason = selection.ProtectionBlockedReason
			protected = append(protected, step)
			if backupEnabled {
				capture := selection
				capture.Action = "backup_before"
				capture.BackupPlanID = policy.BackupPlanID
				capture.BackupPlanFingerprint = policy.BackupPlanFingerprint
				capture.BackupSourceIDs = policy.BackupSourceIDs
				protected = append(protected, capture)
			}
			if rollbackEnabled {
				prepare := selection
				prepare.Action = "prepare_rollback"
				protected = append(protected, prepare)
			}
		case "verify_after":
			protected = append(protected, step)
			if rollbackEnabled {
				rollback := selection
				rollback.Action = "rollback_images"
				if len(selection.RollbackDataServiceNames) > 0 {
					rollback.Action = "rollback_images_and_data"
				}
				protected = append(protected, rollback)
			}
		default:
			protected = append(protected, step)
		}
	}
	return protected, nil
}

func selectUpdateProtection(policy UpdateProtectionPolicy, step store.JobWorkflowStep) (store.JobWorkflowStep, bool, bool) {
	var reasons []string
	hasDataPolicy := policy.RecoveryGroup != nil
	for _, service := range policy.EffectiveServices {
		if step.TargetServiceNames != nil && !slices.Contains(step.TargetServiceNames, service.Name) {
			continue
		}
		switch service.Mode {
		case ProtectionOff:
		case ProtectionImage:
			step.RollbackServiceNames = append(step.RollbackServiceNames, service.Name)
		case ProtectionImageAndData:
			step.RollbackServiceNames = append(step.RollbackServiceNames, service.Name)
			step.RollbackDataServiceNames = append(step.RollbackDataServiceNames, service.Name)
		default:
			reasons = append(reasons, "Unsupported recovery mode for "+service.Name+".")
		}
	}
	selectedData := len(step.RollbackDataServiceNames) > 0
	if selectedData {
		reasons = append(reasons, policy.BlockedReasons...)
		for _, name := range policy.RecoveryGroup.Services {
			if !slices.Contains(step.RollbackDataServiceNames, name) {
				reasons = append(reasons, fmt.Sprintf("Update all services in the data recovery group together; %s is excluded.", name))
			}
		}
		step.RestoreSourceIDs = slices.Clone(policy.RestoreSourceIDs)
		step.DataLossConsent = policy.DataLossConsent
		step.RollbackRequireAll = true
	}
	if len(policy.EffectiveServices) == 0 && policy.EffectiveMode == ProtectionImageAndData {
		reasons = append(reasons, "Cannot establish services for automatic data recovery.")
	}
	step.ProtectionBlockedReason = strings.Join(reasons, " ")
	rollbackEnabled := len(step.RollbackServiceNames) > 0 || (len(policy.EffectiveServices) == 0 && policy.AutoRollback)
	// Legacy required backups remain independent. With service data policies,
	// updating only a stateless sibling does not capture another service's data.
	backupEnabled := policy.BackupPlanID != "" && (!hasDataPolicy || selectedData)
	return step, rollbackEnabled, backupEnabled
}

func isRollbackStep(action string) bool {
	return action == "rollback_images" || action == "rollback_images_and_data"
}

type stackUpdateState struct {
	health        stacks.MaintenanceHealthBaseline
	hasBaseline   bool
	after         stacks.MaintenanceHealthReport
	recovery      stacks.MaintenanceImageRecovery
	images        stacks.MaintenanceRollback
	prepared      bool
	deployBegan   bool
	pullPending   bool
	failedStep    string
	backup        backup.UpdateBackupResult
	localRecovery backup.UpdateRecovery
}

func (s *Service) releaseRollback(ctx context.Context, job store.Job, step *store.JobEventStep, state *stackUpdateState) {
	if state.localRecovery.ID != "" {
		if backups, ok := s.backups.(preUpdateRecovery); ok {
			if err := backups.ReleaseUpdateRecovery(ctx, job, state.localRecovery.ID); err != nil {
				_ = s.jobs.PublishEvent(ctx, job, "job_warning", "Local data recovery material was retained.", err.Error(), step)
			} else {
				state.localRecovery = backup.UpdateRecovery{}
			}
		}
	}
	if state.prepared {
		if err := s.stackReader.ReleaseMaintenanceRollback(ctx, state.images); err != nil {
			_ = s.jobs.PublishEvent(ctx, job, "job_warning", "Could not clean up saved rollback images.", err.Error(), step)
		} else {
			state.prepared = false
		}
	}
}

func (s *Service) updateDashboardImageWarnings(ctx context.Context, job store.Job, step store.JobWorkflowStep, state *stackUpdateState, stepErr error) error {
	if !state.hasBaseline || ctx.Err() != nil || errors.Is(stepErr, context.Canceled) {
		return nil
	}
	if isRollbackStep(step.Action) {
		return s.stackReader.RecordMaintenanceImageFailure(ctx, job, state.health, state.recovery, state.pullPending)
	}
	// When the workflow will attempt recovery, take a single observation
	// afterwards. Diagnostic I/O must not delay the actual rollback.
	if stepErr != nil && state.prepared && (step.Action == "up" || step.Action == "verify_after") {
		return nil
	}
	if stepErr != nil {
		return s.stackReader.RecordMaintenanceImageFailure(ctx, job, state.health, stacks.MaintenanceImageRecovery{}, state.pullPending)
	}
	if step.Action == "verify_after" {
		return s.stackReader.ClearMaintenanceImageWarnings(ctx, step.TargetStackID, state.after)
	}
	return nil
}
