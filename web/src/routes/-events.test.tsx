import '@testing-library/jest-dom/vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { cleanup, fireEvent, render, screen } from '@testing-library/react'
import { afterEach, expect, it, vi } from 'vitest'

import { Route } from './app.$org.$site.events'

const { get, address } = vi.hoisted(() => ({ get: vi.fn(), address: { search: {} as Record<string, unknown> } }))
vi.mock('@tanstack/react-router', async (original) => ({
  ...await original<typeof import('@tanstack/react-router')>(),
  useLocation: ({ select }: { select: (location: typeof address) => unknown }) => select(address),
}))
vi.mock('@/lib/api', () => ({ api: { GET: get } }))
vi.mock('./app.$org', () => ({
  useMe: () => ({ data: { memberships: [{ org: { id: 3, slug: 'org' }, sites: [{ id: 7, slug: 'site', kind: 'web' }] }] } }),
}))
vi.mock('@/components/FilterBar', () => ({ FilterBar: () => null }))
vi.mock('@/components/DatePicker', () => ({ DatePicker: () => null }))

function closeLink() {
  cleanup()
  vi.restoreAllMocks()
  get.mockReset()
}

afterEach(closeLink)

function openLink(raw: Record<string, unknown>) {
  const navigate = vi.fn()
  const validate = Route.options.validateSearch
  if (typeof validate !== 'function') throw new Error('Expected an events search validator')
  const search = validate(raw)
  address.search = raw
  vi.spyOn(Route, 'useSearch').mockReturnValue(search)
  vi.spyOn(Route, 'useParams').mockReturnValue({ org: 'org', site: 'site' })
  vi.spyOn(Route, 'useNavigate').mockReturnValue(navigate)
  get.mockImplementation((path: string) => Promise.resolve({
    data: path.endsWith('/events') ? { data: [] } : path.endsWith('/properties') ? [{ key: 'lcp', events: 1 }] : [], response: new Response(),
  }))
  const EventsRoute = Route.options.component!
  render(<QueryClientProvider client={new QueryClient()}><EventsRoute /></QueryClientProvider>)
  return { navigate, toggle: screen.getByRole('switch', { name: /time on page and Web Vitals/ }) }
}

function expectLink(raw: Record<string, unknown>, mode: 'show' | 'hide') {
  const { toggle } = openLink(raw)
  expect(toggle).toHaveAttribute('aria-checked', String(mode === 'show'))
  expect(get).toHaveBeenCalledWith(expect.stringMatching(/\/events$/), {
    params: expect.objectContaining({ query: expect.objectContaining({ automatic: mode }) }),
  })
  closeLink()
}

it.each([
  { name: 'Web Vitals' },
  { f: ['event:is:Web%20Vitals'] },
  { f: ['prop:cls:is:120'] },
  { f: ['prop:lcp:is:900'] },
  { f: ['event:contains:Vitals'] },
  { f: ['event:starts_with:Web'] },
  { f: ['prop:kind:is:engagement'] },
  { property: 'ttfb' },
])('includes automatic events for %j unless explicitly hidden', (raw) => {
  expectLink(raw, 'show')
  expectLink({ ...raw, automatic: 'hide' }, 'hide')
})

it('distinguishes positive event filters from exclusions and explicit choices', () => {
  expectLink({ f: ['event:is:Web%20Vitals'] }, 'show')
  expectLink({ f: ['event:is_not:Web%20Vitals', 'prop:plan:is:pro'] }, 'hide')
  expectLink({ name: 'signup', automatic: 'show' }, 'show')
})

it('can switch off automatic events inferred from a saved link', () => {
  const { navigate, toggle } = openLink({ name: 'Web Vitals' })
  fireEvent.click(toggle)
  expect(navigate).toHaveBeenCalledWith({ search: expect.objectContaining({ name: 'Web Vitals', automatic: 'hide' }) })
})

it.each([
  { automatic: undefined, page: 1, cursors: [] },
  { automatic: 'show', page: 2, cursors: ['next'] },
])('clearing lcp goes to page $page with automatic=$automatic', async ({ automatic, page, cursors }) => {
  const { navigate } = openLink({ property: 'lcp', page: 2, cursors: ['next'], automatic })
  fireEvent.click(await screen.findByRole('button', { name: /Property lcp/ }))
  expect(navigate).toHaveBeenCalledWith({ search: expect.objectContaining({ property: '', page, cursors }) })
})
