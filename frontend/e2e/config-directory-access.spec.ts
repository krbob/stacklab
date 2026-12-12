import { expect, test } from '@playwright/test'

for (const width of [1440, 390, 320]) {
  test(`wraps permission errors and repairs the config directory at ${width}px`, async ({ page }, testInfo) => {
    await page.setViewportSize({ width, height: 1000 })
    let repaired = false
    await page.route('**/api/**', async (route) => {
      const url = new URL(route.request().url())
      let json: unknown
      switch (url.pathname) {
        case '/api/session': json = { authenticated: true }; break
        case '/api/meta': json = { app: { version: 'test' }, docker: { engine_version: 'test', compose_version: 'test' } }; break
        case '/api/jobs/active': json = { items: [], summary: {} }; break
        case '/api/git/workspace/incoming': json = { available: true, branch: 'main', ahead_count: 0, behind_count: 0, checked_at: '2026-12-12T09:00:00Z' }; break
        case '/api/config/workspace/tree': {
          const path = url.searchParams.get('path') ?? ''
          if (path && !repaired) {
            await route.fulfill({
              status: 409,
              headers: { 'X-Request-ID': 'req_282d462e8dde41d6ea587916ad28eba0123456789' },
              json: { error: { code: 'permission_denied', message: 'Config workspace path is not readable by the Stacklab service.', details: { repair_capability: { supported: true, recursive: true } } } },
            })
            return
          }
          json = { workspace_root: '/srv/stacklab/config', current_path: path, parent_path: path ? '' : null, items: path ? [] : [{ name: 'ddclient', path: 'ddclient', type: 'directory' }] }
          break
        }
        case '/api/config/workspace/repair-permissions':
          expect(route.request().method()).toBe('POST')
          expect(route.request().postDataJSON()).toEqual({ path: 'ddclient', recursive: false })
          repaired = true
          json = { repaired: true, changed_items: 1 }
          break
        default:
          await route.fulfill({ status: 404, json: { error: { message: 'Not part of this fixture' } } })
          return
      }
      await route.fulfill({ json })
    })

    await page.goto('/config')
    if (width < 1024) await page.getByTestId('config-open-tree').click()
    await page.getByRole('button', { name: 'ddclient', exact: true }).click()
    const alert = page.getByRole('alert').filter({ hasText: 'Files unavailable' })
    await expect(alert).toContainText('req_282d462e8dde41d6ea587916ad28eba0123456789')
    await page.evaluate(() => document.fonts.ready)
    expect(await alert.evaluate((element) => element.scrollWidth <= element.clientWidth)).toBe(true)
    expect(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth)).toBe(true)
    await page.screenshot({ path: testInfo.outputPath('directory-access.png'), fullPage: true })
    expect(repaired).toBe(false)
    await alert.getByRole('button', { name: 'Repair access' }).click()
    await expect(alert).not.toBeVisible()
    await expect(page.getByText('Empty directory', { exact: true }).filter({ visible: true })).toBeVisible()
    expect(repaired).toBe(true)
  })
}
