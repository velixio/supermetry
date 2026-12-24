import type { Locator } from '@playwright/test'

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

for (const locale of ['en', 'ar']) {
  test(`active filters and the controls of the header are all in sight (${locale})`, async ({ page, owner }) => {
    await page.addInitScript((code) => window.localStorage.setItem('supermetry.locale', code), locale)
    await owner.login(page, `/app/${owner.orgSlug}/${owner.siteSlug}`)
    for (const width of [1024, 1280, 1440]) {
      for (const count of [0, 1, 3]) {
        await page.setViewportSize({ width, height: 900 })
        const filters = three.slice(0, count).map((filter) => `&f=${encodeURIComponent(filter)}`).join('')
        await page.goto(`/app/${owner.orgSlug}/${owner.siteSlug}?period=30d${filters}`)
        await expect(page.locator('html')).toHaveAttribute('dir', locale === 'ar' ? 'rtl' : 'ltr')
        // The names of the chips are translated; each ends with the same sign.
        const chips = page.getByRole('main').or(page.locator('[data-slot=header-toolbar]')).getByRole('button').filter({ hasText: '×' })
        await expect(chips).toHaveCount(count)
        const trailing = page.getByTestId('filters-trailing')
        // The switcher, view options and export; the first one is loaded later than the others.
        await expect.poll(() => trailing.getByRole('button').count()).toBeGreaterThanOrEqual(3)
        // Everything in the header, and the row of the filters if there is one.
        const controls = page.locator('[data-slot=header-toolbar] button, [role=group].sticky button')
        const place = `${locale}, ${width} px, ${count} filters`
        await expect(async () => {
          for (const control of await controls.all()) {
            expect(await visiblePart(control), `${place}: ${await control.innerText()}`).toBeGreaterThan(0.95)
          }
        }).toPass({ timeout: 5_000 })
        expect(await page.evaluate(() => document.documentElement.scrollWidth), place).toBeLessThanOrEqual(width)
      }
    }
  })
}

test('the focus stays on Add filter when its first chip moves the filters to a row of their own', async ({ page, owner }) => {
  await page.setViewportSize({ width: 1440, height: 900 })
  await owner.login(page, `/app/${owner.orgSlug}/${owner.siteSlug}`)
  const add = page.getByRole('button', { name: 'Add filter' })
  await add.click()
  const dialog = page.getByRole('dialog')
  await dialog.getByLabel('Dimension').selectOption('country')
  await dialog.getByLabel('Value').selectOption('DE')
  await dialog.getByRole('button', { name: 'Apply filter' }).click()
  await expect(page.getByRole('button', { name: /Country is Germany/ })).toBeVisible()
  await expect(add).toBeFocused()
})
