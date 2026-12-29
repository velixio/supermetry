import { expect, test } from './fixtures'

// The switcher's project list takes the height that the window leaves; adding a project and the
// organizations stay in view below it, and only the projects scroll.
test('the site switcher shows more projects when the window has room, and keeps the actions in view', async ({ page, owner, request }) => {
  const created: number[] = []
  // Other tests in the same run leave projects behind; count what is there.
  const me = await request.get('/api/private/me', { headers: owner.apiHeaders })
  const before = ((await me.json()) as { memberships: Array<{ org: { slug: string }; sites: unknown[] }> }).memberships
    .find((membership) => membership.org.slug === owner.orgSlug)!.sites.length
  try {
    for (let i = 1; i <= 16; i += 1) {
      const response = await request.post('/api/private/sites', {
        headers: owner.apiHeaders,
        data: { name: `Many ${String(i).padStart(2, '0')}`, hosts: [`many-${i}.test`], timezone: 'UTC', retention_days: 30 },
      })
      expect(response.ok(), await response.text()).toBe(true)
      created.push(((await response.json()) as { id: number }).id)
    }

    await page.setViewportSize({ width: 1280, height: 900 })
    await owner.login(page, `/app/${owner.orgSlug}/${owner.siteSlug}`)
    const sidebar = page.getByRole('complementary', { name: 'Application sidebar' })
    await sidebar.locator('[data-slot="dropdown-menu-trigger"]').first().click()
    const menu = page.getByRole('menu')
    const projects = menu.getByTestId('switcher-projects')
    await expect(projects.getByRole('menuitem')).toHaveCount(before + 16)

    // More than the nine rows that a fixed 18rem showed fit at this height.
    const box = (await projects.boundingBox())!
    const rows = await projects.getByRole('menuitem').evaluateAll((items, bottom) =>
      items.filter((item) => item.getBoundingClientRect().bottom <= bottom + 1).length, box.y + box.height)
    expect(rows).toBeGreaterThan(9)

    // The arrow below shows only when some projects do not fit; nothing is above yet.
    await expect(menu.getByTestId('switcher-more-below')).toHaveCount(rows < before + 16 ? 1 : 0)
    await expect(menu.getByTestId('switcher-more-above')).toHaveCount(0)

    // The actions after the list stay on screen.
    for (const name of [/^Add project/, /^Acme/]) {
      const item = menu.getByRole('menuitem', { name }).first()
      await expect(item).toBeInViewport({ ratio: 1 })
    }

    // The last project is reached by scrolling the list.
    const last = projects.getByRole('menuitem', { name: /^Many 16/ })
    await last.scrollIntoViewIfNeeded()
    await expect(last).toBeInViewport({ ratio: 1 })

    // A short window still leaves room for the list and the actions.
    await page.keyboard.press('Escape')
    await page.setViewportSize({ width: 1280, height: 560 })
    await sidebar.locator('[data-slot="dropdown-menu-trigger"]').first().click()
    await expect(menu.getByRole('menuitem', { name: /^Add project/ })).toBeInViewport({ ratio: 1 })
    const list = menu.getByTestId('switcher-projects')
    const short = (await list.boundingBox())!
    expect(short.height).toBeGreaterThanOrEqual(96)

    // More projects below: an arrow says so, and clicking it scrolls on until the last one shows.
    await expect(menu.getByTestId('switcher-more-above')).toHaveCount(0)
    const below = menu.getByTestId('switcher-more-below')
    await expect(below).toBeVisible()
    for (let i = 0; i < 10 && (await below.count()) > 0; i += 1) {
      await below.locator('button').click()
      await page.waitForTimeout(400)
    }
    await expect(below).toHaveCount(0)
    await expect(list.getByRole('menuitem').last()).toBeInViewport({ ratio: 0.9 })
    await expect(menu.getByTestId('switcher-more-above')).toBeVisible()
  } finally {
    for (const id of created) {
      await request.delete(`/api/private/sites/${id}`, { headers: owner.apiHeaders })
    }
  }
})
