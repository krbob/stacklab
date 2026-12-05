import { readFileSync } from 'node:fs'
import { runInNewContext } from 'node:vm'
import { describe, expect, it, vi } from 'vitest'

const source = readFileSync('public/sw.js', 'utf8')

function worker() {
  const handlers: Record<string, (event: unknown) => void> = {}
  const showNotification = vi.fn().mockResolvedValue(undefined)
  const fetch = vi.fn()
  const openWindow = vi.fn().mockResolvedValue(undefined)
  const matchAll = vi.fn().mockResolvedValue([])
  runInNewContext(source, {
    URL, Response, fetch, caches: {},
    self: { location: { origin: 'https://stacklab.test' }, addEventListener: (name: string, handler: (event: unknown) => void) => { handlers[name] = handler }, registration: { showNotification }, clients: { openWindow, matchAll } },
  })
  return { handlers, showNotification, fetch, openWindow, matchAll }
}

async function dispatch(handler: (event: unknown) => void, fields: Record<string, unknown>) {
  const pending: Promise<unknown>[] = []
  handler({ ...fields, waitUntil: (promise: Promise<unknown>) => pending.push(promise) })
  await Promise.all(pending)
}

describe('notification service worker', () => {
  it('displays the safe payload without fetching the private API', async () => {
    const w = worker()
    await dispatch(w.handlers.push, { data: { json: () => ({ title: 'Backup failed', body: 'Offsite copy needs attention', url: '/settings/notifications?job_id=job_1', tag: 'incident_1' }) } })
    expect(w.showNotification).toHaveBeenCalledWith('Backup failed', expect.objectContaining({ body: 'Offsite copy needs attention', tag: 'incident_1', data: { url: '/settings/notifications?job_id=job_1' } }))
    expect(w.fetch).not.toHaveBeenCalled()
  })

  it.each(['https://evil.test', '//evil.test', '/\\evil.test', '/api/jobs/job_1', '/downloads/private', '/settings/../api/secrets'])('rejects unsafe push click destination %s', async (url) => {
    const w = worker()
    await dispatch(w.handlers.push, { data: { json: () => ({ url }) } })
    expect(w.showNotification).toHaveBeenCalledWith('Stacklab', expect.objectContaining({ data: { url: '/settings/notifications' } }))
  })

  it('shows a visible fallback for malformed payloads', async () => {
    const w = worker()
    await dispatch(w.handlers.push, { data: { json: () => { throw new Error('Invalid JSON') } } })
    expect(w.showNotification).toHaveBeenCalledWith('Stacklab', expect.objectContaining({ body: 'Stacklab needs attention. Open the app for details.' }))
  })

  it('validates stored notification data again and opens only same-origin details', async () => {
    const w = worker()
    const close = vi.fn()
    await dispatch(w.handlers.notificationclick, { notification: { close, data: { url: 'https://evil.test' } } })
    expect(close).toHaveBeenCalled()
    expect(w.openWindow).toHaveBeenCalledWith('https://stacklab.test/settings/notifications')
  })

  it('focuses and navigates an existing same-origin window', async () => {
    const w = worker()
    const focus = vi.fn().mockResolvedValue(undefined)
    const navigate = vi.fn().mockResolvedValue({ focus })
    w.matchAll.mockResolvedValue([{ url: 'https://stacklab.test/stacks', navigate }])
    await dispatch(w.handlers.notificationclick, { notification: { close: vi.fn(), data: { url: '/settings/notifications?job_id=job_1' } } })
    expect(navigate).toHaveBeenCalledWith('https://stacklab.test/settings/notifications?job_id=job_1')
    expect(focus).toHaveBeenCalled()
    expect(w.openWindow).not.toHaveBeenCalled()
  })

  it.each(['/api/jobs', '/api', '/backups/download/snapshot', '/diagnostics.tar', '/private.txt'])('does not intercept or cache sensitive path %s', (path) => {
    const w = worker()
    const respondWith = vi.fn()
    w.handlers.fetch({ request: { method: 'GET', url: `https://stacklab.test${path}`, mode: 'navigate' }, respondWith })
    expect(respondWith).not.toHaveBeenCalled()
    expect(w.fetch).not.toHaveBeenCalled()
  })
})
