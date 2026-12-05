import { fireEvent, render, screen, waitFor } from '@testing-library/react'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { getNotificationPushCapabilities, getNotificationPushDevices, revokeNotificationPushDevice, testNotificationPushDevice } from '@/lib/api-client'
import { enrollPushDevice, forgetBrowserPushSubscription, pushSupportReason, readPushDevice } from '@/lib/web-push'
import { NotificationPushDevices } from './notification-push-devices'

vi.mock('@/lib/api-client', () => ({ getNotificationPushCapabilities: vi.fn(), getNotificationPushDevices: vi.fn(), revokeNotificationPushDevice: vi.fn(), revokeAllNotificationPushDevices: vi.fn(), testNotificationPushDevice: vi.fn() }))
vi.mock('@/lib/web-push', () => ({ defaultDeviceName: () => 'This browser', enrollPushDevice: vi.fn(), forgetBrowserPushSubscription: vi.fn(), pushSupportReason: vi.fn(), readPushDevice: vi.fn() }))
const device = { id: 'phone', name: 'My phone', revoked: false, created_at: '2026-12-05T10:00:00Z', last_seen_at: '2026-12-05T10:00:00Z' }

beforeEach(() => {
  vi.resetAllMocks()
  vi.mocked(getNotificationPushCapabilities).mockResolvedValue({ supported: true, enabled: true, public_key: 'public-key' })
  vi.mocked(getNotificationPushDevices).mockResolvedValue({ items: [] })
  vi.mocked(pushSupportReason).mockReturnValue(null)
  vi.mocked(readPushDevice).mockReturnValue(null)
})

describe('PWA notification devices', () => {
  it('explains unavailable VAPID keys and keeps enrollment disabled', async () => {
    vi.mocked(getNotificationPushCapabilities).mockResolvedValue({ supported: true, enabled: false, reason: 'vapid_key_unavailable' })
    render(<NotificationPushDevices />)
    expect(await screen.findByText('Web Push keys are unavailable. Ask the administrator to restore or repair the private Web Push key and restart Stacklab. If the keys are replaced, enroll your devices again.')).toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Enable on this device' })).toBeDisabled()
    expect(enrollPushDevice).not.toHaveBeenCalled()
  })

  it('explains a missing prerequisite and disables enrollment', async () => {
    vi.mocked(pushSupportReason).mockReturnValue('Install Stacklab on the Home Screen first.')
    render(<NotificationPushDevices />)
    expect(await screen.findByText('Install Stacklab on the Home Screen first.')).toBeInTheDocument()
    await waitFor(() => expect(screen.getByRole('button', { name: 'Enable on this device' })).toBeDisabled())
    expect(enrollPushDevice).not.toHaveBeenCalled()
  })

  it('enrolls from an explicit click with the device name and public key', async () => {
    vi.mocked(enrollPushDevice).mockResolvedValue(device)
    render(<NotificationPushDevices />)
    await waitFor(() => expect(screen.getByRole('button', { name: 'Enable on this device' })).toBeEnabled())
    fireEvent.change(screen.getByLabelText('Device name'), { target: { value: 'My phone' } })
    fireEvent.click(screen.getByRole('button', { name: 'Enable on this device' }))
    expect(await screen.findByText('This device is enrolled. Send a test and confirm it appears on your phone.')).toBeInTheDocument()
    expect(enrollPushDevice).toHaveBeenCalledWith('My phone', 'public-key')
  })

  it('reports a provider failure instead of claiming the device received a test', async () => {
    vi.mocked(getNotificationPushDevices).mockResolvedValue({ items: [device] })
    vi.mocked(testNotificationPushDevice).mockResolvedValue({ status: 'retry', code: 'provider_unavailable' })
    render(<NotificationPushDevices />)
    fireEvent.click(await screen.findByRole('button', { name: 'Test My phone' }))
    expect(await screen.findByText('Test was not accepted (retry: provider_unavailable).')).toBeInTheDocument()
    expect(screen.queryByText('Test accepted by the push provider. Confirm visibility on the device.')).not.toBeInTheDocument()
  })

  it('unsubscribes locally only after server revocation succeeds', async () => {
    vi.mocked(readPushDevice).mockReturnValue({ id: device.id, name: device.name })
    vi.mocked(getNotificationPushDevices).mockResolvedValue({ items: [device] })
    vi.mocked(revokeNotificationPushDevice).mockRejectedValueOnce(new Error('Server unavailable'))
    render(<NotificationPushDevices />)
    fireEvent.click(await screen.findByRole('button', { name: 'Revoke My phone' }))
    expect(await screen.findByText('Server unavailable')).toBeInTheDocument()
    expect(forgetBrowserPushSubscription).not.toHaveBeenCalled()
    vi.mocked(revokeNotificationPushDevice).mockResolvedValue(undefined)
    fireEvent.click(screen.getByRole('button', { name: 'Revoke My phone' }))
    await waitFor(() => expect(forgetBrowserPushSubscription).toHaveBeenCalledTimes(1))
  })
})
