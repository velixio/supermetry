import '@testing-library/jest-dom/vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { createMemoryHistory, createRouter, RouterProvider } from '@tanstack/react-router'
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'

const { get, post } = vi.hoisted(() => ({ get: vi.fn(), post: vi.fn() }))
vi.mock('@/lib/api', async (importOriginal) => ({
  ...(await importOriginal<typeof import('@/lib/api')>()),
  api: { GET: get, POST: post },
}))

// The sidebar has its own tests, and its goal links would ask for data, too.
vi.mock('@/components/Sidebar', async (importOriginal) => ({
  ...(await importOriginal<typeof import('@/components/Sidebar')>()),
  SupermetrySidebar: () => null,
}))

import { routeTree } from '@/routeTree.gen'
import { parseSearch, stringifySearch } from '@/router'
import { settle } from '@/test/settle'

const me = {
  user: { id: 1, name: 'Owner', email: 'owner@example.com' },
  memberships: [{
    org: { id: 1, name: 'Acme', slug: 'acme' },
    role: 'owner',
    effective_capabilities: ['profiles.read', 'replay.read'],
    sites: [{
      id: 7, name: 'Example', slug: 'example', timezone: 'UTC', kind: 'web', revenue_currency: 'USD', revenue_currency_state: 'configured',
      tracking_policy: { instance_mode: 'identified', effective_mode: 'identified', configured_profiles_enabled: true, restrictions: [] },
    }],
  }],
}
const goals = [{ id: 4, name: 'Signed up', kind: 'event' }, { id: 5, name: 'Pricing seen', kind: 'page' }]

async function open(path: string) {
  const router = createRouter({ routeTree, history: createMemoryHistory({ initialEntries: [`/app/acme/example${path}`] }), parseSearch, stringifySearch })
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  render(<QueryClientProvider client={client}><RouterProvider router={router} /></QueryClientProvider>)
  await settle({ router, client })
  return router
}

beforeEach(() => {
  vi.clearAllMocks()
  Object.defineProperty(window, 'matchMedia', { configurable: true, value: vi.fn().mockReturnValue({ matches: false, addEventListener: vi.fn(), removeEventListener: vi.fn() }) })
  Object.defineProperty(window, 'scrollTo', { configurable: true, value: vi.fn() })
  const known: Record<string, unknown> = { '/api/private/me': me, '/api/private/sites/{site_id}/goals': goals, '/api/private/sites/{site_id}/segments': [] }
  // Which reports are asked for is enough here.
  const failed = async () => ({ error: { detail: 'no report' }, response: new Response(null, { status: 400 }) })
  get.mockImplementation(async (path: string) => known[path] ? { data: known[path], response: new Response(null, { status: 200 }) } : failed())
  post.mockImplementation(failed)
})
afterEach(cleanup)

const isReport = (path: string) => /\/(stats|query)|sessions|event|journeys|retention|vitals/.test(path)
const reports = () => [...get.mock.calls, ...post.mock.calls].map(([path]) => path as string).filter(isReport)

it.each(['sessions', 'events', 'journeys', 'retention', 'vitals'])('says that a page cannot filter by a goal, and asks the server for no report: %s', async (page) => {
  const router = await open(`/${page}?f=${encodeURIComponent('goal_id:is:4')}`)
  expect(await screen.findByText('This page cannot filter by a goal. Remove the filter to see its numbers.')).toBeVisible()
  expect(screen.getByRole('heading', { level: 1 })).toBeInTheDocument()
  expect(reports()).toEqual([])
  fireEvent.click(await screen.findByRole('button', { name: 'Remove filter: Goal is Signed up' }))
  await waitFor(() => expect(JSON.stringify(router.state.location.search)).not.toContain('goal_id'))
  await waitFor(() => expect(reports()).not.toEqual([]))
  expect(screen.queryByText(/cannot filter by a goal/)).not.toBeInTheDocument()
})

it.each(['?', '/revenue?'])('says once that a goal no longer exists, with the filter to remove and nothing to retry: %s', async (page) => {
  await open(`${page}f=${encodeURIComponent('goal_id:is:9')}`)
  expect(await screen.findByText('This goal no longer exists.')).toBeVisible()
  expect(screen.getAllByRole('button', { name: 'Remove filter: Goal is #9' })).not.toHaveLength(0)
  expect(screen.queryByRole('button', { name: 'Retry' })).not.toBeInTheDocument()
})

it('says in the side panel that a goal no longer exists, and leaves the dashboard as it is', async () => {
  await open('?inspect=goal:9')
  expect(await screen.findByText('This goal no longer exists.')).toBeVisible()
  expect(screen.queryByText(/Remove the filter/)).not.toBeInTheDocument()
  expect(screen.getByTestId('kpi-chart')).toBeInTheDocument()
})

it('filters revenue only by a goal that an event reaches', async () => {
  await open(`/revenue?f=${encodeURIComponent('goal_id:is:5')}`)
  expect(await screen.findByText(/^Revenue can only be filtered by a goal that an event reaches/)).toBeVisible()
  cleanup()
  await open(`/revenue?f=${encodeURIComponent('goal_id:is:4')}`)
  await waitFor(() => expect(reports()).not.toEqual([]))
  expect(screen.queryByText(/Remove the filter to see/)).not.toBeInTheDocument()
})

it.each(['journeys', 'retention'])('keeps cohort filters out of %s and lets the user remove one from a link', async (page) => {
  const router = await open(`/${page}?f=${encodeURIComponent('cohort:is:9')}`)
  expect(await screen.findByText(/This report cannot filter by cohort/)).toBeVisible()
  expect(reports()).toEqual([])
  fireEvent.click(screen.getByRole('button', { name: 'Remove cohort filter #9' }))
  await waitFor(() => expect(JSON.stringify(router.state.location.search)).not.toContain('cohort'))
  await waitFor(() => expect(reports()).not.toEqual([]))
  fireEvent.pointerDown(screen.getByRole('button', { name: 'Segments' }), { button: 0, ctrlKey: false })
  expect(await screen.findByRole('menu')).toBeVisible()
  expect(screen.queryByText('Cohorts')).not.toBeInTheDocument()
})
