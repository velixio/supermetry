import type { Page } from '@playwright/test'

import { axePath } from './axe'
import { expect, test } from './fixtures'

const locales = ['en', 'ar', 'bn', 'de', 'es', 'fr', 'hi', 'id', 'it', 'ja', 'ko', 'nl', 'pl', 'pt', 'ru', 'tr', 'zh']

/** The elements that make the page wider than the window, by their text. */
const tooWide = (page: Page) => page.evaluate(() => {
  const room = document.documentElement.clientWidth
  if (document.documentElement.scrollWidth <= room) return []
  const scrolls = (element: Element | null): boolean => element !== null && element !== document.body
    && (getComputedStyle(element).overflowX !== 'visible' || scrolls(element.parentElement))
  return [...document.querySelectorAll('body *')]
    .filter((element) => { const box = element.getBoundingClientRect(); return box.width > 0 && (box.right > room + 1 || box.left < -1) && !scrolls(element.parentElement) })
    .map((element) => `${element.tagName} ${element.textContent?.trim().slice(0, 60)}`)
})

/** Buttons whose accessible name lacks their visible text (WCAG 2.5.3). */
async function misnamed(page: Page): Promise<string[]> {
  await page.addScriptTag({ path: axePath })
  return page.evaluate(async () => {
    const axe = (window as unknown as { axe: { run(context: unknown, options: unknown): Promise<{ violations: { nodes: { html: string }[] }[] }> } }).axe
    const { violations } = await axe.run(document, { runOnly: { type: 'rule', values: ['label-content-name-mismatch'] }, rules: { 'label-content-name-mismatch': { enabled: true } } })
    return violations.flatMap((violation) => violation.nodes.map((node) => node.html.slice(0, 200)))
  })
}

test.use({ bypassCSP: true, viewport: { width: 320, height: 640 } }) // axe is an inline script

async function inEveryLanguage(page: Page, path: string, ready: string, check: () => Promise<string[]>) {
  const problems: Record<string, string[]> = {}
  for (const locale of locales) {
    await page.evaluate((code) => window.localStorage.setItem('supermetry.locale', code), locale)
    await page.goto(path)
    await expect(page.locator('html')).toHaveAttribute('lang', locale)
    await expect(page.locator(ready).first()).toBeVisible()
    const found = await check()
    if (found.length) problems[locale] = found
  }
  expect(problems).toEqual({})
}

test('the installation page of an app fits a 320 px window in every language', async ({ page, owner }) => {
  test.setTimeout(180_000)
  const created = await page.request.post('/api/private/sites', {
    headers: owner.apiHeaders, data: { name: 'Narrow app', kind: 'app', timezone: 'UTC', retention_days: 365 },
  })
  expect(created.ok(), await created.text()).toBe(true)
  const app = await created.json() as { id: number; slug: string }
  const key = await page.request.post(`/api/private/sites/${app.id}/app/dsn-keys`, { headers: owner.apiHeaders, data: { label: 'Web', allowed_origins: [] } })
  expect(key.ok(), await key.text()).toBe(true)
  const path = `/app/${owner.orgSlug}/${app.slug}/settings/installation`
  await owner.login(page, path)
  await inEveryLanguage(page, path, '#app-dsn-title ~ div code', async () => {
    // The closed part of the page too.
    await page.evaluate(() => { document.querySelectorAll('details').forEach((details) => { details.open = true }) })
    // Code reads left to right in every language.
    const turned = await page.locator('main pre').evaluateAll((blocks) => blocks.filter((block) => getComputedStyle(block).direction !== 'ltr').map((block) => `not ltr: ${block.getAttribute('aria-label')}`))
    return [...await tooWide(page), ...await misnamed(page), ...turned]
  })
})

for (const enabled of [false, true]) {
  test(`account security with two-factor ${enabled ? 'on' : 'off'} fits a 320 px window in every language`, async ({ page, owner }) => {
    test.setTimeout(180_000)
    await page.route('**/api/private/me', async (route) => {
      const response = await route.fetch()
      const me = await response.json() as { user: object }
      await route.fulfill({ response, json: { ...me, user: { ...me.user, totp_enabled: enabled } } })
    })
    const path = '/app/account/security'
    await owner.login(page, path)
    await inEveryLanguage(page, path, 'main h1', async () => {
      const found = [...await tooWide(page), ...await misnamed(page)]
      const buttons = page.locator('main [data-slot=card-footer] button')
      for (let index = 0; index < (enabled ? 2 : 1); index++) {
        await buttons.nth(index).click()
        const dialog = page.getByRole('dialog')
        await expect(dialog).toBeVisible()
        if (await dialog.evaluate((element) => element.scrollWidth > element.clientWidth)) found.push(`dialog ${index}`)
        await page.keyboard.press('Escape')
        await expect(dialog).toHaveCount(0)
      }
      return found
    })
  })
}

/** An error and a transaction of one release, as a Sentry SDK sends them. */
function releaseEnvelopes(n: number, release: string): string[] {
  const id = (kind: number) => `${kind}${n}`.repeat(16)
  const now = Date.now() / 1000 - 20 + n
  const wrap = (type: string, payload: object, event: string) => [JSON.stringify({ event_id: event, sent_at: new Date().toISOString() }), JSON.stringify({ type }), JSON.stringify(payload)].join('\n') + '\n'
  return [
    wrap('event', {
      event_id: id(1), platform: 'node', level: 'error', release, timestamp: now,
      exception: { values: [{ type: 'TypeError', value: 'total is undefined', stacktrace: { frames: [{ filename: 'src/cart.js', function: 'pay', lineno: 3, in_app: true }] } }] },
    }, id(1)),
    wrap('transaction', {
      type: 'transaction', transaction: 'GET /items', platform: 'node', release, start_timestamp: now - 1, timestamp: now,
      contexts: { trace: { trace_id: id(2), span_id: id(3).slice(0, 16), op: 'http.server', status: 'ok' } }, spans: [],
    }, id(4)),
  ]
}

test('pages with long release names fit a 320 px window, and the full name can be read', async ({ page, owner }) => {
  test.setTimeout(120_000)
  const names = ['a', 'b'].map((end) => `com.example.shop-frontend@12.4.0+${'0123456789'.repeat(4)}`.slice(0, 63) + end)
  // The server may store shorter names than it will later; the pages get the longest one from the test.
  const longest = names.map((name) => name.slice(0, -1) + 'c0ffee12'.repeat(17) + name.at(-1))
  let length = 64
  await page.route('**/api/private/sites/*/app/**', async (route) => {
    if (length === 64) return route.fallback()
    const swap = (text: string, from: string[], to: string[]) => from.reduce((result, name, index) => result.replaceAll(name, to[index]!), text)
    const response = await route.fetch({ url: swap(route.request().url(), longest.map(encodeURIComponent), names.map(encodeURIComponent)) })
    await route.fulfill({ response, body: swap(await response.text(), names, longest) })
  })

  await owner.login(page, `/app/${owner.orgSlug}/sites`)
  const created = await page.request.post('/api/private/sites', { headers: owner.apiHeaders, data: { name: 'Long names', kind: 'app', timezone: 'UTC', retention_days: 365 } })
  expect(created.ok(), await created.text()).toBe(true)
  const app = await created.json() as { id: number; slug: string }
  const key = await page.request.post(`/api/private/sites/${app.id}/app/dsn-keys`, { headers: owner.apiHeaders, data: { label: 'e2e', allowed_origins: [] } })
  const { public_key: publicKey } = await key.json() as { public_key: string }
  for (const body of names.flatMap((name, index) => releaseEnvelopes(index + 1, name))) {
    const intake = await page.request.post(`/api/${app.id}/envelope/?sentry_key=${publicKey}`, { headers: { 'Content-Type': 'application/x-sentry-envelope' }, data: body })
    expect(intake.ok(), await intake.text()).toBe(true)
  }
  const base = `/app/${owner.orgSlug}/${app.slug}`
  await expect(async () => {
    await page.goto(`${base}/releases`)
    await expect(page.getByRole('link', { name: names[1]! })).toBeVisible({ timeout: 2_000 })
    await page.goto(`${base}/performance`)
    await expect(page.getByRole('link', { name: 'GET /items' })).toBeVisible({ timeout: 2_000 })
    await page.goto(`${base}/issues`)
    await expect(page.getByRole('link', { name: /TypeError/ })).toBeVisible({ timeout: 2_000 })
  }).toPass({ timeout: 40_000 })
  await page.getByRole('link', { name: /TypeError/ }).click()
  await expect(page.getByRole('heading', { level: 1, name: /TypeError/ })).toBeAttached()
  const issue = new URL(page.url()).pathname
  const resolved = await page.request.patch(`/api/private/sites/${app.id}/app/issues/${issue.split('/').at(-1)}`, { headers: owner.apiHeaders, data: { status: 'resolved', resolved_in_release: names[1] } })
  expect(resolved.ok(), await resolved.text()).toBe(true)

  for (const shown of [names, longest]) {
    length = shown[0]!.length
    const b = encodeURIComponent(shown[1]!)
    const pages: [string, () => Promise<void>][] = [
      [base, () => expect(page.getByRole('table', { name: 'Platforms' })).toBeVisible()],
      [`${base}/releases`, () => expect(page.getByRole('link', { name: shown[1]! })).toBeVisible()],
      [`${base}/releases/${b}`, () => expect(page.getByRole('heading', { level: 1, name: shown[1]! })).toBeAttached()],
      [`${base}/releases/compare?a=${encodeURIComponent(names[0]!)}&b=${encodeURIComponent(names[1]!)}`, () => expect(page.getByRole('link', { name: shown[1]! })).toBeVisible()],
      [`${base}/issues?status=all`, () => expect(page.getByRole('link', { name: /TypeError/ })).toBeVisible()],
      [`${base}/issues?status=all&release=${b}`, () => expect(page.getByRole('link', { name: /TypeError/ })).toBeVisible()],
      [issue, () => expect(page.getByText(/reports|Activity/).first()).toBeVisible()],
      [`${base}/performance`, () => expect(page.getByRole('combobox', { name: 'Target release' })).toContainText(shown[1]!)],
      [`${base}/performance/${encodeURIComponent('GET /items')}`, () => expect(page.getByRole('table', { name: 'Slowest samples' })).toBeVisible()],
    ]
    const problems: Record<string, string[]> = {}
    for (const [path, ready] of pages) {
      await page.goto(path)
      await ready()
      const found = await tooWide(page)
      if (found.length) problems[path.replace(base, '')] = found
    }
    expect(problems, `${length} characters`).toEqual({})

    // By keyboard, the cut name in the table opens to the full one.
    const cut = page.getByRole('table', { name: 'Slowest samples' }).getByRole('button', { name: shown[1]! })
    expect((await cut.boundingBox())!.width).toBeLessThan(200)
    await cut.press('Enter')
    const full = page.getByRole('dialog', { name: 'Release' })
    await expect(full).toHaveText(shown[1]!)
    expect(await full.evaluate((element) => element.scrollWidth <= element.clientWidth && element.getBoundingClientRect().right <= window.innerWidth)).toBe(true)
    await page.keyboard.press('Escape')
    await expect(cut).toBeFocused()
  }
})
