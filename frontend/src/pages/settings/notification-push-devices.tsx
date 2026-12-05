import { useCallback, useEffect, useRef, useState } from 'react'
import { StatusMessage } from '@/components/status-message'
import { getNotificationPushCapabilities, getNotificationPushDevices, revokeAllNotificationPushDevices, revokeNotificationPushDevice, testNotificationPushDevice } from '@/lib/api-client'
import type { NotificationPushCapabilities, NotificationPushDevice } from '@/lib/api-types'
import { defaultDeviceName, enrollPushDevice, forgetBrowserPushSubscription, pushSupportReason, readPushDevice } from '@/lib/web-push'
import { notificationButtonClass, notificationCardClass, notificationInputClass } from './notification-shared'

function capabilityReason(capabilities: NotificationPushCapabilities | null) {
  if (!capabilities) return null
  if (capabilities.reason === 'configure_web_push_subject') return 'The server needs a Web Push contact address. Set STACKLAB_WEB_PUSH_SUBJECT to a mailto: or HTTPS address, or configure STACKLAB_PUBLIC_URL, then restart Stacklab.'
  if (capabilities.reason === 'vapid_key_unavailable') return 'Web Push keys are unavailable. Ask the administrator to restore or repair the private Web Push key and restart Stacklab. If the keys are replaced, enroll your devices again.'
  if (capabilities.reason === 'push_unavailable') return 'Web Push is unavailable on this server. Check service health and refresh this section.'
  return capabilities.reason ? 'Web Push is not available with the current server configuration.' : null
}

export function NotificationPushDevices() {
  const requestID = useRef(0)
  const [capabilities, setCapabilities] = useState<NotificationPushCapabilities | null>(null)
  const [devices, setDevices] = useState<NotificationPushDevice[]>([])
  const [name, setName] = useState(() => readPushDevice()?.name ?? defaultDeviceName())
  const [currentID, setCurrentID] = useState(() => readPushDevice()?.id ?? '')
  const [loading, setLoading] = useState(true)
  const [busy, setBusy] = useState<string | null>(null)
  const [error, setError] = useState<string | null>(null)
  const [message, setMessage] = useState<string | null>(null)
  const [browserReason, setBrowserReason] = useState(() => pushSupportReason())
  const refresh = useCallback(async () => {
    const id = ++requestID.current
    setLoading(true); setError(null); setBrowserReason(pushSupportReason())
    try {
      const [capabilitiesResponse, devicesResponse] = await Promise.all([getNotificationPushCapabilities(), getNotificationPushDevices()])
      if (id !== requestID.current) return
      setCapabilities(capabilitiesResponse); setDevices(devicesResponse.items)
      setCurrentID(readPushDevice()?.id ?? '')
    } catch (cause) { if (id === requestID.current) setError(cause instanceof Error ? cause.message : 'Failed to load notification devices') }
    finally { if (id === requestID.current) setLoading(false) }
  }, [])
  const invalidateRequest = useCallback(() => { requestID.current++ }, [])
  useEffect(() => { void refresh(); return invalidateRequest }, [refresh, invalidateRequest])
  const enable = async () => {
    if (!capabilities?.public_key) return
    setBusy('enroll'); setMessage(null); setError(null)
    try {
      const device = await enrollPushDevice(name, capabilities.public_key)
      setCurrentID(device.id)
      setMessage('This device is enrolled. Send a test and confirm it appears on your phone.')
      await refresh()
    } catch (cause) { setError(cause instanceof Error ? cause.message : 'Device enrollment failed'); setBrowserReason(pushSupportReason()) }
    finally { setBusy(null) }
  }
  const revoke = async (device: NotificationPushDevice) => {
    setBusy(device.id); setMessage(null); setError(null)
    try {
      await revokeNotificationPushDevice(device.id)
      if (device.id === currentID) { await forgetBrowserPushSubscription(); setCurrentID('') }
      setMessage(`Notifications revoked for ${device.name}.`)
      await refresh()
    } catch (cause) { setError(cause instanceof Error ? cause.message : 'Device revocation failed') }
    finally { setBusy(null) }
  }
  const test = async (device: NotificationPushDevice) => {
    setBusy(device.id); setMessage(null); setError(null)
    try {
      const result = await testNotificationPushDevice(device.id)
      await refresh()
      if (result.status === 'accepted') setMessage('Test accepted by the push provider. Confirm visibility on the device.')
      else setError(`Test was not accepted (${result.status}${result.code ? `: ${result.code}` : ''}).`)
    } catch (cause) { setError(cause instanceof Error ? cause.message : 'Device test failed') }
    finally { setBusy(null) }
  }
  const revokeAll = async () => {
    setBusy('revoke-all'); setMessage(null); setError(null)
    try {
      await revokeAllNotificationPushDevices()
      await forgetBrowserPushSubscription()
      setCurrentID('')
      setMessage('All PWA notification devices revoked.')
      await refresh()
    } catch (cause) { setError(cause instanceof Error ? cause.message : 'Device revocation failed') }
    finally { setBusy(null) }
  }
  const enrolled = devices.some((device) => device.id === currentID && !device.revoked)
  const serverReason = capabilityReason(capabilities)
  return <section id="notification-devices" className={notificationCardClass} aria-label="PWA notification devices" aria-busy={loading}>
    <div className="flex flex-wrap justify-between gap-2"><h3 className="text-sm font-medium text-[var(--text)]">Notify this phone or browser</h3><button type="button" className={notificationButtonClass} disabled={loading || busy !== null} onClick={() => { void refresh() }}>Refresh devices</button></div>
    <p className="text-xs text-[var(--muted)]">On iPhone or iPad, install Stacklab on the Home Screen and open it there. Push can display while the app is closed; opening private details requires LAN or VPN access and login.</p>
    <p className="text-xs text-[var(--muted)]">Session expiry does not stop alerts. Signing out of this app revokes this device; changing the password revokes all devices.</p>
    {browserReason && <p className="text-xs text-[var(--muted)]">{browserReason}</p>}
    {serverReason && <p className="text-xs text-[var(--muted)]">{serverReason}</p>}
    <div className="flex flex-wrap items-end gap-3"><label className="block min-w-0 flex-1 text-xs text-[var(--muted)]">Device name<input value={name} onChange={(e) => setName(e.target.value)} maxLength={80} className={`mt-1 ${notificationInputClass}`} /></label><button type="button" className={notificationButtonClass} disabled={loading || busy !== null || Boolean(browserReason) || !capabilities?.supported || !capabilities.enabled || !capabilities.public_key || !name.trim()} onClick={() => { void enable() }}>{busy === 'enroll' ? 'Enabling…' : enrolled ? 'Update this device' : 'Enable on this device'}</button></div>
    {error && <StatusMessage className="text-xs text-[var(--danger)]">{error}</StatusMessage>}
    {message && <StatusMessage className="text-xs text-[var(--ok)]">{message}</StatusMessage>}
    {loading && !capabilities && <p role="status" className="text-xs text-[var(--muted)]">Loading devices…</p>}
    {!loading && devices.length === 0 && <p className="text-xs text-[var(--muted)]">No devices enrolled yet.</p>}
    {devices.some((device) => !device.revoked) && <button type="button" className={notificationButtonClass} disabled={loading || busy !== null} onClick={() => { void revokeAll() }}>Revoke all PWA devices</button>}
    {devices.length > 0 && <ul className="divide-y divide-[var(--panel-border)]">{devices.map((device) => <li key={device.id} className="flex flex-wrap items-center justify-between gap-3 py-3"><div className="min-w-0 text-xs"><p className="break-words font-medium text-[var(--text)]">{device.name}{device.id === currentID ? ' · This device' : ''}{device.revoked ? ' · Revoked' : ''}</p><p className="text-[var(--muted)]">Registered {new Date(device.created_at).toLocaleString()}{device.last_success_at ? ` · Last accepted ${new Date(device.last_success_at).toLocaleString()}` : ''}</p>{device.last_error && <p className="break-words text-[var(--danger)]">{device.last_error}</p>}</div>{!device.revoked && <div className="flex gap-2"><button type="button" className={notificationButtonClass} disabled={loading || busy !== null} onClick={() => { void test(device) }}>Test {device.name}</button><button type="button" className={notificationButtonClass} disabled={loading || busy !== null} onClick={() => { void revoke(device) }}>Revoke {device.name}</button></div>}</li>)}</ul>}
  </section>
}
