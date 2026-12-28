import { useState } from 'react'
import { Link } from 'react-router-dom'
import { acceptDeployment, reviewDeployment, type DeploymentReview } from '@/lib/backup-api'
import { buttonClass, primaryClass } from './backup-primitives'

const statusLabels = {
  unchanged: 'Unchanged',
  recreated: 'Replacement verified',
  digest: 'Pinned image verified',
  blocked: 'Blocked',
}

interface Props {
  stackId: string
  disabled: boolean
  onPending: (pending: boolean) => void
  onAccepted: () => void
}

export function DeploymentReviewPanel({ stackId, disabled, onPending, onAccepted }: Props) {
  const [review, setReview] = useState<DeploymentReview>()
  const [pending, setPending] = useState<'review' | 'accept'>()
  const [error, setError] = useState('')

  async function run(action: 'review' | 'accept') {
    if (pending || disabled) return
    const revision = review?.status === 'ready' ? review.revision : undefined
    if (action === 'accept' && !revision) return
    setPending(action)
    onPending(true)
    setError('')
    setReview(undefined)
    try {
      const result = action === 'accept' && revision
        ? await acceptDeployment(stackId, revision)
        : await reviewDeployment(stackId)
      setReview(result)
      if (result.status === 'accepted') onAccepted()
    } catch (cause) {
      setError(cause instanceof Error ? cause.message : 'Unable to verify the deployment. Review it again.')
    } finally {
      setPending(undefined)
      onPending(false)
    }
  }

  return <section aria-label="External deployment" className="space-y-3 rounded-md border border-[var(--panel-border)] p-3">
    <div className="flex flex-wrap items-center justify-between gap-3">
      <div className="min-w-0 flex-1 basis-52">
        <h3 className="font-medium">External deployment</h3>
        <p className="mt-1 text-xs text-[var(--muted)]">Compare running services with Compose and the last verified deployment.</p>
      </div>
      <button type="button" className={buttonClass} disabled={disabled || !!pending} onClick={() => void run('review')}>
        {pending === 'review' ? 'Checking services…' : 'Review deployment'}
      </button>
    </div>
    {disabled && <p className="text-xs text-[var(--muted)]">Save or discard pending protection changes before reviewing.</p>}
    {error && <p role="alert" className="text-[var(--danger)]">{error}</p>}
    {review && !disabled && <div className="space-y-3" aria-live="polite">
      {review.status === 'current' && <p role="status">The deployment already matches the saved configuration.</p>}
      {review.status === 'accepted' && <p role="status">Deployment accepted. No containers were restarted.</p>}
      {review.reason && <p className="text-[var(--warning)]">{review.reason}</p>}
      {review.services.length > 0 && <ul className="divide-y divide-[var(--panel-border)]">
        {review.services.map(service => <li key={service.name} className="space-y-1 py-2">
          <div className="flex flex-wrap justify-between gap-2">
            <code>{service.name}</code>
            <span className={service.status === 'blocked' ? 'text-[var(--warning)]' : 'text-[var(--muted)]'}>{statusLabels[service.status]}</span>
          </div>
          {service.reason && <p className="text-xs text-[var(--warning)]">{service.reason}</p>}
          {!!service.changed_fields?.length && <p className="text-xs">Changed Compose fields · {service.changed_fields.join(', ')}</p>}
          {!!service.environment_keys?.length && <p className="text-xs">Changed environment keys · {service.environment_keys.join(', ')}</p>}
          {service.digest && <p className="break-all font-mono text-xs">{service.digest}</p>}
        </li>)}
      </ul>}
      {review.status === 'ready' && review.revision && <>
        {review.manual_only && <p className="text-[var(--warning)]">This change needs manual approval. Review the image and configuration before accepting.</p>}
        {review.services.some(service => service.digest) && <p className="text-xs">The running image is pinned by digest. Future deployments use the Compose tag. Pull it first if your local tag still points to an older version.</p>}
        <p className="text-xs text-[var(--muted)]">Accept this deployment as the recovery baseline for the entire stack. This records the current files and container identities without pulling images or restarting services.</p>
        <button type="button" className={primaryClass} onClick={() => void run('accept')}>Accept current deployment</button>
      </>}
      {review.status === 'blocked' && <Link className="text-xs text-[var(--accent)] underline" to="/settings/updates">Review update settings</Link>}
    </div>}
    {pending === 'accept' && <p role="status">Rechecking the deployment…</p>}
  </section>
}
