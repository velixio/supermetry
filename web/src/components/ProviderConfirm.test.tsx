import '@testing-library/jest-dom/vitest'

import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { afterEach, expect, it, vi } from 'vitest'

import { privateRequest } from '@/features/settings/privateApi'
import { ApiProblem, apiProblem } from '@/lib/apiProblem'
import { useReauth } from '@/lib/useReauth'
import { sso } from '@/messages/sso'

vi.mock('@/features/settings/privateApi', () => ({ privateRequest: vi.fn() }))

afterEach(() => { cleanup(); vi.restoreAllMocks(); vi.unstubAllGlobals() })

const refused = () => new ApiProblem(403, { code: 'reauth_required' })

function Harness({ run }: { run: () => Promise<string> }) {
  const { withReauth, reauthDialog } = useReauth()
  return <>
    <button onClick={() => withReauth(run).then((value) => { document.title = value }, (error: Error) => { document.title = `rejected: ${error.message}` })}>Go</button>
    {reauthDialog}
  </>
}

function show(run: () => Promise<string>) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: Infinity } } })
  client.setQueryData(['me'], { user: { id: 1, password_set: false, sso_linked: true }, memberships: [] })
  client.setQueryData(['auth-config'], { sso: { name: 'Example ID' } })
  render(<QueryClientProvider client={client}><Harness run={run} /></QueryClientProvider>)
  // Like a real click: the focus returns here when the dialog closes, and nothing goes on waiting for it.
  const go = screen.getByRole('button', { name: 'Go' })
  go.focus()
  fireEvent.click(go)
}
const closed = () => waitFor(() => expect(screen.getByRole('button', { name: 'Go' })).toHaveFocus())
const click = async (name: string) => fireEvent.click(await screen.findByRole('button', { name }))

it('opens the provider in a new tab and repeats the request until it is confirmed', async () => {
  const tab = { opener: window as unknown, location: { replace: vi.fn() }, close: vi.fn() }
  vi.stubGlobal('open', vi.fn(() => tab))
  vi.mocked(privateRequest).mockResolvedValue({ url: 'https://id.example.com/a' })
  const run = vi.fn().mockRejectedValueOnce(refused()).mockRejectedValueOnce(refused()).mockResolvedValueOnce('done')
  show(run)
  await click('Confirm at Example ID')
  await waitFor(() => expect(tab.location.replace).toHaveBeenCalledWith('https://id.example.com/a'))
  expect(tab.opener).toBeNull()
  expect(privateRequest).toHaveBeenCalledWith('POST', '/api/private/auth/oidc/begin', { body: { purpose: 'reauth', next: '/sso/done' } })
  const focused = await screen.findByRole('button', { name: 'Continue' })
  await waitFor(() => expect(focused).toHaveFocus())
  await click('Continue')
  expect(await screen.findByRole('alert')).toHaveTextContent(sso.confirm.notYet)
  await click('Continue')
  await waitFor(() => expect(document.title).toBe('done'))
  await closed()
  expect(run).toHaveBeenCalledTimes(3)
})

it('closes and passes on another failure of the request', async () => {
  vi.stubGlobal('open', vi.fn(() => null))
  vi.mocked(privateRequest).mockResolvedValue({ url: 'https://id.example.com/a' })
  show(vi.fn().mockRejectedValueOnce(refused()).mockRejectedValue(new ApiProblem(409, { detail: 'conflict' })))
  await click('Confirm at Example ID')
  // The browser allowed no tab: a link takes its place.
  expect(await screen.findByRole('link', { name: 'Confirm at Example ID' })).toHaveAttribute('href', 'https://id.example.com/a')
  await click('Continue')
  await waitFor(() => expect(document.title).toBe('rejected: conflict'))
  await closed()
})

it('says how long to wait when continuing too early used up the attempts', async () => {
  vi.stubGlobal('open', vi.fn(() => ({ location: { replace: vi.fn() }, close: vi.fn() })))
  vi.mocked(privateRequest).mockResolvedValue({ url: 'https://id.example.com/a' })
  const limited = apiProblem(new Response(null, { status: 429, headers: { 'Retry-After': '60' } }), { detail: 'retry after the indicated delay' })
  show(vi.fn().mockRejectedValueOnce(refused()).mockRejectedValueOnce(refused()).mockRejectedValue(limited))
  await click('Confirm at Example ID')
  await click('Continue')
  expect(await screen.findByRole('alert')).toHaveTextContent(sso.confirm.notYet)
  await click('Continue')
  await waitFor(() => expect(document.title).toBe('rejected: Too many attempts. Try again in 1 minute.'))
  await closed()
})

it('closes the empty tab when the provider cannot be used, and says so', async () => {
  const tab = { close: vi.fn() }
  vi.stubGlobal('open', vi.fn(() => tab))
  vi.mocked(privateRequest).mockRejectedValue(new ApiProblem(503, { code: 'sso_unavailable' }))
  const run = vi.fn().mockRejectedValue(refused())
  show(run)
  await click('Confirm at Example ID')
  expect(await screen.findByRole('alert')).toHaveTextContent('Example ID cannot be reached')
  expect(tab.close).toHaveBeenCalled()
  // The button was never disabled, so it still has the focus.
  expect(screen.getByRole('button', { name: 'Confirm at Example ID' })).toBeEnabled()
  await click('Cancel')
  await waitFor(() => expect(document.title).toBe(`rejected: ${sso.confirm.cancelled}`))
  await closed()
  expect(run).toHaveBeenCalledTimes(1)
})

it('does not send people back to a tab when a second start failed, and has its buttons in reading order', async () => {
  vi.stubGlobal('open', vi.fn(() => ({ location: { replace: vi.fn() }, close: vi.fn() })))
  vi.mocked(privateRequest).mockResolvedValueOnce({ url: 'https://id.example.com/a' }).mockRejectedValueOnce(new ApiProblem(503, { code: 'sso_unavailable' }))
  show(vi.fn().mockRejectedValue(refused()))
  await click('Confirm at Example ID')
  expect(await screen.findByText(sso.confirm.next)).toBeInTheDocument()
  await click('Confirm at Example ID')
  expect(await screen.findByRole('alert')).toHaveTextContent('Example ID cannot be reached')
  expect(screen.queryByText(sso.confirm.next)).toBeNull()
  expect(screen.getAllByRole('button').map((button) => button.textContent).slice(0, 3)).toEqual(['Continue', 'Confirm at Example ID', 'Cancel'])
  await click('Cancel')
  await closed()
})
