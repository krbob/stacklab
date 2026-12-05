import type { NotificationPolicy } from '@/lib/api-types'

export const notificationInputClass = 'w-full rounded-md border border-[var(--panel-border)] bg-[rgba(255,255,255,0.03)] px-3 py-2 text-xs text-[var(--text)] outline-none focus:border-[rgba(245,165,36,0.35)]'
export const notificationButtonClass = 'rounded-md border border-[var(--panel-border)] px-3 py-1.5 text-xs text-[var(--muted)] hover:text-[var(--text)] disabled:opacity-40'
export const notificationCardClass = 'space-y-3 rounded-md border border-[var(--panel-border)] bg-[rgba(255,255,255,0.02)] p-4'

export function defaultNotificationPolicy(): NotificationPolicy {
  return {
    delivery_enabled: true, application_url: '', privacy: 'summary', minimum_severity: 'info',
    excluded_stack_ids: [], routes: [],
    quiet_hours: { enabled: false, timezone: 'UTC', start: '22:00', end: '07:00', allow_critical: true },
  }
}
