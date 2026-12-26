import type { Page } from '@playwright/test'

import { expect, test } from './fixtures'

test('funnels and member settings render for the owner', async ({ page, owner }) => {
  const funnels = `/app/${owner.orgSlug}/${owner.siteSlug}/funnels`
  await owner.login(page, funnels)

  await expect(page.getByRole('heading', { name: 'Funnels', exact: true })).toBeVisible()
  await page.setViewportSize({ width: 1440, height: 1000 })
  await page.evaluate(() => window.scrollTo(0, 0))
  await page.screenshot({ path: 'e2e/screenshots/funnels.png', fullPage: true })

  await page.goto(`/app/${owner.orgSlug}/settings/members`)
  await expect(page.getByRole('heading', { name: 'Members' })).toBeVisible()
  await expect(page.getByRole('paragraph').filter({ hasText: owner.email })).toBeVisible()
  await page.evaluate(() => window.scrollTo(0, 0))
  await page.screenshot({ path: 'e2e/screenshots/settings-members.png', fullPage: true })
})

// Browsers offer no Clipboard API on plain http, except on localhost. The e2e server only listens on
// 127.0.0.1, so its pages are served to the browser under another host name.
const plainHTTP = 'http://supermetry-plain-http.test'

async function servePlainHTTP(page: Page, baseURL: string) {
  await page.route(`${plainHTTP}/**`, async (route) => {
    const request = route.request()
    const headers = await request.allHeaders()
    // A live stream never ends, so it cannot be passed on as one response.
    if (headers.accept?.includes('text/event-stream')) return route.abort()
    if (headers.origin) headers.origin = baseURL
    const response = await route.fetch({ url: request.url().replace(plainHTTP, baseURL), headers })
    await route.fulfill({ response })
  })
}

test('copy buttons in a menu and a dialog work over plain http', async ({ page, owner }, testInfo) => {
  await servePlainHTTP(page, String(testInfo.project.use.baseURL))
  await page.context().addCookies(owner.storageState.cookies.map(({ name, value }) => ({ name, value, url: plainHTTP })))
  const pad = await page.context().newPage()
  await pad.setContent('<textarea></textarea>')
  const pasted = async () => {
    const area = pad.locator('textarea')
    await pad.bringToFront()
    await area.fill('')
    await area.press('ControlOrMeta+v')
    const text = await area.inputValue()
    await page.bringToFront()
    return text
  }

  await page.goto(`${plainHTTP}/app/${owner.orgSlug}/sites`)
  await page.getByRole('button', { name: 'Actions for Site 1', exact: true }).click()
  expect(await page.evaluate(() => 'clipboard' in navigator)).toBe(false)
  await page.getByRole('menuitem', { name: 'Copy tracking snippet' }).click()
  await expect(page.getByRole('menu')).toHaveCount(0)
  expect(await pasted()).toContain(`/js/${owner.sitePublicID}.js`)

  // The key is shown once, so the request that creates it is the only one mocked.
  const response = await page.request.post('/api/private/sites', { headers: owner.apiHeaders, data: { name: 'Copy app', kind: 'app', timezone: 'UTC', retention_days: 30 } })
  expect(response.status(), await response.text()).toBe(201)
  const app = await response.json() as { slug: string }
  await page.route('**/api/private/sites/*/ingest-keys', (route) => route.request().method() === 'POST'
    ? route.fulfill({ status: 201, json: { key: 'smk_copy_test' } })
    : route.fallback())
  await page.goto(`${plainHTTP}/app/${owner.orgSlug}/${app.slug}/settings/app`)
  await page.getByRole('button', { name: 'Create key', exact: true }).click()
  const dialog = page.getByRole('dialog')
  const copySnippet = dialog.getByRole('button', { name: 'Copy snippet', exact: true })
  await copySnippet.click()
  expect(await pasted()).toBe(await dialog.locator('pre').first().textContent())
  await expect(copySnippet).toBeFocused()
  await dialog.getByRole('button', { name: 'Copy key', exact: true }).click()
  expect(await pasted()).toBe('smk_copy_test')
})
