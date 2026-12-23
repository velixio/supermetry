import type { APIRequestContext } from '@playwright/test'

import { blocking, describeViolations, runAxe } from './axe'
import { expect, test } from './fixtures'

// The page's CSP blocks the injected axe script; the other axe specs do the same.
test.use({ bypassCSP: true })

/** A path without a space to break at; the intake keeps 200 bytes of one. */
const longPath = `src/${'verylongfoldername'.repeat(9)}/index.js`

/** One error as a Sentry SDK sends it, with the SDK's own source context lines. */
function errorEnvelope(n: number, over: Record<string, unknown> = {}): string {
  const id = n.toString(16).padStart(32, '0')
  const payload = {
    event_id: id, platform: 'node', level: 'error', release: '1.4.0', environment: 'production', timestamp: Date.now() / 1000 - (60 - n),
    exception: { values: [{ type: 'TypeError', value: 'total is undefined', stacktrace: { frames: [
      { filename: 'node_modules/express/index.js', function: 'handle', lineno: 7, in_app: false },
      { filename: longPath, function: 'checkout', lineno: 12, in_app: true },
      { filename: 'src/cart.js', function: 'pay', lineno: 3, colno: 9, in_app: true, pre_context: ['// cart', 'export function pay(cart) {'], context_line: '  return cart.total.value()', post_context: ['}'] },
    ] } }] },
    ...over,
  }
  return [JSON.stringify({ event_id: id, sent_at: new Date().toISOString() }), JSON.stringify({ type: 'event' }), JSON.stringify(payload)].join('\n') + '\n'
}

test('app project: find an issue by tag and user, page through its events and read the source', async ({ page, owner }) => {
  await owner.login(page, `/app/${owner.orgSlug}/sites`)
  const created = await page.request.post('/api/private/sites', { headers: owner.apiHeaders, data: { name: 'Issue app', kind: 'app', timezone: 'UTC', retention_days: 365 } })
  expect(created.status(), await created.text()).toBe(201)
  const site = await created.json()
  const keyResponse = await page.request.post(`/api/private/sites/${site.id}/app/dsn-keys`, { headers: owner.apiHeaders, data: { label: 'e2e', allowed_origins: [] } })
  const { public_key: publicKey } = await keyResponse.json()
  const send = async (request: APIRequestContext, body: string) => {
    const intake = await request.post(`/api/${site.id}/envelope/?sentry_key=${publicKey}`, { headers: { 'Content-Type': 'application/x-sentry-envelope' }, data: body })
    expect(intake.status(), await intake.text()).toBe(200)
  }
  for (let n = 1; n <= 12; n++) await send(page.request, errorEnvelope(n, n === 5 ? { tags: { plan: 'enterprise' }, user: { id: 'cust-77' } } : {}))
  await send(page.request, errorEnvelope(13, { exception: { values: [{ type: 'RangeError', value: 'other', stacktrace: { frames: [{ filename: 'src/other.js', function: 'other', lineno: 1, in_app: true }] } }] } }))

  // Both searches find the first issue only, seconds after the events arrived.
  const issues = `/app/${owner.orgSlug}/${site.slug}/issues`
  await expect(async () => {
    await page.goto(issues)
    await expect(page.getByRole('link', { name: /TypeError/ })).toBeVisible({ timeout: 2_000 })
    await expect(page.getByRole('link', { name: /RangeError/ })).toBeVisible({ timeout: 2_000 })
  }).toPass({ timeout: 30_000 })
  const bar = page.getByLabel('Search query')
  for (const query of ['tag:plan:enterprise', 'user:cust-77', 'release:1.4.0 !user:cust-78 tag:plan:enterprise']) {
    await bar.fill(query)
    await bar.press('Enter')
    await expect(page.getByRole('link', { name: /RangeError/ })).toHaveCount(0)
    await expect(page.getByRole('link', { name: /TypeError/ })).toBeVisible()
  }
  await bar.fill('user.email:ann@example.com')
  await bar.press('Enter')
  await expect(page.getByRole('alert')).toContainText('user.email is not stored')
  await page.getByRole('button', { name: 'Syntax help' }).click()
  await expect(page.getByText('user:4821')).toBeVisible()
  expect(describeViolations(blocking(await runAxe(page))), 'issue search').toBe('')
  await bar.fill('tag:plan:enterprise')
  await bar.press('Enter')
  await page.getByRole('link', { name: /TypeError/ }).click()

  // The newest event is open, with its source.
  const source = page.getByRole('group', { name: 'Source code at src/cart.js:3:9' })
  await expect(source).toContainText('return cart.total.value()')
  await expect(page.getByText('node_modules/express/index.js:7')).toHaveCount(0)
  await page.getByRole('button', { name: 'Show all 3 frames' }).press('Enter')
  await expect(page.getByText('node_modules/express/index.js:7')).toBeVisible()
  await page.evaluate(() => window.scrollTo(0, 0)) // axe counts a control half under the sticky header as too small.
  expect(describeViolations(blocking(await runAxe(page))), 'issue detail').toBe('')

  // Twelve events: ten, then two, with the keyboard only. Keys go to whatever has the focus, so a lost focus fails.
  const next = page.getByRole('button', { name: 'Next page' })
  const previous = page.getByRole('button', { name: 'Previous page' })
  await expect(page.getByText('Events 1–10')).toBeVisible()
  await next.focus()
  await page.keyboard.press('Enter')
  await expect(page.getByText('Events 11–12')).toBeVisible()
  await expect(page.getByRole('list', { name: 'Events', exact: true }).locator('> li')).toHaveCount(2)
  await expect(next).toBeFocused()
  await page.keyboard.press('Shift+Tab')
  await expect(previous).toBeFocused()
  await page.keyboard.press('Enter')
  await expect(page.getByText('Events 1–10')).toBeVisible()
  await expect(previous).toBeFocused()

  // The user ID searched for above is in no storage of the browser.
  const stored = await page.evaluate(() => JSON.stringify({ ...localStorage }) + JSON.stringify({ ...sessionStorage }))
  expect(stored).toContain('contextPanel.recent')
  expect(stored).not.toContain('cust-7')

  // A long file path wraps inside the page, on a phone and in a right-to-left language too.
  for (const locale of ['', 'ar']) {
    await page.evaluate((code) => { if (code) localStorage.setItem('supermetry.locale', code) }, locale)
    for (const width of [360, 1280]) {
      await page.setViewportSize({ width, height: 800 })
      await page.reload()
      await expect(page.getByText(longPath).first()).toBeVisible()
      expect(await page.evaluate(() => document.documentElement.dir || 'ltr')).toBe(locale ? 'rtl' : 'ltr')
      expect(await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth), `sideways scroll at ${width} px ${locale}`).toBeLessThanOrEqual(0)
      // A clipped path would pass the check above, so the text itself must also lie inside the window.
      const box = await page.getByText(longPath).first().boundingBox()
      expect(box && box.x >= 0 && box.x + box.width <= width, JSON.stringify(box)).toBe(true)
      if (process.env.SHOTS) await page.screenshot({ path: `${process.env.SHOTS}/issue-${width}${locale}.png` })
    }
  }
})

test('app project: a double click archives an issue once, and the keyboard keeps its place', async ({ page, owner }) => {
  await page.setViewportSize({ width: 1280, height: 800 })
  await owner.login(page, `/app/${owner.orgSlug}/sites`)
  const created = await page.request.post('/api/private/sites', { headers: owner.apiHeaders, data: { name: 'Double click app', kind: 'app', timezone: 'UTC', retention_days: 365 } })
  expect(created.status(), await created.text()).toBe(201)
  const site = await created.json()
  const { public_key: publicKey } = await (await page.request.post(`/api/private/sites/${site.id}/app/dsn-keys`, { headers: owner.apiHeaders, data: { label: 'e2e', allowed_origins: [] } })).json()
  const intake = await page.request.post(`/api/${site.id}/envelope/?sentry_key=${publicKey}`, { headers: { 'Content-Type': 'application/x-sentry-envelope' }, data: errorEnvelope(1) })
  expect(intake.status(), await intake.text()).toBe(200)
  await expect(async () => {
    await page.goto(`/app/${owner.orgSlug}/${site.slug}/issues`)
    await expect(page.getByRole('link', { name: /TypeError/ })).toBeVisible({ timeout: 2_000 })
  }).toPass({ timeout: 30_000 })
  await page.getByRole('link', { name: /TypeError/ }).click()

  const changes: unknown[] = []
  page.on('request', (request) => { if (request.method() === 'PATCH' && /\/app\/issues\/\d+$/.test(new URL(request.url()).pathname)) changes.push(request.postDataJSON()) })
  const archive = page.getByRole('button', { name: 'Archive until escalating' })
  const unarchive = page.getByRole('button', { name: 'Unarchive' })
  /** Two clicks as a hand makes them: the page has time to swap the buttons in between. */
  const doubleClick = async (button: typeof archive, next: typeof archive) => {
    const box = (await button.boundingBox())!
    const [x, y] = [box.x + box.width / 2, box.y + box.height / 2]
    await page.mouse.move(x, y)
    await page.mouse.down({ clickCount: 1 })
    await page.mouse.up({ clickCount: 1 })
    await expect(next).toBeVisible()
    await page.mouse.down({ clickCount: 2 })
    await page.mouse.up({ clickCount: 2 })
    // Long enough for a second change to show and to be sent.
    await page.waitForTimeout(1_000)
    await expect(next).toBeVisible()
  }
  await doubleClick(archive, unarchive)
  expect(changes).toEqual([{ archive: true }])
  await doubleClick(unarchive, archive)
  expect(changes).toEqual([{ archive: true }, { archive: false }])

  // Keys go to whatever has the focus, so a lost focus fails.
  await archive.focus()
  await page.keyboard.press('Enter')
  await expect(unarchive).toBeFocused()
  await page.keyboard.press('Enter')
  await expect(page.getByRole('button', { name: 'Resolve', exact: true })).toBeFocused()
  expect(changes).toEqual([{ archive: true }, { archive: false }, { archive: true }, { archive: false }])
  await page.reload()
  await expect(archive).toBeVisible()
})
