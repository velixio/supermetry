import type { Page } from '@playwright/test'

import { expect, test } from './fixtures'

/** Long enough for the scroll event of a focus change, which comes with the next frame. */
const settle = (page: Page) => page.evaluate(() => new Promise<void>((done) => requestAnimationFrame(() => requestAnimationFrame(() => setTimeout(done, 100)))))
const tip = (page: Page) => page.getByRole('tooltip')

test('info tips stay open when the Tab key scrolls to them', async ({ page, owner }) => {
  test.setTimeout(60_000)
  // A low window, so that the Tab key has to scroll the page.
  await page.setViewportSize({ width: 1000, height: 320 })
  await owner.login(page, `/app/${owner.orgSlug}/${owner.siteSlug}/settings/general`)
  await expect(page.getByRole('button', { name: 'About Revenue currency' })).toBeAttached()
  await page.evaluate(() => {
    const state = window as unknown as { scrolls: number }
    state.scrolls = 0
    window.addEventListener('scroll', () => { state.scrolls += 1 }, { capture: true })
  })
  await page.getByRole('main').getByRole('textbox').first().focus()
  let scrolled = 0
  const seen = new Set<string>()
  const closed: string[] = []
  for (let i = 0; i < 80; i++) {
    const before = await page.evaluate(() => (window as unknown as { scrolls: number }).scrolls)
    await page.keyboard.press('Tab')
    const name = await page.evaluate(() => (document.activeElement?.matches('[data-slot=info-tip]') ? document.activeElement.getAttribute('aria-label') : null))
    await settle(page)
    if (!name) continue
    if (seen.has(name)) break // once round the page
    seen.add(name)
    if (await page.evaluate(() => (window as unknown as { scrolls: number }).scrolls) === before) continue
    scrolled += 1
    if (!(await tip(page).isVisible())) closed.push(name)
  }
  expect(scrolled, 'info tips the page scrolled to').toBeGreaterThan(0)
  expect(closed).toEqual([])
})

test('an info tip closes on Escape and blur, and stays open on a mouse click', async ({ page, owner }) => {
  await owner.login(page, `/app/${owner.orgSlug}/${owner.siteSlug}/settings/general`)
  const button = page.getByRole('button', { name: 'About Revenue currency' })
  await button.scrollIntoViewIfNeeded()
  await settle(page)

  await button.hover()
  await expect(tip(page)).toBeVisible()
  await button.click()
  await settle(page)
  await expect(tip(page)).toBeVisible()
  await page.mouse.move(0, 0, { steps: 5 })
  await expect(tip(page)).toHaveCount(0)

  await page.keyboard.press('Shift+Tab')
  await page.keyboard.press('Tab')
  await expect(button).toBeFocused()
  await expect(tip(page)).toBeVisible()
  await page.keyboard.press('Escape')
  await expect(tip(page)).toHaveCount(0)
  await page.keyboard.press('Enter')
  await expect(tip(page)).toBeVisible()
  await page.keyboard.press('Tab')
  await expect(button).not.toBeFocused()
  await expect(tip(page)).toHaveCount(0)
})

test.describe('on a touch screen', () => {
  test.use({ hasTouch: true, isMobile: true, viewport: { width: 390, height: 844 } })
  test('a tap opens an info tip and the next tap closes it', async ({ page, owner }) => {
    await owner.login(page, `/app/${owner.orgSlug}/${owner.siteSlug}/settings/general`)
    const button = page.getByRole('button', { name: 'About Revenue currency' })
    await button.scrollIntoViewIfNeeded()
    await settle(page)
    await button.tap()
    await settle(page)
    await expect(tip(page)).toBeVisible()
    await button.tap()
    await settle(page)
    await expect(tip(page)).toHaveCount(0)
  })
})
