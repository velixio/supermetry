import { mkdirSync } from 'node:fs'

import { expect, test } from './fixtures'
import { setTheme } from './theme'

const screenshotDir = 'e2e/screenshots/admin'

async function noHorizontalOverflow(page: import('@playwright/test').Page) {
  await expect
    .poll(() => page.evaluate(() => document.documentElement.scrollWidth - window.innerWidth), { message: 'page must not scroll horizontally' })
    .toBeLessThanOrEqual(0)
}

test('instance admin console lists users, organizations and sites and manages settings and the 2FA policy', async ({ page, owner }) => {
  mkdirSync(screenshotDir, { recursive: true })
  await page.setViewportSize({ width: 1440, height: 1000 })
  await owner.login(page, '/app/admin')
  await expect(page).toHaveURL(/\/app\/admin\/users\?/)
  await expect(page).toHaveURL(/sort=last_login_at/)
  await expect(page).toHaveURL(/order=desc/)
  await expect(page.getByRole('heading', { level: 1, name: 'Users' })).toBeVisible()
  await expect(page.getByTestId('admin-user-row').first()).toContainText(owner.email)
  await expect(page.getByText('Instance admin', { exact: true }).first()).toBeVisible()
  await expect(page.getByRole('button', { name: `Disable ${owner.email}` })).toBeDisabled()

  await page.goto('/app/admin/users?order=asc')
  await expect(page).toHaveURL(/sort=last_login_at/)
  await expect(page).toHaveURL(/order=asc/)
  await page.goto('/app/admin/users')
  await expect(page).toHaveURL(/order=desc/)
  await page.getByLabel('Search', { exact: true }).fill('nobody-matches-this')
  await page.getByRole('button', { name: 'Search', exact: true }).click()
  await expect(page.getByText('Nothing matches this search.')).toBeVisible()
  await page.getByLabel('Search', { exact: true }).fill('')
  await page.getByRole('button', { name: 'Search', exact: true }).click()
  await expect(page.getByTestId('admin-user-row').first()).toBeVisible()
  await noHorizontalOverflow(page)
  await page.screenshot({ path: `${screenshotDir}/users-1440-light.png`, fullPage: true })

  await page.getByRole('link', { name: 'Organizations', exact: true }).click()
  await expect(page.getByRole('heading', { level: 1, name: 'Organizations' })).toBeVisible()
  await page.getByRole('button', { name: /^Details: / }).first().click()
  await expect(page.getByRole('button', { name: 'Close details' })).toBeVisible()

  await page.getByRole('link', { name: 'Projects', exact: true }).click()
  await expect(page.getByRole('heading', { level: 1, name: 'Projects' })).toBeVisible()
  await expect(page.getByRole('cell', { name: /Site 1/ }).first()).toBeVisible()

  await page.getByRole('link', { name: 'Instance settings', exact: true }).click()
  await expect(page.getByRole('heading', { level: 1, name: 'Instance settings' })).toBeVisible()
  const replay = page.getByRole('checkbox', { name: 'Show session replay in the interface' })
  const before = await replay.isChecked()
  await replay.click()
  await expect(replay).toBeChecked({ checked: !before })
  await expect(page.getByText('Saved.')).toBeVisible()
  await replay.click()
  await expect(replay).toBeChecked({ checked: before })

  await page.getByRole('link', { name: 'Security', exact: true }).click()
  await expect(page.getByRole('heading', { level: 1, name: 'Security' })).toBeVisible()
  try {
    await page.getByRole('radio', { name: 'Instance admins', exact: true }).check()
    await page.getByLabel('Grace period in days').fill('7')
    await page.getByRole('button', { name: 'Save policy' }).click()
    await expect(page.getByText('Saved.').first()).toBeVisible()
    await noHorizontalOverflow(page)
    await page.screenshot({ path: `${screenshotDir}/security-1440-light.png`, fullPage: true })
    await setTheme(page, 'dark')
    await expect(page.locator('html')).toHaveClass(/dark/)
    await page.screenshot({ path: `${screenshotDir}/security-1440-dark.png`, fullPage: true })
    await setTheme(page, 'light')
    await page.setViewportSize({ width: 1024, height: 900 })
    await noHorizontalOverflow(page)
    await page.screenshot({ path: `${screenshotDir}/security-1024.png`, fullPage: true })
    await page.setViewportSize({ width: 390, height: 844 })
    await noHorizontalOverflow(page)
    await page.screenshot({ path: `${screenshotDir}/security-390.png`, fullPage: true })
  } finally {
    await page.setViewportSize({ width: 1440, height: 1000 })
    await page.getByRole('radio', { name: 'Nobody', exact: true }).check()
    await page.getByRole('button', { name: 'Save policy' }).click()
    await expect(page.getByText('Saved.').first()).toBeVisible()
  }

  await page.getByRole('link', { name: 'Audit log', exact: true }).click()
  await expect(page.getByRole('heading', { level: 1, name: 'Recent administration activity' })).toBeVisible()
  await expect(page.getByRole('listitem').filter({ hasText: 'instance.two_factor_policy.updated' }).first()).toBeVisible()
})

test('a one-time password link stays until it was used', async ({ page, owner, playwright, baseURL }) => {
  const email = `link-${Date.now()}@example.test`
  await page.setViewportSize({ width: 320, height: 720 })
  await owner.login(page, '/app/admin/users')
  await page.getByRole('button', { name: 'Add user', exact: true }).click()
  await page.getByLabel('Email', { exact: true }).fill(email)
  await page.getByRole('button', { name: 'Create user', exact: true }).click()
  const dialog = page.getByRole('dialog', { name: 'One-time password link' })
  const link = await dialog.getByLabel('One-time password link', { exact: true }).textContent()
  await page.keyboard.press('Escape')
  await page.mouse.click(5, 5)
  await expect(dialog).toContainText(link!)
  await noHorizontalOverflow(page)

  const visitor = await playwright.request.newContext({ baseURL })
  const token = new URL(link!).pathname.split('/').pop()
  const response = await visitor.post('/api/private/auth/password-reset/confirm', { data: { token, password: 'correct horse battery staple 9' } })
  expect(response.ok(), await response.text()).toBe(true)
  await visitor.dispose()
  await expect(dialog.getByRole('status')).toHaveText('This link was used. The password is set.', { timeout: 20_000 })
  await expect(dialog).not.toContainText(link!)
  await dialog.getByRole('button', { name: 'Close' }).first().click()
  await expect(dialog).toBeHidden()
})

const adminPages = ['users', 'organizations', 'sites', 'settings', 'email', 'security', 'audit', 'system', 'update']

// German fits into one line only until the web font is there; Russian has the longest labels.
for (const [locale, width, names] of [
  ['de', 1440, ['users', 'security']],
  ['de', 390, ['users', 'security', 'update']],
  ['ru', 390, ['security']],
] as const) {
  test(`the administration pages do not move when the web font arrives (${locale}, ${width} px)`, async ({ page, owner }) => {
    await page.addInitScript((code) => {
      window.localStorage.setItem('supermetry.locale', code)
      const seen = { shift: 0, heights: [] as number[] }
      Object.assign(window, { seen })
      new PerformanceObserver((list) => {
        for (const entry of list.getEntries() as (PerformanceEntry & { value: number })[]) seen.shift += entry.value
      }).observe({ type: 'layout-shift', buffered: true })
      const look = () => {
        const height = document.querySelector('#main-content nav')?.clientHeight
        if (height && seen.heights.at(-1) !== height) seen.heights.push(height)
        requestAnimationFrame(look)
      }
      look()
    }, locale)
    // Late, so that every page is drawn in the other font first.
    await page.route('**/*.woff2', async (route) => {
      await new Promise((done) => setTimeout(done, 1_000))
      await route.continue()
    })
    await page.setViewportSize({ width, height: 1000 })
    await owner.login(page, '/app/account/profile')
    const tabs = page.locator('#main-content nav').first()
    const current = tabs.locator('[aria-current=page]')
    const links = tabs.getByRole('link')
    const fontArrived = async () => {
      await page.waitForFunction(() => document.fonts.check('14px "Geist Variable"'))
      await page.waitForTimeout(200)
    }
    for (const name of names) {
      await page.goto(`/app/admin/${name}`)
      await expect(current).toBeInViewport({ ratio: 1 })
      await fontArrived()
      const seen = await page.evaluate(() => (window as unknown as { seen: { shift: number; heights: number[] } }).seen)
      expect(seen.heights, `height of the tabs, ${name}`).toHaveLength(1)
      expect(seen.shift, name).toBeLessThan(0.1)
      await expect(current, name).toBeInViewport({ ratio: 1 })
    }
    // At 1440 px only the empty edge of a German tab is hidden, so nothing is faded.
    if (width === 1440) expect(await tabs.evaluate((row) => ['--more-left', '--more-right'].map((side) => row.style.getPropertyValue(side)))).toEqual(['0px', '0px'])
    // One line, no label cut off or broken, and the keyboard reaches each of them, clear of the faded edges.
    await expect(links).toHaveCount(adminPages.length)
    expect(await links.evaluateAll((all) => new Set(all.map((link) => link.getBoundingClientRect().top)).size)).toBe(1)
    expect(await links.evaluateAll((all) => all.filter((link) => link.scrollWidth > link.clientWidth || link.getClientRects().length > 1).length)).toBe(0)
    await links.first().focus()
    for (let index = 0; index < adminPages.length; index++) {
      const link = links.nth(index)
      await expect(link).toBeFocused()
      await expect(link).toBeInViewport({ ratio: 1 })
      expect(await link.evaluate((element) => {
        const row = element.parentElement!
        const [box, own] = [row.getBoundingClientRect(), element.getBoundingClientRect()]
        const faded = (side: string) => (parseFloat(row.style.getPropertyValue(side)) || 0) * 16
        return own.left - box.left >= faded('--more-left') && box.right - own.right >= faded('--more-right')
      }), `focus clear of the fade, tab ${index + 1}`).toBe(true)
      await page.keyboard.press('Tab')
    }
    expect(await page.evaluate(() => document.documentElement.scrollWidth - window.innerWidth)).toBeLessThanOrEqual(0)
  })
}

test('the row of administration tabs follows a late font and another width', async ({ page, owner }) => {
  let sendFont = () => {}
  const font = new Promise<void>((done) => { sendFont = done })
  await page.route('**/*.woff2', async (route) => { await font; await route.continue() })
  await page.setViewportSize({ width: 390, height: 844 })
  await owner.login(page, '/app/admin/security')
  const tabs = page.getByRole('navigation', { name: 'Instance administration sections' })
  const [current, last] = [tabs.getByRole('link', { name: 'Security', exact: true }), tabs.getByRole('link').last()]
  await expect(current).toBeInViewport({ ratio: 1 })

  // The font arrives while the keyboard is at the end of the row: the row must not go back to the current tab.
  await page.keyboard.press('Tab')
  await last.focus()
  await expect(last).toBeInViewport({ ratio: 1 })
  sendFont()
  await page.waitForFunction(() => document.fonts.check('14px "Geist Variable"'))
  await page.waitForTimeout(200)
  await expect(last).toBeInViewport({ ratio: 1 })

  // In a narrower window the current tab is in sight again.
  await last.click()
  await expect(last).toHaveAttribute('aria-current', 'page')
  await page.setViewportSize({ width: 320, height: 844 })
  await expect(last).toBeInViewport({ ratio: 1 })
})

test('the administration page stays where it is in another width while a tab has the focus', async ({ page, owner }) => {
  await page.setViewportSize({ width: 390, height: 300 })
  await owner.login(page, '/app/admin/security')
  const tabs = page.getByRole('navigation', { name: 'Instance administration sections' })
  await expect(tabs.locator('[aria-current=page]')).toBeInViewport({ ratio: 1 })
  await page.keyboard.press('Tab')
  await tabs.getByRole('link').last().focus()
  // Once the page is there and long enough.
  await expect.poll(() => page.evaluate(() => { window.scrollTo(0, 300); return window.scrollY })).toBe(300)
  await page.setViewportSize({ width: 340, height: 300 })
  await page.waitForTimeout(300)
  // The texts can take more lines now, but the page must not go back up to the tabs.
  expect(await page.evaluate(() => window.scrollY)).toBeGreaterThan(200)
  // The row alone follows.
  expect(await tabs.getByRole('link').last().evaluate((link) => link.parentElement!.getBoundingClientRect().right - link.getBoundingClientRect().right)).toBeGreaterThanOrEqual(0)
})

test('the current tab of the administration is in sight after Back', async ({ page, owner }) => {
  await page.setViewportSize({ width: 390, height: 844 })
  await owner.login(page, '/app/admin/users')
  const tabs = page.getByRole('navigation', { name: 'Instance administration sections' })
  const [first, last] = [tabs.getByRole('link').first(), tabs.getByRole('link').last()]
  await expect(first).toBeInViewport({ ratio: 1 })
  await last.scrollIntoViewIfNeeded()
  await last.click()
  await expect(last).toHaveAttribute('aria-current', 'page')
  await expect(last).toBeInViewport({ ratio: 1 })
  await page.goBack()
  await expect(first).toHaveAttribute('aria-current', 'page')
  await expect(page.getByRole('button', { name: 'Add user', exact: true })).toBeVisible()
  await expect(first).toBeInViewport({ ratio: 1 })
})
