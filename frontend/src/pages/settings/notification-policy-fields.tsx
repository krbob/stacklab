import type { NotificationCategory, NotificationChannelType, NotificationPolicy, NotificationSeverity } from '@/lib/api-types'

import { notificationCardClass, notificationInputClass } from './notification-shared'

const categories: { id: NotificationCategory; label: string }[] = [
  { id: 'jobs', label: 'Jobs' }, { id: 'updates', label: 'Updates' },
  { id: 'backups', label: 'Backups' }, { id: 'runtime', label: 'Runtime' },
  { id: 'host', label: 'Host' }, { id: 'monitoring', label: 'Monitoring' },
  { id: 'stacklab', label: 'Stacklab' }, { id: 'schedules', label: 'Schedules' },
]
const channels: { id: NotificationChannelType; label: string }[] = [
  { id: 'webhook', label: 'Webhook' }, { id: 'telegram', label: 'Telegram' },
  { id: 'ntfy', label: 'ntfy' }, { id: 'web_push', label: 'PWA' },
]
const severities: NotificationSeverity[] = ['info', 'warning', 'error', 'critical']

function localDateTime(value?: string) {
  if (!value) return ''
  const date = new Date(value)
  if (Number.isNaN(date.getTime())) return ''
  return new Date(date.getTime() - date.getTimezoneOffset() * 60000).toISOString().slice(0, 16)
}

export function NotificationPolicyFields({ policy, onChange }: { policy: NotificationPolicy; onChange: (value: NotificationPolicy) => void }) {
  const update = (patch: Partial<NotificationPolicy>) => onChange({ ...policy, ...patch })
  const customRouting = policy.routes.length > 0
  return (
    <details className={notificationCardClass}>
      <summary className="cursor-pointer text-sm font-medium text-[var(--text)]">Delivery rules and privacy</summary>
      <div className="space-y-4 pt-2">
        <label className="block text-xs text-[var(--muted)]">Stacklab address for notification links
          <input type="url" value={policy.application_url} onChange={(e) => update({ application_url: e.target.value })} placeholder="https://stacklab.example.lan" className={`mt-1 ${notificationInputClass}`} />
        </label>
        <p className="text-xs text-[var(--muted)]">Use the HTTPS address you open on your phone. A private address needs LAN or VPN access to view details.</p>
        <div className="grid gap-3 sm:grid-cols-2">
          <label className="block text-xs text-[var(--muted)]">Minimum severity
            <select value={policy.minimum_severity} onChange={(e) => update({ minimum_severity: e.target.value as NotificationSeverity })} className={`mt-1 ${notificationInputClass}`}>
              {severities.map((value) => <option key={value} value={value}>{value}</option>)}
            </select>
          </label>
          <label className="block text-xs text-[var(--muted)]">Lock-screen details
            <select value={policy.privacy} onChange={(e) => update({ privacy: e.target.value as NotificationPolicy['privacy'] })} className={`mt-1 ${notificationInputClass}`}>
              <option value="summary">Short problem summary</option><option value="minimal">Only “Stacklab needs attention”</option>
            </select>
          </label>
        </div>
        <label className="block text-xs text-[var(--muted)]">Excluded stack IDs, separated by commas
          <input value={policy.excluded_stack_ids.join(',')} onChange={(e) => update({ excluded_stack_ids: e.target.value.split(',') })} className={`mt-1 ${notificationInputClass}`} placeholder="sandbox, test-stack" />
        </label>
        <label className="block text-xs text-[var(--muted)]">Mute all deliveries until (your local time)
          <input type="datetime-local" value={localDateTime(policy.muted_until)} onChange={(e) => update({ muted_until: e.target.value ? new Date(e.target.value).toISOString() : undefined })} className={`mt-1 ${notificationInputClass}`} />
        </label>
        <label className="flex items-center gap-2 text-xs text-[var(--text)]">
          <input type="checkbox" checked={policy.quiet_hours.enabled} onChange={(e) => update({ quiet_hours: { ...policy.quiet_hours, enabled: e.target.checked } })} /> Quiet hours
        </label>
        {policy.quiet_hours.enabled && <div className="space-y-3">
          <div className="grid gap-3 sm:grid-cols-3">
            {(['start', 'end'] as const).map((field) => <label key={field} className="block text-xs text-[var(--muted)]">{field === 'start' ? 'Quiet hours start' : 'Quiet hours end'}
              <input type="time" value={policy.quiet_hours[field]} onChange={(e) => update({ quiet_hours: { ...policy.quiet_hours, [field]: e.target.value } })} className={`mt-1 ${notificationInputClass}`} />
            </label>)}
            <label className="block text-xs text-[var(--muted)]">Quiet hours timezone
              <input value={policy.quiet_hours.timezone} onChange={(e) => update({ quiet_hours: { ...policy.quiet_hours, timezone: e.target.value } })} placeholder="Europe/Warsaw" className={`mt-1 ${notificationInputClass}`} />
            </label>
          </div>
          <label className="flex items-center gap-2 text-xs text-[var(--text)]"><input type="checkbox" checked={policy.quiet_hours.allow_critical} onChange={(e) => update({ quiet_hours: { ...policy.quiet_hours, allow_critical: e.target.checked } })} /> Allow critical alerts during quiet hours</label>
          <p className="text-xs text-[var(--muted)]">This controls Stacklab delivery. Your phone’s Focus and notification settings still apply.</p>
        </div>}
        <label className="flex items-center gap-2 text-xs text-[var(--text)]"><input type="checkbox" checked={customRouting} onChange={(e) => update({ routes: e.target.checked ? categories.map(({ id }) => ({ category: id, channels: channels.map(({ id }) => id), minimum_severity: 'info', recovery: true })) : [] })} /> Choose channels by category</label>
        {!customRouting && <p className="text-xs text-[var(--muted)]">Selected events go to every enabled channel and enrolled PWA device.</p>}
        {customRouting && <div className="overflow-x-auto">
          <table className="w-full text-left text-xs text-[var(--text)]">
            <caption className="sr-only">Notification category routing; channels must also be enabled.</caption>
            <thead><tr><th scope="col" className="p-2">Category</th>{channels.map(({ id, label }) => <th key={id} scope="col" className="p-2">{label}</th>)}<th scope="col" className="p-2">Minimum</th><th scope="col" className="p-2">Recovery</th></tr></thead>
            <tbody>{categories.map(({ id, label }) => {
              const route = policy.routes.find((item) => item.category === id) ?? { category: id, channels: channels.map(({ id }) => id), minimum_severity: 'info' as const, recovery: true }
              const changeRoute = (patch: Partial<typeof route>) => update({ routes: [...policy.routes.filter((item) => item.category !== id), { ...route, ...patch }] })
              return <tr key={id} className="border-t border-[var(--panel-border)]"><th scope="row" className="p-2 font-normal">{label}</th>{channels.map((channel) => <td key={channel.id} className="p-2"><input type="checkbox" aria-label={`${label} via ${channel.label}`} checked={route.channels.includes(channel.id)} onChange={(e) => changeRoute({ channels: e.target.checked ? [...route.channels, channel.id] : route.channels.filter((item) => item !== channel.id) })} /></td>)}<td className="p-2"><select aria-label={`${label} minimum severity`} value={route.minimum_severity} onChange={(e) => changeRoute({ minimum_severity: e.target.value as NotificationSeverity })} className={notificationInputClass}>{severities.map((value) => <option key={value} value={value}>{value}</option>)}</select></td><td className="p-2"><input type="checkbox" aria-label={`${label} recovery`} checked={route.recovery} onChange={(e) => changeRoute({ recovery: e.target.checked })} /></td></tr>
            })}</tbody>
          </table>
          <p className="mt-2 text-xs text-[var(--muted)]">Event switches and global severity still apply. Empty category selections keep that category in history only.</p>
        </div>}
      </div>
    </details>
  )
}
