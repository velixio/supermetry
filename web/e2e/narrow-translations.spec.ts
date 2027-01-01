import type { Locator, Page } from '@playwright/test'

import { axePath } from './axe'
import { removeSavedDashboards } from './dashboards-cleanup'
import { expect, test } from './fixtures'

const locales = ['en', 'ar', 'bn', 'de', 'es', 'fr', 'hi', 'id', 'it', 'ja', 'ko', 'nl', 'pl', 'pt', 'ru', 'tr', 'zh']

/** The elements that make the page wider than the window, by their text. */
const tooWide = (page: Page) => page.evaluate(() => {
  const room = document.documentElement.clientWidth
  if (document.documentElement.scrollWidth <= room) return []
  const scrolls = (element: Element | null): boolean => element !== null && element !== document.body
    && (getComputedStyle(element).overflowX !== 'visible' || scrolls(element.parentElement))
  const found = [...document.querySelectorAll('body *')]
    .filter((element) => { const box = element.getBoundingClientRect(); return box.width > 0 && (box.right > room + 1 || box.left < -1) && !scrolls(element.parentElement) })
    .map((element) => `${element.tagName} ${element.textContent?.trim().slice(0, 60)}`)
  // Something hidden inside a scrolling box can widen the page too.
  return found.length ? found : [`the page is ${document.documentElement.scrollWidth} px wide`]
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
  await inEveryLanguage(page, path, 'section[aria-labelledby="app-dsn-title"] textarea[readonly][dir="ltr"]:has-text("@")', async () => {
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

test('the buttons of a saved cohort have their visible text in their name in every language', async ({ page, owner }) => {
  test.setTimeout(180_000)
  const saved = await page.request.post(`/api/private/sites/${owner.siteId}/cohorts`, {
    headers: owner.apiHeaders,
    data: { name: 'Narrow cohort', definition: { match: 'all', window_days: 90, conditions: [{ type: 'activity', metric: 'sessions', min_count: 1 }] } },
  })
  expect(saved.status(), await saved.text()).toBe(201)
  const { id } = await saved.json() as { id: number }
  const path = `/app/${owner.orgSlug}/${owner.siteSlug}/cohorts`
  await owner.login(page, path)
  await inEveryLanguage(page, path, 'main tbody button', () => misnamed(page))
  expect((await page.request.delete(`/api/private/cohorts/${id}`, { headers: owner.apiHeaders })).ok()).toBe(true)
})

/** Texts and controls that stick out of their card or lie under its button, and what overlaps in the bar above the page. */
const outOfPlace = (page: Page) => page.evaluate(() => {
  const name = (element: Element) => `${element.tagName} ${(element.getAttribute('aria-label') ?? element.textContent ?? '').trim().slice(0, 40)}`
  const shown = (element: Element) => element.getClientRects().length > 0 && !element.closest('.sr-only')
  const over = (a: DOMRect, b: DOMRect) => Math.min(a.right, b.right) - Math.max(a.left, b.left) > 1 && Math.min(a.bottom, b.bottom) - Math.max(a.top, b.top) > 1
  const problems: string[] = []
  const bar = [...document.querySelectorAll('header.sticky :is(button, a)')].filter(shown)
  bar.forEach((one, index) => bar.slice(index + 1).forEach((other) => {
    if (over(one.getBoundingClientRect(), other.getBoundingClientRect())) problems.push(`${name(one)} over ${name(other)}`)
  }))
  for (const card of document.querySelectorAll('main .bg-card')) {
    const box = card.getBoundingClientRect()
    const parts = [...card.querySelectorAll('button, select, input:not([type=file]), p, span, label')]
      .filter((part) => shown(part) && !part.closest('[data-slot=table-container], .overflow-x-auto, [aria-hidden=true]'))
    for (const part of parts) {
      // The text itself, which may be wider than its box.
      const range = document.createRange()
      range.selectNodeContents(part)
      const { right, bottom } = part.matches('select, input') ? part.getBoundingClientRect() : range.getBoundingClientRect()
      if (right > box.right - 8 || bottom > box.bottom + 1) problems.push(`${name(part)} sticks out of its card`)
      if (part.matches('li span')) {
        for (const button of part.closest('li')!.querySelectorAll('button')) {
          if (!button.contains(part) && over(range.getBoundingClientRect(), button.getBoundingClientRect())) problems.push(`${name(part)} under ${name(button)}`)
        }
      }
    }
  }
  return problems
})

/** A version that waits, which shows a button in the header, and an update that needed a manual recovery. */
const withWaitingUpdate = (page: Page) => page.route('**/api/private/admin/update', (route) => route.fulfill({ json: {
  current_version: '1.2.0', latest_version: '1.3.0', update_available: true, release_url: null, published_at: null,
  checked_at: null, check_error: null, update_supported: true, deployment_mode: 'binary', job: null,
  history: [{ id: 'job-1', status: 'recovery_required', from_version: '1.1.10', target_version: '1.2.0', created_at: '2026-12-20T22:10:00Z', finished_at: '2026-12-20T22:14:00Z' }],
} }))

/** Revenue in the millions, which needs the most room. */
async function withRevenue(page: Page) {
  const amounts = { total_revenue: 1234567.89, average_revenue: 432.1 }
  const row = { source: 'newsletter', channel: 'Organic Search', utm_campaign: 'autumn-campaign-2026', ...amounts }
  await page.route('**/api/private/query', async (route) => {
    if (!page.url().includes('/revenue')) return route.fallback()
    const { dimensions } = route.request().postDataJSON() as { dimensions?: string[] }
    await route.fulfill({ json: {
      columns: [...dimensions ?? [], 'total_revenue', 'average_revenue'], rows: [dimensions?.includes('time') ? { time: '2026-09-28', ...amounts } : row], totals: amounts,
      meta: { sources_used: ['closed'], cached: false, imported_included: true, event_attribution: { basis: 'event', coverage: 'exact', legacy_excluded: false } },
    } })
  })
  const orders = { orders: 12000, revenue: 1234567.89, average_order_value: 1432.1, unique_customers: 9000, repeat_customers: 2000, repeat_rate: 22.2 }
  await page.route('**/revenue/report?*', (route) => route.fulfill({ json: {
    currency: 'USD', breakdown: 'source', attribution: 'event', lookback_days: 30, visitors: 48000, revenue_per_visitor: 25.72, truncated: false, ...orders, rows: [{ key: 'newsletter', ...orders }],
  } }))
  await page.route('**/revenue/customers?*', (route) => route.fulfill({ json: { data: [
    { profile_id: 1, external_id: 'customer-a', orders: 3000, revenue: 1234567.89, first_order_at: '2026-09-20T10:00:00Z', last_order_at: '2026-09-29T10:00:00Z' },
  ] } }))
}

/** Neighbours in a table row whose texts have less than 8 px between them. */
const touching = (page: Page) => page.evaluate(() => [...document.querySelectorAll('main table tr')].flatMap((row) => {
  const cells = [...row.children].filter((cell) => cell.getClientRects().length > 0 && !cell.closest('.sr-only')).map((cell) => {
    const range = document.createRange()
    range.selectNodeContents(cell)
    return { text: cell.textContent, box: range.getBoundingClientRect() }
  })
  return cells.slice(1).flatMap((cell, index) => cell.box.left - cells[index]!.box.right < 8 ? [`${cells[index]!.text} touches ${cell.text}`] : [])
}))

test('account, organization and administration pages fit a 320 px window while an update waits, in English and German', async ({ page, owner }) => {
  test.setTimeout(120_000)
  await withWaitingUpdate(page)
  await withRevenue(page)
  const org = `/app/${owner.orgSlug}`
  const site = `${org}/${owner.siteSlug}`
  await owner.login(page, org)
  const problems: Record<string, string[]> = {}
  for (const locale of ['en', 'de']) {
    await page.evaluate((code) => window.localStorage.setItem('supermetry.locale', code), locale)
    for (const path of [
      `${org}/sites`, `${org}/settings/invites`, `${org}/settings/members`, `${org}/settings/replay-storage`, `${org}/github-stars`,
      `${site}/revenue?period=custom&from=2026-09-28&to=2026-09-30`, `${site}/heatmaps`, `${site}/settings/replay`, `${site}/settings/shares`,
      '/app/account/profile', '/app/account/sessions', '/app/admin/email', '/app/admin/users', '/app/admin/system', '/app/admin/update',
    ]) {
      await page.goto(path)
      await expect(page.locator('html')).toHaveAttribute('lang', locale)
      await expect(page.locator('header.sticky a[href="/app/admin/update"]')).toBeVisible()
      await page.waitForLoadState('networkidle', { timeout: 3_000 }).catch(() => undefined)
      // Room for a longer highlight in the card of a project.
      if (path.endsWith('/sites')) await page.getByTestId('site-overview-card').first().locator('p').first().evaluate((text) => { text.style.cssText = 'height: 6rem; white-space: normal' })
      if (path.includes('/revenue')) await expect(page.getByRole('cell', { name: /1[.,]234[.,]567/ }).first()).toBeVisible()
      const headings = await page.locator('main h1').count()
      const cut = path.endsWith('/admin/update') ? await page.locator('main [data-slot=table-container]').evaluate((box) => box.scrollWidth > box.clientWidth ? [`the history is ${box.scrollWidth - box.clientWidth} px too wide`] : []) : []
      const found = [...await tooWide(page), ...await outOfPlace(page), ...path.includes('/revenue') ? await touching(page) : [], ...cut, ...headings === 1 ? [] : [`${headings} h1`]]
      if (found.length) problems[`${path}, ${locale}`] = found
    }
  }
  expect(problems).toEqual({})

  // In the sidebar of a middle width, which shows icons only, the project switcher keeps its name.
  await page.evaluate(() => window.localStorage.setItem('supermetry.locale', 'en'))
  await page.setViewportSize({ width: 1000, height: 700 })
  await page.goto(`${site}/heatmaps`)
  await expect(page.getByRole('button', { name: /Site 1\s*Acme/ })).toBeVisible()
})

test('a saved dashboard fits a 320 px window in every language', async ({ page, owner }) => {
  test.setTimeout(180_000)
  await removeSavedDashboards(page.request, owner)
  const saved = await page.request.post(`/api/private/sites/${owner.siteId}/dashboards`, {
    headers: owner.apiHeaders,
    data: { name: 'Marketing', layout: { schema_version: 1, period: '7d', widgets: [
      { id: 'kpis', kind: 'kpi_strip', x: 0, y: 0, w: 12, h: 2, config: { metrics: ['visitors', 'bounce_rate'] } },
      { id: 'trend', kind: 'time_series', x: 0, y: 2, w: 12, h: 5, config: { metric: 'visitors' } },
      { id: 'rhythm', kind: 'weekly_rhythm', x: 0, y: 7, w: 5, h: 5, config: { metric: 'visitors' } },
    ] } },
  })
  expect(saved.status(), await saved.text()).toBe(201)
  const { id } = await saved.json() as { id: number }
  const path = `/app/${owner.orgSlug}/${owner.siteSlug}?dash=${id}`
  await owner.login(page, path)
  // The button to edit loads later than the page.
  await inEveryLanguage(page, path, `main:has([data-dashboard-id="${id}"]) [data-testid=filters-trailing] .lucide-pencil`, async () => {
    const edit = await page.locator('[data-testid=filters-trailing] button:has(.lucide-pencil)').boundingBox()
    return [...await tooWide(page), ...await misnamed(page), ...edit!.width < 44 || edit!.height < 44 ? [`edit button ${edit!.width} x ${edit!.height}`] : []]
  })
  await removeSavedDashboards(page.request, owner)
})

/** An error and a transaction of one release, as a Sentry SDK sends them. */
function releaseEnvelopes(n: number, release: string): string[] {
  const id = (kind: number) => `${kind}${n}`.repeat(16)
  const now = Date.now() / 1000 - 20 + n
  const wrap = (type: string, payload: object, event: string) => [JSON.stringify({ event_id: event, sent_at: new Date().toISOString() }), JSON.stringify({ type }), JSON.stringify(payload)].join('\n') + '\n'
  return [
    wrap('event', {
      event_id: id(1), platform: 'node', level: 'error', release, timestamp: now,
      tags: { url: `https://shop.example.com/${'segment'.repeat(20)}` }, breadcrumbs: [{ timestamp: now, category: `navigation.${'step'.repeat(20)}` }],
      exception: { values: [{ type: 'TypeError', value: 'total is undefined', stacktrace: { frames: [{ filename: 'src/cart.js', function: 'pay', lineno: 3, in_app: true }] } }] },
    }, id(1)),
    wrap('transaction', {
      type: 'transaction', transaction: 'GET /items', platform: 'node', release, start_timestamp: now - 1, timestamp: now,
      contexts: { trace: { trace_id: id(2), span_id: id(3).slice(0, 16), op: 'http.server', status: 'ok' } }, spans: [],
    }, id(4)),
  ]
}

/** What lies over something else in the header and the search bar, and a title squeezed to a column. */
const squeezed = (page: Page) => page.evaluate(() => {
  const problems: string[] = []
  const name = (element: Element) => `${element.tagName} ${(element.getAttribute('aria-label') ?? element.textContent ?? '').trim().slice(0, 30)}`
  for (const root of document.querySelectorAll('main header, main div:has(> form[role=search])')) {
    const parts = [...root.querySelectorAll('h1,button,input,select,label > span,a')].filter((element) => element.getClientRects().length > 0 && !element.closest('.sr-only'))
    parts.forEach((one, index) => parts.slice(index + 1).forEach((other) => {
      if (one.contains(other) || other.contains(one)) return
      const [a, b] = [one.getBoundingClientRect(), other.getBoundingClientRect()]
      if (Math.min(a.right, b.right) - Math.max(a.left, b.left) > 1 && Math.min(a.bottom, b.bottom) - Math.max(a.top, b.top) > 1) problems.push(`${name(one)} over ${name(other)}`)
    }))
  }
  const title = document.querySelector('main h1:not(.sr-only)')
  if (title) {
    const { width, height } = title.getBoundingClientRect()
    if (height > 30 && width < 250) problems.push(`title ${Math.round(width)} px wide and ${Math.round(height)} px high`)
  }
  return problems
})

/** What a selection of the element copies, whether the browser finds the text in the page, and what its parts show. */
const readName = (table: Locator, name: string) => table.locator('span').filter({ hasText: name }).last().evaluate((text, name) => {
  const box = text.parentElement!
  const selection = getSelection()!
  selection.selectAllChildren(box.closest('td')!)
  const copied = selection.toString().trim()
  selection.removeAllRanges()
  const found = (window as unknown as { find: (text: string) => boolean }).find(name) && box.contains(selection.anchorNode)
  selection.removeAllRanges()
  return { copied, found, pieces: box.querySelectorAll('[data-text]').length }
}, name)

/** Thirty days, with a deploy on the first, the two in the middle and the last. */
async function withDeploys(page: Page) {
  const days = Array.from({ length: 30 }, (_, index) => new Date(Date.UTC(2026, 8, 1 + index)).toISOString().slice(0, 10))
  const releases = ['shop@12.4.0-rc.1', 'My Shop App 1.2.3 (45)', 'shop@2.0.0', 'shop@12.5.0+c0ffee12c0ffee12']
  const deploys = releases.map((release, index) => ({ id: index + 1, release, environment: 'production', name: '', url: '', at: `${days[[0, 14, 15, 29][index]!]}T12:00:00Z` }))
  const change = (url: RegExp, more: object) => page.route(url, async (route) => {
    const response = await route.fetch()
    await route.fulfill({ response, json: { ...await response.json() as object, ...more } })
  })
  await change(/\/app\/overview\?/, { series: days.map((day) => ({ day, events: 2000, crashes: 5, crash_free_users: 0.9, crash_free_sessions: 0.9 })) })
  await change(/\/app\/deploys\?/, { deploys })
  await change(/\/app\/releases\/[^/?]+\?/, { deploys, rollout: days.map((day) => ({ day, sessions: 10, adoption: 0.5, crash_free_sessions: 0.9 })) })
}

/** The labels of the deploys in a chart, and what is wrong with them: turned round, outside the plot or on another one. */
const deployLabels = (chart: Locator) => chart.evaluate((box) => {
  const plot = box.querySelector('.recharts-cartesian-grid')!.getBoundingClientRect()
  const labels = [...box.querySelectorAll<SVGTextElement>('.recharts-label')]
  const at = labels.map((label) => label.getBoundingClientRect())
  const problems = labels.flatMap((label, index) => {
    const text = label.textContent!
    const mine = at[index]!
    return [
      label.getStartPositionOfChar(0).x < label.getStartPositionOfChar(text.length - 1).x ? '' : `${text} is turned round`,
      mine.left >= plot.left - 1 && mine.right <= plot.right + 1 ? '' : `${text} leaves the plot`,
      ...at.slice(index + 1).map((other, later) => Math.min(mine.right, other.right) - Math.max(mine.left, other.left) > 1 && Math.min(mine.bottom, other.bottom) - Math.max(mine.top, other.top) > 1 ? `${text} over ${labels[index + 1 + later]!.textContent}` : ''),
    ].filter(Boolean)
  })
  return { texts: labels.map((label) => label.textContent), problems }
})

test('pages with long release names fit narrow and middle widths, and the full name can be read', async ({ page, owner }) => {
  test.setTimeout(180_000)
  const names = ['a', 'b'].map((end) => `com.example.shop-frontend@12.4.0+${'c0ffee12'.repeat(21)}`.slice(0, 199) + end)
  const short = 'shop@2.14.0'
  const fits = ['com.example.shop@12.4.0', 'My Shop App 1.2.3 (456)']

  await owner.login(page, `/app/${owner.orgSlug}/sites`)
  const created = await page.request.post('/api/private/sites', { headers: owner.apiHeaders, data: { name: 'Long names', kind: 'app', timezone: 'UTC', retention_days: 365 } })
  expect(created.ok(), await created.text()).toBe(true)
  const app = await created.json() as { id: number; slug: string }
  const key = await page.request.post(`/api/private/sites/${app.id}/app/dsn-keys`, { headers: owner.apiHeaders, data: { label: 'e2e', allowed_origins: [] } })
  const { public_key: publicKey } = await key.json() as { public_key: string }
  for (const body of [...names, ...fits, short].flatMap((name, index) => releaseEnvelopes(index + 1, name))) {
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

  const b = encodeURIComponent(names[1]!)
  const issues = () => expect(page.getByRole('link', { name: /TypeError/ })).toBeVisible()
  const pages: [string, () => Promise<void>][] = [
    [base, () => expect(page.getByRole('table', { name: 'Platforms' })).toBeVisible()],
    [`${base}/releases`, () => expect(page.getByRole('link', { name: names[1]! })).toBeVisible()],
    [`${base}/releases/${b}`, () => expect(page.getByRole('heading', { level: 1, name: names[1]! })).toBeAttached()],
    [`${base}/releases/compare?a=${encodeURIComponent(names[0]!)}&b=${b}`, () => expect(page.getByRole('link', { name: names[1]! })).toBeVisible()],
    [`${base}/issues?status=all`, issues],
    [`${base}/issues?status=all&release=${b}`, issues],
    [issue, () => expect(page.getByText(/reports|Activity/).first()).toBeVisible()],
    [`${issue}/events/${JSON.parse(releaseEnvelopes(1, names[0]!)[0]!.split('\n')[0]!).event_id}`, () => expect(page.getByRole('list', { name: 'Breadcrumbs' })).toBeVisible()],
    [`${base}/users`, () => expect(page.getByRole('tablist', { name: 'Adoption by' })).toBeVisible()],
    [`${base}/performance`, () => expect(page.getByRole('combobox', { name: 'Target release' })).toBeVisible()],
    [`${base}/performance/${encodeURIComponent('GET /items')}`, () => expect(page.getByRole('table', { name: 'Slowest samples' })).toBeVisible()],
  ]
  const problems: Record<string, string[]> = {}
  const note = (place: string, found: string[]) => { if (found.length) problems[place.replace(base, '')] = found }
  for (const [path, ready] of pages) {
    await page.goto(path)
    await ready()
    if (path === `${base}/releases` || path === `${base}/performance`) {
      const controls = page.locator('[data-slot="page-header-actions"]')
      const tables = page.locator('main [data-slot="table-container"]')
      await expect(tables.first()).toBeVisible()
      for (const box of [controls, ...await tables.all()]) {
        expect(await box.evaluate((element) => element.scrollWidth <= element.clientWidth + 1), path).toBe(true)
      }
    }
    note(path, await tooWide(page))
  }

  for (const [path, title] of [[`${base}/releases`, 'Releases'], [`${base}/performance/${encodeURIComponent('GET /items')}`, 'Slowest samples']] as const) {
    await page.goto(path)
    const table = title === 'Releases' ? page.locator('main table').first() : page.getByRole('table', { name: title })
    for (const name of [names[1]!, ...fits]) {
      await expect(table.getByText(name, { exact: true })).toBeVisible()
      expect(await readName(table, name), `${title}: ${name}`).toEqual({ copied: name, found: true, pieces: name === names[1] ? 3 : 0 })
    }
  }

  // A link to the text of a cut name marks it, without moving it or painting the hidden letters.
  await page.goto('about:blank')
  await page.goto(`${base}/releases#:~:text=${encodeURIComponent(names[1]!).replaceAll('-', '%2D')}`)
  const target = page.locator('main table .cut-text').filter({ hasText: names[1]! })
  await expect(target).toBeVisible()
  const mark = await target.evaluate((text) => {
    const { color, backgroundColor } = getComputedStyle(text, '::target-text')
    return { color, marked: backgroundColor !== 'rgba(0, 0, 0, 0)', scrolled: text.parentElement!.scrollLeft }
  })
  expect(mark).toEqual({ color: 'rgba(0, 0, 0, 0)', marked: true, scrolled: 0 })
  // In forced colours the text itself shows, so that the browser can mark it as selected.
  await page.emulateMedia({ forcedColors: 'active' })
  await expect(target.locator('+ [aria-hidden]')).toBeHidden()
  await page.emulateMedia({ forcedColors: 'none' })
  await expect(target.locator('+ [aria-hidden]')).toBeVisible()
  await page.goto(`${base}/performance/${encodeURIComponent('GET /items')}`)

  // The filters of the issues with text twice as large.
  await page.goto(`${base}/issues?status=all`)
  await issues()
  await page.evaluate(() => { document.documentElement.style.fontSize = '200%' })
  await page.waitForTimeout(100)
  note('issues, text 200%', await tooWide(page))
  // The header has a button more while an update waits.
  await withWaitingUpdate(page)
  for (const locale of ['en', 'de']) {
    await page.evaluate((code) => window.localStorage.setItem('supermetry.locale', code), locale)
    await page.goto(`${base}/users`)
    await expect(page.locator('html')).toHaveAttribute('lang', locale)
    const tabs = page.locator('main [role=tablist]').last()
    await expect(tabs).toBeVisible()
    await expect(page.locator('header.sticky a[href="/app/admin/update"]')).toBeVisible()
    await page.evaluate(() => { document.documentElement.style.fontSize = '200%' })
    await page.waitForTimeout(100)
    note(`users, ${locale}, text 200%`, [...await tooWide(page), ...await tabs.evaluate((list) => {
      const card = list.closest('.bg-card')!.getBoundingClientRect()
      return [list, ...list.children].filter((part) => part.getBoundingClientRect().right > card.right || part.scrollWidth > part.clientWidth + 1).map((part) => `${part.textContent} sticks out of its card`)
    })])
  }
  await page.unroute('**/api/private/admin/update')
  await page.evaluate(() => window.localStorage.setItem('supermetry.locale', 'en'))
  await page.goto(`${base}/performance/${encodeURIComponent('GET /items')}`)

  // By keyboard, the cut name in the table opens to the full one. Its version and its end are visible in the table too.
  const table = page.getByRole('table', { name: 'Slowest samples' })
  const cut = table.getByRole('button', { name: names[1]! })
  expect((await cut.boundingBox())!.width).toBeLessThan(200)
  await cut.press('Enter')
  const full = page.getByRole('dialog', { name: 'Release' })
  await expect(full).toHaveText(names[1]!)
  expect(await full.evaluate((element) => element.scrollWidth <= element.clientWidth && element.getBoundingClientRect().right <= window.innerWidth)).toBe(true)
  await page.keyboard.press('Escape')
  await expect(cut).toBeFocused()
  await expect(table.getByText(short)).toBeVisible()
  await expect(table.getByRole('button', { name: short })).toHaveCount(0)

  // With a long name selected, the last entry of each list of releases can be reached.
  for (const [path, list] of [[`${base}/issues?status=all&release=${b}`, 'Release'], [`${base}/performance`, 'Target release']] as const) {
    await page.goto(path)
    await page.getByRole('combobox', { name: list, exact: true }).click()
    const options = page.getByRole('option')
    await expect.poll(() => options.count()).toBeGreaterThan(2)
    await page.keyboard.press('End')
    await expect(options.last()).toBeFocused()
    await expect.poll(() => options.last().evaluate((element) => { const box = element.getBoundingClientRect(); return box.top >= 0 && box.bottom <= window.innerHeight })).toBe(true)
    await page.keyboard.press('Escape')
  }

  for (const locale of ['en', 'de']) {
    await page.evaluate((code) => window.localStorage.setItem('supermetry.locale', code), locale)
    for (const path of [`${base}/issues?status=all`, issue, `${base}/releases/${b}?release=${b}`, `${base}/releases/${encodeURIComponent(short)}`]) {
      await page.setViewportSize({ width: 320, height: 640 })
      await page.goto(path)
      await expect(page.locator('html')).toHaveAttribute('lang', locale)
      await expect(page.locator('main h1')).toBeAttached()
      await expect(page.locator('main [data-slot=card], main table').first()).toBeVisible()
      for (const width of [320, 667, 768, 1024]) {
        await page.setViewportSize({ width, height: 640 })
        // The header bar takes the actions over from some width on, one render later.
        await page.waitForTimeout(100)
        note(`${path}, ${locale}, ${width} px`, [...await tooWide(page), ...await squeezed(page)])
      }
    }
  }
  expect(problems).toEqual({})

  // The labels of deploys read left to right and stay inside the chart, in Arabic too.
  await withDeploys(page)
  for (const locale of ['en', 'ar']) {
    await page.evaluate((code) => window.localStorage.setItem('supermetry.locale', code), locale)
    for (const path of [base, `${base}/releases/${b}`]) {
      for (const width of [320, 1280]) {
        await page.setViewportSize({ width, height: 640 })
        await page.goto(path)
        const chart = page.locator('main [role=img]').filter({ has: page.locator('.recharts-label') })
        await expect(chart.locator('.recharts-label')).toHaveCount(4)
        expect(await deployLabels(chart), `${path}, ${locale}, ${width} px`).toEqual({ texts: ['12.4.0-rc.1', '1.2.3', '2.0.0', '12.5.0+c0f…'], problems: [] })
        // One grid line for each number, not only the first and the last.
        expect(await chart.locator('.recharts-cartesian-grid-horizontal line').count(), `grid on ${path}, ${locale}, ${width} px`).toBeGreaterThan(2)
        if (width !== 320) continue
        await chart.hover({ position: { x: 150, y: 100 } })
        const tooltip = chart.locator('.recharts-tooltip-wrapper')
        await expect(tooltip).toContainText('90.0%')
        await expect.poll(() => tooltip.evaluate((box) => box.getBoundingClientRect().right <= document.documentElement.clientWidth), { message: `tooltip on ${path}, ${locale}` }).toBe(true)
      }
    }
  }
})

test('realtime, goals and replays fit a 320 px window while an update waits, in English and German', async ({ page, owner }) => {
  await withWaitingUpdate(page)
  const site = `/app/${owner.orgSlug}/${owner.siteSlug}`
  await owner.login(page, site)
  const problems: Record<string, string[]> = {}
  for (const locale of ['en', 'de']) {
    await page.evaluate((code) => window.localStorage.setItem('supermetry.locale', code), locale)
    for (const [path, ready] of [['realtime', page.getByRole('tablist')], ['goals', page.locator('main table')], ['replays', page.locator('#replay-search')]] as const) {
      await page.goto(`${site}/${path}`)
      await expect(page.locator('html')).toHaveAttribute('lang', locale)
      await expect(ready).toBeVisible()
      await expect(page.locator('header.sticky a[href="/app/admin/update"]')).toBeVisible()
      const found = await tooWide(page)
      if (found.length) problems[`${path}, ${locale}`] = found
      if (path === 'goals') continue
      await page.evaluate(() => { document.documentElement.style.fontSize = '200%' })
      await page.waitForTimeout(100)
      const large = await tooWide(page)
      if (large.length) problems[`${path}, ${locale}, text 200%`] = large
    }
  }
  expect(problems).toEqual({})
})

test('the audit logs fit a 320 px window with the user of each entry in every language', async ({ page, owner }) => {
  test.setTimeout(300_000)
  const actors = [
    { kind: 'user', name: 'Maximiliane Oberschmidt-Hohenstein', email: 'maximiliane.oberschmidt-hohenstein@accounting.example.test' },
    { kind: 'not_member' }, { kind: 'deleted_user' }, { kind: 'admin_api_key' }, { kind: 'unknown' }, { kind: 'system' }, { kind: 'system_or_deleted_api_key' },
    { kind: 'api_key', name: 'Nightly_export_of_the_accounting_department', prefix: 'abcd1234' },
  ]
  const path = `/app/${owner.orgSlug}/settings/audit`
  await page.route('**/api/private/orgs/*/audit*', (route) => route.fulfill({ json: { next_cursor: null, data: actors.map((actor, i) => ({
    id: 100 - i, actor_user_id: 7, actor, action: 'site.replay_settings_changed', target_type: 'site', target_id: 7, created_at: '2026-12-25T20:15:00Z',
    metadata: { impersonated_by: i ? undefined : 1, changes: [{ setting: 'mask', old: false, new: true }, { setting: 'triggers.url_patterns', old: [], new: Array.from({ length: 900 }, (_, n) => `/a-long-path-without-a-break-in-it/${n}`) }] },
  })) } }))
  await owner.login(page, path)
  await inEveryLanguage(page, path, 'tbody tr', async () => {
    const hidden = await page.locator('tbody td').evaluateAll((cells) => cells
      .filter((cell) => { const box = cell.getBoundingClientRect(); return box.left < 0 || box.right > document.documentElement.clientWidth || cell.scrollWidth > cell.clientWidth })
      .map((cell) => cell.textContent ?? ''))
    return [...await tooWide(page), ...hidden]
  })
  await page.route('**/api/private/admin/audit*', (route) => route.fulfill({ json: { next_cursor: null, data: actors.map((actor, i) => ({
    id: 100 - i, actor_user_id: 7, actor, action: 'instance.two_factor_exemption.updated', target_type: 'organization', target_id: 1234567, created_at: '2026-12-25T20:15:00Z', metadata: {},
  })) } }))
  await inEveryLanguage(page, '/app/admin/audit', 'main li', async () => {
    const hidden = await page.locator('main li').evaluateAll((rows) => rows.filter((row) => row.scrollWidth > row.clientWidth).map((row) => row.textContent ?? ''))
    return [...await tooWide(page), ...hidden]
  })
})
