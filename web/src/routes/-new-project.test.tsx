import '@testing-library/jest-dom/vitest'

import { QueryClientProvider } from '@tanstack/react-query'
import { cleanup, fireEvent, render, screen } from '@testing-library/react'
import { createMemoryHistory, createRouter, RouterProvider } from '@tanstack/react-router'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'

import { queryClient } from '@/lib/queryClient'
import { routeTree } from '@/routeTree.gen'

// A server that remembers: a project it creates is in the account's list from then on.
function server(names: string[]) {
  const sites = names.map((name, index) => ({ id: index + 1, name, slug: name.replaceAll('.', '-'), public_id: `pub_${index + 1}`, kind: 'web', timezone: 'UTC', allowed_hosts: [name], install_status: 'waiting' }))
  const posts: unknown[] = []
  const fetch = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
    const request = input instanceof Request ? input : new Request(new URL(String(input), 'http://localhost'), init)
    const path = new URL(request.url).pathname
    const json = (body: unknown, status = 200) => new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } })
    if (path === '/api/private/sites' && request.method === 'POST') {
      const body = await request.json() as { name: string; hosts: string[] }
      posts.push(body)
      const site = { ...sites[0], id: sites.length + 1, name: body.name, slug: body.name.replaceAll('.', '-'), public_id: `pub_${sites.length + 1}`, allowed_hosts: body.hosts, kind: 'web', timezone: 'UTC', install_status: 'waiting' }
      sites.push(site)
      return json(site, 201)
    }
    if (path === '/api/private/me') return json({ user: { id: 1, name: 'Owner', email: 'owner@example.test' }, memberships: [{ org: { id: 1, name: 'Acme', slug: 'acme' }, role: 'owner', sites: [...sites] }], demo_prompt_dismissed: true })
    if (path === '/api/private/me/orgs/deleted') return json([])
    const one = /^\/api\/private\/sites\/(\d+)(\/snippet)?$/.exec(path)
    if (one) return json(one[2] ? { snippet: `<script defer data-site="pub_${one[1]}" src="https://stats.example.com/js/pub_${one[1]}.js"></script>`, full_snippet: '' } : sites.find((site) => site.id === Number(one[1])))
    return json({ data: [] })
  })
  vi.stubGlobal('fetch', fetch)
  return { posts, sites }
}

function open(path: string) {
  const router = createRouter({ routeTree, history: createMemoryHistory({ initialEntries: ['/app/account/profile', path] }) })
  const view = render(<QueryClientProvider client={queryClient}><RouterProvider router={router} /></QueryClientProvider>)
  return { router, view }
}

beforeEach(() => {
  queryClient.clear()
  window.scrollTo = vi.fn()
  Object.defineProperty(window, 'innerWidth', { configurable: true, writable: true, value: 1440 })
  Object.defineProperty(window, 'matchMedia', { configurable: true, value: () => ({ matches: false, addEventListener: () => undefined, removeEventListener: () => undefined }) })
  vi.stubGlobal('ResizeObserver', class { observe() {} unobserve() {} disconnect() {} })
})
afterEach(() => { cleanup(); queryClient.clear(); vi.unstubAllGlobals() })

it('opens the project whose slug matches before an earlier numeric ID', async () => {
  const { sites } = server(['alpha.example.com', 'zulu.example.com'])
  sites[1].slug = String(sites[0].id)
  open('/app/acme/1/install')
  expect(await screen.findByLabelText('HTML snippet', undefined, { timeout: 5_000 })).toHaveTextContent('pub_2')
})

it.each([
  ['another project', ['docs.example'], '/app/acme/sites/new', 'Add project'],
  ['the first project', [], '/app', 'Add project'],
])('opens the snippet of %s at its own address, which a reload keeps', async (_case, existing, start, submit) => {
  const { posts } = server(existing)
  const { router, view } = open(start)
  fireEvent.change(await screen.findByLabelText('Domain'), { target: { value: 'shop.example' } })
  fireEvent.click(screen.getByRole('button', { name: submit }))

  expect(await screen.findByRole('heading', { name: 'Install the tracker' }, { timeout: 5_000 })).toBeVisible()
  expect(router.state.location.pathname).toBe('/app/acme/shop-example/install')
  expect(await screen.findByLabelText('HTML snippet')).toHaveTextContent(`pub_${existing.length + 1}`)
  expect(screen.queryByLabelText('Domain')).not.toBeInTheDocument()
  expect(posts).toHaveLength(1)
  // The form that was sent is not in the history: Back leads to the page before it.
  expect(router.history.length).toBe(2)

  // The list of projects changes again while the page is open.
  await queryClient.invalidateQueries({ queryKey: ['me'] })
  expect(await screen.findByRole('heading', { name: 'Install the tracker' })).toBeVisible()

  view.unmount()
  queryClient.clear()
  open(router.state.location.pathname)
  expect(await screen.findByLabelText('HTML snippet', undefined, { timeout: 5_000 })).toBeVisible()
  expect(posts).toHaveLength(1)
})
