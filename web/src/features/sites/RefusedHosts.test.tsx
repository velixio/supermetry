import '@testing-library/jest-dom/vitest'

import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

const { privateRequest } = vi.hoisted(() => ({ privateRequest: vi.fn() }))
vi.mock('@/features/settings/privateApi', () => ({ privateRequest }))

import { RefusedHosts } from './RefusedHosts'

let refused: { host: string; last_seen_at: string }[]
let allowedHosts: string[]
let failure: Error | undefined

beforeEach(() => {
  refused = [{ host: 'www.mysite.example', last_seen_at: new Date().toISOString() }, { host: 'stranger.example', last_seen_at: new Date().toISOString() }]
  allowedHosts = ['mysite.example', 'added-meanwhile.example']
  failure = undefined
  privateRequest.mockImplementation((method: string, path: string, options: { body?: { hosts: string[] } }) => {
    if (path.endsWith('/refused-hosts')) return Promise.resolve({ hosts: refused.filter(({ host }) => !allowedHosts.includes(host)) })
    if (method === 'PATCH') {
      if (failure) return Promise.reject(failure)
      allowedHosts = options.body!.hosts
    }
    return Promise.resolve({ id: 7, allowed_hosts: allowedHosts })
  })
})
afterEach(() => { cleanup(); vi.clearAllMocks() })

function mount() {
  return render(<QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}><RefusedHosts orgId={1} siteId={7} /></QueryClientProvider>)
}

const patches = () => privateRequest.mock.calls.filter(([method]) => method === 'PATCH')

describe('RefusedHosts', () => {
  it('names the hosts as plain text and says that anybody can send them', async () => {
    mount()
    const section = await screen.findByRole('region', { name: 'Refused events' })
    expect(section).toHaveTextContent('Anybody can send events with any host name. Allow only names of your own site.')
    expect(within(section).getAllByRole('listitem')).toHaveLength(2)
    expect(within(section).queryByRole('link')).not.toBeInTheDocument()
    // The age changes with every look at the server; a screen reader must not read it again each time.
    for (const age of within(section).getAllByText(/^Last event/)) expect(age).toHaveAttribute('aria-live', 'off')
  })

  it('asks before it allows one, and keeps the domains of now', async () => {
    mount()
    fireEvent.click(await screen.findByRole('button', { name: 'Allow www.mysite.example' }))
    const dialog = await screen.findByRole('alertdialog', { name: 'Is this your own site?' })
    expect(dialog).toHaveTextContent('www.mysite.example')
    expect(patches()).toHaveLength(0)
    fireEvent.click(within(dialog).getByRole('button', { name: 'Yes, allow it' }))
    await waitFor(() => expect(patches()).toHaveLength(1))
    expect(patches()[0]![2].body).toEqual({ hosts: ['mysite.example', 'added-meanwhile.example', 'www.mysite.example'] })
    const message = await screen.findByText('www.mysite.example is an allowed domain now. New events from it are counted.')
    await waitFor(() => expect(message).toHaveFocus())
    expect(screen.queryByRole('button', { name: 'Allow www.mysite.example' })).not.toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Allow stranger.example' })).toBeInTheDocument()
  })

  it('changes nothing after Cancel, and shows why the server refused', async () => {
    mount()
    fireEvent.click(await screen.findByRole('button', { name: 'Allow www.mysite.example' }))
    fireEvent.click(await screen.findByRole('button', { name: 'Cancel' }))
    expect(patches()).toHaveLength(0)
    failure = new Error('The project was deleted.')
    await waitFor(() => expect(screen.queryByRole('alertdialog')).not.toBeInTheDocument())
    fireEvent.click(screen.getByRole('button', { name: 'Allow www.mysite.example' }))
    fireEvent.click(await screen.findByRole('button', { name: 'Yes, allow it' }))
    expect(await screen.findByRole('alert')).toHaveTextContent('The project was deleted.')
  })

  it('shows nothing without refused events', async () => {
    refused = []
    const { container } = mount()
    await waitFor(() => expect(privateRequest).toHaveBeenCalled())
    expect(container).toHaveTextContent('')
  })

  it('has its live region before the first name, so that a screen reader announces it', async () => {
    const { container } = mount()
    const live = container.querySelector('[aria-live="polite"]')
    expect(live).toBeEmptyDOMElement()
    expect(live).not.toHaveClass('empty:hidden')
    expect(live).toContainElement(await screen.findByRole('region', { name: 'Refused events' }))
  })
})
