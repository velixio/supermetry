import { randomUUID } from 'node:crypto'

import type { APIRequestContext, BrowserContext, Page, Request } from '@playwright/test'

import { expect, test, type Owner } from './fixtures'

const streamPath = '/api/private/realtime/stream'
const status = (page: Page) => page.locator('[data-live-state]')
const isPoll = (request: Request) => new URL(request.url()).pathname === '/api/private/realtime'

/** Records a page view of a new visitor, as the tracker would. */
async function visit(request: APIRequestContext, owner: Owner, path: string) {
  const response = await request.post('/api/public/v1/events', {
    headers: { Origin: 'http://site1.test', 'User-Agent': `Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/140.0.0.0 Safari/537.36 ${randomUUID()}` },
    data: { name: 'pageview', url: `http://site1.test${path}`, site: owner.sitePublicID },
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
