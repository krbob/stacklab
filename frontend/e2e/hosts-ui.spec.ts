import { expect, test } from '@playwright/test'

for (const width of [1440, 390, 320]) {
  test(`review an existing host entry at ${width}px`, async ({ page }, testInfo) => {
    await page.setViewportSize({ width, height: 900 })
    const entry = '192.0.2.15 s3.example.org bucket.s3.example.org # OVH\n'
    const content = '10.0.0.5 nas.home nas # Storage\n'
    const local = '127.0.0.1 localhost\n::1 localhost ip6-loopback\n'
    const section = (body: string) => '# BEGIN STACKLAB\n' + body + '# END STACKLAB\n'
    let applied = false
    await page.route('**/api/**', async (route) => {
      const path = new URL(route.request().url()).pathname
      let json: unknown
      switch (path) {
        case '/api/session': json = { authenticated: true }; break
        case '/api/meta': json = { app: { version: 'test' }, docker: { engine_version: 'test', compose_version: 'test' } }; break
        case '/api/jobs/active': json = { items: [], summary: {} }; break
        case '/api/host/hosts': {
          const managed = applied ? content + entry : content
          json = { current: local + (applied ? '' : entry) + section(managed), content: managed, managed,
            writable: true, can_restore: applied, revision: 'start', exists: true, movable: applied ? [] : [3] }
          break
        }
        case '/api/host/hosts/preview':
        case '/api/host/hosts/apply':
          applied = path.endsWith('apply')
          expect(route.request().postDataJSON()).toEqual({ revision: 'start', content, move: [3], restore: false, ...(applied ? { target: 'reviewed' } : {}) })
          json = { current: local + section(content + entry), content: content + entry, target: 'reviewed' }
          break
        default: await route.fulfill({ status: 404, json: { error: { message: 'Outside test fixture' } } }); return
      }
      await route.fulfill({ json })
    })
    await page.goto('/host/hosts')
    const checkbox = page.getByRole('checkbox', { name: /s3.example.org/ })
    await checkbox.check()
    await page.evaluate(() => document.fonts.ready)
    expect(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth)).toBe(true)
    await page.screenshot({ path: testInfo.outputPath('editor.png'), fullPage: true })
    await page.getByRole('button', { name: /Preview changes/ }).click()
    await expect(page.getByText('Review changes')).toBeVisible()
    expect(applied).toBe(false)
    expect(await page.evaluate(() => document.documentElement.scrollWidth <= window.innerWidth)).toBe(true)
    await page.getByRole('button', { name: 'Save and apply' }).click()
    await expect(page.getByText('Hosts configuration applied.')).toBeVisible()
    await expect(page.getByRole('button', { name: 'Preview previous version' })).toBeVisible()
    await expect(checkbox).toHaveCount(0)
  })
}
