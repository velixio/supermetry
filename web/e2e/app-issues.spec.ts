import type { APIRequestContext } from '@playwright/test'

import { blocking, describeViolations, runAxe } from './axe'
import { expect, test } from './fixtures'

// The page's CSP blocks the injected axe script; the other axe specs do the same.
test.use({ bypassCSP: true })

/** One error as a Sentry SDK sends it, with the SDK's own source context lines. */
function errorEnvelope(n: number, over: Record<string, unknown> = {}): string {
  const id = n.toString(16).padStart(32, '0')
  const payload = {
    event_id: id, platform: 'node', level: 'error', release: '1.4.0', environment: 'production', timestamp: Date.now() / 1000 - (60 - n),
    exception: { values: [{ type: 'TypeError', value: 'total is undefined', stacktrace: { frames: [
      { filename: 'node_modules/express/index.js', function: 'handle', lineno: 7, in_app: false },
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
  await page.getByRole('button', { name: 'Show all 2 frames' }).press('Enter')
  await expect(page.getByText('node_modules/express/index.js:7')).toBeVisible()
  await page.evaluate(() => window.scrollTo(0, 0)) // axe counts a control half under the sticky header as too small.
  expect(describeViolations(blocking(await runAxe(page))), 'issue detail').toBe('')

  // Twelve events: ten, then two, with the keyboard.
  await expect(page.getByText('Events 1–10')).toBeVisible()
  await page.getByRole('button', { name: 'Next page' }).press('Enter')
  await expect(page.getByText('Events 11–12')).toBeVisible()
  await expect(page.getByRole('list', { name: 'Events', exact: true }).locator('> li')).toHaveCount(2)
  await page.getByRole('button', { name: 'Previous page' }).press('Enter')
  await expect(page.getByText('Events 1–10')).toBeVisible()
})
