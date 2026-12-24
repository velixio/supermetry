import { expect, test } from './fixtures'

const response = {
  overall: {
    lcp: { p75: 2800, samples: 20, good: 0.6, needs_improvement: 0.25, poor: 0.15 },
    cls: { p75: 80, samples: 18, good: 0.8, needs_improvement: 0.15, poor: 0.05 },
    inp: { p75: 550, samples: 12, good: 0.25, needs_improvement: 0.5, poor: 0.25 },
    fcp: { p75: 1900, samples: 16, good: 0.5, needs_improvement: 0.3, poor: 0.2 },
    ttfb: { p75: 1900, samples: 14, good: 0.4, needs_improvement: 0.3, poor: 0.3 },
  },
  breakdown: [
    {
      value: 'Chrome',
      lcp: { p75: 3100, samples: 10, good: 0.5, needs_improvement: 0.3, poor: 0.2 },
      cls: { p75: 120, samples: 9, good: 0.7, needs_improvement: 0.2, poor: 0.1 },
      inp: { p75: 220, samples: 7, good: 0.4, needs_improvement: 0.4, poor: 0.2 },
      fcp: { p75: 1800, samples: 8, good: 0.6, needs_improvement: 0.3, poor: 0.1 },
      ttfb: { p75: 900, samples: 6, good: 0.5, needs_improvement: 0.3, poor: 0.2 },
    },
  ],
  timeseries: [
    { date: '2026-09-28', lcp: { p50: 2100, p75: 2700, p95: 3900, samples: 6 }, cls: { p50: 50, p75: 80, p95: 130, samples: 5 }, inp: { p50: 170, p75: 220, p95: 480, samples: 4 }, fcp: { p50: 1300, p75: 1800, p95: 2900, samples: 5 }, ttfb: { p50: 500, p75: 800, p95: 1700, samples: 5 } },
    { date: '2026-09-29', lcp: { p50: 2200, p75: 2900, p95: 4300, samples: 7 }, cls: { p50: 60, p75: 90, p95: 180, samples: 6 }, inp: { p50: 190, p75: 260, p95: 560, samples: 4 }, fcp: { p50: 1400, p75: 1900, p95: 3200, samples: 6 }, ttfb: { p50: 600, p75: 900, p95: 1900, samples: 5 } },
    { date: '2026-09-30', lcp: { p50: 1900, p75: 2400, p95: 3700, samples: 7 }, cls: { p50: 40, p75: 70, p95: 120, samples: 7 }, inp: { p50: 150, p75: 190, p95: 420, samples: 4 }, fcp: { p50: 1200, p75: 1600, p95: 2600, samples: 5 }, ttfb: { p50: 450, p75: 700, p95: 1500, samples: 4 } },
  ],
}

test('Web Vitals diagnostic breakdowns work at desktop and mobile widths', async ({ page, owner }) => {
  await page.route('**/api/private/vitals/query', async (route) => {
    const dimension = (route.request().postDataJSON() as { dimension?: string }).dimension
    const value =
      dimension === 'country'
        ? 'US'
        : dimension === 'device'
          ? 'Desktop'
          : dimension === 'page'
            ? '/'
            : 'Chrome'
    await route.fulfill({ json: { ...response, breakdown: [{ ...response.breakdown[0], value }] } })
  })

  const vitals = `/app/${owner.orgSlug}/${owner.siteSlug}/vitals?period=custom&from=2026-09-28&to=2026-09-30`
  await page.setViewportSize({ width: 1440, height: 1000 })
  await owner.login(page, vitals)

  const trend = page.getByRole('region', { name: 'Web Vitals trend' })
  await expect(trend.getByRole('img', { name: 'Largest Contentful Paint daily percentiles' })).toBeVisible()
  // The numbers of the y axis are inside the chart, one for each grid line, and "Good" has the colour of its line.
  const chart = trend.locator('svg.recharts-surface').first()
  const numbers = chart.locator('.recharts-yAxis-tick-labels text')
  await expect(numbers.first()).toHaveText('0 ms')
  const besideThePlot = async () => {
    const left = (await chart.boundingBox())!.x
    const plot = (await chart.locator('.recharts-cartesian-grid-horizontal line').first().boundingBox())!.x
    for (const number of await numbers.all()) {
      const box = (await number.boundingBox())!
      expect(box.x).toBeGreaterThanOrEqual(left)
      expect(box.x + box.width).toBeLessThanOrEqual(plot)
    }
    await expect(chart.locator('.recharts-cartesian-grid-horizontal line')).toHaveCount(await numbers.count())
  }
  await besideThePlot()
  const good = trend.getByText('Good', { exact: true })
  const colours = await good.evaluate((element) => {
    const probe = document.createElement('span')
    probe.style.color = 'var(--success)'
    element.append(probe)
    const success = getComputedStyle(probe).color
    probe.remove()
    return { success, legend: getComputedStyle(element).color }
  })
  expect(colours.legend).toBe(colours.success)
  // Also in a language written from right to left: the chart itself keeps its direction.
  await page.evaluate(() => localStorage.setItem('supermetry.locale', 'ar'))
  await page.reload()
  await expect(page.locator('html')).toHaveAttribute('dir', 'rtl')
  const arabic = page.locator('[role=img]:has(.recharts-yAxis)')
  for (const width of [320, 1440]) {
    await page.setViewportSize({ width, height: 1000 })
    await expect(arabic.locator('.recharts-yAxis-tick-labels text').first()).toHaveText('0 ms')
    const boxes = await arabic.evaluate((element) => ({
      plot: element.querySelector('.recharts-cartesian-grid-horizontal line')!.getBoundingClientRect().left,
      left: element.getBoundingClientRect().left,
      numbers: [...element.querySelectorAll('.recharts-yAxis-tick-labels text')].map((text) => { const { left, right } = text.getBoundingClientRect(); return { left, right } }),
    }))
    expect(boxes.numbers.length).toBeGreaterThan(2)
    for (const number of boxes.numbers) {
      expect(number.left, `${width} px`).toBeGreaterThanOrEqual(boxes.left)
      expect(number.right, `${width} px`).toBeLessThanOrEqual(boxes.plot)
    }
  }
  await page.evaluate(() => localStorage.setItem('supermetry.locale', 'en'))
  await page.reload()
  await trend.getByRole('tab', { name: 'CLS' }).click()
  await expect(trend.getByRole('img', { name: 'Cumulative Layout Shift daily percentiles' })).toBeVisible()
  await expect(trend.getByText('18 samples shown')).toBeVisible()
  await expect(page.getByRole('region', { name: 'First Contentful Paint' })).toContainText('1.9 s')
  await expect(page.getByRole('region', { name: 'Time to First Byte' })).toContainText('Poor')

  // The five values stand on one line, also when the text above one of them needs two lines.
  const values = page.getByRole('region', { name: /Paint|Shift|Byte/ }).locator('strong')
  await expect(values).toHaveCount(5)
  const tops = await values.evaluateAll((items) => items.map((item) => Math.round(item.getBoundingClientRect().top)))
  expect(new Set(tops).size).toBe(1)

  const breakdown = page.getByRole('tablist', { name: 'Vitals breakdown' })
  for (const label of ['Page', 'Device', 'Country', 'Browser']) {
    await expect(breakdown.getByRole('tab', { name: label })).toBeVisible()
  }
  await breakdown.getByRole('tab', { name: 'Country' }).click()
  await expect(page.getByRole('columnheader', { name: 'Country' })).toBeVisible()
  await expect(page.getByRole('cell', { name: 'United States' })).toBeVisible()
  await page.screenshot({ path: 'e2e/screenshots/vitals/1440-light.png', fullPage: true })

  await page.evaluate(() => {
    localStorage.setItem('theme', 'dark')
    document.documentElement.classList.add('dark')
    document.documentElement.style.colorScheme = 'dark'
  })
  await page.screenshot({ path: 'e2e/screenshots/vitals/1440-dark.png', fullPage: true })

  await page.setViewportSize({ width: 1024, height: 900 })
  await page.screenshot({ path: 'e2e/screenshots/vitals/1024-dark.png', fullPage: true })

  await page.setViewportSize({ width: 390, height: 844 })
  await breakdown.getByRole('tab', { name: 'Browser' }).click()
  await expect(page.getByRole('columnheader', { name: 'Browser' })).toBeVisible()
  await expect(page.getByRole('cell', { name: 'Chrome' })).toBeVisible()
  expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(390)
  await page.screenshot({ path: 'e2e/screenshots/vitals/390-dark.png', fullPage: true })
})
