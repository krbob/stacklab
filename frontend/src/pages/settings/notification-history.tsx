import { useCallback, useEffect, useRef, useState } from 'react'
import { useSearchParams } from 'react-router-dom'
import { useJobDrawer } from '@/hooks/use-job-drawer'
import { StatusMessage } from '@/components/status-message'
import { getNotificationDeliveries, retryNotificationDelivery } from '@/lib/api-client'
import type { NotificationDeliveriesResponse } from '@/lib/api-types'
import { notificationButtonClass, notificationCardClass, notificationInputClass } from './notification-shared'

function dateLabel(value?: string) {
  if (!value) return '—'
  const date = new Date(value)
  return Number.isNaN(date.getTime()) ? '—' : date.toLocaleString()
}

export function NotificationHistory() {
  const { openJob } = useJobDrawer()
  const [searchParams] = useSearchParams()
  const linkedJob = searchParams.get('job_id')
  useEffect(() => { if (linkedJob && /^[a-zA-Z0-9_-]{1,128}$/.test(linkedJob)) openJob(linkedJob) }, [linkedJob, openJob])
  const [data, setData] = useState<NotificationDeliveriesResponse | null>(null)
  const [error, setError] = useState<string | null>(null)
  const [loading, setLoading] = useState(true)
  const [state, setState] = useState('')
  const [retrying, setRetrying] = useState<string | null>(null)
  const [message, setMessage] = useState<string | null>(null)
  const requestID = useRef(0)
  const refresh = useCallback(async () => {
    const id = ++requestID.current
    setLoading(true)
    setError(null)
    try {
      const response = await getNotificationDeliveries(state)
      if (id === requestID.current) setData(response)
    } catch (cause) {
      if (id === requestID.current) setError(cause instanceof Error ? cause.message : 'Failed to load delivery history')
    } finally { if (id === requestID.current) setLoading(false) }
  }, [state])
  const invalidateRequest = useCallback(() => { requestID.current++ }, [])
  useEffect(() => { setData(null); void refresh(); return invalidateRequest }, [refresh, invalidateRequest])
  const retry = async (id: string) => {
    setRetrying(id)
    setMessage(null)
    try {
      await retryNotificationDelivery(id)
      setMessage('Delivery queued under the current notification rules.')
      await refresh()
    } catch (cause) { setMessage(cause instanceof Error ? cause.message : 'Retry failed') }
    finally { setRetrying(null) }
  }
  return <section className={notificationCardClass} aria-label="Delivery history" aria-busy={loading}>
    <div className="flex flex-wrap items-center justify-between gap-2"><h3 className="text-sm font-medium text-[var(--text)]">Delivery history</h3><button type="button" className={notificationButtonClass} disabled={loading} onClick={() => { void refresh() }}>Refresh history</button></div>
    <p className="text-xs text-[var(--muted)]">Provider acceptance means the provider accepted the message. It does not confirm that your phone displayed it.</p>
    <label className="block max-w-xs text-xs text-[var(--muted)]">Delivery state<select value={state} onChange={(e) => setState(e.target.value)} className={`mt-1 ${notificationInputClass}`}><option value="">All states</option>{['pending', 'sending', 'retry', 'accepted', 'failed', 'expired', 'suppressed'].map((value) => <option key={value} value={value}>{value}</option>)}</select></label>
    {error && <StatusMessage className="text-xs text-[var(--danger)]">{error}{data ? ' Showing the last successful result.' : ''}</StatusMessage>}
    {message && <StatusMessage className="text-xs text-[var(--text)]">{message}</StatusMessage>}
    {data && <>
      <p className="text-xs text-[var(--muted)]">{data.stats.pending} pending · {data.stats.failed} failed · {data.stats.accepted} accepted{data.stats.oldest_pending_at ? ` · Oldest pending: ${dateLabel(data.stats.oldest_pending_at)}` : ''}</p>
      {data.items.length === 0 ? <p className="text-xs text-[var(--muted)]">No deliveries match this view.</p> : <ul className="divide-y divide-[var(--panel-border)]">{data.items.map((item) => <li key={item.id} className="space-y-1 py-3 text-xs">
        <div className="flex flex-wrap justify-between gap-2"><span className="font-medium text-[var(--text)]">{item.summary || item.event}</span><span className="text-[var(--muted)]">{item.severity} · {item.channel} · {item.state}</span></div>
        <p className="text-[var(--muted)]">{dateLabel(item.occurred_at)} · {item.attempts} attempt{item.attempts === 1 ? '' : 's'}{item.next_attempt_at && ['pending', 'retry'].includes(item.state) ? ` · Next attempt: ${dateLabel(item.next_attempt_at)}` : ''}</p>
        {item.last_error && <p className="break-words text-[var(--danger)]">{item.last_error}</p>}
        <div className="flex flex-wrap items-center gap-3">{item.job_id && <button type="button" className={notificationButtonClass} onClick={() => openJob(item.job_id!)}>Open job</button>}{['failed', 'retry', 'permanent'].includes(item.state) && <button type="button" className={notificationButtonClass} disabled={retrying !== null} onClick={() => { void retry(item.id) }}>{retrying === item.id ? 'Queuing…' : 'Retry delivery'}</button>}</div>
      </li>)}</ul>}
    </>}
    {loading && !data && <p role="status" className="text-xs text-[var(--muted)]">Loading delivery history…</p>}
  </section>
}
