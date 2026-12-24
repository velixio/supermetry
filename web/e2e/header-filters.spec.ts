import type { Locator, Page } from '@playwright/test'

import { expect, test } from './fixtures'

/** The part of an element (0 to 1) that a person can see and press, measured in the middle of its height. */
function visiblePart(element: Locator) {
  return element.evaluate((node) => {
    const box = node.getBoundingClientRect()
    const steps = Math.max(1, Math.floor(box.width))
    let seen = 0
    for (let step = 0; step < steps; step++) {
      const top = document.elementFromPoint(box.left + step + 0.5, box.top + box.height / 2)
      if (top && node.contains(top)) seen++
    }
    return seen / steps
  })
}

const three = ['country:is:DE', 'browser:is:Firefox', 'device:is_not:mobile']

const useLocale = (page: Page, locale: string) => page.addInitScript((code) => window.localStorage.setItem('supermetry.locale', code), locale)

const address = (owner: { orgSlug: string; siteSlug: string }, count: number) =>
  `/app/${owner.orgSlug}/${owner.siteSlug}?period=30d${three.slice(0, count).map((filter) => `&f=${encodeURIComponent(filter)}`).join('')}`

for (const locale of ['en', 'de', 'ar']) {
  test(`active filters and the controls of the header are all in sight (${locale})`, async ({ page, owner }) => {
    await useLocale(page, locale)
    await owner.login(page, `/app/${owner.orgSlug}/${owner.siteSlug}`)
    for (const width of [1024, 1280, 1440]) {
      for (const count of [0, 1, 3]) {
        await page.setViewportSize({ width, height: 900 })
        await page.goto(address(owner, count))
        await expect(page.locator('html')).toHaveAttribute('dir', locale === 'ar' ? 'rtl' : 'ltr')
        // The names of the chips are translated; each ends with the same sign.
        const row = page.getByTestId('filter-chips')
        await expect(row).toHaveCount(count === 0 ? 0 : 1)
        await expect(row.getByRole('button').filter({ hasText: '×' })).toHaveCount(count)
        // The switcher, view options and export; the first one is loaded later than the others.
        await expect.poll(() => page.getByTestId('filters-trailing').getByRole('button').count()).toBeGreaterThanOrEqual(3)
        const controls = page.locator('[data-slot=header-toolbar] button, [data-testid=filter-chips] button')
        // The date, segments, add filter and the three at the end.
        await expect(controls).toHaveCount(6 + count)
        const place = `${locale}, ${width} px, ${count} filters`
        await expect(async () => {
          for (const control of await controls.all()) {
            expect(await visiblePart(control), `${place}: ${await control.getAttribute('aria-label')}`).toBeGreaterThan(0.95)
          }
        }).toPass({ timeout: 5_000 })
        expect(await page.evaluate(() => document.documentElement.scrollWidth), place).toBeLessThanOrEqual(width)
      }
      // The longest date, with two years: it is cut off before anything is pushed out of the header.
      await page.goto(`/app/${owner.orgSlug}/${owner.siteSlug}?period=12mo`)
      await expect(page.getByTestId('filters-trailing').getByRole('button')).toHaveCount(3)
      const hidden = await page.locator('[data-slot=header-toolbar]').evaluate((node) => node.scrollWidth - node.clientWidth)
      expect(hidden, `${locale}, ${width} px, 12 months`).toBe(0)
    }
  })

  test(`the dashboard does not move while it loads (${locale})`, async ({ page, owner }) => {
    await useLocale(page, locale)
    await page.addInitScript(() => {
      const shifts: { value: number; nodes: string[] }[] = []
      Object.assign(window, { layoutShifts: shifts })
      new PerformanceObserver((list) => {
        for (const entry of list.getEntries() as (PerformanceEntry & { value: number; sources: { node: Node | null }[] })[]) {
          const nodes = entry.sources.map(({ node }) => node instanceof Element ? `${node.tagName} ${(node.textContent ?? '').slice(0, 40)}` : String(node?.nodeName))
          shifts.push({ value: entry.value, nodes })
        }
      }).observe({ type: 'layout-shift', buffered: true })
    })
    await owner.login(page, `/app/${owner.orgSlug}/${owner.siteSlug}`)
    for (const width of [1280, 1366, 1440]) {
      for (const count of [0, 1]) {
        await page.setViewportSize({ width, height: 900 })
        await page.goto(address(owner, count))
        await expect(page.getByTestId('filters-trailing').getByRole('button')).toHaveCount(3)
        await expect(page.getByTestId('kpi-chart')).toBeVisible()
        // The page keeps a connection for the live counter, so the network is never idle.
        await expect(page.locator('header').getByText(/^\d+ live$/)).toBeVisible()
        await page.waitForTimeout(1_000)
        const shifts = await page.evaluate(() => (window as unknown as { layoutShifts: { value: number; nodes: string[] }[] }).layoutShifts)
        const total = shifts.reduce((sum, shift) => sum + shift.value, 0)
        expect(total, `${locale}, ${width} px, ${count} filters: ${JSON.stringify(shifts)}`).toBeLessThan(0.1)
      }
    }
  })
}

for (const locale of ['en', 'de', 'ar']) {
  test(`the date is not cut off while there is room (${locale})`, async ({ page, owner }) => {
    await useLocale(page, locale)
    await owner.login(page, `/app/${owner.orgSlug}/${owner.siteSlug}`)
    for (const width of [1280, 1440, 1920]) {
      await page.setViewportSize({ width, height: 900 })
      await page.goto(address(owner, 1))
      await expect(page.getByTestId('filters-trailing').getByRole('button')).toHaveCount(3)
      const label = page.locator('[data-slot=header-toolbar] button').first().locator('span:visible')
      const [text, room] = await label.evaluate((node) => [node.scrollWidth, node.clientWidth])
      expect(room, `${locale}, ${width} px`).toBeGreaterThan(0)
      expect(text, `${locale}, ${width} px`).toBeLessThanOrEqual(room)
    }
  })
}

const longPath = `/blog/${'how-to-measure-visitors-'.repeat(5)}`.slice(0, 120)

for (const locale of ['en', 'ar']) {
  test(`a long filter is not wider than the page (${locale})`, async ({ page, owner }) => {
    await useLocale(page, locale)
    await owner.login(page, `/app/${owner.orgSlug}/${owner.siteSlug}`)
    for (const width of [320, 390, 768]) {
      await page.setViewportSize({ width, height: 844 })
      const filters = [`page:is:${longPath}`, 'country:is:DE,FR,GB,US']
      await page.goto(`/app/${owner.orgSlug}/${owner.siteSlug}?period=30d${filters.map((filter) => `&f=${encodeURIComponent(filter)}`).join('')}`)
      const chips = page.getByTestId('filter-chips').getByRole('button')
      await expect(chips).toHaveCount(2)
      await expect(page.getByTestId('filters-trailing')).toBeVisible()
      const place = `${locale}, ${width} px`
      expect(await page.evaluate(() => document.documentElement.scrollWidth), place).toBeLessThanOrEqual(width)
      for (const chip of await chips.all()) {
        expect(await visiblePart(chip.getByText('×', { exact: true })), `${place}: ×`).toBe(1)
      }
      await chips.first().focus()
      await expect(page.getByRole('tooltip')).toContainText(longPath)
    }
  })
}

test('the focus stays on Add filter when its first chip gets a row, and as an icon it has a tooltip', async ({ page, owner }) => {
  await page.setViewportSize({ width: 1440, height: 900 })
  await owner.login(page, `/app/${owner.orgSlug}/${owner.siteSlug}`)
  const add = page.getByRole('button', { name: 'Add filter' })
  await expect(add).toHaveText('Add filter')
  await add.click()
  const dialog = page.getByRole('dialog')
  await dialog.getByLabel('Dimension').selectOption('country')
  await dialog.getByLabel('Value').selectOption('DE')
  await dialog.getByRole('button', { name: 'Apply filter' }).click()
  await expect(page.getByRole('button', { name: /Country is Germany/ })).toBeVisible()
  await expect(add).toBeFocused()

  await page.setViewportSize({ width: 1024, height: 900 })
  await expect(add.getByText('Add filter')).toBeHidden()
  await add.hover()
  await expect(page.getByRole('tooltip', { name: 'Add filter' })).toBeAttached()
})
