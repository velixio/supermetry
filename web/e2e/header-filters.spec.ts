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
      const shifts: { value: number; nodes: string[]; grown: number }[] = []
      Object.assign(window, { layoutShifts: shifts })
      new PerformanceObserver((list) => {
        for (const entry of list.getEntries() as (PerformanceEntry & { value: number; sources: { node: Node | null; previousRect: DOMRectReadOnly; currentRect: DOMRectReadOnly }[] })[]) {
          const nodes = entry.sources.map(({ node }) => node instanceof Element ? `${node.tagName} ${(node.textContent ?? '').slice(0, 40)}` : String(node?.nodeName))
          // How much wider or narrower the controls at the end of the header get.
          const grown = entry.sources.filter(({ node }) => node instanceof Element && node.matches('[data-testid=filters-trailing]'))
            .reduce((most, { previousRect, currentRect }) => Math.max(most, Math.abs(currentRect.width - previousRect.width)), 0)
          shifts.push({ value: entry.value, nodes, grown })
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
        await expect(page.locator('header').locator('output').filter({ hasText: /\d/ })).toBeVisible()
        await page.waitForTimeout(1_000)
        const shifts = await page.evaluate(() => (window as unknown as { layoutShifts: { value: number; nodes: string[]; grown: number }[] }).layoutShifts)
        const total = shifts.reduce((sum, shift) => sum + shift.value, 0)
        const place = `${locale}, ${width} px, ${count} filters: ${JSON.stringify(shifts)}`
        expect(total, place).toBeLessThan(0.1)
        // A jump of the header counts many times over when it comes in the same moment as the setup checklist, so by chance.
        // The name of the dashboard may take a few pixels.
        expect(Math.max(0, ...shifts.map((shift) => shift.grown)), place).toBeLessThan(40)
      }
    }
  })
}

for (const locale of ['en', 'de', 'ar']) {
  test(`the live counter has its width before the number arrives (${locale})`, async ({ page, owner }) => {
    await useLocale(page, locale)
    // Every frame from the web font on, which changes the width of all texts. Not from the layout-shift entries: they
    // leave out a box that only gets wider, and right to left they compare other edges.
    await page.addInitScript(() => {
      const seen: { text: string; counter: number; trailing: number }[] = []
      Object.assign(window, { headerWidths: seen })
      const width = (selector: string) => document.querySelector(selector)?.getBoundingClientRect().width
      const look = () => {
        const counter = width('header output')
        const trailing = width('[data-testid=filters-trailing]')
        if (counter && trailing && document.fonts.status === 'loaded') seen.push({ text: document.querySelector('header output')!.textContent!, counter, trailing })
        requestAnimationFrame(look)
      }
      look()
    })
    // Late enough that the page is drawn without the number first.
    await page.route('**/api/private/realtime/**', async (route) => {
      await new Promise((resolve) => setTimeout(resolve, 1_500))
      await route.continue()
    })
    await owner.login(page, `/app/${owner.orgSlug}/${owner.siteSlug}`)
    await page.setViewportSize({ width: 1280, height: 900 })
    await page.goto(address(owner, 0))
    await expect(page.locator('header output').filter({ hasText: /\d/ })).toBeVisible()
    await page.waitForTimeout(500)
    const seen = await page.evaluate(() => (window as unknown as { headerWidths: { text: string; counter: number; trailing: number }[] }).headerWidths)
    const before = seen.filter(({ text }) => !/\d/.test(text)).at(-1)
    const after = seen.at(-1)!
    expect(before, 'the page was drawn before the number arrived').toBeDefined()
    expect(Math.abs(after.counter - before!.counter), JSON.stringify([before, after])).toBeLessThan(1)
    expect(Math.abs(after.trailing - before!.trailing), JSON.stringify([before, after])).toBeLessThan(40)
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
const longFilters = [`page:is:${longPath}`, 'country:is:DE,FR,GB,US'].map((filter) => `&f=${encodeURIComponent(filter)}`).join('')

/** Whether a part of the text of a chip is not shown. */
const cutOff = (chip: Locator) => chip.locator('[data-control-label]').evaluate((node) => node.scrollWidth > node.clientWidth || node.scrollHeight > node.clientHeight + 6)

for (const locale of ['en', 'ar']) {
  test(`a long filter is not wider than the page (${locale})`, async ({ page, owner }) => {
    await useLocale(page, locale)
    await owner.login(page, `/app/${owner.orgSlug}/${owner.siteSlug}`)
    for (const width of [320, 390, 768, 1024]) {
      await page.setViewportSize({ width, height: 844 })
      await page.goto(`/app/${owner.orgSlug}/${owner.siteSlug}?period=30d${longFilters}`)
      const chips = page.getByTestId('filter-chips').getByRole('button')
      await expect(chips).toHaveCount(2)
      await expect(page.getByTestId('filters-trailing')).toBeVisible()
      const place = `${locale}, ${width} px`
      expect(await page.evaluate(() => document.documentElement.scrollWidth), place).toBeLessThanOrEqual(width)
      for (const chip of await chips.all()) {
        expect(await visiblePart(chip.getByText('×', { exact: true })), `${place}: ×`).toBe(1)
      }
      if (width < 1024) {
        // A finger cannot open the tooltip: the text takes more lines instead.
        for (const chip of await chips.all()) expect(await cutOff(chip), place).toBe(false)
      } else {
        await chips.first().focus()
        await expect(page.getByRole('tooltip')).toContainText(longPath)
      }
    }
  })
}

for (const part of ['events', 'vitals', 'retention', 'journeys', 'revenue']) {
  test(`a long filter among the controls of a page can be seen as a whole, with its × (${part})`, async ({ page, owner }) => {
    await owner.login(page, `/app/${owner.orgSlug}/${owner.siteSlug}`)
    for (const width of [390, 768, 1280]) {
      await page.setViewportSize({ width, height: 844 })
      await page.goto(`/app/${owner.orgSlug}/${owner.siteSlug}/${part}?period=30d${longFilters}`)
      const chips = page.getByRole('button', { name: /^Remove filter: / })
      await expect(chips).toHaveCount(2)
      const place = `${part}, ${width} px`
      expect(await page.evaluate(() => document.documentElement.scrollWidth), place).toBeLessThanOrEqual(width)
      for (const chip of await chips.all()) {
        // The row scrolls sideways.
        await chip.focus()
        await chip.scrollIntoViewIfNeeded()
        await expect.poll(() => visiblePart(chip), { message: place }).toBeGreaterThan(0.95)
        if (width < 1024) expect(await cutOff(chip), place).toBe(false)
        else if (await cutOff(chip)) await expect(page.getByRole('tooltip')).toContainText((await chip.locator('[data-control-label]').textContent())!)
        // The tooltip of this chip must be gone before the next one is looked at.
        await chip.blur()
        await expect(page.getByRole('tooltip')).toHaveCount(0)
      }
    }
  })
}

test('the filter sheet of a phone shows the whole text of a very long filter', async ({ page, owner }) => {
  await page.setViewportSize({ width: 390, height: 844 })
  await owner.login(page, `/app/${owner.orgSlug}/${owner.siteSlug}`)
  await page.goto(`/app/${owner.orgSlug}/${owner.siteSlug}/sessions?period=30d&f=${encodeURIComponent(`page:is:${longPath.repeat(3)}`)}`)
  await page.getByRole('button', { name: 'Filters', exact: true }).click()
  const chip = page.getByRole('dialog').getByRole('button', { name: /^Remove filter: / })
  await expect(chip).toBeVisible()
  expect(await cutOff(chip)).toBe(false)
})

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

test('a filter by a goal: deleted, and on pages that cannot use it', async ({ page, owner }) => {
  await page.setViewportSize({ width: 320, height: 800 })
  await page.context().addCookies(owner.storageState.cookies)
  const run = Date.now().toString(36)
  const send = async (method: 'post' | 'delete', path: string, data?: object) => {
    const response = await page.request[method](path, { headers: owner.apiHeaders, data })
    expect(response.ok(), `${path}: ${await response.text()}`).toBe(true)
    return response
  }
  const api = `/api/private/sites/${owner.siteId}`
  const goal = await (await send('post', `${api}/goals`, { name: `Goal ${run}`, kind: 'page', match: 'exact', value: `/goal-${run}` })).json() as { id: number }
  const filter = { dimension: 'goal_id', operator: 'is', values: [String(goal.id)] }
  await send('post', `${api}/segments`, { name: `Buyers ${run}`, filters: [filter] })
  const site = `/app/${owner.orgSlug}/${owner.siteSlug}`
  const query = `f=${encodeURIComponent(`goal_id:is:${goal.id}`)}`
  const main = page.locator('main')
  const fits = async () => expect(await page.evaluate(() => document.documentElement.scrollWidth)).toBeLessThanOrEqual(320)

  await page.goto(`${site}/goals`)
  await expect(main.getByRole('rowheader', { name: `Goal ${run}` })).toBeVisible()
  await expect(main.getByLabel('Goal name')).toHaveCount(0)
  const create = main.getByRole('button', { name: 'Create a goal' })
  await create.press('Enter')
  await expect(main.getByLabel('Goal name')).toBeFocused()
  await fits()
  await main.getByRole('button', { name: 'Cancel' }).click()
  await expect(create).toBeFocused()

  for (const path of ['sessions', 'events', 'journeys', 'retention', 'vitals']) {
    await page.goto(`${site}/${path}?${query}`)
    await expect(main.getByText('This page cannot filter by a goal. Remove the filter to see its numbers.')).toBeVisible()
    await expect(page.getByText(/invalid filter/)).toHaveCount(0)
    await fits()
  }
  // The segment says why it cannot be chosen, also with the keyboard.
  await page.goto(`${site}/retention`)
  await page.getByRole('button', { name: 'Segments' }).press('Enter')
  const segment = page.getByRole('menuitem', { name: `Buyers ${run} Filters by a goal, which this page cannot do` })
  await segment.press('Enter')
  await expect(segment).toBeVisible()
  await expect(page).not.toHaveURL(/goal_id/)
  await fits()

  await page.goto(`${site}?${query}`)
  await expect(page.getByTestId('kpi-chart')).toBeVisible()
  await send('delete', `/api/private/goals/${goal.id}`)
  await page.goto(`${site}?${query}`)
  await expect(main.getByText('This goal no longer exists.')).toHaveCount(1)
  await expect(page.getByText(/invalid filter/)).toHaveCount(0)
  await expect(main.getByRole('button', { name: 'Retry' })).toHaveCount(0)
  await fits()
  await page.getByRole('button', { name: `Remove filter: Goal is #${goal.id}` }).click()
  await expect(page.getByTestId('kpi-chart')).toBeVisible()
})
