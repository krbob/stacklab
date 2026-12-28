import { useState } from 'react'
import { Link } from 'react-router-dom'
import { useApi } from '@/hooks/use-api'
import { ApiClientError } from '@/lib/api-client'
import { getUpdateProtectionDefaults, saveUpdateProtectionDefaults, type UpdateProtectionDefaults } from '@/lib/backup-api'
import { AsyncState } from '@/components/async-state'
import { Field, inputClass, primaryClass } from '@/pages/backups/backup-primitives'
import { recoveryModeLabels } from '@/pages/backups/update-protection-policy'

export function UpdateProtectionDefaultsSection() {
  const state = useApi(signal => getUpdateProtectionDefaults(signal), [])
  return <section className="space-y-4" aria-label="Default stack recovery">
    <div><h2 className="text-base font-semibold text-[var(--text)]">Default stack recovery</h2>
      <p className="mt-2 text-sm text-[var(--muted)]">Applies to new stacks and stacks set to Use default. Existing custom stack and service settings stay in effect.</p></div>
    <AsyncState loading={state.loading} error={state.error} hasData={!!state.data} isEmpty={false} emptyMessage="" onRetry={state.refetch}
      loadingLabel="Loading recovery default…" loadingFallback={<p className="text-sm text-[var(--muted)]">Loading recovery default…</p>}>
      {state.data && <DefaultForm key={state.data.revision} initial={state.data} reload={state.refetch} />}
    </AsyncState>
    <Link className="text-sm text-[var(--accent)] underline" to="/maintenance?view=protection">Review recovery for all stacks</Link>
  </section>
}

function DefaultForm({ initial, reload }: { initial: UpdateProtectionDefaults; reload: () => void }) {
  const [saved, setSaved] = useState(initial)
  const [mode, setMode] = useState(initial.mode)
  const [reconciliation, setReconciliation] = useState(initial.reconciliation ?? 'review')
  const changed = mode !== saved.mode || reconciliation !== (saved.reconciliation ?? 'review')
  const [pending, setPending] = useState(false)
  const [error, setError] = useState('')
  const [conflict, setConflict] = useState(false)
  const [success, setSuccess] = useState(false)
  async function save() {
    if (!changed || pending || conflict) return
    setPending(true); setError(''); setSuccess(false)
    try { setSaved(await saveUpdateProtectionDefaults({ revision: saved.revision, mode, reconciliation })); setSuccess(true) }
    catch (cause) { setError(cause instanceof Error ? cause.message : 'Could not save recovery default.'); setConflict(cause instanceof ApiClientError && cause.status === 409) }
    finally { setPending(false) }
  }
  return <form className="space-y-3" onSubmit={event => { event.preventDefault(); void save() }}>
    <Field label="Recovery for stacks using the default">
      <select className={inputClass} disabled={pending} value={mode} onChange={event => { setMode(event.target.value as UpdateProtectionDefaults['mode']); setSuccess(false) }}>
        {Object.entries(recoveryModeLabels).filter(([value]) => value !== 'inherit').map(([value, label]) => <option key={value} value={value}>{label}</option>)}
      </select>
    </Field>
    {mode === 'image_and_data' && <p className="text-sm text-[var(--warning)]">Each stack still needs a reviewed backup plan, selected data and explicit permission to lose writes. Updates are blocked until those requirements are met. This default does not grant that permission.</p>}
    {mode === 'image' && <p className="text-xs text-[var(--muted)]">The previous image must be compatible with current data. Choose data recovery separately for applications that change their stored data during upgrades.</p>}
    <Field label="External deployment reconciliation" hint="Applies to all stacks. Reconciliation updates deployment records without pulling images or restarting containers.">
      <select className={inputClass} disabled={pending} value={reconciliation}
        onChange={event => { setReconciliation(event.target.value as typeof reconciliation); setSuccess(false) }}>
        <option value="strict">Strict</option>
        <option value="review">Review required</option>
        <option value="automatic">Automatic when verified</option>
      </select>
    </Field>
    <p className="text-sm text-[var(--muted)]">
      {reconciliation === 'strict' && 'Use Deploy in Stacklab to record changes made outside Stacklab.'}
      {reconciliation === 'review' && 'Review and accept verified changes from the Backups tab of each stack.'}
      {reconciliation === 'automatic' && 'During full updates, accept verified replacements and unchanged services together. Image digest overrides and other changes that need approval still require review.'}
    </p>
    {error && <p role="alert" className="text-sm text-[var(--danger)]">{error}</p>}
    {conflict && <button type="button" className="text-sm text-[var(--accent)] underline" onClick={reload}>Reload current default</button>}
    <div className="flex items-center gap-3"><button className={primaryClass} disabled={pending || conflict || !changed}>{pending ? 'Saving…' : 'Save recovery default'}</button>
      {success && !changed && <span role="status" className="text-sm text-[var(--text)]">Saved</span>}</div>
  </form>
}
