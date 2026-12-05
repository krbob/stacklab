import { useEffect, useRef, useState } from 'react'
import { Link } from 'react-router-dom'
import { applyUpdateProtection, getBackups, previewUpdateProtection, type BackupPlan, type UpdateProtectionApplyResult, type UpdateProtectionMode, type UpdateProtectionPolicy, type UpdateProtectionPolicySummary, type UpdateProtectionPreview, type UpdateProtectionPreviewRequest } from '@/lib/backup-api'
import type { StackListItem } from '@/lib/api-types'
import { useApi } from '@/hooks/use-api'
import { BackupPanel, Field, buttonClass, inputClass, primaryClass } from './backup-primitives'
import { SourceLabel } from './source-label'
import { dataLossConsentLabel, effectiveMode, hasDataRecovery as policyHasDataRecovery, readinessLabel, recoveryModeLabels, selectedMode, writableProtection } from './update-protection-policy'

export function UpdateProtectionOverview({ stacks }: { stacks: StackListItem[] }) {
  const backups = useApi(signal => getBackups(signal), [])
  const [scope, setScope] = useState<'all' | 'selected'>('all')
  const [selected, setSelected] = useState<string[]>([])
  const [mode, setMode] = useState<UpdateProtectionMode>('image')
  const [consent, setConsent] = useState(false)
  const [current, setCurrent] = useState<UpdateProtectionPreview | null>(null)
  const [preview, setPreview] = useState<UpdateProtectionPreview | null>(null)
  const [result, setResult] = useState<UpdateProtectionApplyResult | null>(null)
  const [busy, setBusy] = useState<'load' | 'preview' | 'apply' | null>('load')
  const [error, setError] = useState('')
  const generation = useRef(0)
  useEffect(() => {
    const controller = new AbortController()
    previewUpdateProtection({ target: { mode: 'all' } }, controller.signal)
      .then(data => { if (!controller.signal.aborted) { setCurrent(data); setBusy(null) } })
      .catch(cause => { if (!controller.signal.aborted) { setError(cause instanceof Error ? cause.message : 'Could not load recovery settings.'); setBusy(null) } })
    return () => { controller.abort(); generation.current += 1 }
  }, [])
  const target: UpdateProtectionPreviewRequest['target'] = scope === 'all' ? { mode: 'all' } : { mode: 'selected', stack_ids: selected as [string, ...string[]] }
  const eligible = preview?.items.filter((item): item is typeof item & { policy: UpdateProtectionPolicy } =>
    !item.error && !!item.policy.revision && !!item.policy.defaults_revision) ?? []
  const hasDataRecovery = preview?.items.some(item => policyHasDataRecovery(item.policy)) ?? false
  function invalidate() { generation.current++; setPreview(null); setResult(null); setError(''); setConsent(false) }
  async function load(proposed: boolean, approved = consent) {
    backups.refetch()
    const request = ++generation.current
    setBusy(proposed ? 'preview' : 'load'); setError(''); setResult(null); setPreview(null)
    try {
      const data = await previewUpdateProtection(proposed ? { target, mode, ...(approved && { data_loss_consent: true }) } : { target: { mode: 'all' } })
      if (request !== generation.current) return
      if (proposed) setPreview(data); else setCurrent(data)
    } catch (cause) { if (request === generation.current) setError(cause instanceof Error ? cause.message : 'Could not review recovery settings.') }
    finally { if (request === generation.current) setBusy(null) }
  }
  async function apply() {
    if (!preview || !eligible.length || (hasDataRecovery && !consent)) return
    const items = eligible.map(item => ({ stack_id: item.stack_id,
      policy: writableProtection(item.policy) }))
    const [first, ...rest] = items
    if (!first) return
    const request = ++generation.current
    setBusy('apply'); setError('')
    try {
      const response = await applyUpdateProtection({ items: [first, ...rest] })
      if (request !== generation.current) return
      setResult(response); setPreview(null); setConsent(false)
      const updated = await previewUpdateProtection({ target: { mode: 'all' } })
      if (request === generation.current) setCurrent(updated)
    } catch (cause) { if (request === generation.current) setError(cause instanceof Error ? cause.message : 'Could not save recovery settings.') }
    finally { if (request === generation.current) setBusy(null) }
  }
  const shown = preview ?? current
  return <BackupPanel title="Update protection for all stacks" actions={<Link className={buttonClass} to="/settings/updates">Change the default</Link>}>
    <p className="mb-4 text-sm text-[var(--muted)]">Review recovery, backup requirements and observed health in one place. Saving settings does not start an update or restore data.</p>
    <fieldset disabled={busy !== null} className="space-y-4 text-sm text-[var(--text)]">
      <div className="grid gap-4 sm:grid-cols-2"><Field label="Stacks to change"><select className={inputClass} value={scope} onChange={event => { setScope(event.target.value as 'all' | 'selected'); invalidate() }}>
        <option value="all">All stacks ({stacks.length})</option><option value="selected">Selected stacks</option>
      </select></Field><Field label="Proposed recovery"><select className={inputClass} value={mode} onChange={event => { setMode(event.target.value as UpdateProtectionMode); invalidate() }}>
        {Object.entries(recoveryModeLabels).map(([value, label]) => <option key={value} value={value}>{label}</option>)}
      </select></Field></div>
      {scope === 'selected' && <div className="flex flex-wrap gap-x-5 gap-y-2">{stacks.map(stack => <label key={stack.id} className="flex items-center gap-2">
        <input type="checkbox" checked={selected.includes(stack.id)} onChange={event => { setSelected(ids => event.target.checked ? [...ids, stack.id] : ids.filter(id => id !== stack.id)); invalidate() }} />{stack.name}
      </label>)}</div>}
      <p className="text-xs text-[var(--muted)]">Bulk changes preserve each stack's service overrides, backup plan and selected data. Configure those separately on the stack's Backups page.</p>
      <div className="flex flex-wrap gap-2"><button className={primaryClass} disabled={!stacks.length || (scope === 'selected' && !selected.length)} onClick={() => { void load(true) }}>Preview changes</button>
        <button className={buttonClass} onClick={() => { invalidate(); void load(false) }}>Refresh current settings</button></div>
    </fieldset>
    {busy && <p role="status" className="mt-3 text-sm text-[var(--muted)]">{busy === 'apply' ? 'Saving reviewed settings…' : 'Loading recovery review…'}</p>}
    {error && <p role="alert" className="mt-3 text-sm text-[var(--danger)]">{error}</p>}
    {backups.error && <p className="mt-3 text-sm text-[var(--warning)]">Backup names and source details are unavailable. Refresh current settings to try again.</p>}
    {shown && <div className="mt-5 space-y-3"><h3 className="text-sm font-medium text-[var(--text)]">{preview ? 'Review proposed changes' : 'Current settings'}</h3><ProtectionReviewTable items={shown.items} plans={backups.error ? [] : backups.data?.plans ?? []} /></div>}
    {preview && <div className="mt-4 space-y-3 text-sm text-[var(--text)]">
      <p>{eligible.length} of {preview.items.length} stacks can be saved. Rows with an error are excluded. Prerequisite warnings remain visible until resolved.</p>
      {hasDataRecovery && <label className="flex items-start gap-2 rounded border border-[var(--warning)]/40 p-3"><input type="checkbox" disabled={busy !== null} checked={consent} onChange={event => { setConsent(event.target.checked); void load(true, event.target.checked) }} />{dataLossConsentLabel}</label>}
      <button className={primaryClass} disabled={busy !== null || !eligible.length || (hasDataRecovery && !consent)} onClick={() => { void apply() }}>Save reviewed settings ({eligible.length})</button>
    </div>}
    {result && <div className="mt-4 space-y-2 text-sm" role="status">{result.items.map(item => <p key={item.stack_id} className={item.status === 'applied' ? 'text-[var(--ok)]' : 'text-[var(--danger)]'}>
      {item.stack_id}: {item.status === 'applied' ? 'Saved' : item.status === 'conflict' ? 'Changed elsewhere — review again' : 'Not saved'}{item.error ? ` · ${item.error}` : ''}
    </p>)}</div>}
  </BackupPanel>
}

export function ProtectionReviewTable({ items, plans }: { items: UpdateProtectionPreview['items']; plans: BackupPlan[] }) {
  return <div className="overflow-x-auto"><table className="w-full text-left text-xs text-[var(--text)]">
    <thead className="text-[var(--muted)]"><tr>{['Stack', 'Recovery', 'Backup and selected data', 'Readiness and prerequisites'].map(label => <th key={label} scope="col" className="border-b border-[var(--panel-border)] p-2 align-top">{label}</th>)}</tr></thead>
    <tbody>{items.map(item => <tr key={item.stack_id} className="border-b border-[var(--panel-border)] align-top">
      <th scope="row" className="p-2 font-medium"><Link className="text-[var(--accent)] underline" to={`/stacks/${encodeURIComponent(item.stack_id)}/backups`}>{item.stack_id}</Link></th>
      <td className="min-w-40 space-y-1 p-2"><p>{item.policy.revision ? recoveryModeLabels[effectiveMode(item.policy)] : 'Settings unavailable'}</p>{item.policy.revision && <p className="text-[var(--muted)]">{selectedMode(item.policy) === 'inherit' ? 'Uses default' : 'Custom stack setting'}</p>}
        {item.policy.effective_services?.map(service => <p key={service.name}>{service.name}: {recoveryModeLabels[service.mode]}</p>)}</td>
      <td className="min-w-44 space-y-1 p-2"><BackupReviewDetails stackId={item.stack_id} policy={item.policy} plans={plans} />
        {!!item.policy.recovery_group?.services?.length && <p>Recover together: {item.policy.recovery_group.services.join(', ')}</p>}</td>
      <td className="min-w-52 space-y-1 p-2">
        {item.policy.effective_services?.map(service => <p key={service.name}>{service.name}: {readinessLabel(service.readiness)}</p>)}
        {Array.from(new Set([...(item.policy.blocked_reasons ?? []), ...item.warnings, ...item.policy.effective_services?.flatMap(service => service.blocked_reasons ?? []) ?? []])).map(reason => <p key={reason} className="text-[var(--warning)]">{reason}</p>)}
        {item.error && <p className="text-[var(--danger)]">Not saved: {item.error}</p>}
      </td>
    </tr>)}</tbody>
  </table></div>
}

function BackupReviewDetails({ stackId, policy, plans }: { stackId: string; policy: UpdateProtectionPolicySummary; plans: BackupPlan[] }) {
  const plan = plans.find(item => item.id === policy.backup_plan_id)
  const scopeMatches = !!plan && !!policy.backup_plan_fingerprint && plan.update_backup_fingerprint === policy.backup_plan_fingerprint
  return <>
    <p>{policy.backup_plan_id ? <>Required plan: <span title={policy.backup_plan_id}>{plan?.name ?? 'Plan unavailable'}</span></> : policy.revision ? 'No required backup' : '—'}</p>
    {!!policy.restore_source_ids?.length && <><p>Replace:</p><ul className="space-y-2">{policy.restore_source_ids.map(id => {
      const source = scopeMatches ? plan.sources.find(item => item.id === id && item.stack_id === stackId) : undefined
      return <li key={id} title={id}>{source ? <SourceLabel source={source} /> : <span className="text-[var(--warning)]">Source unavailable</span>}</li>
    })}</ul></>}
    {plan && !scopeMatches && <p className="text-[var(--warning)]">Plan scope changed since review. Review it on the stack's Backups page.</p>}
  </>
}
