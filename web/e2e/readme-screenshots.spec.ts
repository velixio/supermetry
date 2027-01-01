import { execFileSync } from 'node:child_process'
import { createHash } from 'node:crypto'
import { mkdirSync, writeFileSync } from 'node:fs'
import path from 'node:path'

import type { Page } from '@playwright/test'

import { expect, test, type Owner } from './fixtures'
import { setTheme } from './theme'

// The pictures of the README (docs/assets/readme). Runs only on request, never in CI:
//   SUPERMETRY_README_SCREENSHOT_DIR=/some/folder bunx playwright test e2e/readme-screenshots.spec.ts --project=chromium
// It takes about 15 minutes, because it waits for live visits and for the daily totals of the errors.
// The website data is the built-in demo project, with invented Web Vitals; the errors below are invented too and
// sent as a Sentry SDK sends them.
const directory = process.env.SUPERMETRY_README_SCREENSHOT_DIR ?? ''

// Skip at file scope so the owner fixture (which signs in) is never set up for an opt-out run.
test.skip(!directory, 'set SUPERMETRY_README_SCREENSHOT_DIR to make the pictures of the README')

/** A time zone where it is evening now, so that the last day of the charts is almost complete. */
const localHour = (zone: string) => Number(new Intl.DateTimeFormat('en-US', { timeZone: zone, hour: 'numeric', hourCycle: 'h23' }).format())
const timezone = ['UTC', 'America/New_York', 'America/Los_Angeles', 'Pacific/Honolulu', 'Pacific/Auckland', 'Asia/Tokyo', 'Asia/Dhaka', 'Asia/Dubai']
  .reduce((best, zone) => Math.abs(localHour(zone) - 20) < Math.abs(localHour(best) - 20) ? zone : best)
test.use({ viewport: { width: 1440, height: 900 }, deviceScaleFactor: 2, timezoneId: timezone, locale: 'en-US' })

/** Sources of the demo project that could look like press or community coverage; the pictures leave them out. */
const coverage = /techcrunch|ycombinator|hacker ?news|product ?hunt|medium\.com|hashnode|dev\.to|lobste|indie ?hackers/i

/** What no picture may show: press and community names, email addresses, IP addresses, a failed live view. */
const unwanted = /techcrunch|hacker news|ycombinator|product ?hunt|hashnode|dev\.to|lobste|indie ?hackers|[\w.+-]+@[\w-]+\.[a-z]{2,}|\b\d{1,3}(?:\.\d{1,3}){3}\b|updates unavailable/i

/** The texts of one row of a report; an object that holds a list of rows is not a row. */
function rowTexts(row: unknown): string[] {
  if (typeof row === 'string') return [row]
  if (!row || typeof row !== 'object') return []
  const values = Object.values(row)
  return values.some((value) => Array.isArray(value) && value.some((item) => item && typeof item === 'object')) ? [] : values.flatMap(rowTexts)
}

function withoutCoverage(value: unknown): unknown {
  if (Array.isArray(value)) return value.filter((row) => !(row && typeof row === 'object' && rowTexts(row).some((text) => text === 'Medium' || coverage.test(text)))).map(withoutCoverage)
  if (value && typeof value === 'object') return Object.fromEntries(Object.entries(value).map(([key, inner]) => [key, withoutCoverage(inner)]))
  return value
}

/** Gives the Web Vitals of the demo project the values of a site that is mostly fast, on several pages. */
function plausibleVitals(owner: Owner, siteId: number) {
  if (!/^supermetry_e2e_\d+$/.test(owner.schema)) throw new Error('Expected an isolated synthetic schema')
  const value = (least: number, spread: number) => `(${least} + ${spread} * power(random(), 2) * case when random() < 0.05 then 2.5 else 1 end)::int::text`
  const vitals = `kind = 1 and name_id in (select id from dict where value = 'Web Vitals')`
  const statement = `select setseed(0.4);
    with pages as (
      select array_agg(path_id order by visits desc) as ids from (
        select path_id, count(*) as visits from events
        where site_id = ${siteId} and kind = 0 and path_id not in (select id from dict where value in ('/old-pricing', '/account'))
        group by path_id order by visits desc limit 7) as top)
    update events set path_id = pages.ids[1 + floor(power(random(), 1.6) * cardinality(pages.ids))::int],
      props = jsonb_build_object('lcp', ${value(1100, 2250)}, 'cls', ${value(5, 145)}, 'inp', ${value(50, 230)}, 'fcp', ${value(700, 1400)}, 'ttfb', ${value(140, 700)})
    from pages where site_id = ${siteId} and ${vitals}`
  execFileSync('psql', [String(process.env.SUPERMETRY_TEST_DSN), '-v', 'ON_ERROR_STOP=1', '-c', statement], { env: { ...process.env, PGOPTIONS: `-c search_path=${owner.schema}` }, stdio: 'pipe' })
}

/** One error of the demo shop, `hours` ago, as the Python SDK sends it. */
function shopError(index: number, hours: number): string {
  const id = createHash('md5').update(`demo shop ${index}`).digest('hex')
  const at = Date.now() / 1000 - hours * 3600
  const frame = (filename: string, fn: string, lineno: number, before: string[], line: string, after: string[]) => ({
    filename, module: filename.replace(/\.py$/, '').replaceAll('/', '.'), function: fn, lineno, in_app: true, pre_context: before, context_line: line, post_context: after,
  })
  const event = {
    event_id: id, platform: 'python', level: 'error', release: hours < 60 ? 'shop@2.4.1' : 'shop@2.4.0', environment: 'production', timestamp: at, transaction: '/checkout',
    sdk: { name: 'sentry.python', version: '2.20.0' },
    user: { id: `customer-${index * 7 % 31}` },
    tags: { payment: index % 3 ? 'card' : 'invoice' },
    contexts: { runtime: { name: 'CPython', version: '3.13.1' }, os: { name: 'Debian', version: '13' } },
    exception: { values: [{
      type: 'AttributeError', value: "'NoneType' object has no attribute 'total'", mechanism: { type: 'flask', handled: false },
      stacktrace: { frames: [
        frame('shop/routes/checkout.py', 'checkout', 41, ['def checkout():', '    cart = load_cart(session["cart_id"])'], '    summary = order_summary(cart, request.form.get("coupon"))', ['    order = create_order(summary)', '    return redirect(url_for("orders.show", id=order.id))']),
        frame('shop/checkout/summary.py', 'order_summary', 18, ['def order_summary(cart, coupon):', '    discount = find_discount(coupon)'], '    total = cart.total - discount.total', ['    return Summary(items=cart.items, total=total)']),
      ] },
    }] },
    breadcrumbs: [
      { timestamp: at - 3, category: 'http', level: 'info', message: 'POST /cart/coupon' },
      { timestamp: at - 1, category: 'query', level: 'info', message: 'select * from coupons where code = %s' },
    ],
  }
  return [JSON.stringify({ event_id: id, sent_at: new Date().toISOString() }), JSON.stringify({ type: 'event' }), JSON.stringify(event)].join('\n') + '\n'
}

/** Sets a picture of the window on a gradient from the design tokens and writes it as WebP. */
async function frame(page: Page, studio: Page, name: string, height: number) {
  await page.mouse.move(0, 0)
  await expect.poll(() => page.locator('body').innerText(), { timeout: 120_000 }).not.toMatch(unwanted)
  const theme = await page.evaluate(() => {
    const style = getComputedStyle(document.documentElement)
    return { dark: document.documentElement.classList.contains('dark'), brand: style.getPropertyValue('--chart-1'), second: style.getPropertyValue('--chart-2'), ground: style.getPropertyValue('--background') }
  })
  const shot = (await page.screenshot({ animations: 'disabled' })).toString('base64')
  const mix = (color: string, part: number) => `color-mix(in oklab, ${color} ${part}%, ${theme.ground})`
  const window = page.viewportSize()!
  const shown = Math.round(1680 * window.height / window.width)
  await studio.setViewportSize({ width: 2000, height })
  await studio.setContent(`<body style="margin:0;height:${height}px;display:grid;place-items:center;background:
    radial-gradient(90% 90% at 12% 0%, ${mix(theme.brand, theme.dark ? 60 : 45)}, transparent 70%),
    radial-gradient(80% 90% at 100% 100%, ${mix(theme.second, theme.dark ? 30 : 25)}, transparent 70%), ${mix(theme.brand, theme.dark ? 25 : 18)}">
    <img src="data:image/png;base64,${shot}" style="width:1680px;height:${shown}px;border-radius:20px;outline:1px solid color-mix(in oklab, ${theme.brand} 25%, transparent);box-shadow:0 30px 80px rgb(0 0 0 / ${theme.dark ? 0.55 : 0.28})">`)
  await studio.waitForFunction(() => document.images[0]!.complete)
  const png = (await studio.screenshot()).toString('base64')
  const webp = await studio.evaluate(async (data) => {
    const image = new Image()
    image.src = `data:image/png;base64,${data}`
    await image.decode()
    const canvas = document.createElement('canvas')
    canvas.width = image.width
    canvas.height = image.height
    canvas.getContext('2d')!.drawImage(image, 0, 0)
    return canvas.toDataURL('image/webp', 0.88).split(',')[1]!
  }, png)
  writeFileSync(path.join(directory, `${name}.webp`), Buffer.from(webp, 'base64'))
  writeFileSync(path.join(directory, `${name}.png`), Buffer.from(png, 'base64'))
}

test('makes the pictures of the README', async ({ page, browser, owner }) => {
  test.setTimeout(1_800_000)
  mkdirSync(directory, { recursive: true })
  const studio = await (await browser.newContext({ deviceScaleFactor: 1 })).newPage()
  const headers = owner.apiHeaders
  const post = async (url: string, data: unknown) => {
    const response = await page.request.post(url, { headers, data })
    expect(response.ok(), `${url}: ${await response.text()}`).toBe(true)
    return await response.json()
  }
  const demo = await post(`/api/private/orgs/${owner.orgId}/demo`, { timezone }) as { id: number; slug: string }
  const shop = await post('/api/private/sites', { name: 'Demo shop', kind: 'app', timezone, retention_days: 365 }) as { id: number; slug: string }
  const { public_key: key } = await post(`/api/private/sites/${shop.id}/app/dsn-keys`, { label: 'Server', allowed_origins: [] }) as { public_key: string }
  // More errors towards today, since the release that made it worse.
  for (let index = 0; index < 64; index++) {
    const sent = await page.request.post(`/api/${shop.id}/envelope/?sentry_key=${key}`, { headers: { 'Content-Type': 'application/x-sentry-envelope', 'User-Agent': 'sentry.python/2.20.0' }, data: shopError(index + 1, 0.2 + 140 * (index / 64) ** 2) })
    expect(sent.ok(), await sent.text()).toBe(true)
  }
  await expect.poll(async () => (await (await page.request.get(`/api/private/sites/${demo.id}`, { headers: { ...headers, 'X-Supermetry-Org': String(owner.orgId) } })).json() as { demo_ready?: boolean }).demo_ready, { timeout: 400_000, intervals: [3_000] }).toBe(true)

  plausibleVitals(owner, demo.id)

  // The live stream never ends, so the page itself filters it, one message at a time.
  await page.context().addInitScript((pattern) => {
    const named = new RegExp(pattern, 'i')
    const clean = (value: unknown): unknown => {
      if (Array.isArray(value)) return value.filter((row) => !named.test(JSON.stringify(row))).map(clean)
      if (value && typeof value === 'object') return Object.fromEntries(Object.entries(value).map(([key, inner]) => [key, clean(inner)]))
      return value
    }
    const original = window.fetch
    window.fetch = async (...request) => {
      const response = await original(...request)
      if (!response.body || !response.headers.get('content-type')?.includes('text/event-stream')) return response
      let rest = ''
      const filter = new TransformStream<string, string>({
        transform(text, controller) {
          const messages = (rest + text).split('\n\n')
          rest = messages.pop()!
          for (const message of messages) controller.enqueue(message.replace(/^data: ?(.+)$/m, (_line, data) => `data: ${JSON.stringify(clean(JSON.parse(data)))}`) + '\n\n')
        },
      })
      const body = response.body.pipeThrough(new TextDecoderStream()).pipeThrough(filter).pipeThrough(new TextEncoderStream())
      return new Response(body, { status: response.status, headers: response.headers })
    }
  }, `${coverage.source}|"medium"`)
  await page.route((url) => url.pathname.startsWith('/api/private/') && !url.pathname.endsWith('/stream'), async (route) => {
    const response = await route.fetch().catch(() => null)
    if (!response) return route.abort().catch(() => undefined)
    if (!response.headers()['content-type']?.includes('application/json')) return route.fulfill({ response })
    await route.fulfill({ response, json: withoutCoverage(await response.json()) })
  })
  const site = `/app/${owner.orgSlug}/${demo.slug}`
  await owner.login(page, site)
  const take = async (name: string, url: string, theme: 'light' | 'dark', height = 1300) => {
    await page.goto(url)
    await expect(page.locator('main h1')).toBeAttached()
    await setTheme(page, theme)
    await page.waitForLoadState('networkidle', { timeout: 5_000 }).catch(() => undefined)
    await page.waitForTimeout(2_500)
    const pathname = new URL(page.url()).pathname
    if (pathname === site || pathname.startsWith(`${site}/`)) {
      await expect(page.locator('header output').getByText(/^[1-9]\d* live$/)).toBeVisible({ timeout: 120_000 })
    }
    await frame(page, studio, name, height)
  }
  // Whole days up to yesterday: the visits of today are still under way.
  const day = (ago: number) => new Intl.DateTimeFormat('en-CA', { timeZone: timezone }).format(Date.now() - ago * 86_400_000)
  const month = `period=custom&from=${day(30)}&to=${day(1)}`
  await take('vitals', `${site}/vitals?${month}`, 'light')

  // The demo makes live visits while somebody watches; meanwhile the server adds up the errors per day.
  const watcher = await page.context().newPage()
  await watcher.goto(`${site}/realtime`)
  await page.goto(`/app/${owner.orgSlug}/${shop.slug}/issues`)
  await expect(page.getByRole('link', { name: /AttributeError/ })).toBeVisible()
  await expect(page.getByRole('button', { name: 'Keep', exact: true })).toHaveCount(0)
  await page.getByRole('link', { name: /AttributeError/ }).click()
  await expect(page.getByRole('heading', { level: 1, name: /AttributeError/ })).toBeAttached()
  const issue = new URL(page.url()).pathname
  await expect(async () => {
    await page.goto(`${issue}?period=7d`)
    await expect(page.getByRole('img', { name: 'Daily events for this issue' }).locator('text', { hasText: /^\d\d$/ }).first()).toBeVisible({ timeout: 5_000 })
  }).toPass({ timeout: 900_000, intervals: [15_000] })
  await take('issue', `${issue}?period=7d`, 'light')
  await page.getByRole('link', { name: 'Full event detail' }).first().click()
  await expect(page.getByText('total = cart.total - discount.total').first()).toBeVisible()
  const event = new URL(page.url()).pathname
  await take('stack-trace', event, 'dark')

  await take('revenue', `${site}/revenue?${month}`, 'dark')
  // From the start page, because most visits of the other pages end there.
  // It stands next to Realtime in the README; both have a lower window, which the diagram fills.
  await page.setViewportSize({ width: 1440, height: 620 })
  await take('journeys', `${site}/journeys?${month}&path=%2F&steps=4`, 'light', 973)
  await take('realtime', `${site}/realtime`, 'dark', 973)
  await page.setViewportSize({ width: 1440, height: 900 })

  await take('hero-light', `${site}?period=30d`, 'light', 1250)
  await take('hero-dark', `${site}?period=30d`, 'dark', 1250)
})
