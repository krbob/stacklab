import { ApiClientError, registerNotificationPushDevice } from './api-client'
import type { NotificationPushDevice } from './api-types'

const deviceStorageKey = 'stacklab.notification-device'

export function pushSupportReason(): string | null {
  if (!window.isSecureContext) return 'Open Stacklab through trusted HTTPS to enable notifications on this device.'
  const ios = /iPad|iPhone|iPod/.test(navigator.userAgent) || (navigator.platform === 'MacIntel' && navigator.maxTouchPoints > 1)
  const standalone = window.matchMedia?.('(display-mode: standalone)').matches || (navigator as Navigator & { standalone?: boolean }).standalone
  if (ios && !standalone) return 'On iPhone or iPad, add Stacklab to your Home Screen, open that app, then enable notifications here.'
  if (!('serviceWorker' in navigator) || !('PushManager' in window) || !('Notification' in window)) return 'This browser does not support Web Push. You can use the ntfy or Telegram channel instead.'
  if (Notification.permission === 'denied') return 'Notifications are blocked for this app. Allow them in your browser or phone notification settings, then return here.'
  return null
}

export function defaultDeviceName(): string {
  if (/iPhone/.test(navigator.userAgent)) return 'My iPhone'
  if (/iPad/.test(navigator.userAgent)) return 'My iPad'
  if (/Android/.test(navigator.userAgent)) return 'My Android device'
  return 'This browser'
}

export function readPushDevice(): { id: string; name: string } | null {
  try {
    const value: unknown = JSON.parse(localStorage.getItem(deviceStorageKey) ?? 'null')
    if (value && typeof value === 'object' && 'id' in value && typeof value.id === 'string' && 'name' in value && typeof value.name === 'string') return { id: value.id, name: value.name }
  } catch { /* Device metadata is optional; the server binding authorizes requests. */ }
  return null
}

function rememberDevice(device: NotificationPushDevice) {
  try { localStorage.setItem(deviceStorageKey, JSON.stringify({ id: device.id, name: device.name })) } catch { /* Private browsing may disable storage. */ }
}

function subscriptionBody(subscription: PushSubscription) {
  const json = subscription.toJSON()
  if (!json.endpoint || !json.keys?.p256dh || !json.keys.auth) throw new Error('The browser returned an incomplete push subscription.')
  return { endpoint: json.endpoint, keys: { p256dh: json.keys.p256dh, auth: json.keys.auth } }
}

function applicationServerKey(value: string): Uint8Array<ArrayBuffer> {
  const padded = value.replace(/-/g, '+').replace(/_/g, '/') + '='.repeat((4 - value.length % 4) % 4)
  return Uint8Array.from(atob(padded), (char) => char.charCodeAt(0))
}

async function readyRegistration() {
  await navigator.serviceWorker.register('/sw.js', { scope: '/' })
  let timer: ReturnType<typeof setTimeout> | undefined
  try {
    return await Promise.race([
      navigator.serviceWorker.ready,
      new Promise<never>((_, reject) => { timer = setTimeout(() => reject(new Error('The notification worker did not become ready. Reload the app and try again.')), 10000) }),
    ])
  } finally { if (timer !== undefined) clearTimeout(timer) }
}

export async function enrollPushDevice(name: string, publicKey: string): Promise<NotificationPushDevice> {
  const reason = pushSupportReason()
  if (reason) throw new Error(reason)
  // Ask immediately from the click handler, before network or service-worker awaits.
  const permission = await Notification.requestPermission()
  if (permission !== 'granted') throw new Error('Notification permission was not granted. No device was enrolled.')
  const registration = await readyRegistration()
  let subscription = await registration.pushManager.getSubscription()
  const key = applicationServerKey(publicKey)
  if (subscription?.options.applicationServerKey) {
    const previous = new Uint8Array(subscription.options.applicationServerKey)
    if (previous.length !== key.length || previous.some((value, index) => value !== key[index])) {
      await subscription.unsubscribe()
      subscription = null
    }
  }
  const created = !subscription
  subscription ??= await registration.pushManager.subscribe({ userVisibleOnly: true, applicationServerKey: key })
  try {
    const result = await registerNotificationPushDevice({ name: name.trim() || defaultDeviceName(), subscription: subscriptionBody(subscription) })
    rememberDevice(result.device)
    return result.device
  } catch (error) {
    if (created) await subscription.unsubscribe().catch(() => false)
    throw error
  }
}

export async function refreshExistingPushEnrollment(): Promise<void> {
  if (!('serviceWorker' in navigator) || !('Notification' in window) || Notification.permission !== 'granted') return
  const registration = await navigator.serviceWorker.getRegistration('/')
  const subscription = await registration?.pushManager.getSubscription()
  if (!subscription) return
  const stored = readPushDevice()
  try {
    const result = await registerNotificationPushDevice({ name: stored?.name ?? defaultDeviceName(), subscription: subscriptionBody(subscription), refresh_only: true })
    rememberDevice(result.device)
  } catch (error) {
    if (error instanceof ApiClientError && error.status === 410 && error.code === 'device_revoked') await forgetBrowserPushSubscription()
    // Session expiry, provider configuration and transient errors do not revoke enrollment.
  }
}

export async function forgetBrowserPushSubscription(): Promise<void> {
  try { localStorage.removeItem(deviceStorageKey) } catch { /* Optional metadata. */ }
  if (!('serviceWorker' in navigator)) return
  try {
    const registration = await navigator.serviceWorker.getRegistration('/')
    const subscription = await registration?.pushManager.getSubscription()
    await subscription?.unsubscribe()
  } catch { /* Server revocation remains authoritative when browser cleanup fails. */ }
}
