import { expect, test } from './fixtures'

test('a shared dashboard renders read-only', async ({ page, owner }) => {
  await page.setViewportSize({ width: 1440, height: 1000 })
  await page.emulateMedia({ colorScheme: 'light' })
  await page.goto(`/share/${owner.shareSlug}`)
  await expect(page.getByRole('heading', { name: 'Shared dashboard' })).toBeVisible()
  await expect(page.getByRole('region', { name: 'Analytics summary' })).toBeVisible()
  await expect(page.getByRole('region', { name: 'Analytics summary' }).getByText('Visitors', { exact: true })).toBeVisible()
  await expect(page.getByRole('heading', { name: 'Pages' })).toBeVisible()
  await expect(page.getByRole('heading', { name: 'Sources' })).toBeVisible()
  await expect(page.locator('section[aria-busy="false"]')).toHaveCount(9)
  await expect(page.getByRole('button')).toHaveCount(0)
  await expect(page.locator('body')).not.toHaveCSS('overflow-x', 'scroll')
  await page.evaluate(() => window.scrollTo(0, 0))
  await page.screenshot({ path: 'e2e/screenshots/shares/desktop-light-1440.png', fullPage: true })

  await page.emulateMedia({ colorScheme: 'dark' })
  await page.reload()
  await expect(page.getByRole('heading', { name: 'Shared dashboard' })).toBeVisible()
  await expect(page.locator('section[aria-busy="false"]')).toHaveCount(9)
  await page.screenshot({ path: 'e2e/screenshots/shares/desktop-dark-1440.png', fullPage: true })

  for (const [name, width, height] of [['tablet', 1024, 900], ['mobile', 390, 844]] as const) {
    await page.setViewportSize({ width, height })
    await page.reload()
    await expect(page.getByRole('heading', { name: 'Shared dashboard' })).toBeVisible()
    await expect(page.locator('section[aria-busy="false"]')).toHaveCount(9)
    const overflow = await page.evaluate(() => document.documentElement.scrollWidth > document.documentElement.clientWidth)
    expect(overflow).toBe(false)
    await page.screenshot({ path: `e2e/screenshots/shares/${name}-dark-${width}.png`, fullPage: true })
  }
})

test('a shared dashboard with a long time zone fits a 320 px window', async ({ page, owner }) => {
  await page.setViewportSize({ width: 320, height: 800 })
  await page.route('**/api/private/share/*/stats/summary', async (route) => {
    const response = await route.fetch()
    await route.fulfill({ response, json: { ...await response.json() as object, timezone: 'America/Argentina/Buenos_Aires', date: { mode: 'fixed', from: '2026-09-28', to: '2026-10-30' } } })
  })
  await page.goto(`/share/${owner.shareSlug}`)
  for (const locale of ['en', 'ar', 'de', 'fr', 'ru']) {
    await page.evaluate((code) => window.localStorage.setItem('supermetry.locale', code), locale)
    await page.reload()
    await expect(page.locator('html')).toHaveAttribute('lang', locale)
    await expect(page.getByText('America/Argentina/Buenos_Aires')).toBeVisible()
    expect(await page.evaluate(() => document.documentElement.scrollWidth), locale).toBeLessThanOrEqual(320)
    const header = await page.locator('header').evaluate((element) => element.scrollWidth - element.clientWidth)
    expect(header, `header, ${locale}`).toBeLessThanOrEqual(0)
    // Each word of the name is on one line.
    const broken = await page.getByText('America/Argentina/Buenos_Aires').evaluate((element) => {
      const nodes: Text[] = []
      const walker = document.createTreeWalker(element, NodeFilter.SHOW_TEXT)
      while (walker.nextNode()) nodes.push(walker.currentNode as Text)
      return nodes.flatMap((node) => [...node.data.matchAll(/America|Argentina|Buenos|Aires/g)].filter((word) => {
        const range = document.createRange()
        range.setStart(node, word.index)
        range.setEnd(node, word.index + word[0].length)
        return new Set([...range.getClientRects()].map((box) => Math.round(box.top))).size > 1
      }).map(([word]) => word))
    })
    expect(broken, `broken words, ${locale}`).toEqual([])
  }
})

test('the chart of a shared dashboard shows a long range and fits a 320 px window', async ({ page, owner }) => {
  let rows: { time: string; visitors: number; pageviews: number }[] = []
  await page.route('**/api/private/share/*/query', async (route) => {
    // The other sections are empty: real answers for six page loads would use up what the server allows a share.
    const chart = (route.request().postDataJSON() as { section: string }).section === 'chart'
    await route.fulfill({ json: { totals: {}, columns: ['time', 'visitors', 'pageviews'], rows: chart ? rows : [], meta: { sources_used: [], cached: false, imported_included: false } } })
  })
  const series = (count: number, time: (i: number) => Date, length: number) => Array.from({ length: count }, (_, i) => ({ time: time(i).toISOString().slice(0, length), visitors: 1_000_000 + i, pageviews: 2_000_000 + 1000 * i }))
  for (const [name, wanted] of [
    ['hours', series(48, (i) => new Date(Date.UTC(2026, 9, 11, i)), 19)],
    ['days', series(92, (i) => new Date(Date.UTC(2026, 6, 13 + i)), 10)],
    ['months', series(13, (i) => new Date(Date.UTC(2025, 9 + i, 1)), 10)],
  ] as const) {
    rows = wanted
    for (const width of [320, 1440]) {
      await page.setViewportSize({ width, height: 900 })
      await page.goto(`/share/${owner.shareSlug}`)
      const chart = page.getByRole('figure')
      // Only the months reach until today: their last one is not over and gets dashed lines of its own.
      await expect(chart.locator('.recharts-line-curve')).toHaveCount(name === 'months' ? 3 : 1)
      await expect(chart.getByText('Period so far', { exact: true })).toHaveCount(name === 'months' ? 1 : 0)
      await expect(chart.locator('tbody tr')).toHaveCount(wanted.length)
      const ticks = chart.locator('.recharts-xAxis-tick-labels .recharts-cartesian-axis-tick-value')
      await expect(ticks.nth(1)).toBeVisible()
      const labels = await ticks.evaluateAll((all) => all.map((label) => { const { left, right } = label.getBoundingClientRect(); return { left, right } }))
      labels.slice(1).forEach((label, i) => expect(label.left - labels[i]!.right, `labels of ${name} at ${width} px`).toBeGreaterThan(4))
      expect(await page.evaluate(() => document.documentElement.scrollWidth - document.documentElement.clientWidth), `${name} at ${width} px`).toBe(0)
    }
  }
})

test('a shared dashboard waits when it gets too many requests, and then loads by itself', async ({ page, owner }) => {
  let refused = 0
  const open = new Set<string>()
  const refuse = (retryAfter: string) => ({ status: 429, headers: { 'Retry-After': retryAfter }, contentType: 'application/problem+json', body: JSON.stringify({ title: 'Rate limit exceeded', status: 429, detail: 'retry after the indicated delay' }) })
  await page.route(/\/api\/private\/share\/[^/]+\/(stats\/summary|query)$/, async (route) => {
    const what = route.request().method() === 'GET' ? 'summary' : (route.request().postDataJSON() as { section: string }).section
    if (open.has(what)) return route.continue()
    open.add(what)
    refused += 1
    return route.fulfill(refuse(what === 'summary' ? '2' : '3'))
  })
  await page.setViewportSize({ width: 320, height: 800 })
  await page.goto(`/share/${owner.shareSlug}`)
  await expect(page.getByRole('heading', { name: 'Too many requests' })).toBeVisible()
  await expect(page.getByRole('status')).toContainText('The missing parts load by themselves')
  await expect(page.getByRole('status')).toBeEmpty({ timeout: 10_000 })
  await expect(page.locator('section[aria-busy="true"]')).toHaveCount(0)
  await expect(page.getByRole('heading', { name: 'Shared dashboard' })).toBeVisible()
  expect(refused).toBeGreaterThan(2)
  expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(320)
})

test('a shared dashboard whose link ends while it waits says so', async ({ page, owner }) => {
  const asked = new Map<string, number>()
  await page.route(/\/api\/private\/share\/[^/]+\/(stats\/summary|query)$/, async (route) => {
    const summary = route.request().method() === 'GET'
    const what = summary ? 'summary' : (route.request().postDataJSON() as { section: string }).section
    const times = (asked.get(what) ?? 0) + 1
    asked.set(what, times)
    if (summary && times === 1) return route.continue()
    const status = !summary && times === 1 ? 429 : 404
    return route.fulfill({ status, headers: { 'Retry-After': '2' }, contentType: 'application/problem+json', body: JSON.stringify({ status, detail: 'resource not found' }) })
  })
  await page.goto(`/share/${owner.shareSlug}`)
  await expect(page.getByRole('status')).toContainText('The missing parts load by themselves')
  await expect(page.getByRole('heading', { name: 'Link unavailable' })).toBeVisible({ timeout: 10_000 })
  expect(asked.get('summary')).toBe(2)
})

test('the notes about older activity and grouped names fit a 320 px window', async ({ page, owner }) => {
  const meta = { sources_used: [], cached: false, imported_included: false, cohort_available_from: '2026-10-03', names_grouped: true }
  await page.setViewportSize({ width: 320, height: 800 })
  await page.route('**/api/private/share/*/query', async (route) => {
    const { section } = route.request().postDataJSON() as { section: string }
    if (section === 'goals') {
      await route.fulfill({ status: 400, contentType: 'application/problem+json', json: { type: 'about:blank', title: 'Bad request', status: 400, detail: 'a goal was changed', code: 'goals_changed', params: { date: '2026-10-03' }, available_from: '2026-10-03' } })
      return
    }
    await route.fulfill({ json: { totals: {}, columns: ['page', 'visitors'], rows: section === 'pages' ? [{ page: 'Other', visitors: 3 }] : [], meta: section === 'pages' ? meta : { ...meta, names_grouped: undefined } } })
  })
  await page.goto(`/share/${owner.shareSlug}`)
  await expect(page.getByText(/^Some activity from before Oct 3, 2026 is no longer kept\./)).toHaveCount(1)
  await expect(page.getByText(/^On days without details, names with few visitors/)).toHaveCount(1)
  await expect(page.getByText(/^A goal was added, changed or deleted .* Oct 3, 2026 or later\.$/)).toBeVisible()
  for (const locale of ['en', 'ar', 'de', 'ru']) {
    await page.evaluate((code) => window.localStorage.setItem('supermetry.locale', code), locale)
    await page.reload()
    await expect(page.locator('html')).toHaveAttribute('lang', locale)
    await expect(page.locator('section[aria-busy="false"]')).toHaveCount(9)
    expect(await page.evaluate(() => document.documentElement.scrollWidth), locale).toBeLessThanOrEqual(320)
    await page.screenshot({ path: `e2e/screenshots/shares/notes-${locale}-320.png`, fullPage: true })
  }
})
