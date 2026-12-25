import '@testing-library/jest-dom/vitest'

import { StrictMode } from 'react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { createMemoryHistory, createRootRoute, createRouter, RouterProvider } from '@tanstack/react-router'
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'

import type { SSOSearch } from '@/features/auth/ssoSearch'
import { ApiProblem } from '@/lib/apiProblem'
import { sso } from '@/messages/sso'

import { privateRequest } from './privateApi'
import { SSOCard, StillConnectedNote } from './SSOCard'

vi.mock('./privateApi', () => ({ privateRequest: vi.fn() }))
const request = vi.mocked(privateRequest)

afterEach(() => { cleanup(); vi.unstubAllGlobals() })
beforeEach(() => { request.mockReset(); window.scrollTo = vi.fn() })

type User = { password_set?: boolean; sso_linked?: boolean }
function show(user: User, options: { outcome?: SSOSearch; config?: object; go?: (url: string) => void; ui?: React.ReactNode } = {}) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: Infinity } } })
  client.setQueryData(['me'], { user: { id: 1, name: 'A', email: 'a@example.test', password_set: true, ...user }, memberships: [] })
  client.setQueryData(['auth-config'], { signup: 'invite', setup_required: false, homepage_url: '/', sso: { name: 'Example ID' }, ...options.config })
  vi.stubGlobal('fetch', vi.fn(async () => new Response(JSON.stringify({ user: { id: 1, name: 'A', email: 'a@example.test', password_set: true, ...user }, memberships: [] }), { headers: { 'Content-Type': 'application/json' } })))
  const children = options.ui ?? <SSOCard {...options.outcome} go={options.go} />
  const router = createRouter({ routeTree: createRootRoute({ component: () => children }), history: createMemoryHistory({ initialEntries: ['/'] }) })
  render(<StrictMode><QueryClientProvider client={client}><RouterProvider router={router} /></QueryClientProvider></StrictMode>)
  return client
}

it('shows nothing without a provider', async () => {
  show({}, { config: { sso: undefined }, ui: <><p>page</p><SSOCard /></> })
  await screen.findByText('page')
  expect(screen.queryByText('Single sign-on')).toBeNull()
})

it('connects: goes to the address that the server gives', async () => {
  request.mockResolvedValue({ url: 'https://id.example.com/authorize?x=1' })
  const go = vi.fn()
  show({ sso_linked: false }, { go })
  fireEvent.click(await screen.findByRole('button', { name: 'Connect to Example ID' }))
  await waitFor(() => expect(go).toHaveBeenCalledExactlyOnceWith('https://id.example.com/authorize?x=1'))
  expect(request).toHaveBeenCalledExactlyOnceWith('POST', '/api/private/me/identity', { body: { next: '/app/account/security' } })
})

it('asks for the address once and keeps it out of the query cache', async () => {
  request.mockResolvedValue({ email: 'me@id.test' })
  const client = show({ sso_linked: true }, { outcome: { sso: 'connected' } })
  const focused = await screen.findByText(sso.account.connectedAs('me@id.test', 'Example ID'))
  await waitFor(() => expect(focused).toHaveFocus())
  expect(request).toHaveBeenCalledTimes(1)
  expect(JSON.stringify(client.getQueryCache().getAll().map((query) => query.state.data))).not.toContain('me@id.test')
})

it('is content without the address', async () => {
  request.mockRejectedValue(new ApiProblem(404, { code: 'sso_expired' }))
  show({ sso_linked: true }, { outcome: { sso: 'connected' } })
  expect(await screen.findByRole('status')).toHaveTextContent('Your account is connected to Example ID.')
  expect(screen.queryByRole('alert')).toBeNull()
})

it('has a text of its own for a confirmation that ran out', async () => {
  show({ sso_linked: false }, { outcome: { sso_error: 'not_fresh' } })
  expect(await screen.findByRole('alert')).toHaveTextContent('Your confirmation ran out while you were at Example ID')
})

it('sends someone without a password to set one first', async () => {
  show({ sso_linked: true, password_set: false })
  expect(await screen.findByRole('link', { name: 'Set a password' })).toHaveAttribute('href', '/app/account/profile')
  expect(screen.queryByRole('button', { name: /Disconnect/ })).toBeNull()
})

it('says why nobody can disconnect while passwords are off', async () => {
  show({ sso_linked: true }, { config: { password_signin: 'off' } })
  expect(await screen.findByText(sso.account.onlyWay('Example ID'))).toBeInTheDocument()
  expect(screen.queryByRole('button')).toBeNull()
})

it('explains the refusal of a disconnection', async () => {
  request.mockRejectedValue(new ApiProblem(409, { code: 'sso_last_sign_in' }))
  show({ sso_linked: true })
  fireEvent.click(await screen.findByRole('button', { name: 'Disconnect from Example ID' }))
  expect(await screen.findByRole('alert')).toHaveTextContent('set a password first')
})

it.each([[true, 1], [false, 0]])('reminds of a connection after a new password: %s', async (linked, count) => {
  show({ sso_linked: linked }, { ui: <><p>page</p><StillConnectedNote /></> })
  await screen.findByText('page')
  expect(screen.queryAllByRole('link', { name: 'Check the connection' })).toHaveLength(count)
})
