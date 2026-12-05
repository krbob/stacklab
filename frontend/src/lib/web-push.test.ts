import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import { ApiClientError, registerNotificationPushDevice } from './api-client'
import { enrollPushDevice, forgetBrowserPushSubscription, pushSupportReason, readPushDevice, refreshExistingPushEnrollment } from './web-push'

vi.mock('./api-client', async (importOriginal) => ({
  ...await importOriginal<typeof import('./api-client')>(),
  registerNotificationPushDevice: vi.fn(),
}))

const registerDevice = vi.mocked(registerNotificationPushDevice)
const device = { id: 'device_phone', name: 'Phone', created_at: '2026-12-05T10:00:00Z', last_seen_at: '2026-12-05T10:00:00Z', revoked: false }
const permission = vi.fn()
const unsubscribe = vi.fn()
const getSubscription = vi.fn()
const subscribe = vi.fn()
const registerWorker = vi.fn()
const subscription = {
  endpoint: 'https://push.example/device',
  options: { applicationServerKey: new Uint8Array([1, 2, 3]).buffer },
  toJSON: () => ({ endpoint: 'https://push.example/device', expirationTime: null, keys: { p256dh: 'public-key', auth: 'auth-key' } }),
  unsubscribe,
}
const registration = { pushManager: { getSubscription, subscribe } }
const originalWorker = Object.getOwnPropertyDescriptor(navigator, 'serviceWorker')

beforeEach(() => {
  vi.clearAllMocks()
  localStorage.clear()
  vi.stubGlobal('isSecureContext', true)
  vi.stubGlobal('PushManager', class {})
  vi.stubGlobal('Notification', { permission: 'granted', requestPermission: permission })
  permission.mockResolvedValue('granted')
  unsubscribe.mockResolvedValue(true)
  getSubscription.mockResolvedValue(null)
  subscribe.mockResolvedValue(subscription)
  registerWorker.mockResolvedValue(registration)
  Object.defineProperty(navigator, 'serviceWorker', { configurable: true, value: { register: registerWorker, ready: Promise.resolve(registration), getRegistration: vi.fn().mockResolvedValue(registration) } })
  registerDevice.mockResolvedValue({ device })
})
afterEach(() => {
  vi.unstubAllGlobals()
  if (originalWorker) Object.defineProperty(navigator, 'serviceWorker', originalWorker)
  else Reflect.deleteProperty(navigator, 'serviceWorker')
})

describe('Web Push enrollment', () => {
  it('asks permission in the click turn and registers only the expected subscription fields', async () => {
    const pending = enrollPushDevice('Phone', 'AQID')
    expect(permission).toHaveBeenCalledTimes(1)
    expect(registerWorker).not.toHaveBeenCalled()
    await pending
    expect(subscribe).toHaveBeenCalledWith({ userVisibleOnly: true, applicationServerKey: new Uint8Array([1, 2, 3]) })
    expect(registerDevice).toHaveBeenCalledWith({ name: 'Phone', subscription: { endpoint: 'https://push.example/device', keys: { p256dh: 'public-key', auth: 'auth-key' } } })
    expect(readPushDevice()).toEqual({ id: device.id, name: device.name })
  })

  it('cleans up a new browser subscription when server enrollment fails', async () => {
    registerDevice.mockRejectedValue(new Error('Server unavailable'))
    await expect(enrollPushDevice('Phone', 'AQID')).rejects.toThrow('Server unavailable')
    expect(unsubscribe).toHaveBeenCalledTimes(1)
    expect(readPushDevice()).toBeNull()
  })

  it('does not enroll or touch service workers when permission is denied', async () => {
    permission.mockResolvedValue('denied')
    await expect(enrollPushDevice('Phone', 'AQID')).rejects.toThrow('not granted')
    expect(registerWorker).not.toHaveBeenCalled()
    expect(registerDevice).not.toHaveBeenCalled()
  })

  it('uses refresh-only reconciliation and removes a remotely revoked browser subscription', async () => {
    getSubscription.mockResolvedValue(subscription)
    localStorage.setItem('stacklab.notification-device', JSON.stringify({ id: device.id, name: 'Phone' }))
    registerDevice.mockRejectedValue(new ApiClientError(410, 'device_revoked', 'Device revoked'))
    await refreshExistingPushEnrollment()
    expect(registerDevice).toHaveBeenCalledWith(expect.objectContaining({ refresh_only: true, name: 'Phone' }))
    expect(permission).not.toHaveBeenCalled()
    expect(subscribe).not.toHaveBeenCalled()
    expect(unsubscribe).toHaveBeenCalledTimes(1)
    expect(readPushDevice()).toBeNull()
  })

  it.each([
    ['session expiry', new ApiClientError(401, 'unauthorized', 'Session expired')],
    ['disabled Web Push', new ApiClientError(409, 'push_disabled', 'Push configuration unavailable')],
    ['device limit', new ApiClientError(409, 'device_limit', 'Device limit reached')],
    ['unrelated gone response', new ApiClientError(410, 'unavailable', 'Resource unavailable')],
    ['network failure', new TypeError('Network unavailable')],
  ])('keeps enrollment on %s', async (_reason, error) => {
    getSubscription.mockResolvedValue(subscription)
    localStorage.setItem('stacklab.notification-device', JSON.stringify({ id: device.id, name: 'Phone' }))
    registerDevice.mockRejectedValue(error)
    await refreshExistingPushEnrollment()
    expect(unsubscribe).not.toHaveBeenCalled()
    expect(readPushDevice()).toEqual({ id: device.id, name: 'Phone' })
  })

  it('cleans up local subscription metadata even if browser unsubscribe fails', async () => {
    getSubscription.mockResolvedValue(subscription)
    localStorage.setItem('stacklab.notification-device', JSON.stringify({ id: device.id, name: 'Phone' }))
    unsubscribe.mockRejectedValue(new Error('Browser failure'))
    await forgetBrowserPushSubscription()
    expect(readPushDevice()).toBeNull()
  })

  it('requires HTTPS before offering device enrollment', () => {
    vi.stubGlobal('isSecureContext', false)
    expect(pushSupportReason()).toContain('trusted HTTPS')
  })
})
