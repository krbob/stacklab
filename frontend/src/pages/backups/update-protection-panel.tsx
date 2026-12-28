import { useState } from 'react'
import { Link } from 'react-router-dom'
import { AsyncState } from '@/components/async-state'
import { ApiClientError } from '@/lib/api-client'
import { useApi } from '@/hooks/use-api'
import { getUpdateProtection, saveUpdateProtection, type BackupDestination, type BackupPlan, type UpdateProtectionMode, type UpdateProtectionPolicy } from '@/lib/backup-api'
import { BackupPanel, Field, inputClass, primaryClass } from './backup-primitives'
import { DeploymentReviewPanel } from './deployment-review-panel'
import { SourceLabel } from './source-label'
import { dataLossConsentLabel, readinessLabel, recoveryModeLabels, selectedMode } from './update-protection-policy'

interface PanelProps {
  stackId: string
  plans: BackupPlan[]
  destinations: BackupDestination[]
  refreshPlans: () => void
}

export function UpdateProtectionPanel(props: PanelProps) {
  const state = useApi(signal => getUpdateProtection(props.stackId, signal), [props.stackId])
  return <BackupPanel title="Maintenance update protection">
    <AsyncState loading={state.loading} error={state.error} hasData={!!state.data} isEmpty={false} emptyMessage=""
      loadingFallback={<p className="text-sm text-[var(--muted)]">Loading settings…</p>} loadingLabel="Loading update protection…" onRetry={state.refetch}>
      {state.data && <ProtectionForm key={`${props.stackId}:${state.data.revision}:${state.data.defaults_revision ?? ''}`} {...props} initial={state.data} reloadPolicy={state.refetch} />}
    </AsyncState>
  </BackupPanel>
}

function ProtectionForm({ stackId, plans, destinations, refreshPlans, initial, reloadPolicy }: PanelProps & { initial: UpdateProtectionPolicy; reloadPolicy: () => void }) {
  const [localSave, setSaved] = useState(initial)
  const saved = localSave.revision === initial.revision ? initial : localSave
  const [mode, setMode] = useState<UpdateProtectionMode>(selectedMode(initial))
  const [serviceModes, setServiceModes] = useState(initial.service_modes ?? {})
  const [planId, setPlanId] = useState(initial.backup_plan_id ?? '')
  const [restoreIds, setRestoreIds] = useState(initial.restore_source_ids ?? [])
  const initialPlanChanged = plans.some(plan => plan.id === initial.backup_plan_id && plan.update_backup_fingerprint !== initial.backup_plan_fingerprint)
  const [consent, setConsent] = useState(!!initial.data_loss_consent && !initialPlanChanged)
  const [consentFingerprint, setConsentFingerprint] = useState(initial.backup_plan_fingerprint ?? '')
  const [reviewPending, setReviewPending] = useState(false)
  const [pending, setPending] = useState(false)
  const [error, setError] = useState('')
  const [conflict, setConflict] = useState(false)
  const [success, setSuccess] = useState(false)
  const eligible = plans.filter(plan => plan.enabled && plan.update_backup_fingerprint && plan.sources.every(source => source.stack_id === stackId))
  const selected = eligible.find(plan => plan.id === planId)
  const changedPlan = !!selected && saved.backup_plan_id === planId && selected.update_backup_fingerprint !== saved.backup_plan_fingerprint
  const stackMode = mode === 'inherit' ? (saved.defaults_mode ?? saved.effective_mode ?? 'off') : mode
  const services = saved.effective_services ?? []
  const modeForService = (name: string) => {
    const override = serviceModes[name]
    return !override || override === 'inherit' ? stackMode : override
  }
  const dataServices = services.filter(service => modeForService(service.name) === 'image_and_data').map(service => service.name)
  const needsData = dataServices.length > 0 || (services.length === 0 && stackMode === 'image_and_data')
  const restorable = selected?.sources.filter(source => ['service_mount', 'managed_config'].includes(source.kind) && !source.excludes?.length) ?? []
  const selectedRestoreIds = restoreIds.filter(id => restorable.some(source => source.id === id))
  const consentApproved = consent && (!changedPlan || consentFingerprint === selected?.update_backup_fingerprint)
  const invalidData = needsData && (!selected || selected.consistency !== 'stop' || selectedRestoreIds.length === 0 || !consentApproved)
  const changed = mode !== selectedMode(saved) || JSON.stringify(serviceModes) !== JSON.stringify(saved.service_modes ?? {})
    || planId !== (saved.backup_plan_id ?? '') || changedPlan || JSON.stringify(restoreIds) !== JSON.stringify(saved.restore_source_ids ?? [])
    || consent !== !!saved.data_loss_consent
  function changeScope() { setConsent(false); setConsentFingerprint(''); setSuccess(false) }

  async function save() {
    if (!changed || pending || reviewPending || conflict || invalidData || (planId && !selected)) return
    setPending(true); setError(''); setSuccess(false)
    try {
      const policy = await saveUpdateProtection(stackId, {
        mode, service_modes: serviceModes, auto_rollback: mode !== 'off' && mode !== 'inherit', revision: saved.revision,
        ...(saved.defaults_revision && { defaults_revision: saved.defaults_revision }),
        data_loss_consent: consentApproved, restore_source_ids: selectedRestoreIds,
        ...(selected && { backup_plan_id: selected.id, backup_source_ids: selected.sources.map(source => source.id), backup_plan_fingerprint: selected.update_backup_fingerprint }),
      })
      setSaved(policy); setMode(selectedMode(policy)); setServiceModes(policy.service_modes ?? {})
      setPlanId(policy.backup_plan_id ?? ''); setRestoreIds(policy.restore_source_ids ?? []); setConsent(!!policy.data_loss_consent)
      setConsentFingerprint(policy.backup_plan_fingerprint ?? ''); setSuccess(true)
    } catch (cause) {
      setConflict(cause instanceof ApiClientError && cause.status === 409)
      setError(cause instanceof Error ? cause.message : 'Could not save update protection.')
      refreshPlans()
    } finally { setPending(false) }
  }

  return <form className="space-y-4 text-sm text-[var(--text)]" onSubmit={event => { event.preventDefault(); void save() }}>
    <DeploymentReviewPanel key={saved.revision} stackId={stackId} disabled={pending || changed || conflict}
      onPending={setReviewPending} onAccepted={() => { setSuccess(false); reloadPolicy() }} />
    <fieldset disabled={pending || reviewPending} className="space-y-4">
      <Field label="Recovery after a failed update" hint="Choose previous images alone or include the stored data you explicitly select below.">
        <select className={inputClass} value={mode} onChange={event => { setMode(event.target.value as UpdateProtectionMode); changeScope() }}>
          {Object.entries(recoveryModeLabels).map(([value, label]) => <option key={value} value={value}>{label}</option>)}
        </select>
      </Field>
      {mode === 'inherit' && <p className="text-xs text-[var(--muted)]">Current default: {recoveryModeLabels[stackMode]}. <Link className="text-[var(--accent)] underline" to="/settings/updates">Manage defaults</Link></p>}
      <p className="text-xs text-[var(--muted)]">Recovery requires a healthy version with a working readiness check before the update. A running container alone is not enough.</p>
      {!!services.length && <fieldset className="space-y-3 rounded border border-[var(--panel-border)] p-3">
        <legend className="px-1 font-medium">Service settings</legend>
        {services.map(service => <div key={service.name} className="grid items-start gap-2 sm:grid-cols-[minmax(0,1fr)_minmax(0,2fr)]">
          <div><p>{service.name}</p><p className={`text-xs ${service.readiness === 'unhealthy' ? 'text-[var(--danger)]' : 'text-[var(--muted)]'}`}>{readinessLabel(service.readiness)}</p></div>
          <div><select aria-label={`Recovery for ${service.name}`} className={inputClass} value={serviceModes[service.name] ?? 'inherit'}
            onChange={event => { setServiceModes(current => ({ ...current, [service.name]: event.target.value as UpdateProtectionMode })); changeScope() }}>
            <option value="inherit">Use stack setting</option>
            {Object.entries(recoveryModeLabels).filter(([value]) => value !== 'inherit').map(([value, label]) => <option key={value} value={value}>{label}</option>)}
          </select>{service.blocked_reasons?.map(reason => <p key={reason} className="mt-1 text-xs text-[var(--warning)]">{reason}</p>)}</div>
        </div>)}
      </fieldset>}
      <Field label="Required backup before deployment" hint="Choose an enabled plan dedicated to this stack. Deployment waits for a verified copy of every source in that plan.">
        <select className={inputClass} value={planId} onChange={event => { setPlanId(event.target.value); setRestoreIds([]); changeScope() }}>
          <option value="">No required backup</option>
          {planId && !selected && <option value={planId} disabled>Configured plan unavailable</option>}
          {eligible.map(plan => <option key={plan.id} value={plan.id}>{plan.name}</option>)}
        </select>
      </Field>
      {selected && <div className="space-y-2 rounded border border-[var(--panel-border)] p-3">
        <p>{selected.consistency === 'stop' ? 'Stop writers during capture' : 'Live file capture'}</p>
        <p className="text-xs text-[var(--muted)]">All listed sources are backed up. Only checked sources are automatically replaced during data recovery.</p>
        <ul className="space-y-3">{selected.sources.map(source => {
          const canRestore = restorable.some(item => item.id === source.id)
          return <li key={source.id}><SourceLabel source={source} />
            {!!source.excludes?.length && <p className="text-xs text-[var(--muted)]">Excluded paths: {source.excludes.join(', ')}</p>}
            {needsData && <label className="mt-1 flex items-start gap-2 text-xs">
              <input type="checkbox" aria-label={`Restore ${source.service ? `${source.service} ${source.mount ?? source.path ?? source.id}` : source.path ?? source.id}`}
                disabled={!canRestore || selected.consistency !== 'stop'} checked={canRestore && restoreIds.includes(source.id)}
                onChange={event => { setRestoreIds(current => event.target.checked ? [...current, source.id] : current.filter(id => id !== source.id)); changeScope() }} />
              {canRestore ? 'Replace this source after a failed update' : 'Backup only: automatic replacement is unavailable for definitions or sources with excluded paths.'}
            </label>}
          </li>
        })}</ul>
        <p>Backup destinations</p>
        <ul className="space-y-1 text-xs text-[var(--muted)]">{selected.destinations.filter(assignment => assignment.enabled).map(({ destination_id: id }) => {
          const destination = destinations.find(item => item.id === id)
          return <li key={id} className="break-all">{destination ? [destination.name, destination.repository, destination.region,
            destination.expected_filesystem && `Filesystem ${destination.expected_filesystem}`].filter(Boolean).join(' · ') : id}</li>
        })}</ul>
      </div>}
      {needsData && <div className="space-y-3 rounded border border-[var(--warning)]/40 p-3">
        <p className="font-medium">Recover selected services together</p>
        <p>Data recovery services: {dataServices.length ? dataServices.join(', ') : 'services using the stack setting'}. Services that write to the selected data recover together, including services set to restore images alone. Stacklab blocks recovery if a required writer is unprotected.</p>
        <p className="text-xs text-[var(--muted)]">Recovery stops the group, replaces the selected directories with the pre-update copy and starts the previous images. New files and writes in those directories are lost. Sources not selected for restoration remain untouched.</p>
        {(!selected || selected.consistency !== 'stop') && <p className="text-[var(--warning)]">Choose a plan that stops writers during capture.</p>}
        {selectedRestoreIds.length === 0 && <p className="text-[var(--warning)]">Select at least one source to restore.</p>}
        <label className="flex items-start gap-2"><input type="checkbox" checked={consentApproved} onChange={event => { setConsent(event.target.checked); setConsentFingerprint(selected?.update_backup_fingerprint ?? ''); setSuccess(false) }} />{dataLossConsentLabel}</label>
      </div>}
      {changedPlan && <p className="text-[var(--warning)]" role="status">The plan has changed. Review its sources and destinations before saving.</p>}
      {!!saved.blocked_reasons?.length && <div className="space-y-1 text-xs text-[var(--warning)]"><p>Current saved settings need attention:</p>{saved.blocked_reasons.map(reason => <p key={reason}>{reason}</p>)}</div>}
      <Link className="text-[var(--accent)] underline" to={`/backups?view=plans&stack=${encodeURIComponent(stackId)}`}>Configure backup sources and destinations</Link>
    </fieldset>
    {error && <p role="alert" className="text-[var(--danger)]">{error}</p>}
    {conflict && <button type="button" className="text-[var(--accent)] underline" onClick={reloadPolicy}>Reload current settings</button>}
    <div className="flex items-center gap-3">
      <button className={primaryClass} type="submit" disabled={!changed || pending || reviewPending || conflict || invalidData || (!!planId && !selected)}>{pending ? 'Saving…' : 'Save update protection'}</button>
      {success && !changed && <span role="status">Saved</span>}
    </div>
  </form>
}
