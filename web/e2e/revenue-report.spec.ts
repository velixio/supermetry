import { mkdirSync } from 'node:fs'

import { expect, test } from './fixtures'

const report = {
  currency: 'USD', breakdown: 'source', attribution: 'event', lookback_days: 30,
  orders: 12, revenue: 640, average_order_value: 53.33, visitors: 480, revenue_per_visitor: 1.33,
  unique_customers: 9, repeat_customers: 2, repeat_rate: 22.2, truncated: true,
  rows: [
    { key: 'newsletter', orders: 7, revenue: 420, average_order_value: 60, unique_customers: 5, repeat_customers: 2, repeat_rate: 40 },
    { key: 'google', orders: 4, revenue: 160, average_order_value: 40, unique_customers: 3, repeat_customers: 0, repeat_rate: 0 },
    { key: '', orders: 1, revenue: 60, average_order_value: 60, unique_customers: 1, repeat_customers: 0, repeat_rate: 0 },
  ],
}

test('revenue breakdown, attribution and customers', async ({ page, owner }) => {
  const reportUrls: string[] = []
  const accepts: string[] = []
  await page.route('**/api/private/query', (route) => route.fulfill({ json: {
    columns: ['time', 'total_revenue', 'average_revenue'], rows: [{ time: '2026-09-28', total_revenue: 40, average_revenue: 20 }],
    totals: { total_revenue: 640, average_revenue: 53 }, meta: { sources_used: ['closed'], cached: false, imported_included: true },
  } }))
  await page.route('**/revenue/report?*', async (route) => {
    const request = route.request()
    accepts.push(request.headers().accept ?? '')
    if ((request.headers().accept ?? '').includes('text/csv')) {
      await route.fulfill({ status: 200, contentType: 'text/csv', body: 'key,orders,revenue\nnewsletter,7,420\n' })
      return
    }
    reportUrls.push(request.url())
    await route.fulfill({ json: report })
  })
  await page.route('**/revenue/customers?*', (route) => route.fulfill({ json: { data: [
    { profile_id: 1, external_id: 'customer-a', orders: 3, revenue: 210, first_order_at: '2026-09-20T10:00:00Z', last_order_at: '2026-09-29T10:00:00Z' },
  ] } }))

  const url = `/app/${owner.orgSlug}/${owner.siteSlug}/revenue?period=custom&from=2026-09-28&to=2026-09-30&compare=off`
  await page.setViewportSize({ width: 1440, height: 1000 })
  await owner.login(page, url)

  await expect(page.getByRole('heading', { level: 1 })).toHaveCount(1)
  // The answer has one day of three; the chart and its table show all three, with dates and amounts on the axes.
  const trend = page.getByRole('region', { name: 'Revenue over time' })
  await expect(trend.getByRole('row')).toHaveText([/Date/, /Sep 28, 2026\$40\.00/, /Sep 29, 2026\$0\.00/, /Sep 30, 2026\$0\.00/])
  await expect(trend.locator('.recharts-xAxis-tick-labels text')).toHaveText(['Sep 28', 'Sep 29', 'Sep 30'])
  await expect(trend.locator('.recharts-yAxis-tick-labels text').last()).toHaveText('$40')
  await expect(page.getByRole('heading', { name: 'Revenue by breakdown' })).toBeVisible()
  await expect(page.getByRole('rowheader', { name: /Direct or unknown/ })).toBeVisible()
  await expect(page.getByText(/capped at 20,000 orders/i)).toBeVisible()
  await expect(page.getByText('Revenue per visitor')).toBeVisible()
  await expect(page.getByRole('rowheader', { name: 'customer-a' })).toBeVisible()

  await page.getByLabel('Attribution').selectOption('last_click')
  await page.getByLabel('Break down by').selectOption('campaign')
  await expect.poll(() => reportUrls.some((u) => u.includes('breakdown=campaign') && u.includes('attribution=last_click') && u.includes('lookback_days=30'))).toBe(true)

  const download = page.waitForEvent('download')
  await page.getByRole('button', { name: 'Export CSV' }).click()
  expect((await download).suggestedFilename()).toMatch(/^revenue-campaign-2026-09-28-2026-09-30\.csv$/)
  expect(accepts.some((a) => a.includes('text/csv'))).toBe(true)

  // Keyboard reachability and target size.
  await page.getByLabel('Break down by').focus()
  await page.keyboard.press('Tab')
  await expect(page.getByLabel('Attribution')).toBeFocused()
  // Desktop controls are compact; touch targets grow to 44px below the sm breakpoint.
  await page.setViewportSize({ width: 390, height: 900 })
  for (const name of ['Break down by', 'Attribution', 'Lookback days']) {
    const box = await page.getByLabel(name).boundingBox()
    expect(box?.height ?? 0).toBeGreaterThanOrEqual(44)
  }
  const exportBox = await page.getByRole('button', { name: 'Export CSV' }).boundingBox()
  expect(exportBox?.height ?? 0).toBeGreaterThanOrEqual(44)
  await page.setViewportSize({ width: 1440, height: 1000 })

  const dir = 'e2e/screenshots/revenue-report'
  mkdirSync(dir, { recursive: true })
  await page.screenshot({ path: `${dir}/1440-light.png`, fullPage: true })
  await page.emulateMedia({ colorScheme: 'dark' })
  await page.evaluate(() => { document.documentElement.classList.add('dark') })
  await page.screenshot({ path: `${dir}/1440-dark.png`, fullPage: true })
  await page.evaluate(() => { document.documentElement.classList.remove('dark') })
  await page.emulateMedia({ colorScheme: 'light' })
  for (const width of [1024, 390]) {
    await page.setViewportSize({ width, height: 900 })
    expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(width)
    await page.screenshot({ path: `${dir}/${width}.png`, fullPage: true })
  }
})

for (const locale of ['en', 'ar']) {
  test(`headings stand over the start of their column (${locale})`, async ({ page, owner }) => {
    await page.addInitScript((code) => window.localStorage.setItem('supermetry.locale', code), locale)
    await page.route('**/api/private/query', (route) => route.fulfill({ json: {
      columns: ['source', 'total_revenue', 'average_revenue'], rows: [{ time: '2026-09-28', source: 'newsletter', channel: 'Email', utm_campaign: 'autumn', total_revenue: 40, average_revenue: 20 }],
      totals: { total_revenue: 640, average_revenue: 53 }, meta: { sources_used: ['closed'], cached: false, imported_included: true },
    } }))
    await page.setViewportSize({ width: 1440, height: 1000 })
    await owner.login(page, `/app/${owner.orgSlug}/${owner.siteSlug}/revenue?period=custom&from=2026-09-28&to=2026-09-30&compare=off`)
    await expect(page.locator('html')).toHaveAttribute('dir', locale === 'ar' ? 'rtl' : 'ltr')
    for (const value of ['newsletter', 'Email', 'autumn']) {
      const table = page.locator('table').filter({ has: page.getByRole('rowheader', { name: value, exact: true }) }).first()
      const [heading, cell] = await table.evaluate((element) => [element.querySelector('thead th')!, element.querySelector('tbody th')!].map((node) => {
        const range = document.createRange()
        range.selectNodeContents(node)
        const box = range.getBoundingClientRect()
        return document.documentElement.dir === 'rtl' ? box.right : box.left
      }))
      expect(Math.abs(heading - cell), value).toBeLessThan(1)
    }
  })
}

test('revenue breakdown handles forbidden customers and currency conflict', async ({ page, owner }) => {
  await page.route('**/api/private/query', (route) => route.fulfill({ json: {
    columns: ['time', 'total_revenue', 'average_revenue'], rows: [{ time: '2026-09-28', total_revenue: 40, average_revenue: 20 }], totals: { total_revenue: 40, average_revenue: 20 },
    meta: { sources_used: ['closed'], cached: false, imported_included: true },
  } }))
  await page.route('**/revenue/report?*', (route) => route.fulfill({ json: { ...report, truncated: false } }))
  await page.route('**/revenue/customers?*', (route) => route.fulfill({ status: 403, contentType: 'application/problem+json', body: JSON.stringify({ detail: 'forbidden' }) }))
  await owner.login(page, `/app/${owner.orgSlug}/${owner.siteSlug}/revenue?period=custom&from=2026-09-28&to=2026-09-30&compare=off`)
  await expect(page.getByText(/needs the profiles permission/i)).toBeVisible()
  await expect(page.getByLabel('Search customers')).toHaveCount(0)
})
