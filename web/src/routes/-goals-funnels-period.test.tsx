import '@testing-library/jest-dom/vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { createMemoryHistory, createRouter, RouterProvider } from '@tanstack/react-router'
import { act, cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

const { get, post } = vi.hoisted(() => ({ get: vi.fn(), post: vi.fn() }))
vi.mock('@/lib/api', async (importOriginal) => ({
  ...(await importOriginal<typeof import('@/lib/api')>()),
  api: { GET: get, POST: post },
}))

// The sidebar has its own tests. Drawn with every page here, it takes a third of the time of a test.
vi.mock('@/components/Sidebar', async (importOriginal) => ({
  ...(await importOriginal<typeof import('@/components/Sidebar')>()),
  SupermetrySidebar: () => null,
}))

import { routeTree } from '@/routeTree.gen'
import { parseSearch, stringifySearch } from '@/router'
import { settle } from '@/test/settle'

// In Kiritimati, 14 hours ahead of UTC, it is already October 9.
const now = new Date('2026-10-08T12:00:00Z')

const me = {
  user: { id: 1, name: 'Owner', email: 'owner@example.com' },
  memberships: [{
    org: { id: 1, name: 'Acme', slug: 'acme' },
    role: 'owner',
    effective_capabilities: ['profiles.read'],
    sites: [{ id: 7, name: 'Example', slug: 'example', timezone: 'Pacific/Kiritimati', profiles_enabled: true, tracking_policy: { instance_mode: 'identified', effective_mode: 'identified', configured_profiles_enabled: true, restrictions: [] } }],
  }],
}
const steps = [{ kind: 'page', match: 'exact', value: '/' }, { kind: 'page', match: 'exact', value: '/thanks' }]

async function renderPath(path: string) {
  const router = createRouter({ routeTree, history: createMemoryHistory({ initialEntries: [path] }), parseSearch, stringifySearch })
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  render(<QueryClientProvider client={client}><RouterProvider router={router} /></QueryClientProvider>)
  await settle({ router, client })
  return router
}

function requestedRanges(path: string) {
  return post.mock.calls.filter(([called]) => called === path).map(([, options]) => options.body.date_range)
}

describe('period of goals and funnels', () => {
  beforeEach(() => {
    vi.stubGlobal('matchMedia', () => ({ matches: false, addEventListener: () => {}, removeEventListener: () => {} }))
    vi.useFakeTimers({ now, toFake: ['Date'] })
    const funnels = [{ id: 4, site_id: 7, name: 'Checkout', steps }, { id: 8, site_id: 7, name: 'Join', steps }]
    get.mockImplementation((path: string) => Promise.resolve({
      data: path === '/api/private/me' ? me
        : path.endsWith('/funnels') ? [...funnels]
          : path.endsWith('/goals') ? [{ id: 11, site_id: 7, kind: 'page', match: 'exact', value: '/thanks', name: 'Signup' }] : [],
      response: new Response(null, { status: 200 }),
    }))
    post.mockImplementation(async (path: string, { body }) => {
      if (path.endsWith('/funnels')) {
        const saved = { ...body, id: 9, site_id: 7 }
        funnels.push(saved)
        return { data: saved, response: new Response() }
      }
      return { data: { rows: [], totals: {}, steps: [] }, response: new Response() }
    })
  })
  afterEach(() => {
    cleanup()
    vi.useRealTimers()
    vi.unstubAllGlobals()
    vi.clearAllMocks()
  })

  it.each([
    ['/app/acme/example/goals', '/api/private/query'],
    ['/app/acme/example/funnels/4', '/api/private/funnels/query'],
  ])('%s takes the period from the address, in the zone of the project', async (page, api) => {
    await renderPath(`${page}?period=7d`)
    await waitFor(() => expect(requestedRanges(api)).toContainEqual({ from: '2026-10-03', to: '2026-10-09' }))
    expect(screen.getByRole('button', { name: /Last 7 days/ })).toBeVisible()
  })

  it.each(['goals', 'funnels', 'funnels/4'])('%s drops filters from the address, which it does not apply', async (page) => {
    const router = await renderPath(`/app/acme/example/${page}?period=7d&f=country%3Ais%3ADE`)
    expect(router.state.location.search).toMatchObject({ period: '7d' })
    expect(router.state.location.href).toContain('period=7d')
    expect(router.state.location.href).not.toContain('country')
  })

  it.each([
    ['funnels', 'Checkout', 'Join', 8],
    ['funnels/8', 'Join', 'Checkout', 4],
  ] as const)('keeps the period and restores the selection on Back from %s', async (path, initial, next, id) => {
    const router = await renderPath(`/app/acme/example/${path}?period=7d`)
    const selected = (name: string) => expect(screen.getByRole('button', { name })).toHaveAttribute('aria-pressed', 'true')
    selected(initial)
    fireEvent.click(screen.getByRole('button', { name: next }))
    await waitFor(() => expect(router.state.location.href).toBe(`/app/acme/example/funnels/${id}?period=7d&compare=off&metric=visitors&include_imported=true`))
    selected(next)
    act(() => router.history.back())
    await waitFor(() => selected(initial))
  })

  it.each(['funnels', 'funnels/4'])('keeps the draft and focus when saving from %s and restores the report on Back', async (path) => {
    const router = await renderPath(`/app/acme/example/${path}?period=7d`)
    const button = (name: string) => screen.getByRole('button', { name })
    fireEvent.click(button('New funnel'))
    await waitFor(() => expect(router.state.location.pathname).toBe('/app/acme/example/funnels/new'))
    act(() => router.history.back())
    await waitFor(() => expect(button('Checkout')).toHaveAttribute('aria-pressed', 'true'))
    expect(screen.queryByLabelText('Funnel name')).toBeNull()

    fireEvent.click(button('New funnel'))
    const name = await screen.findByLabelText('Funnel name')
    fireEvent.change(name, { target: { value: 'Trial' } })
    fireEvent.change(document.getElementById('funnel-step-0')!, { target: { value: '/' } })
    fireEvent.click(button('Add step'))
    const last = document.getElementById('funnel-step-1')!
    fireEvent.change(last, { target: { value: '/trial' } })
    last.focus()
    fireEvent.click(button('Save funnel'))
    await waitFor(() => expect(router.state.location.pathname).toBe('/app/acme/example/funnels/9'))
    expect(router.state.location.search.period).toBe('7d')
    await waitFor(() => expect(button('Trial')).toHaveAttribute('aria-pressed', 'true'))
    expect(name).toHaveValue('Trial')
    expect(last).toHaveFocus()
    expect(last).toHaveValue('/trial')
    expect(button('Save changes')).toBeEnabled()
    act(() => router.history.back())
    await waitFor(() => expect(button('Checkout')).toHaveAttribute('aria-pressed', 'true'))
    expect(screen.queryByLabelText('Funnel name')).toBeNull()
  })

  it.each(['new', '8'])('keeps the path, draft and focus when changing the period on funnels/%s', async (id) => {
    const path = `/app/acme/example/funnels/${id}`
    const router = await renderPath(`${path}?period=7d`)
    if (id === '8') fireEvent.click(screen.getByRole('button', { name: 'Edit' }))
    const name = screen.getByLabelText('Funnel name')
    fireEvent.change(name, { target: { value: 'Trial' } })
    fireEvent.click(screen.getByRole('button', { name: /Last 7 days/ }))
    fireEvent.click(await screen.findByRole('button', { name: /October 1, 2026/ }))
    name.focus()
    fireEvent.click(screen.getByRole('button', { name: /October 8, 2026/ }))
    await waitFor(() => expect(router.state.location.search.period).toBe('custom'))
    expect(router.state.location.pathname).toBe(path)
    expect(name).toHaveValue('Trial')
    expect(name).toHaveFocus()
  })

  it.each(['abc', '0'])('shows the missing funnel message on funnels/%s', async (id) => {
    await renderPath(`/app/acme/example/funnels/${id}`)
    expect(screen.getByText('This funnel no longer exists.')).toBeVisible()
  })

  it('starts with 30 days and says so', async () => {
    await renderPath('/app/acme/example/goals')
    expect(screen.getByRole('button', { name: /Last 30 days/ })).toBeVisible()
  })

  it.each(['goals', 'funnels'])('leads an old link to the settings of %s to their page', async (page) => {
    const router = await renderPath(`/app/acme/example/settings/${page}`)
    expect(router.state.location.pathname).toBe(`/app/acme/example/${page}`)
  })
})
