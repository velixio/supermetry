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

  // Use a fixed key to check the clipboard contents over plain HTTP.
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

test('an owner can retrieve the current public ingest key after a reload', async ({ page, owner }) => {
  const response = await page.request.post('/api/private/sites', {
    headers: owner.apiHeaders,
    data: { name: 'Public key app', kind: 'app', timezone: 'UTC', retention_days: 30 },
  })
  expect(response.status(), await response.text()).toBe(201)
  const app = await response.json() as { slug: string }
  await owner.login(page, `/app/${owner.orgSlug}/${app.slug}/settings/app`)
  await page.getByRole('button', { name: 'Create key', exact: true }).click()
  const field = page.getByRole('dialog').locator('#app-ingest-key')
  await expect(field).toHaveValue(/^smk_[a-z2-7]{39}$/)
  const key = await field.inputValue()
  await page.reload()
  await expect(page.getByLabel('Ingest key', { exact: true })).toHaveValue(key)
  await expect(page.getByRole('button', { name: 'Copy key', exact: true })).toBeVisible()
  await page.goto(`/app/${owner.orgSlug}/${app.slug}/settings/installation`)
  await page.locator('summary').filter({ hasText: 'Legacy kits' }).click()
  await expect(page.getByLabel('Ingest key', { exact: true })).toHaveValue(key)
  await expect(page.getByLabel('TypeScript setup', { exact: true })).toContainText(key)
})

test('switching DSNs updates the OTLP key and SDK examples together', async ({ page, owner }) => {
  const response = await page.request.post('/api/private/sites', {
    headers: owner.apiHeaders,
    data: { name: 'Client environments', kind: 'app', timezone: 'UTC', retention_days: 30 },
  })
  expect(response.status(), await response.text()).toBe(201)
  const app = await response.json() as { slug: string }
  await owner.login(page, `/app/${owner.orgSlug}/${app.slug}/settings/installation`)
  await page.getByRole('button', { name: 'Create DSN', exact: true }).click()
  const otlp = page.getByLabel('OTLP key', { exact: true })
  await expect(otlp).toHaveValue(/^[a-f0-9]{32}$/)
  const original = await otlp.inputValue()
  await page.getByRole('button', { name: 'Create key', exact: true }).click()
  const ingest = page.getByLabel('Ingest key', { exact: true })
  await expect(ingest).toHaveValue(/^smk_[a-z2-7]{39}$/)
  await expect(page.getByRole('heading', { name: 'Keys and endpoints' })).toBeFocused()
  await ingest.focus()
  expect(await ingest.evaluate((node: HTMLTextAreaElement) => node.value.slice(node.selectionStart, node.selectionEnd))).toBe(await ingest.inputValue())
  await page.getByRole('button', { name: 'Create a DSN key' }).click()
  const dialog = page.getByRole('dialog')
  await dialog.getByLabel('Label (optional)', { exact: true }).fill('Staging')
  await dialog.getByRole('button', { name: 'Create key', exact: true }).click()
  await expect(dialog).toHaveCount(0)
  await expect(otlp).not.toHaveValue(original)
  await page.locator('summary').filter({ hasText: 'Add your SDK' }).click()
  const example = page.getByLabel('JavaScript (browser) setup', { exact: true })
  const staging = await otlp.inputValue()
  await expect(example).toContainText(staging)
  const check = page.locator('summary').filter({ hasText: 'Check it works' })
  const command = page.locator('details').filter({ has: check }).locator('pre')
  await expect(command).toHaveCount(0)
  await check.click()
  await expect(command).toContainText(`sentry_key=${staging}`)
  const firstCommand = await command.innerText()
  await check.click()
  await check.click()
  await expect(command).toHaveText(firstCommand)
  await page.getByRole('combobox', { name: 'DSN keys' }).selectOption(original)
  await expect(otlp).toHaveValue(original)
  await expect(example).toContainText(original)
  await expect(command).toContainText(`sentry_key=${original}`)
})
