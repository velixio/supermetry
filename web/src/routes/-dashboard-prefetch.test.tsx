import '@testing-library/jest-dom/vitest'
import { QueryClientProvider } from '@tanstack/react-query'
import { createMemoryHistory, createRouter, RouterProvider } from '@tanstack/react-router'
import { cleanup, render } from '@testing-library/react'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'

const { get, post } = vi.hoisted(() => ({ get: vi.fn(), post: vi.fn() }))

vi.mock('@/lib/api', async (importOriginal) => ({
  ...(await importOriginal<typeof import('@/lib/api')>()),
  api: { GET: get, POST: post },
}))

vi.mock('@/components/Sidebar', async (importOriginal) => ({
  ...(await importOriginal<typeof import('@/components/Sidebar')>()),
  SupermetrySidebar: () => null,
}))

import { rememberInterval } from '@/lib/chart'
import { queryClient } from '@/lib/queryClient'
import { routeTree } from '@/routeTree.gen'
import { parseSearch, stringifySearch } from '@/router'
import { settle } from '@/test/settle'

const site = { id: 7, name: 'Shop', slug: 'shop', public_id: 'shop00000001', kind: 'web', timezone: 'UTC', allowed_hosts: ['shop.example'], tracking_policy: { instance_mode: 'identified', effective_mode: 'identified', configured_profiles_enabled: true, restrictions: [] } }
const me = {
  user: { id: 1, name: 'Owner', email: 'owner@example.com' },
  memberships: [{ org: { id: 1, name: 'Acme', slug: 'acme' }, role: 'owner', effective_capabilities: ['data.export'], sites: [site] }],
}

beforeEach(() => {
  Object.defineProperty(window, 'matchMedia', { configurable: true, value: vi.fn().mockReturnValue({ matches: false, addEventListener: vi.fn(), removeEventListener: vi.fn() }) })
  Object.defineProperty(window, 'scrollTo', { configurable: true, value: vi.fn() })
  const answer = (data: unknown) => Promise.resolve({ data, response: new Response(null, { status: 200 }) })
  get.mockImplementation((path: string) => answer(path === '/api/private/me' ? me : path.includes('/stats/') ? { columns: [], rows: [], totals: {}, meta: { sources_used: [], cached: false } } : []))
  post.mockImplementation(() => answer({ columns: [], rows: [], totals: {}, meta: { sources_used: [], cached: false } }))
})

afterEach(() => {
  cleanup()
  queryClient.clear()
  window.localStorage.clear()
  vi.restoreAllMocks()
})

/** The keys of the early request, and of the requests for a series over time that the open page uses. */
async function open(search: string) {
  queryClient.setQueryData(['me'], me)
  const prefetch = vi.spyOn(queryClient, 'prefetchQuery')
  const router = createRouter({ routeTree, history: createMemoryHistory({ initialEntries: [`/app/acme/shop${search}`] }), parseSearch, stringifySearch })
  render(<QueryClientProvider client={queryClient}><RouterProvider router={router} /></QueryClientProvider>)
  await settle({ router, client: queryClient })
  const series = (key: readonly unknown[]) => key[0] === 'stats' && key[2] === 'timeseries'
  return {
    early: prefetch.mock.calls.map(([options]) => options.queryKey as readonly unknown[]).filter(series),
    page: queryClient.getQueryCache().getAll().filter((query) => series(query.queryKey) && query.getObserversCount() > 0 && !query.isDisabled()).map((query) => query.queryKey),
  }
}

it.each([
  ['nothing chosen', '', undefined, 'day'],
  ['by hour in the address', '?period=7d&granularity=hour', undefined, 'hour'],
  ['by week in the address', '?period=30d&granularity=week', undefined, 'week'],
  ['by month in the address', '?period=12mo&granularity=month', undefined, 'month'],
  ['by week remembered for the project', '?period=30d', 'week', 'week'],
  ['the address before the remembered one', '?period=30d&granularity=day', 'week', 'day'],
  ['by hour, which 12 months do not allow', '?period=12mo&granularity=hour', undefined, 'month'],
  ['by hour, with another one remembered', '?period=12mo&granularity=hour', 'week', 'month'],
  ['compared, with a filter and another figure', '?period=30d&compare=previous_period&metric=pageviews&f=country:is:DE&granularity=week', undefined, 'week'],
  ['the built-in dashboard by name', '?dash=builtin', undefined, 'day'],
] as const)('asks early for exactly what the chart needs: %s', async (_name, search, remembered, interval) => {
  if (remembered) rememberInterval(site.id, remembered)
  const { early, page } = await open(search)
  expect(early).toHaveLength(1)
  expect(early[0]![3]).toMatchObject({ interval })
  expect(page).toEqual(early)
})

it('asks for nothing early when a saved dashboard is open', async () => {
  const { early } = await open('?dash=12')
  expect(early).toEqual([])
})
