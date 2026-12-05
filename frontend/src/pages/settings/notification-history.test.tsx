import { act, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { MemoryRouter } from 'react-router-dom'
import { beforeEach, describe, expect, it, vi } from 'vitest'
import { getNotificationDeliveries } from '@/lib/api-client'
import type { NotificationDeliveriesResponse } from '@/lib/api-types'
import { NotificationHistory } from './notification-history'

vi.mock('@/lib/api-client', () => ({ getNotificationDeliveries: vi.fn(), retryNotificationDelivery: vi.fn() }))
function deferred<T>() {
  let resolve!: (value: T) => void
  const promise = new Promise<T>((done) => { resolve = done })
  return { promise, resolve }
}
function history(summary: string): NotificationDeliveriesResponse {
  return { items: [{ id: summary, event_id: 'event_1', event: 'job_failed', category: 'jobs', severity: 'error', summary, channel: 'ntfy', target_id: 'ntfy', state: 'failed', attempts: 1, created_at: '2026-12-05T10:00:00Z', occurred_at: '2026-12-05T10:00:00Z' }], stats: { pending: 0, accepted: 0, failed: 1 } }
}
beforeEach(() => { vi.resetAllMocks() })
describe('notification delivery history', () => {
  it('ignores a delayed response for an older filter and preserves the selected state', async () => {
    const oldRequest = deferred<NotificationDeliveriesResponse>()
    const newRequest = deferred<NotificationDeliveriesResponse>()
    vi.mocked(getNotificationDeliveries).mockImplementation((state) => state === 'failed' ? newRequest.promise : oldRequest.promise)
    render(<MemoryRouter><NotificationHistory /></MemoryRouter>)
    fireEvent.change(screen.getByLabelText('Delivery state'), { target: { value: 'failed' } })
    await act(async () => { newRequest.resolve(history('Current failed result')) })
    expect(await screen.findByText('Current failed result')).toBeInTheDocument()
    await act(async () => { oldRequest.resolve(history('Outdated all-states result')) })
    expect(screen.queryByText('Outdated all-states result')).not.toBeInTheDocument()
    expect(screen.getByLabelText('Delivery state')).toHaveValue('failed')
  })

  it('does not present a previous filter as the result of a failed new request', async () => {
    vi.mocked(getNotificationDeliveries).mockResolvedValueOnce(history('Previous view')).mockRejectedValueOnce(new Error('History unavailable'))
    render(<MemoryRouter><NotificationHistory /></MemoryRouter>)
    await screen.findByText('Previous view')
    fireEvent.change(screen.getByLabelText('Delivery state'), { target: { value: 'accepted' } })
    await waitFor(() => expect(screen.getByText('History unavailable')).toBeInTheDocument())
    expect(screen.queryByText('Previous view')).not.toBeInTheDocument()
  })
})
