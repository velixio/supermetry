import { randomUUID } from 'node:crypto'

import type { APIRequestContext, BrowserContext, Page, Request } from '@playwright/test'

import { expect, test, type Owner } from './fixtures'
import { streamPath, streamProxy } from './stream-proxy'

const status = (page: Page) => page.locator('[data-live-state]')
const isPoll = (request: Request) => new URL(request.url()).pathname === '/api/private/realtime'

/** Records a page view or an event as the tracker would, of a new visitor unless one is named. */
async function visit(request: APIRequestContext, owner: Owner, path: string, { name = 'pageview', visitor = randomUUID() } = {}) {
  const response = await request.post('/api/public/v1/events', {
    headers: { Origin: 'http://site1.test', 'User-Agent': `Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/140.0.0.0 Safari/537.36 ${visitor}` },
    data: { name, url: `http://site1.test${path}`, site: owner.sitePublicID },
  })
  expect(response.ok(), await response.text()).toBe(true)
}

/** Counts the stream requests of every tab of a context. */
function countStreams(context: BrowserContext) {
  const streams: Request[] = []
  context.on('request', (request) => { if (new URL(request.url()).pathname === streamPath) streams.push(request) })
  return streams
}

const realtime = (owner: Owner) => `/app/${owner.orgSlug}/${owner.siteSlug}/realtime`

test('shows a new page view within 2 s without a reload or a polling timer', async ({ page, owner, request }) => {
  await owner.login(page, realtime(owner))
  await expect(status(page)).toHaveAttribute('data-live-state', 'live')
  await expect(status(page)).toHaveRole('status')
  // Past the page's own first request, so that polling could not explain the update.
  await page.waitForTimeout(6_000)
  const polls: Request[] = []
  page.on('request', (item) => { if (isPoll(item)) polls.push(item) })
  await page.waitForTimeout(11_000)
  expect(polls).toHaveLength(0)

  const path = `/live-${randomUUID().slice(0, 8)}`
  await visit(request, owner, path)
  const topPages = page.locator('[data-slot=card]').filter({ hasText: 'Top pages' })
  await expect(topPages.getByText(path)).toBeVisible({ timeout: 2_000 })
  await expect(page.getByRole('listitem', { name: 'Recent activity item' }).filter({ hasText: path })).toBeVisible({ timeout: 2_000 })
})

test('two tabs share one connection, and the second takes over when the first closes', async ({ page, owner, request }) => {
  const streams = countStreams(page.context())
  await owner.login(page, realtime(owner))
  await expect(status(page)).toHaveAttribute('data-live-state', 'live')
  const second = await page.context().newPage()
  await second.goto(realtime(owner))
  await expect(status(second)).toHaveAttribute('data-live-state', 'live')
  expect(streams).toHaveLength(1)

  const shared = `/shared-${randomUUID().slice(0, 8)}`
  await visit(request, owner, shared)
  for (const tab of [page, second]) await expect(tab.getByText(shared).first()).toBeVisible({ timeout: 2_000 })
  expect(streams).toHaveLength(1)

  await page.close()
  await expect.poll(() => streams.length).toBe(2)
  await second.waitForTimeout(1_500)
  const after = `/after-${randomUUID().slice(0, 8)}`
  await visit(request, owner, after)
  await expect(second.getByText(after).first()).toBeVisible({ timeout: 2_000 })
  await expect(status(second)).toHaveAttribute('data-live-state', 'live')
})

test('falls back to polling when the stream is cut, and returns to it', async ({ page, owner, request }) => {
  test.setTimeout(120_000)
  // The route cannot cut an open response, so the first connection is one that ends by itself.
  let cut = true
  await page.route(`**${streamPath}*`, async (route) => {
    if (!cut) return route.continue()
    if (streams.length > 1) return route.abort()
    const at = new Date().toISOString()
    const data = { v: 1, at, site_id: owner.siteId, active_visitors: 0, visitors_last_30m: 0 }
    await route.fulfill({ contentType: 'text/event-stream', body: `event: snapshot\ndata: ${JSON.stringify(data)}\n\n` })
  })
  const streams = countStreams(page.context())
  await owner.login(page, realtime(owner))
  await expect(status(page)).toHaveAttribute('data-live-state', 'reconnecting', { timeout: 10_000 })
  await expect(status(page)).toHaveAttribute('data-live-state', 'polling', { timeout: 15_000 })
  await expect(status(page)).toHaveText(/every 5 seconds/)

  const path = `/polled-${randomUUID().slice(0, 8)}`
  await visit(request, owner, path)
  await expect(page.getByText(path).first()).toBeVisible({ timeout: 8_000 })

  cut = false
  await expect(status(page)).toHaveAttribute('data-live-state', 'live', { timeout: 60_000 })
})

test('polls after a single request when the server has the stream turned off', async ({ page, owner, request }) => {
  await page.route(`**${streamPath}*`, (route) => route.fulfill({
    status: 404,
    contentType: 'application/problem+json',
    body: JSON.stringify({ type: 'https://supermetry.com/problems/realtime-stream-disabled', title: 'Not found', status: 404 }),
  }))
  const streams = countStreams(page.context())
  await owner.login(page, realtime(owner))
  await expect(status(page)).toHaveAttribute('data-live-state', 'polling')
  const path = `/off-${randomUUID().slice(0, 8)}`
  await visit(request, owner, path)
  await expect(page.getByText(path).first()).toBeVisible({ timeout: 8_000 })
  expect(streams).toHaveLength(1)
})

test('updates the header count on the overview, and signing out in one tab stops the stream of all', async ({ page, owner, request }) => {
  const streams = countStreams(page.context())
  await owner.login(page, `/app/${owner.orgSlug}/${owner.siteSlug}`)
  await expect.poll(() => streams.length).toBe(1)
  const badge = page.getByRole('banner').getByText(/^\d+ live$/)
  const count = async () => parseInt(await badge.innerText(), 10)
  await page.waitForTimeout(3_000)
  const before = await count()
  await visit(request, owner, '/badge')
  await expect.poll(count, { timeout: 2_000 }).toBe(before + 1)

  const second = await page.context().newPage()
  await second.goto(realtime(owner))
  await expect(status(second)).toHaveAttribute('data-live-state', 'live')
  await second.getByRole('button', { name: /Account/ }).click()
  await second.getByRole('menuitem', { name: 'Log out', exact: true }).click()
  for (const tab of [page, second]) await expect(tab).toHaveURL(/\/login/)
  const ended = streams.length
  await page.waitForTimeout(5_000)
  expect(streams).toHaveLength(ended)
})

test('recovers by itself when the first answer for the page fails', async ({ page, owner }) => {
  let fails = true
  await page.route((url) => url.pathname === '/api/private/realtime', (route) => fails
    ? route.fulfill({ status: 503, contentType: 'application/problem+json', body: '{"title":"Service unavailable","status":503}' })
    : route.continue())
  await owner.login(page, realtime(owner))
  await expect(page.getByRole('button', { name: 'Retry' })).toBeVisible()
  fails = false
  await expect(status(page)).toHaveAttribute('data-live-state', 'live', { timeout: 15_000 })
})

test('shows an event sent while the stream was cut, and survives a 404 of a proxy', async ({ page, owner, request, baseURL }) => {
  test.setTimeout(120_000)
  const proxy = await streamProxy(baseURL!)
  try {
    const visitor = randomUUID()
    await visit(request, owner, '/before', { visitor })
    await owner.login(page)
    await page.goto(proxy.url + realtime(owner))
    await expect(status(page)).toHaveAttribute('data-live-state', 'live')
    // Past the request that follows every connection, so that it cannot bring the event.
    await page.waitForTimeout(6_500)

    // The visitor is counted already, so no number tells of this event.
    proxy.cut()
    const name = `gap-${randomUUID().slice(0, 8)}`
    await visit(request, owner, '/before', { name, visitor })
    await expect(page.getByText(name).first()).toBeVisible({ timeout: 15_000 })
    await expect(status(page)).toHaveAttribute('data-live-state', 'live')
    expect(proxy.asked).toHaveLength(2)

    proxy.refuseNext = 404
    proxy.cut()
    await expect(status(page)).toHaveAttribute('data-live-state', 'polling', { timeout: 15_000 })
    await expect(status(page)).toHaveAttribute('data-live-state', 'live', { timeout: 60_000 })
  } finally {
    proxy.close()
  }
})

test('serves tabs on two sites that join late, and the allowed one after access to the other is lost', async ({ page, owner, request, baseURL }) => {
  test.setTimeout(120_000)
  const headers = { ...owner.apiHeaders, 'X-Supermetry-Org': String(owner.orgId), Origin: baseURL! }
  const created = await request.post('/api/private/sites', { headers, data: { name: `Second ${randomUUID().slice(0, 8)}`, hosts: ['second.test'], timezone: 'UTC', retention_days: 0, revenue_currency: 'USD' } })
  expect(created.ok(), await created.text()).toBe(true)
  const second = await created.json() as { id: number; slug: string }
  const proxy = await streamProxy(baseURL!)
  try {
    const email = `stream-${randomUUID().slice(0, 8)}@supermetry.test`
    const password = 'realtime-stream-test-password'
    const invited = await request.post(`/api/private/orgs/${owner.orgId}/invitations`, { headers, data: { email, role: 'viewer', site_ids: [owner.siteId, second.id] } })
    expect(invited.ok(), await invited.text()).toBe(true)
    const token = new URL((await invited.json() as { link: string }).link).searchParams.get('token')
    const accepted = await request.post(`/api/private/invitations/${token}/accept`, { headers: { Origin: baseURL! }, data: { name: 'Stream viewer', password } })
    expect(accepted.ok(), await accepted.text()).toBe(true)
    const { user_id: user } = await accepted.json() as { user_id: number }

    // Not through the proxy: the page after signing in opens a stream of its own.
    await page.goto('/login')
    await page.getByLabel('Email', { exact: true }).fill(email)
    await page.getByLabel('Password', { exact: true }).fill(password)
    await page.getByRole('button', { name: 'Sign in', exact: true }).click()
    await expect(page).toHaveURL(/\/app\//)

    proxy.delayMs = 3_000
    await page.goto(proxy.url + realtime(owner))
    await expect.poll(() => proxy.asked.length).toBe(1)
    const other = await page.context().newPage()
    await other.goto(`${proxy.url}/app/${owner.orgSlug}/${second.slug}/realtime`)
    for (const tab of [page, other]) await expect(status(tab)).toHaveAttribute('data-live-state', 'live', { timeout: 20_000 })
    const both = `site_id=${owner.siteId}&site_id=${second.id}`
    expect(proxy.asked).toEqual([`site_id=${owner.siteId}`, both])

    proxy.delayMs = 0
    const limited = await request.patch(`/api/private/orgs/${owner.orgId}/members/${user}`, { headers, data: { site_ids: [second.id] } })
    expect(limited.ok(), await limited.text()).toBe(true)
    // The server checks access again every 15 s.
    await expect.poll(() => proxy.asked.at(-1), { timeout: 40_000 }).toBe(`site_id=${second.id}`)
    await expect(status(other)).toHaveAttribute('data-live-state', 'live', { timeout: 15_000 })
    await other.waitForTimeout(5_000)
    expect(proxy.asked).toEqual([`site_id=${owner.siteId}`, both, both, `site_id=${second.id}`])
  } finally {
    proxy.close()
    await request.delete(`/api/private/sites/${second.id}`, { headers })
  }
})
