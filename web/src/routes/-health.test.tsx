import '@testing-library/jest-dom/vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { createMemoryHistory, createRouter, RouterProvider } from '@tanstack/react-router'
import { cleanup, render, screen } from '@testing-library/react'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'

const { get } = vi.hoisted(() => ({ get: vi.fn() }))
vi.mock('@/lib/api', async (importOriginal) => ({
  ...(await importOriginal<typeof import('@/lib/api')>()),
  api: { GET: get, POST: vi.fn() },
}))

import { routeTree } from '@/routeTree.gen'
import { parseSearch, stringifySearch } from '@/router'

const health = {
  ingest_rate: 0, drops_503: 0, bots_filtered: 0, queue_depth: 0, close_lag_seconds: 0, duplicates: 0, late_drops: 0, clock_skew_clamps: 0,
  failed_profile_erasures: 0, failed_app_user_erasures: 0, instance_scope: false, site_drops: [], writer_problem: 'none',
  rollup_backfill: { status: 'finished', days_done: 0, total_days: 0 },
}
const erasures = {
  data: [{ id: 41, status: 'failed', requested_at: '2026-10-09T10:00:00Z', last_attempt_at: null, next_attempt_at: null, last_error: null, left: { profile_and_visits: true, recordings: 0, linked_app: null } }],
  next_cursor: null,
}

const leftStorages = '/api/private/instance/replay-storage/left'

function open(role: string) {
  const me = {
    user: { id: 1, name: 'Person', email: 'person@example.com' },
    memberships: [{ org: { id: 1, name: 'Acme', slug: 'acme' }, role, sites: [{ id: 7, name: 'Shop', slug: 'shop', timezone: 'UTC' }] }],
  }
  get.mockImplementation((path: string) => Promise.resolve({
    data: path === '/api/private/health' ? health : path.endsWith('/erasures') ? erasures : path === leftStorages ? { storages: [], earlier: [{ backend: 'disk', place: '/srv/first', left_at: '2026-09-01T10:00:00Z' }] } : me,
    response: new Response(null, { status: 200 }),
  }))
  const router = createRouter({ routeTree, history: createMemoryHistory({ initialEntries: ['/app/acme/health'] }), parseSearch, stringifySearch })
  render(<QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}><RouterProvider router={router} /></QueryClientProvider>)
}

beforeEach(() => {
  vi.clearAllMocks()
  Object.defineProperty(window, 'matchMedia', { configurable: true, value: vi.fn().mockReturnValue({ matches: false, addEventListener: vi.fn(), removeEventListener: vi.fn() }) })
  Object.defineProperty(window, 'scrollTo', { configurable: true, value: vi.fn() })
})
afterEach(cleanup)

it.each(['owner', 'admin'])('shows the open deletions to an %s', async (role) => {
  open(role)
  expect(await screen.findByRole('heading', { name: 'Open profile deletions: Shop' })).toBeVisible()
})

it.each(['editor', 'viewer'])('does not ask for the open deletions of an %s', async (role) => {
  open(role)
  await screen.findByRole('heading', { name: 'Data health' })
  await vi.waitFor(() => expect(get).toHaveBeenCalledWith('/api/private/health', expect.anything()))
  expect(get).not.toHaveBeenCalledWith(expect.stringContaining('/erasures'), expect.anything())
})

it('tells an owner of storages that deletions do not reach', async () => {
  open('owner')
  expect(await screen.findByRole('link', { name: 'Open Replay storage' })).toHaveAttribute('href', '/app/acme/settings/replay-storage')
})

it.each(['admin', 'editor', 'viewer'])('does not ask for the storages for an %s', async (role) => {
  open(role)
  await screen.findByRole('heading', { name: 'Data health' })
  await vi.waitFor(() => expect(get).toHaveBeenCalledWith('/api/private/health', expect.anything()))
  expect(get).not.toHaveBeenCalledWith(leftStorages, expect.anything())
})
