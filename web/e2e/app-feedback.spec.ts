import { blocking, describeViolations, runAxe } from './axe'
import { expect, test } from './fixtures'
import { setTheme } from './theme'

const EVENT_ID = 'fb'.repeat(16)

const envelope = (items: [string, object][]) => [
  JSON.stringify({ event_id: EVENT_ID, sent_at: new Date().toISOString() }),
  ...items.flatMap(([type, payload]) => [JSON.stringify({ type }), JSON.stringify(payload)]),
].join('\n') + '\n'

const feedback = (message: string, extra: object = {}) => ({
  type: 'feedback', timestamp: Date.now() / 1000, contexts: { feedback: { message, ...extra } },
})

// axe is added to the page by a script tag.
test.use({ bypassCSP: true })

test('app project: feedback with and without an issue, filter, paging and accessibility', async ({ page, owner }) => {
  test.setTimeout(90_000)
  await owner.login(page, `/app/${owner.orgSlug}/sites`)
  const created = await page.request.post('/api/private/sites', {
    headers: owner.apiHeaders, data: { name: 'Feedback app', kind: 'app', timezone: 'UTC', retention_days: 365 },
  })
  expect(created.status(), await created.text()).toBe(201)
  const site = await created.json()
  const key = await page.request.post(`/api/private/sites/${site.id}/app/dsn-keys`, { headers: owner.apiHeaders, data: { label: 'e2e', allowed_origins: [] } })
  expect(key.status(), await key.text()).toBe(201)
  const { public_key: publicKey } = await key.json()
  const send = async (items: [string, object][]) => {
    const sent = await page.request.post(`/api/${site.id}/envelope/?sentry_key=${publicKey}`, { headers: { 'Content-Type': 'application/x-sentry-envelope' }, data: envelope(items) })
    expect(sent.status(), await sent.text()).toBe(200)
  }
  const audit = async (name: string) => {
    const violations = blocking(await runAxe(page))
    expect(violations, `${name}\n${describeViolations(violations)}`).toEqual([])
  }

  // From the menu to the empty page, which says how to send feedback.
  await page.goto(`/app/${owner.orgSlug}/${site.slug}/issues`)
  await page.getByRole('link', { name: 'User feedback' }).click()
  await expect(page).toHaveURL(/\/feedback$/)
  await expect(page.getByRole('heading', { name: 'No feedback yet' })).toBeVisible()
  await audit('empty')

  const attack = '<img src=x onerror="document.title=1"> javascript:alert(1)'
  await send([
    ['event', { event_id: EVENT_ID, timestamp: Date.now() / 1000, platform: 'javascript', level: 'error', release: 'shop@2.1.0', environment: 'staging', exception: { values: [{ type: 'TypeError', value: 'cart is empty' }] } }],
    ['feedback', feedback('Checkout froze', { associated_event_id: EVENT_ID, contact_email: 'visitor@example.test', name: 'Visitor', url: 'https://shop.example/checkout?token=abc' })],
  ])
  // More than one page, sent together: they arrive at the same time.
  await send([['feedback', feedback(attack)], ...Array.from({ length: 24 }, (_, i): [string, object] => ['feedback', feedback(`Idea ${i + 1}`)])])

  const list = page.getByRole('list', { name: 'User feedback' })
  const rows = list.getByRole('listitem')
  const older = page.getByRole('button', { name: 'Load older feedback' })
  // The report is linked once its error is stored, a few seconds later at most.
  await expect(async () => {
    await page.goto(`/app/${owner.orgSlug}/${site.slug}/feedback?show=linked`)
    await expect(rows).toHaveCount(1, { timeout: 2_000 })
    await expect(rows.first()).toContainText('shop@2.1.0', { timeout: 1_000 })
  }).toPass({ timeout: 30_000 })
  for (const text of ['Checkout froze', 'on /checkout', 'left a contact address', 'staging']) await expect(rows.first()).toContainText(text)
  for (const hidden of ['visitor@example.test', 'Visitor', 'token']) await expect(page.getByRole('main')).not.toContainText(hidden)

  await page.getByRole('combobox', { name: 'Filter by issue' }).click()
  await page.getByRole('option', { name: 'All feedback' }).click()
  await expect(page).toHaveURL(/\/feedback$/)
  await expect(rows).toHaveCount(20)
  await expect(page.getByRole('main').getByRole('status')).toHaveText('All feedback: the newest 20 reports')
  await older.focus()
  await page.keyboard.press('Enter')
  await expect(rows).toHaveCount(26)
  await expect(rows.nth(20)).toBeFocused()
  await expect(older).toHaveCount(0)
  await expect(list.getByText(attack)).toBeVisible()
  await expect(list.locator('img')).toHaveCount(0)

  await audit('list, light')
  await setTheme(page, 'dark')
  await audit('list, dark')
  await page.setViewportSize({ width: 320, height: 720 })
  expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(320)
  await audit('list, dark, phone')

  await list.getByRole('link', { name: /cart is empty|TypeError/ }).click()
  await expect(page).toHaveURL(/\/issues\/\d+/)
  await expect(page.getByRole('list', { name: 'User feedback' })).toContainText('Checkout froze')
})
