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
