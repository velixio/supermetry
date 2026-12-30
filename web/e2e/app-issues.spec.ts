import type { APIRequestContext, Page } from '@playwright/test'

import { blocking, describeViolations, runAxe } from './axe'
import { expect, test, type Owner } from './fixtures'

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
  const first = page.locator('tbody tr').first()
  await expect(first).toContainText('RangeError')
  await page.getByRole('button', { name: 'Last seen', exact: true }).click()
  await expect(page).toHaveURL(/sort=last_seen_asc/)
  await expect(first).toContainText('TypeError')
  await expect(page.getByRole('button', { name: 'Last seen', exact: true })).toBeFocused()
  await page.goBack()
  await expect(first).toContainText('RangeError')
  await page.goto(issues)
  await expect(first).toContainText('TypeError')
  await page.getByRole('button', { name: 'Last seen', exact: true }).click()
  await expect(first).toContainText('RangeError')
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

  const order = page.getByRole('combobox', { name: 'Order', exact: true })
  await order.focus()
  await order.selectOption('oldest')
  await expect(page).toHaveURL(/eventOrder=oldest/)
  await expect(order).toBeFocused()
  await expect(order).toBeInViewport()
  await page.reload()
  await expect(order).toHaveValue('oldest')
  await order.selectOption('newest')
  await expect(page).toHaveURL(/eventOrder=newest/)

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

/** Opens the issue page of the first error of a new app project. */
async function openNewIssue(page: Page, owner: Owner, name: string, timezone = 'UTC', error: Record<string, unknown> = {}) {
  await owner.login(page, `/app/${owner.orgSlug}/sites`)
  const created = await page.request.post('/api/private/sites', { headers: owner.apiHeaders, data: { name: name, kind: 'app', timezone, retention_days: 365 } })
  expect(created.status(), await created.text()).toBe(201)
  const site = await created.json()
  const { public_key: publicKey } = await (await page.request.post(`/api/private/sites/${site.id}/app/dsn-keys`, { headers: owner.apiHeaders, data: { label: 'e2e', allowed_origins: [] } })).json()
  const intake = await page.request.post(`/api/${site.id}/envelope/?sentry_key=${publicKey}`, { headers: { 'Content-Type': 'application/x-sentry-envelope' }, data: errorEnvelope(1, error) })
  expect(intake.status(), await intake.text()).toBe(200)
  await expect(async () => {
    await page.goto(`/app/${owner.orgSlug}/${site.slug}/issues`)
    await expect(page.getByRole('link', { name: /TypeError/ })).toBeVisible({ timeout: 2_000 })
  }).toPass({ timeout: 30_000 })
  await page.getByRole('link', { name: /TypeError/ }).click()
  return site as { id: number }
}

test('app project: an event and its breadcrumbs show the time of the project, not of the server', async ({ page, owner }) => {
  const timezone = 'Asia/Kathmandu' // 5 hours 45 minutes ahead of UTC: hardly the zone of a test server.
  const at = Math.floor(Date.now() / 1000) - 60
  const site = await openNewIssue(page, owner, 'Zone app', timezone, { timestamp: at, breadcrumbs: [{ timestamp: at - 2, category: 'http', message: 'POST /cart' }] })
  const displayed = (seconds: number) => new Intl.DateTimeFormat('en-US', { timeZone: timezone, dateStyle: 'medium', timeStyle: 'medium' }).format(seconds * 1000)
  const local = (seconds: number) => new Intl.DateTimeFormat('sv-SE', { timeZone: timezone, dateStyle: 'short', timeStyle: 'medium' }).format(seconds * 1000)

  // What the server really sends: the right moment, written in another zone than the project's.
  const answer = await (await page.request.get(`/api/private/sites/${site.id}/app/events/${'1'.padStart(32, '0')}`, { headers: owner.apiHeaders })).json() as { ts: string }
  expect(new Date(answer.ts).getTime()).toBe(at * 1000)
  expect(answer.ts.slice(0, 19).replace('T', ' ')).not.toBe(local(at))

  await expect(page.getByRole('list', { name: 'Events', exact: true }).getByRole('button').first()).toContainText(displayed(at))
  await page.getByRole('link', { name: 'Full event detail' }).click()
  await expect(page.getByText(displayed(at))).toBeVisible()
  await expect(page.getByRole('list', { name: 'Breadcrumbs' })).toContainText(local(at - 2).slice(11))
})

test('app project: the days and times of an issue are those of the project', async ({ page, owner }) => {
  const timezone = 'Asia/Kathmandu'
  // 18:20 UTC yesterday is 00:05 today in Kathmandu, but still yesterday in India and every zone west of it.
  const at = Math.floor(Date.now() / 86_400_000) * 86_400 - 340 * 60
  const site = await openNewIssue(page, owner, 'Issue days app', timezone, { timestamp: at })
  const local = (moment: number | string) => new Intl.DateTimeFormat('sv-SE', { timeZone: timezone, dateStyle: 'short', timeStyle: 'medium' }).format(new Date(moment))
  const today = new Intl.DateTimeFormat('en-US', { timeZone: timezone, dateStyle: 'medium' }).format(at * 1000)
  const displayed = (moment: string) => new Intl.DateTimeFormat('en-US', { timeZone: timezone, dateStyle: 'medium', timeStyle: 'short' }).format(new Date(moment))

  const { issues } = await (await page.request.get(`/api/private/sites/${site.id}/app/issues?period=7d`, { headers: owner.apiHeaders })).json() as { issues: { id: number; first_seen: string }[] }
  expect(new Date(issues[0]!.first_seen).getTime()).toBe(at * 1000)
  expect(issues[0]!.first_seen.slice(0, 10)).not.toBe(local(at * 1000).slice(0, 10))
  await expect(page.locator('main')).toContainText(`first ${today}, last ${today}`)

  const comment = await page.request.post(`/api/private/sites/${site.id}/app/issues/${issues[0]!.id}/comments`, { headers: owner.apiHeaders, data: { body: 'Looking at it' } })
  expect(comment.ok(), await comment.text()).toBe(true)
  const { created_at: written } = await comment.json() as { created_at: string }
  await page.reload()
  await expect(page.getByRole('listitem').filter({ hasText: 'Looking at it' })).toContainText(displayed(written))
  await expect(page.getByRole('list', { name: 'Activity timeline' }).getByRole('listitem').filter({ hasText: 'commented' })).toContainText(displayed(written))

  await page.getByRole('link', { name: 'Issues', exact: true }).first().click()
  const times = page.getByRole('row').filter({ hasText: 'TypeError' }).locator('time')
  await expect(times).toHaveCount(2)
  for (const time of await times.all()) {
    await expect(time).toHaveAttribute('title', new RegExp(today + '.*Asia/Kathmandu'))
    expect(Date.parse((await time.getAttribute('datetime'))!)).toBe(at * 1000)
  }
})

test('app project: a double click archives an issue once, and the keyboard keeps its place', async ({ page, owner }) => {
  await page.setViewportSize({ width: 1280, height: 800 })
  await openNewIssue(page, owner, 'Double click app')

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

for (const pointer of ['mouse', 'touch'] as const) {
  test(`app project: a double click with the ${pointer} counts once while the browser and the server are slow`, async ({ browser, owner }) => {
    const context = await browser.newContext({ hasTouch: pointer === 'touch', viewport: { width: 1280, height: 800 } })
    const page = await context.newPage()
    await openNewIssue(page, owner, `Slow ${pointer} app`)
    const changes: unknown[] = []
    await page.route(/\/app\/issues\/\d+$/, async (route) => {
      if (route.request().method() !== 'PATCH') return route.continue()
      changes.push(route.request().postDataJSON())
      await new Promise((resolve) => setTimeout(resolve, 2_000))
      await route.continue()
    })
    // The page shows the new button and then hangs, so the second click waits much longer than a double click takes.
    await page.evaluate(() => {
      const clicks: { detail: number; at: number; handled: number; text: string }[] = []
      Object.assign(window, { clicks })
      document.addEventListener('click', (event) => {
        clicks.push({ detail: event.detail, at: event.timeStamp, handled: performance.now(), text: (event.target as Element).textContent ?? '' })
      }, true)
      new MutationObserver((_changes, observer) => {
        if (![...document.querySelectorAll('button')].some((button) => button.textContent === 'Unarchive')) return
        observer.disconnect()
        requestAnimationFrame(() => setTimeout(() => { const until = performance.now() + 1_500; while (performance.now() < until) { /* hang */ } }))
      }).observe(document.body, { childList: true, subtree: true })
    })
    const box = (await page.getByRole('button', { name: 'Archive until escalating' }).boundingBox())!
    const at = { x: Math.round(box.x + box.width / 2), y: Math.round(box.y + box.height / 2) }
    // Sent without waiting for the page, as a hand does.
    const input = await context.newCDPSession(page)
    const click = (count: number) => pointer === 'mouse'
      ? [input.send('Input.dispatchMouseEvent', { type: 'mousePressed', ...at, button: 'left', clickCount: count }), input.send('Input.dispatchMouseEvent', { type: 'mouseReleased', ...at, button: 'left', clickCount: count })]
      : [input.send('Input.dispatchTouchEvent', { type: 'touchStart', touchPoints: [at] }), input.send('Input.dispatchTouchEvent', { type: 'touchEnd', touchPoints: [] })]
    const sent = click(1)
    await new Promise((resolve) => setTimeout(resolve, 250))
    await Promise.all([...sent, ...click(2)])
    await page.waitForTimeout(3_000)

    const clicks = await page.evaluate(() => (window as unknown as { clicks: { detail: number; at: number; handled: number; text: string }[] }).clicks)
    // The second click did reach the new button, and late.
    expect(clicks.map((one) => one.text), JSON.stringify(clicks)).toEqual(['Archive until escalating', 'Unarchive'])
    expect(clicks[1].handled - clicks[0].handled, JSON.stringify(clicks)).toBeGreaterThan(1_000)
    if (process.env.SHOW_CLICKS) console.log(pointer, JSON.stringify(clicks))
    expect(changes).toEqual([{ archive: true }])
    await expect(page.getByRole('button', { name: 'Unarchive' })).toBeVisible()
    await context.close()
  })
}
