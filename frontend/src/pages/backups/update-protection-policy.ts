import type { UpdateProtectionMode, UpdateProtectionPolicy, UpdateProtectionPolicySummary } from '@/lib/backup-api'

export const recoveryModeLabels: Record<UpdateProtectionMode, string> = {
  inherit: 'Use default',
  off: 'No automatic recovery',
  image: 'Restore previous images',
  image_and_data: 'Restore previous images and selected data',
}

export const dataLossConsentLabel = 'I allow automatic replacement of the selected data after a failed update. Writes made since the backup will be lost.'

export function selectedMode(policy: UpdateProtectionPolicySummary): UpdateProtectionMode {
  return policy.mode ?? (policy.auto_rollback ? 'image' : 'off')
}

export function effectiveMode(policy: UpdateProtectionPolicySummary) {
  return policy.effective_mode ?? (selectedMode(policy) === 'inherit' ? 'off' : selectedMode(policy))
}

export function hasDataRecovery(policy: UpdateProtectionPolicySummary) {
  return policy.effective_services?.length
    ? policy.effective_services.some(service => service.mode === 'image_and_data')
    : effectiveMode(policy) === 'image_and_data'
}

// Never echo observed health, computed groups or prerequisite messages as edits.
export function writableProtection(policy: UpdateProtectionPolicy): UpdateProtectionPolicy {
  return {
    revision: policy.revision,
    auto_rollback: policy.auto_rollback,
    ...(policy.defaults_revision && { defaults_revision: policy.defaults_revision }),
    ...(policy.mode && { mode: policy.mode }),
    ...(policy.service_modes && { service_modes: policy.service_modes }),
    ...(policy.data_loss_consent !== undefined && { data_loss_consent: policy.data_loss_consent }),
    ...(policy.restore_source_ids && { restore_source_ids: policy.restore_source_ids }),
    ...(policy.backup_plan_id && {
      backup_plan_id: policy.backup_plan_id,
      backup_plan_fingerprint: policy.backup_plan_fingerprint,
      backup_source_ids: policy.backup_source_ids,
    }),
  }
}

export function readinessLabel(readiness: string) {
  if (readiness === 'healthy') return 'Healthy'
  if (readiness === 'unhealthy') return 'Unhealthy'
  if (readiness === 'inactive') return 'Inactive'
  return 'Readiness not confirmed'
}
