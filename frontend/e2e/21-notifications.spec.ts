import { createServer } from 'node:http'
import type { AddressInfo } from 'node:net'
import { test, expect } from '@playwright/test'
import { login } from './helpers'

test.describe('Notification settings', () => {
  test('tests a local ntfy draft, saves private channel settings, and reloads policy on desktop and mobile', async ({ page }) => {
    const received: { authorization: string; body: Record<string, unknown> }[] = []
    const receiver = createServer((request, response) => {
      let body = ''
      request.on('data', (chunk) => { body += chunk })
      request.on('end', () => {
        received.push({ authorization: request.headers.authorization ?? '', body: JSON.parse(body) })
        response.writeHead(200, { 'Content-Type': 'application/json' })
        response.end('{"id":"local-test"}')
      })
    })
    await new Promise<void>((resolve) => receiver.listen(0, '127.0.0.1', resolve))
    const serverURL = `http://127.0.0.1:${(receiver.address() as AddressInfo).port}`
    try {
      await login(page)
      await page.goto('/settings/notifications')
      await expect(page.getByRole('heading', { name: 'Notifications', exact: true })).toBeVisible()
      await expect(page.getByRole('region', { name: 'Delivery history' })).toBeVisible()
      await page.getByLabel('ntfy server URL').fill(serverURL)
      await page.getByLabel('ntfy topic', { exact: true }).fill('stacklab-test')
      await page.getByLabel(/ntfy access token/).fill('test-local-only')
      await page.getByRole('region', { name: 'ntfy channel' }).getByRole('button', { name: 'Send test' }).click()
      await expect(page.getByText('Test accepted by provider. Check your device.')).toBeVisible()
      expect(received).toHaveLength(1)
      expect(received[0]).toMatchObject({ authorization: 'Bearer test-local-only', body: { topic: 'stacklab-test' } })
      // A test does not silently enable outgoing traffic or save its credential.
      const beforeSave = await (await page.request.get('/api/settings/notifications')).json()
      expect(beforeSave.channels.ntfy.enabled).toBe(false)
      expect(beforeSave.channels.ntfy.access_token_configured).toBe(false)
      await page.getByLabel('Failed jobs', { exact: true }).uncheck()
      await page.getByLabel('Host reboot detected').check()
      await page.getByText('Delivery rules and privacy', { exact: true }).click()
      await page.getByLabel('Lock-screen details').selectOption('minimal')
      await page.getByLabel('Quiet hours', { exact: true }).check()
      await page.getByLabel('Quiet hours timezone').fill('Europe/Warsaw')
      await page.getByLabel('Choose channels by category').check()
      await page.getByLabel('Backups via Webhook').uncheck()
      const saveResponse = page.waitForResponse((response) => response.url().endsWith('/api/settings/notifications') && response.request().method() === 'PUT')
      await page.getByRole('button', { name: 'Save', exact: true }).click()
      const savedResponse = await saveResponse
      expect(savedResponse.ok()).toBeTruthy()
      const saved = await savedResponse.json()
      expect(saved.channels.ntfy).toMatchObject({ enabled: false, access_token_configured: true })
      expect(saved.channels.ntfy).not.toHaveProperty('access_token')
      expect(saved.events).toMatchObject({ job_failed: false, backup_protection: true, host_rebooted: true })
      await expect(page.getByText('Saved', { exact: true })).toBeVisible()
      await page.reload()
      await expect(page.getByLabel(/ntfy access token/)).toHaveValue('')
      await expect(page.getByLabel('Host reboot detected')).toBeChecked()
      await page.getByText('Delivery rules and privacy', { exact: true }).click()
      await expect(page.getByLabel('Lock-screen details')).toHaveValue('minimal')
      await expect(page.getByLabel('Quiet hours timezone')).toHaveValue('Europe/Warsaw')
      await expect(page.getByLabel('Backups via Webhook')).not.toBeChecked()
      for (const viewport of [{ width: 1440, height: 1000 }, { width: 390, height: 844 }]) {
        await page.setViewportSize(viewport)
        await expect(page.getByLabel('ntfy topic', { exact: true })).toBeVisible()
        const overflow = await page.evaluate(() => document.documentElement.scrollWidth > window.innerWidth)
        expect(overflow).toBe(false)
      }
      const deliveryFilter = page.getByLabel('Delivery state')
      await deliveryFilter.focus()
      await expect(deliveryFilter).toBeFocused()
      await deliveryFilter.selectOption('suppressed')
      await expect(deliveryFilter).toHaveValue('suppressed')
      await expect(page.getByText('No deliveries match this view.')).toBeVisible()
      await page.route('**/api/notifications/deliveries?*', (route) => route.fulfill({ status: 503, contentType: 'application/json', body: JSON.stringify({ error: { code: 'unavailable', message: 'History temporarily unavailable' } }) }))
      await page.getByRole('button', { name: 'Refresh history' }).focus()
      await page.getByRole('button', { name: 'Refresh history' }).press('Enter')
      await expect(page.getByText(/History temporarily unavailable/)).toBeVisible()
      await page.unroute('**/api/notifications/deliveries?*')
      await page.getByRole('button', { name: 'Refresh history' }).click()
      await expect(page.getByText(/History temporarily unavailable/)).toHaveCount(0)
      await expect(page.getByRole('button', { name: 'Enable on this device' })).toBeDisabled()
      await expect(page.getByText(/server needs a Web Push contact address/)).toBeVisible()
    } finally {
      // The dedicated harness has no real channel targets. Clear the local test
      // credential so later browser tests cannot target a stopped receiver.
      try {
        const settings = await (await page.request.get('/api/settings/notifications')).json()
        if (settings.events) await page.request.put('/api/settings/notifications', { data: { events: settings.events, channels: { ntfy: { enabled: false, server_url: '', topic: '', clear_access_token: true } } } })
      } finally {
        await new Promise<void>((resolve, reject) => receiver.close((error) => error ? reject(error) : resolve()))
      }
    }
  })
})
