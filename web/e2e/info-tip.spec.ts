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

test('a tip hides while its button is scrolled out of view', async ({ page, owner }) => {
  await page.setViewportSize({ width: 1000, height: 320 })
  await owner.login(page, `/app/${owner.orgSlug}/${owner.siteSlug}/settings/general`)
  const button = page.getByRole('button', { name: 'About Revenue currency' })
  await button.scrollIntoViewIfNeeded()
  await settle(page)
  await page.keyboard.press('Tab') // the page is in keyboard use
  await button.focus()
  const bubble = page.locator('[data-slot=tooltip-content]')
  await expect(bubble).toBeVisible()
  const scrollBy = (distance: number) => button.evaluate((element, top) => {
    let box = element.parentElement
    while (box && !(box.scrollHeight > box.clientHeight && /auto|scroll/.test(getComputedStyle(box).overflowY))) box = box.parentElement
    ;(box ?? document.scrollingElement!).scrollBy({ top, behavior: 'instant' })
  }, distance)
  await scrollBy(400)
  await expect(button).not.toBeInViewport()
  await expect(bubble).toBeHidden()
  // Nor does it take the Escape key, which is for what the user sees.
  await page.evaluate(() => window.addEventListener('keydown', (event) => Object.assign(window, { escapeTaken: event.defaultPrevented }), { once: true }))
  await settle(page)
  await page.keyboard.press('Escape')
  expect(await page.evaluate(() => (window as unknown as { escapeTaken?: boolean }).escapeTaken)).toBe(false)
  await scrollBy(-400)
  await expect(button).toBeInViewport()
  await expect(bubble).toBeVisible()
})

test('the first Escape closes the mobile menu, also with the focus on an entry', async ({ page, owner }) => {
  await page.setViewportSize({ width: 390, height: 844 })
  await owner.login(page, `/app/${owner.orgSlug}/${owner.siteSlug}/settings/general`)
  await page.getByRole('button', { name: 'Toggle sidebar' }).click()
  const menu = page.getByRole('dialog')
  await expect(menu).toBeVisible()
  await page.keyboard.press('Tab')
  const entry = menu.locator('[data-sidebar=menu-button]').last()
  await entry.focus()
  await settle(page)
  await page.keyboard.press('Escape')
  await expect(menu).toHaveCount(0)
})

test('a sidebar entry whose name is visible has no tooltip', async ({ page, owner }) => {
  await page.setViewportSize({ width: 1280, height: 800 })
  await owner.login(page, `/app/${owner.orgSlug}/${owner.siteSlug}/settings/general`)
  const entry = page.locator('[data-sidebar=menu-button]').last()
  await page.keyboard.press('Tab')
  await entry.focus()
  await settle(page)
  await expect(tip(page)).toHaveCount(0)
  // The keyboard focus opens the collapsed sidebar, so the name is visible there too.
  await page.getByRole('button', { name: 'Toggle sidebar' }).first().click()
  await page.mouse.move(900, 500, { steps: 5 })
  await page.keyboard.press('Tab')
  await entry.focus()
  await expect(page.locator('[data-slot=sidebar][data-peek=true]')).toHaveCount(1)
  await settle(page)
  await expect(tip(page)).toHaveCount(0)
})

test('an entry of the collapsed sidebar shows its name in a tooltip', async ({ page, owner }) => {
  await page.setViewportSize({ width: 1280, height: 800 })
  await owner.login(page, `/app/${owner.orgSlug}/${owner.siteSlug}`)
  await page.getByRole('button', { name: 'Toggle sidebar' }).first().click()
  await page.mouse.move(900, 500, { steps: 5 })
  await expect(page.locator('[data-slot=sidebar][data-state=collapsed]')).toHaveCount(1)
  await expect(page.locator('[data-slot=sidebar][data-peek=true]')).toHaveCount(0)
  const entry = page.locator('[data-sidebar=menu-button][href*="/sessions?"]').first()
  // The sidebar opens after 300 ms under the pointer and the tooltip goes, so the page itself notes what it showed.
  await page.evaluate(() => {
    const seen: string[] = []
    Object.assign(window, { tooltipsSeen: seen })
    new MutationObserver(() => {
      for (const bubble of document.querySelectorAll('[data-slot=tooltip-content]')) {
        if (getComputedStyle(bubble).visibility === 'visible') seen.push(bubble.firstChild?.textContent ?? '')
      }
    }).observe(document.body, { childList: true, subtree: true, attributes: true })
  })
  await entry.hover()
  await expect.poll(() => page.evaluate(() => (window as unknown as { tooltipsSeen: string[] }).tooltipsSeen)).toContain('Sessions')
  await expect(page.locator('[data-slot=sidebar][data-peek=true]')).toHaveCount(1)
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
