import { execFileSync } from 'node:child_process'

import type { Page } from '@playwright/test'

import { expect, test } from './fixtures'

// The keyboard focus after an action that really removes a row or leads to another page. The server answers late, so the
// dialog has already closed when its button goes.

const DELAY = 700
const name = (label: string | RegExp) => ({ name: label, exact: typeof label === 'string' })
const press = (page: Page, label: string | RegExp) => page.getByRole('button', name(label)).first().press('Enter')
const confirm = (page: Page, label: string | RegExp) => page.locator('[role=alertdialog],[role=dialog]').last().getByRole('button', name(label)).press('Enter')

/** The title has the focus, and a person can see that: on the page itself or in the label below the header. */
async function titleShows(page: Page) {
  await expect(page.locator('main h1').first()).toBeFocused()
  await expect.poll(() => page.evaluate(() => {
    const element = document.querySelector('[data-slot=focused-title] > span') ?? document.activeElement!
    const box = element.getBoundingClientRect()
    return box.width > 5 && box.height > 5 && box.top >= 0 && box.left >= 0 && box.right <= innerWidth && box.bottom <= innerHeight && getComputedStyle(element).outlineStyle
  })).toBe('solid')
}

for (const width of [320, 1280]) test(`the focus stays on the page when a row or the page goes late, ${width} px`, async ({ page, owner, browserName }) => {
  test.setTimeout(120_000)
  page.setDefaultTimeout(10_000)
  await page.setViewportSize({ width, height: width === 320 ? 568 : 800 })
  await page.context().addCookies(owner.storageState.cookies)
  await page.route('**/api/private/**', async (route) => {
    if (['DELETE', 'POST'].includes(route.request().method())) await new Promise((resolve) => setTimeout(resolve, DELAY))
    await route.fallback().catch(() => undefined)
  })
  const run = `${browserName}-${width}-${Date.now().toString(36)}`
  const org = `/app/${owner.orgSlug}`
  const site = `${org}/${owner.siteSlug}`
  const post = async (url: string, data: unknown) => {
    const response = await page.request.post(url, { headers: owner.apiHeaders, data })
    expect(response.ok(), `${url}: ${await response.text()}`).toBe(true)
    return await response.json()
  }
  const siteApi = `/api/private/sites/${owner.siteId}`
  await post(`${siteApi}/links`, { slug: `focus-${run}`, name: `Focus ${run}`, destination: 'https://supermetry.com/' })
  const app = await post('/api/private/sites', { name: `Focus app ${run}`, kind: 'app', timezone: 'UTC', retention_days: 365 })
  const pixels = await post('/api/private/sites', { name: `Focus pixels ${run}`, kind: 'pixel', timezone: 'UTC', retention_days: 365 })
  await post(`/api/private/sites/${pixels.id}/pixels`, { name: `Focus pixel ${run}` })
  const dashboard = await post(`${siteApi}/dashboards`, {
    name: `Focus dashboard ${run}`,
    layout: { schema_version: 1, period: '30d', widgets: [{ id: 'kpis', kind: 'kpi_strip', title: 'Headline numbers', x: 0, y: 0, w: 12, h: 2, config: { metrics: ['visitors'] } }] },
  })

  await test.step('a short link', async () => {
    await page.goto(`${site}/links`)
    await press(page, `Delete Focus ${run}`)
    await confirm(page, /delete/i)
    await expect(page.getByRole('button', name(`Delete Focus ${run}`))).toHaveCount(0)
    await titleShows(page)
  })
  await test.step('a pixel', async () => {
    await page.goto(`${org}/${pixels.slug}`)
    await press(page, `Delete Focus pixel ${run}`)
    await confirm(page, /delete/i)
    await expect(page.getByRole('button', name(`Delete Focus pixel ${run}`))).toHaveCount(0)
    await titleShows(page)
  })
  await test.step('a dashboard', async () => {
    await page.goto(`${site}?dash=${dashboard.id}`)
    await press(page, 'Edit dashboard')
    await press(page, 'Delete')
    await confirm(page, /delete/i)
    await expect(page).not.toHaveURL(new RegExp(`dash=${dashboard.id}`))
    await titleShows(page)
  })

  await test.step('a DSN key', async () => {
    const { prefix } = await post(`/api/private/sites/${app.id}/app/dsn-keys`, { label: 'focus', allowed_origins: [] })
    await page.goto(`${org}/${app.slug}/settings/installation`)
    await expect(page.locator('main h1')).toHaveCount(1)
    await press(page, 'Manage DSNs')
    const revoke = page.getByRole('button', { name: new RegExp(`${prefix}`) }).filter({ hasText: 'Revoke' })
    await revoke.press('Enter')
    await confirm(page, /revoke/i)
    await expect(revoke).toHaveCount(0)
    await expect(page.locator('#app-dsn-title')).toBeFocused()
    await expect(page.locator('#app-dsn-title')).toBeInViewport()
  })

  await test.step('app settings: a refused and a new key, then erased data', async () => {
    expect((await page.request.post(`/api/private/sites/${app.id}/ingest-keys`, { headers: owner.apiHeaders })).status()).toBe(201)
    await page.goto(`${org}/${app.slug}/settings/app`)
    await page.route('**/ingest-keys', async (route) => {
      if (route.request().method() !== 'POST') return route.fallback()
      await new Promise((resolve) => setTimeout(resolve, DELAY))
      return route.fulfill({ status: 500, contentType: 'application/problem+json', json: { title: 'No', status: 500 } })
    })
    await press(page, 'Rotate key')
    const note = page.locator('main p:focus')
    await expect(note).toHaveText(/keeps working/)
    await press(page, 'Rotate')
    await expect(page.locator('main section').getByRole('alert')).toBeVisible()
    await expect(note).toHaveText(/keeps working/)
    await page.unroute('**/ingest-keys')
    await press(page, 'Cancel')
    await press(page, 'Rotate key')
    await press(page, 'Rotate')
    const dialog = page.getByRole('dialog')
    await dialog.getByRole('button', { name: 'Close' }).last().press('Enter')
    await expect(dialog).toHaveCount(0)
    await expect(page.getByRole('button', name('Rotate key'))).toBeFocused()
    await expect(page.getByRole('button', name('Rotate key'))).toBeInViewport()
    await page.locator('#erase-user-id').fill('someone')
    await press(page, 'Erase data')
    await confirm(page, 'Erase')
    const title = page.getByRole('heading', { level: 2, name: /erase/i })
    await expect(title).toBeFocused()
    await expect(title).toBeInViewport()
  })

  await test.step('a repository: a refused and a new secret, then all its data', async () => {
    const repo = {
      id: 1, repo: 'acme/focus', enabled: true, time_zone: 'UTC', has_token: true, public_counter: false, public_count_url: '', webhook_url: 'https://supermetry.test/hook',
      last_webhook_at: null, last_reconcile_at: '2026-10-01T03:00:00Z', last_error: '',
    }
    let refuse = true
    await page.route('**/github-stars/repos**', async (route) => {
      if (route.request().method() === 'GET') return /\/repos$/.test(new URL(route.request().url()).pathname) ? route.fulfill({ json: { data: [repo] } }) : route.fallback()
      await new Promise((resolve) => setTimeout(resolve, DELAY))
      if (route.request().method() === 'DELETE') return route.fulfill({ status: 204 })
      if (refuse) return route.fulfill({ status: 500, contentType: 'application/problem+json', json: { title: 'No', status: 500 } })
      return route.fulfill({ json: { repo, webhook_secret: 'secret', webhook_url: repo.webhook_url } })
    })
    await page.goto(`${org}/github-stars/acme/focus`)
    await press(page, 'Rotate secret')
    await confirm(page, 'Rotate secret')
    await expect(page.getByRole('alertdialog').getByRole('alert')).toBeVisible()
    await expect(page.getByRole('alertdialog').getByRole('button', name('Rotate secret'))).toBeFocused()
    refuse = false
    await page.keyboard.press('Enter')
    await expect(page.locator('#stars-reveal')).toBeFocused()
    await expect(page.locator('#stars-reveal')).toBeInViewport()
    await press(page, 'Remove')
    await confirm(page, 'Remove repository and all its data')
    await confirm(page, /remove|delete/i)
    await expect(page).toHaveURL(/github-stars$/)
    await titleShows(page)
  })

  // Firefox keeps the last control as the active element of the page meanwhile, so nothing seems lost there.
  if (browserName === 'chromium') await test.step('Tab past the last control leaves the page', async () => {
    await page.goto(`${site}/links`)
    await expect(page.locator('main h1')).toBeAttached()
    const focused = () => page.evaluate(() => document.activeElement!.outerHTML.slice(0, 200).replace(/<body.*/s, 'body'))
    await page.evaluate(() => {
      const last = document.body.appendChild(document.createElement('button'))
      last.textContent = 'Last'
      last.focus()
    })
    await page.keyboard.press('?')
    await expect(page.getByRole('dialog')).toBeVisible()
    await page.keyboard.press('Escape')
    await expect(page.getByRole('button', name('Last'))).toBeFocused()
    await page.keyboard.press('Tab')
    const after = await focused()
    expect(after).not.toContain('Last')
    await page.evaluate(() => { document.querySelector('main')!.append(document.createElement('p')) })
    await page.waitForTimeout(500)
    expect(await focused()).toBe(after)
  })

  await test.step('another page through the command palette', async () => {
    await page.goto(`${site}/links`)
    await expect(page.locator('main h1')).toBeAttached()
    // The first load leaves the focus alone.
    await page.waitForTimeout(400)
    expect(await page.evaluate(() => document.activeElement === document.body)).toBe(true)
    await page.keyboard.press('Control+k')
    await page.getByRole('dialog').getByRole('combobox').fill('Goals')
    await page.keyboard.press('Enter')
    await expect(page).toHaveURL(/goals/)
    await titleShows(page)
  })

  await test.step('signing in as a user', async () => {
    const email = `focus-${run}@supermetry.test`
    const dsn = new URL(process.env.SUPERMETRY_TEST_DSN!)
    expect(owner.schema).toMatch(/^supermetry_e2e_\d+$/)
    dsn.searchParams.set('options', `-csearch_path=${owner.schema}`)
    execFileSync('psql', [dsn.toString(), '-qAt', '-v', 'ON_ERROR_STOP=1', '-c', `insert into users(email,name,password_hash) select '${email}','Focus',password_hash from users where email='${owner.email}'`])
    // A session of its own: it ends as the other person's. Playwright gives each test a new context.
    await owner.login(page, '/app/admin/users')
    await press(page, `Sign in as user: ${email}`)
    await page.locator('#impersonate-password').fill(owner.password)
    await page.keyboard.press('Enter')
    await expect(page.getByTestId('impersonation-banner')).toBeVisible()
    await titleShows(page)
  })
})
