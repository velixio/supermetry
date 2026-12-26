import { execFileSync } from 'node:child_process'

import type { Locator, Page } from '@playwright/test'

import { expect, test, type Owner } from './fixtures'

// Every dialog, alert dialog and sheet that the test data can open, on a small phone, on a phone held sideways and
// with text twice as large: all of it can be reached by wheel, touch and keyboard, and the page behind stays still.

test.use({ hasTouch: true, viewport: { width: 320, height: 568 } })

const sizes = [
  { name: '320x568', width: 320, height: 568, text: 1 },
  { name: '667x375', width: 667, height: 375, text: 1 },
  { name: '320x568, text 200%', width: 320, height: 568, text: 2 },
  { name: '667x375, text 200%', width: 667, height: 375, text: 2 },
]

const updateStatus = {
  current_version: '1.2.0', latest_version: '1.3.0', update_available: true, release_url: null, published_at: null,
  checked_at: null, check_error: null, update_supported: true, deployment_mode: 'binary', job: null, history: [],
}

function sql(owner: Owner, statement: string): string {
  if (!/^supermetry_e2e_\d+$/.test(owner.schema)) throw new Error('isolated e2e schema required')
  const dsn = new URL(process.env.SUPERMETRY_TEST_DSN!)
  dsn.searchParams.set('options', `-csearch_path=${owner.schema}`)
  return execFileSync('psql', [dsn.toString(), '-qAt', '-v', 'ON_ERROR_STOP=1', '-c', statement], { stdio: ['ignore', 'pipe', 'pipe'] }).toString().trim()
}

type Step = { name: string; go: (page: Page) => Promise<unknown> }
type Dialog = { name: string; path: string; open: (page: Page) => Promise<unknown>; steps?: Step[] }

const button = (page: Page | Locator, name: string | RegExp) => page.getByRole('button', { name, exact: true }).first()
const press = (name: string | RegExp) => (page: Page) => button(page, name).click()
const inDialog = (name: string | RegExp) => (page: Page) => button(page.locator(overlay).last(), name).click()
const fromMenu = (menu: string | RegExp, item: string | RegExp) => async (page: Page) => {
  await button(page, menu).click()
  await page.getByRole('menuitem', { name: item }).first().click()
}

const popups = '[data-slot=select-content],[data-slot=popover-content],[data-slot^=dropdown-menu][role=menu]'
const overlay = '[role=dialog]:not([data-slot=popover-content]),[role=alertdialog]'

type View = { problems: string[]; atTop: boolean; atEnd: boolean; page: number }

/** Looks at the open dialog as it is scrolled now. */
function look(dialog: Locator): Promise<View> {
  return dialog.evaluate((root: HTMLElement) => {
    const problems: string[] = []
    const scroller = root.querySelector<HTMLElement>('[data-slot=overlay-body]') ?? root
    const name = (element: Element) => `${element.tagName.toLowerCase()} "${(element.getAttribute('aria-label') ?? element.textContent ?? '').trim().slice(0, 40)}"`
    const inside = (element: Element) => {
      const box = element.getBoundingClientRect()
      const area = scroller.contains(element) ? scroller.getBoundingClientRect() : new DOMRect(0, 0, innerWidth, innerHeight)
      return box.top >= Math.max(0, area.top) - 1 && box.bottom <= Math.min(innerHeight, area.bottom) + 1 && box.left >= -1 && box.right <= innerWidth + 1
    }
    const shown = (element: Element) => {
      const box = element.getBoundingClientRect()
      return box.width > 1 && box.height > 1 && getComputedStyle(element).visibility !== 'hidden'
    }
    const box = root.getBoundingClientRect()
    if (box.top < -1 || box.left < -1 || box.bottom > innerHeight + 1 || box.right > innerWidth + 1)
      problems.push(`the dialog is larger than the screen: ${[box.left, box.top, box.right, box.bottom].map(Math.round)}`)
    if (scroller.scrollWidth > scroller.clientWidth + 1) problems.push(`content ${scroller.scrollWidth} px wide in ${scroller.clientWidth} px`)
    const area = scroller.getBoundingClientRect()
    for (const element of root.querySelectorAll('h2,h3,p,label,button,input,select,textarea,code,li,dd')) {
      if (!shown(element) || element.closest('[role=region],.overflow-x-auto,[aria-hidden=true]')) continue
      const rect = element.getBoundingClientRect()
      if (rect.left < area.left - 1 || rect.right > area.right + 1) problems.push(`too wide: ${name(element)}`)
    }
    const close = [...root.children].find((child) => child.matches('button') && getComputedStyle(child).display !== 'none')
    if (close) {
      const at = close.getBoundingClientRect()
      const hit = document.elementFromPoint(at.left + at.width / 2, at.top + at.height / 2)
      if (!inside(close) || !hit || !close.contains(hit)) problems.push('the close button is covered or outside')
      if (at.width < 24 || at.height < 24) problems.push(`the close button is only ${at.width}x${at.height}`)
    }
    const title = root.querySelector('[data-slot$=-title]')
    const buttons = [...scroller.querySelectorAll('button')].filter(shown)
    const last = buttons.at(-1) ?? scroller.lastElementChild
    return {
      problems,
      atTop: scroller.scrollTop < 1 && (!title || !shown(title) || inside(title)),
      atEnd: scroller.scrollTop + scroller.clientHeight >= scroller.scrollHeight - 2 && (!last || inside(last) || last.getBoundingClientRect().height > innerHeight / 2),
      page: Math.round(scrollY + (document.querySelector('main')?.scrollTop ?? 0)),
    }
  })
}

/**
 * The scrolling area is a tab stop exactly when it scrolls and holds no control, and then the keys move it. Runs after
 * tabThrough, which marked every tab stop.
 */
async function scrollByKeys(page: Page, dialog: Locator): Promise<string[]> {
  const area = dialog.locator('[data-slot=overlay-body]')
  // The command palette and the replay arrange their own lists.
  if (await area.count() === 0) return []
  const { scrolls, stop, control } = await area.evaluate((element) => ({
    scrolls: element.scrollHeight > element.clientHeight + 1,
    stop: element.hasAttribute('data-tabbed'),
    control: element.querySelector('[data-tabbed]') !== null,
  }))
  if (stop !== (scrolls && !control)) return [stop ? 'the scrolling area is a needless tab stop' : 'the keyboard cannot scroll: nothing in the scrolling area takes the focus']
  if (!stop) return []
  const problems: string[] = []
  for (let presses = 0; presses < 5 && !await area.evaluate((element) => element === document.activeElement); presses++) await page.keyboard.press('Tab')
  const { ring, name, role } = await area.evaluate((element) => {
    const style = getComputedStyle(element)
    return { ring: style.outlineStyle !== 'none' && parseFloat(style.outlineWidth) >= 2, name: document.getElementById(element.getAttribute('aria-labelledby') ?? '')?.textContent?.trim(), role: element.getAttribute('role') }
  })
  if (!ring) problems.push('the focused scrolling area has no ring')
  if (!name || !role) problems.push('the focused scrolling area has no name or role')
  const top = () => area.evaluate((element) => element.scrollTop)
  const reaches = (key: string, done: () => Promise<boolean>) => expect.poll(done, { timeout: 2_000 }).toBe(true).catch(() => { problems.push(`the key ${key} does not scroll`) })
  const start = async () => { await page.keyboard.press('Home'); await reaches('Home', async () => await top() < 1) }
  await start()
  for (const [down, up] of [['ArrowDown', 'ArrowUp'], ['PageDown', 'PageUp']] as const) {
    await page.keyboard.press(down)
    await reaches(down, async () => await top() > 0)
    for (let presses = 0; presses < 3; presses++) await page.keyboard.press(up)
    await reaches(up, async () => await top() < 1)
  }
  await page.keyboard.press('End')
  await reaches('End', async () => (await look(dialog)).atEnd)
  await start()
  return problems
}

/** Tabs once through the dialog. Returns what had the focus without being visible. */
async function tabThrough(page: Page, dialog: Locator): Promise<string[]> {
  const problems: string[] = []
  await dialog.evaluate((root) => root.querySelectorAll('[data-tabbed]').forEach((element) => element.removeAttribute('data-tabbed')))
  for (let presses = 0; presses < 80; presses++) {
    await page.keyboard.press('Tab')
    const seen = await dialog.evaluate((root) => {
      const element = document.activeElement as HTMLElement
      if (!root.contains(element)) return 'the focus left the dialog'
      if (element.hasAttribute('data-tabbed')) return 'done'
      element.setAttribute('data-tabbed', '')
      const box = element.getBoundingClientRect()
      // Points on the part of the control that is inside the scrolling area; a copy button may lie on one of them.
      const area = (element.closest('[data-slot=overlay-body]') ?? root).getBoundingClientRect()
      const left = Math.max(box.left, area.left)
      const right = Math.min(box.right, area.right)
      const y = (Math.max(box.top, area.top) + Math.min(box.bottom, area.bottom)) / 2
      const hits = [0.1, 0.5, 0.9].map((part) => document.elementFromPoint(left + (right - left) * part, y))
      return box.top < area.bottom && box.bottom > area.top && hits.some((hit) => hit && (element.contains(hit) || hit.contains(element)))
        ? '' : `focused but not visible: ${element.tagName.toLowerCase()} "${(element.getAttribute('aria-label') ?? element.textContent ?? element.id).trim().slice(0, 40)}" (${[box.left, box.top, box.right, box.bottom].map(Math.round)}, in front: ${hits.map((hit) => hit?.tagName)})`
    })
    if (seen === 'done') return problems
    if (seen) problems.push(seen)
  }
  return [...problems, 'Tab never came back to the start']
}

/** Turns the wheel or swipes with a finger until the end is reached. An inner list first moves to its own end. */
async function scrollTo(page: Page, dialog: Locator, how: 'wheel' | 'touch', end: 'atTop' | 'atEnd'): Promise<boolean> {
  const box = (await dialog.boundingBox())!
  const down = end === 'atEnd'
  const x = Math.round(box.x + box.width / 2)
  const top = Math.max(0, box.y)
  const height = Math.min(box.y + box.height, page.viewportSize()!.height) - top
  const cdp = how === 'touch' ? await page.context().newCDPSession(page) : null
  try {
    for (let turn = 0; turn < 25; turn++) {
      if ((await look(dialog))[end]) return true
      if (cdp) {
        const y = (part: number) => Math.round(top + height * (down ? 0.85 - part * 0.7 : 0.15 + part * 0.7))
        await cdp.send('Input.dispatchTouchEvent', { type: 'touchStart', touchPoints: [{ x, y: y(0) }] })
        for (let part = 1; part <= 8; part++) await cdp.send('Input.dispatchTouchEvent', { type: 'touchMove', touchPoints: [{ x, y: y(part / 8) }] })
        await cdp.send('Input.dispatchTouchEvent', { type: 'touchEnd', touchPoints: [] })
      } else {
        await page.mouse.move(x, top + height / 2)
        await page.mouse.wheel(0, down ? 3_000 : -3_000)
      }
      await page.waitForTimeout(80)
    }
    return (await look(dialog))[end]
  } finally {
    await cdp?.detach()
  }
}

async function check(page: Page, dialog: Locator, report: (text: string) => void) {
  for (const size of sizes) {
    const say = (text: string) => report(`${size.name}: ${text}`)
    await page.setViewportSize(size)
    await dialog.evaluate(async (root, text) => {
      document.documentElement.style.fontSize = `${text * 100}%`
      // Otherwise the browser itself moves the page behind while that takes on the new size.
      document.documentElement.style.overflowAnchor = 'none'
      await Promise.all(root.getAnimations({ subtree: true }).filter((animation) => animation.effect?.getComputedTiming().endTime !== Infinity).map((animation) => animation.finished.catch(() => undefined)))
      const scroller = root.querySelector('[data-slot=overlay-body]') ?? root
      scroller.scrollTop = 0
    }, size.text)
    // The page behind takes on the new size as well; wait until it is still.
    for (let last = -1, now = (await look(dialog)).page; last !== now;) {
      await page.waitForTimeout(100)
      last = now
      now = (await look(dialog)).page
    }
    const start = await look(dialog)
    start.problems.forEach(say)
    if (!start.atTop) say('the title is not visible at the top')
    for (const how of size.text === 1 ? ['wheel', 'touch'] as const : ['wheel'] as const) {
      for (const end of ['atEnd', 'atTop'] as const) {
        if (!await scrollTo(page, dialog, how, end)) say(`${how} does not reach the ${end === 'atEnd' ? 'last button' : 'title'}`)
        const now = await look(dialog)
        now.problems.filter((problem) => !start.problems.includes(problem)).forEach((problem) => say(`after ${how}: ${problem}`))
      }
    }
    await page.mouse.move(1, 1)
    await page.mouse.wheel(0, 500)
    for (const problem of await tabThrough(page, dialog)) say(problem)
    for (const problem of await scrollByKeys(page, dialog)) say(problem)
    if ((await look(dialog)).page !== start.page) say(`the page behind moved from ${start.page} to ${(await look(dialog)).page}`)

    // Lists and menus that open from the dialog fit on the screen.
    if (size.width !== 320) continue
    const triggers = dialog.locator('button[role=combobox]:visible:enabled,button[aria-haspopup=menu]:visible:enabled')
    for (let index = 0; index < Math.min(3, await triggers.count()); index++) {
      const trigger = triggers.nth(index)
      const label = await trigger.getAttribute('aria-label') ?? await trigger.textContent()
      await trigger.click()
      const popup = page.locator(popups).last()
      if (!await popup.waitFor({ timeout: 3_000 }).then(() => true, () => false)) {
        say(`"${label?.trim()}" opens no list`)
        continue
      }
      const cut = await popup.evaluate(async (element) => {
        await Promise.all(element.getAnimations().map((animation) => animation.finished.catch(() => undefined)))
        const box = element.getBoundingClientRect()
        const fits = box.top >= -1 && box.left >= -1 && box.bottom <= innerHeight + 1 && box.right <= innerWidth + 1 && box.height > 40
        return fits ? '' : [box.left, box.top, box.right, box.bottom].map(Math.round).join()
      })
      if (cut) say(`what "${label?.trim()}" opens does not fit: ${cut}`)
      await page.keyboard.press('Escape')
      await expect(popup).toBeHidden({ timeout: 3_000 }).catch(() => say(`"${label?.trim()}" stays open`))
    }
  }
  await page.setViewportSize(sizes[0])
  await page.evaluate(() => { document.documentElement.style.fontSize = '' })
}

type Data = { run: string; target: string; userId: string; app: string; pixels: string; dashboard: number }

let created: Promise<Data> | undefined

/** Creates what the dialogs need, once for all tests. The names are new each time, so a server can be used again. */
async function create(page: Page, owner: Owner): Promise<Data> {
  const post = async (url: string, data: unknown) => {
    const response = await page.request.post(url, { headers: owner.apiHeaders, data })
    expect(response.ok(), `${url}: ${await response.text()}`).toBe(true)
    return await response.json()
  }
  const run = Date.now().toString(36)
  const target = `overlay-${run}@supermetry.test`
  const orgApi = `/api/private/orgs/${owner.orgId}`
  const siteApi = `/api/private/sites/${owner.siteId}`
  sql(owner, `insert into users(email,name,password_hash) select '${target}','Overlay Target',password_hash from users where email='${owner.email}' on conflict do nothing`)
  const userId = sql(owner, `select id from users where email='${target}'`)
  await post(`${siteApi}/links`, { slug: `overlay-${run}`, name: `Overlay link ${run}`, destination: 'https://supermetry.com/' })
  await post(`${orgApi}/api-keys`, { name: `Overlay key ${run}`, scopes: ['stats:read'] })
  const app = await post('/api/private/sites', { name: `Overlay app ${run}`, kind: 'app', timezone: 'UTC', retention_days: 365 })
  await post(`/api/private/sites/${app.id}/ingest-keys`, {})
  const pixels = await post('/api/private/sites', { name: `Overlay pixels ${run}`, kind: 'pixel', timezone: 'UTC', retention_days: 365 })
  await post(`/api/private/sites/${pixels.id}/pixels`, { name: `Overlay pixel ${run}` })
  const dashboard = await post(`${siteApi}/dashboards`, {
    name: `Overlay dashboard ${run}`,
    layout: { schema_version: 1, period: '30d', widgets: [{ id: 'kpis', kind: 'kpi_strip', title: 'Headline numbers', x: 0, y: 0, w: 12, h: 2, config: { metrics: ['visitors'] } }] },
  })
  return { run, target, userId, app: app.slug, pixels: pixels.slug, dashboard: dashboard.id }
}

type Area = 'navigation and dashboards' | 'project pages' | 'organization settings' | 'account and administration'

async function prepare(page: Page, owner: Owner): Promise<Record<Area, Dialog[]>> {
  const { run, target, userId, app, pixels, dashboard } = await (created ??= create(page, owner))
  const org = `/app/${owner.orgSlug}`
  const site = `${org}/${owner.siteSlug}`
  await page.context().addCookies(owner.storageState.cookies)
  // The test server has no updater, no storage for exports and no GitHub.
  await page.route('**/api/private/admin/update', (route) => route.fulfill({ json: updateStatus }))
  const schedule = {
    id: 1, name: 'Overlay export', site_id: null, frequency: 'daily', incremental: true, endpoint: 'https://s3.example.com', region: 'eu', bucket: 'overlay',
    prefix: '', access_key_id: 'key', secret_set: true, path_style: false, enabled: true, next_run_at: '2026-10-02T03:00:00Z', last_run_at: null, last_status: null, last_error: null,
  }
  const exportRun = (id: number) => ({ id, started_at: '2026-10-01T03:00:00Z', finished_at: '2026-10-01T03:01:00Z', status: 'succeeded', from_day: '2026-09-30', to_day: '2026-09-30', bytes: 1000, error: '' })
  await page.route('**/export-schedules', (route) => route.fulfill({ json: { schedules: [schedule] } }))
  await page.route('**/export-schedules/1/runs', (route) => route.fulfill({ json: { runs: Array.from({ length: 20 }, (_, id) => exportRun(id + 1)) } }))
  await page.route('**/github-stars/repos', (route) => route.fulfill({ json: { data: [{
    id: 1, repo: 'acme/overlay', enabled: true, time_zone: 'UTC', has_token: true, public_counter: false, public_count_url: '', webhook_url: 'https://supermetry.test/hook',
    last_webhook_at: null, last_reconcile_at: '2026-10-01T03:00:00Z', last_error: '',
  }] } }))

  const range = 'period=custom&from=2026-09-28&to=2026-09-30'
  const keys = `${org}/settings/api-keys`
  const exports = `${org}/settings/exports`
  const stars = `${org}/github-stars/acme/overlay`
  const editor = async (page: Page) => { await button(page, 'Edit dashboard').click() }
  return {
    'navigation and dashboards': [
      { name: 'shortcuts', path: org, open: (page) => page.keyboard.press('?') },
      { name: 'about', path: org, open: fromMenu('Help', 'About Supermetry') },
      { name: 'command palette', path: site, open: (page) => page.keyboard.press('Control+k') },
      { name: 'navigation', path: site, open: press(/toggle sidebar/i) },
      { name: 'page panel', path: `${site}/events`, open: (page) => page.keyboard.press('Control+.') },
      { name: 'dashboard filters', path: `${site}?${range}`, open: press('Filters') },
      { name: 'add a filter', path: `${site}?${range}`, open: async (page) => { await press('Filters')(page); await inDialog('Add filter')(page) } },
      { name: 'save a segment', path: `${site}?${range}&f=${encodeURIComponent('country:is:IN')}`, open: async (page) => { await press('Filters')(page); await inDialog('Segments')(page); await page.getByRole('menuitem', { name: /as segment/i }).click() } },
      { name: 'annotation', path: `${site}?${range}`, open: press('Add annotation') },
      { name: 'full report', path: `${site}?${range}`, open: press('View all Location') },
      { name: 'country', path: `${site}?${range}`, open: async (page) => { const country = page.getByRole('region', { name: 'Where' }).locator('path[role=button][data-country]').first(); await country.focus(); await page.keyboard.press('Enter') } },
      { name: 'new dashboard', path: `${site}?${range}`, open: fromMenu(/Switch dashboard/, /new dashboard/i) },
      { name: 'add a widget', path: `${site}?dash=${dashboard}`, open: async (page) => { await editor(page); await press('Add widget')(page) } },
      { name: 'delete a dashboard', path: `${site}?dash=${dashboard}`, open: async (page) => { await editor(page); await press('Delete')(page) } },
    ],
    'project pages': [
      { name: 'session', path: `${site}/sessions?${range}`, open: (page) => page.getByRole('list', { name: /sessions/i }).getByRole('button').first().click() },
      { name: 'new link', path: `${site}/links`, open: press('Create link') },
      { name: 'link as QR code', path: `${site}/links`, open: press(`QR code Overlay link ${run}`) },
      { name: 'delete a link', path: `${site}/links`, open: press(`Delete Overlay link ${run}`) },
      { name: 'new alert', path: `${site}/settings/alerts`, open: press('Create alert') },
      { name: 'shorter retention', path: `${site}/settings/general`, open: async (page) => { await page.locator('#site-retention').selectOption('30'); await press('Save changes')(page) } },
      { name: 'new alert rule', path: `${org}/${app}/settings/alerts`, open: press('Create rule') },
      { name: 'app key', path: `${org}/${app}/settings/app`, open: async (page) => { await press('Rotate key')(page); await press('Rotate')(page) } },
      { name: 'erase data', path: `${org}/${app}/settings/app`, open: async (page) => { await page.locator('#erase-user-id').fill('someone'); await press('Erase data')(page) } },
      { name: 'new pixel', path: `${org}/${pixels}`, open: press('Create pixel') },
      { name: 'delete a pixel', path: `${org}/${pixels}`, open: press(`Delete Overlay pixel ${run}`) },
      { name: 'delete a project', path: `${org}/sites`, open: fromMenu(`Actions for Overlay app ${run}`, /delete/i) },
    ],
    'organization settings': [
      { name: 'new notification channel', path: `${org}/settings/notifications`, open: async (page) => { await press('Add channel')(page); await page.locator('#channel-kind').selectOption('telegram') } },
      {
        name: 'new API key', path: keys, open: press('Create key'),
        steps: [
          { name: 'access', go: inDialog('Next') },
          { name: 'the key', go: inDialog('Create key') },
        ],
      },
      { name: 'roll an API key', path: keys, open: fromMenu(`Actions for Overlay key ${run}`, 'Roll key'), steps: [{ name: 'the key', go: inDialog('Roll key') }] },
      { name: 'API key details', path: keys, open: fromMenu(`Actions for Overlay key ${run}`, 'Details') },
      { name: 'revoke an API key', path: keys, open: fromMenu(`Actions for Overlay key ${run}`, 'Revoke') },
      { name: 'new export', path: exports, open: press('New schedule') },
      { name: 'export history', path: exports, open: fromMenu('Actions for Overlay export', 'Run history') },
      { name: 'delete an export', path: exports, open: fromMenu('Actions for Overlay export', /^delete/i) },
      { name: 'leave the organization', path: `${org}/settings/members`, open: press('Leave organization') },
      { name: 'delete the organization', path: `${org}/settings`, open: press('Delete organization') },
      { name: 'add a repository', path: `${org}/github-stars`, open: press('Add repository') },
      { name: 'repository settings', path: stars, open: press('Settings') },
      { name: 'rotate a repository secret', path: stars, open: press('Rotate secret') },
      { name: 'remove a repository', path: stars, open: press('Remove'), steps: [{ name: 'with its data', go: inDialog('Remove repository and all its data') }] },
    ],
    'account and administration': [
      { name: 'two-factor sign-in', path: '/app/account/security', open: press('Set up authenticator') },
      { name: 'sign out other sessions', path: '/app/account/sessions', open: press('Sign out others') },
      { name: 'delete the account', path: '/app/account/profile', open: async (page) => { await page.locator('#delete-password').fill(owner.password); await press('Delete account')(page) } },
      {
        name: 'new user', path: '/app/admin/users', open: press('Add user'),
        steps: [{ name: 'the link', go: async (page) => { await page.locator('#admin-new-email').fill(`overlay-new-${Date.now().toString(36)}@supermetry.test`); await inDialog('Create user')(page) } }],
      },
      { name: 'disable a user', path: '/app/admin/users', open: press(`Disable ${target}`) },
      { name: 'sign in as a user', path: '/app/admin/users', open: press(`Sign in as user: ${target}`) },
      { name: 'end the sessions of a user', path: `/app/admin/users/${userId}`, open: press(/revoke|sign out/i) },
      { name: 'reset the password of a user', path: `/app/admin/users/${userId}`, open: press('Send password reset') },
      { name: 'update', path: '/app/admin/update', open: press('Update to 1.3.0') },
    ],
  }
}

for (const area of ['navigation and dashboards', 'project pages', 'organization settings', 'account and administration'] as const) test(`every dialog can be used on a small screen and with large text: ${area}`, async ({ page, owner }) => {
  test.setTimeout(240_000)
  page.setDefaultTimeout(10_000)
  const dialogs = (await prepare(page, owner))[area]
  const problems: string[] = []
  for (const item of dialogs) {
    await test.step(item.name, async () => {
      const report = (text: string) => { problems.push(`${item.name}, ${text}`) }
      try {
        await page.goto(item.path)
        await page.locator('main').getByRole('heading').first().waitFor()
        // The dashboard grows and shrinks while its cards load, which moves the page behind by itself.
        if (item.path.includes('period=')) await page.waitForLoadState('networkidle', { timeout: 3_000 }).catch(() => undefined)
        const dialog = page.locator(overlay).last()
        await item.open(page)
        await dialog.waitFor()
        await check(page, dialog, report)
        for (const step of item.steps ?? []) {
          await step.go(page)
          await expect(dialog.locator('[data-slot$=-title]')).toBeVisible()
          await expect.poll(async () => (await look(dialog)).atTop, { message: 'a new step starts at the top', timeout: 5_000 }).toBe(true)
          await check(page, dialog, (text) => report(`${step.name}, ${text}`))
        }
      } catch (error) {
        report(`stopped: ${error instanceof Error ? error.message.split('\n').slice(0, 4).join(' ') : error}`)
      }
    })
  }
  expect(problems.join('\n')).toBe('')
})

test('a dialog whose only control is the close button scrolls with the keyboard, also on a desktop', async ({ page, owner }) => {
  test.setTimeout(120_000)
  const all = Object.values(await prepare(page, owner)).flat()
  // A visit with 60 events.
  await page.route(/\/api\/private\/sessions\/[^/?]+(\?|$)/, async (route) => {
    const response = await route.fetch()
    const detail = await response.json() as { timeline: unknown[] }
    await route.fulfill({ response, json: { ...detail, timeline: Array.from({ length: 60 }, (_, index) => detail.timeline[index % detail.timeline.length]) } })
  })
  const problems: string[] = []
  for (const { name, width, height, text } of [
    { name: 'session', width: 1280, height: 800, text: 1 },
    { name: 'session', width: 320, height: 568, text: 1 },
    { name: 'export history', width: 1280, height: 800, text: 1 },
    { name: 'export history', width: 320, height: 568, text: 1 },
    { name: 'shortcuts', width: 667, height: 375, text: 1 },
    { name: 'shortcuts', width: 320, height: 568, text: 2 },
    { name: 'API key details', width: 667, height: 375, text: 1 },
  ]) {
    await test.step(`${name}, ${width}x${height}, text ${text * 100}%`, async () => {
      const item = all.find((dialog) => dialog.name === name)!
      const say = (problem: string) => problems.push(`${name}, ${width}x${height}, text ${text * 100}%: ${problem}`)
      await page.setViewportSize({ width, height })
      await page.goto(item.path)
      await page.locator('main').getByRole('heading').first().waitFor()
      await page.evaluate((size) => { document.documentElement.style.fontSize = `${size * 100}%` }, text)
      if (name === 'session') await page.getByRole('button', { name: /^View session/ }).filter({ visible: true }).first().click()
      else await item.open(page)
      const dialog = page.locator(overlay).last()
      const area = dialog.locator('[data-slot=overlay-body]')
      await expect.poll(() => area.evaluate((element) => element.scrollHeight - element.clientHeight), { message: `${name} has more than fits` }).toBeGreaterThan(5)
      // Right after opening, wherever the dialog put the focus.
      await page.keyboard.press('End')
      await expect.poll(async () => (await look(dialog)).atEnd, { timeout: 2_000 }).toBe(true).catch(() => say('End does not scroll right after opening'))
      for (const problem of [...await tabThrough(page, dialog), ...await scrollByKeys(page, dialog)]) say(problem)
    })
  }
  expect(problems.join('\n')).toBe('')
})

test('long German headings of a form stay inside the dialog with large text', async ({ page, owner }) => {
  const { 'project pages': dialogs } = await prepare(page, owner)
  await page.addInitScript(() => localStorage.setItem('supermetry.locale', 'de'))
  for (const [name, opener] of [['new link', 'Link erstellen'], ['new alert', 'Alarm erstellen']] as const) {
    await page.goto(dialogs.find((dialog) => dialog.name === name)!.path)
    await expect(page.locator('html')).toHaveAttribute('lang', 'de')
    await page.locator('main').getByRole('button', { name: opener }).first().click()
    const dialog = page.locator(overlay).last()
    await dialog.locator('legend').first().waitFor()
    await page.evaluate(() => { document.documentElement.style.fontSize = '200%' })
    expect(await dialog.locator('[data-slot=overlay-body]').evaluate((element) => element.scrollWidth - element.clientWidth), name).toBeLessThanOrEqual(1)
  }
})

/** What has the focus once every dialog is closed with Escape: the title, or the control with its name. */
async function closeAll(page: Page): Promise<string> {
  for (let turn = 0; turn < 4 && await page.locator(overlay).count(); turn++) {
    const open = await page.locator(overlay).count()
    await page.locator(overlay).last().evaluate((root) => new Promise<void>((resolve) => {
      const wait = () => root.contains(document.activeElement) ? resolve() : requestAnimationFrame(wait)
      wait()
    }))
    await page.keyboard.press('Escape')
    const closed = await expect.poll(() => page.locator(overlay).count(), { timeout: 1_000 }).toBeLessThan(open).then(() => true, () => false)
    // A key that is shown only once: Escape does not close it.
    if (!closed) await page.locator(overlay).last().getByRole('button', { name: 'Close' }).last().click()
  }
  await expect(page.locator(overlay)).toHaveCount(0)
  const focused = () => page.evaluate(() => {
    const element = document.activeElement
    return element && element !== document.body ? `${element.tagName.toLowerCase()} ${element.getAttribute('aria-label') ?? element.textContent?.trim().slice(0, 40)}` : ''
  })
  await expect.poll(focused, { timeout: 2_000 }).not.toBe('').catch(() => undefined)
  return focused()
}

for (const width of [320, 1280]) test(`the focus returns to the control that opened a dialog, ${width} px`, async ({ page, owner }) => {
  test.setTimeout(240_000)
  page.setDefaultTimeout(10_000)
  await page.setViewportSize({ width, height: width === 320 ? 568 : 800 })
  const problems: string[] = []
  // On a desktop one dialog of each way to open one is enough: a menu, a key, a button, a row and a step before.
  const desktop = ['about', 'command palette', 'annotation', 'delete a dashboard', 'session', 'delete a link', 'app key', 'roll an API key', 'disable a user']
  // Opened with a key while nothing had the focus, or with a button that is gone afterwards.
  const toTitle = ['shortcuts', 'command palette', 'page panel']
  for (const item of Object.values(await prepare(page, owner)).flat()) {
    if (width === 1280 && !desktop.includes(item.name)) continue
    await test.step(item.name, async () => {
      try {
        await page.goto(item.path)
        await page.locator('main').getByRole('heading').first().waitFor()
        if (item.name === 'session') await page.getByRole('button', { name: /^View session/ }).filter({ visible: true }).first().click()
        else if (item.name === 'repository settings') await button(page.locator('main'), 'Settings').click()
        else await item.open(page)
        await page.locator(overlay).last().waitFor()
        const focused = await closeAll(page)
        if (!focused) problems.push(`${item.name}: nothing has the focus`)
        else if (/^h\d/.test(focused) && !toTitle.includes(item.name)) problems.push(`${item.name}: the focus went to the title`)
      } catch (error) {
        problems.push(`${item.name} stopped: ${error instanceof Error ? error.message.split('\n').slice(0, 4).join(' ') : error}`)
      }
    })
  }
  expect(problems.join('\n')).toBe('')
})

test('the focus stays in the API key wizard when the password dialog over it is cancelled, and goes to the title when the wizard was open from the start', async ({ page, owner }) => {
  await page.context().addCookies(owner.storageState.cookies)
  await page.route('**/api-keys', (route) => route.request().method() === 'POST'
    ? route.fulfill({ status: 403, contentType: 'application/problem+json', json: { title: 'Password needed', status: 403, code: 'reauth_required' } })
    : route.continue())
  await page.goto(`/app/${owner.orgSlug}/settings/api-keys?create=1`)
  const wizard = page.getByRole('dialog').first()
  await wizard.getByRole('button', { name: 'Next' }).click()
  const send = wizard.getByRole('button', { name: 'Create key' })
  for (const how of ['Escape', 'Cancel']) {
    await send.click()
    const password = page.locator('#reauth-password')
    await expect(password).toBeFocused()
    if (how === 'Escape') await page.keyboard.press('Escape')
    else await page.getByRole('dialog').last().getByRole('button', { name: 'Cancel' }).click()
    await expect(password).toBeHidden()
    await expect(send).toBeFocused()
  }
  await page.keyboard.press('Escape')
  await expect(wizard).toBeHidden()
  await expect(page.locator('main h1')).toBeFocused()
})

test('a click into a form dialog and Page Down draw no ring around the dialog', async ({ page, owner }) => {
  await page.setViewportSize({ width: 667, height: 375 })
  await page.context().addCookies(owner.storageState.cookies)
  await page.goto(`/app/${owner.orgSlug}/${owner.siteSlug}/links`)
  await button(page, 'Create link').click()
  const area = page.locator('[data-slot=overlay-body]')
  await page.locator('[data-slot=dialog-title]').click()
  await expect(area).toBeFocused()
  await page.keyboard.press('PageDown')
  await expect.poll(() => area.evaluate((element) => element.scrollTop)).toBeGreaterThan(5)
  expect(await area.evaluate((element) => getComputedStyle(element).outlineStyle)).toBe('none')
})

test('after a new app and a saved channel the focus stays on the page, and a failed copy leaves with its page', async ({ page, owner }) => {
  const run = Date.now().toString(36)
  await page.context().addCookies(owner.storageState.cookies)
  // As over plain HTTP in a browser that refuses to copy.
  await page.addInitScript(() => {
    Object.defineProperty(navigator, 'clipboard', { value: undefined })
    document.execCommand = () => false
  })
  const org = `/app/${owner.orgSlug}`
  const focused = () => page.evaluate(() => document.activeElement?.tagName)

  await page.goto(`${org}/sites/new`)
  await page.getByRole('radio', { name: /app/i }).first().click()
  await page.getByLabel(/name/i).first().fill(`Focus app ${run}`)
  await button(page, 'Create app').click()
  await expect(page).toHaveURL(/settings\/installation$/)
  // The DSN is there, and in the snippet.
  const dsn = await page.getByLabel('DSN', { exact: true }).textContent()
  expect(dsn).toMatch(/^https?:\/\/\w+@/)
  await expect(page.getByLabel('JavaScript (browser) setup')).toContainText(dsn!)
  await expect.poll(focused).toBe('H1')

  await page.goto(`${org}/settings/notifications`)
  await button(page, 'Add channel').click()
  await page.locator('#channel-name').fill(`Focus channel ${run}`)
  await page.locator('#channel-recipients').fill('channel@supermetry.test')
  await page.keyboard.press('Enter')
  await expect(page.getByRole('heading', { name: `Focus channel ${run}` })).toBeVisible()
  await expect(button(page, 'Add channel')).toBeFocused()

  await page.goto(`${org}/${owner.siteSlug}/links`)
  const created = await page.request.post(`/api/private/sites/${owner.siteId}/links`, { headers: owner.apiHeaders, data: { slug: `focus-${run}`, name: `Focus link ${run}`, destination: 'https://supermetry.com/' } })
  expect(created.ok()).toBe(true)
  await page.reload()
  await page.getByRole('button', { name: /^copy/i }).first().click()
  const text = page.locator('[data-sonner-toast] textarea')
  await expect(text).toBeVisible()
  await page.keyboard.press('Control+k')
  await page.getByRole('dialog').getByRole('combobox').fill('Notifications')
  await page.getByRole('option', { name: /notifications/i }).first().click()
  await expect(page).not.toHaveURL(/links/)
  await expect(text).toHaveCount(0)
})
