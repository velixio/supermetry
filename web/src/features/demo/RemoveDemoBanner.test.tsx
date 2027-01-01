import '@testing-library/jest-dom/vitest'

import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { act, cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

const { deleteSite } = vi.hoisted(() => ({ deleteSite: vi.fn() }))
vi.mock('@/features/sites/api', () => ({ deleteSite, getSite: vi.fn() }))

import { InstallationPage } from '@/features/settings/SettingsPages'
import type { Membership } from '@/lib/me'
import { RemoveDemoBanner } from './RemoveDemoBanner'

const membership: Membership = {
  org: { id: 1, name: 'Acme', slug: 'acme' },
  role: 'owner',
  sites: [
    { id: 7, name: 'Demo project', public_id: 'demo-public', is_demo: true, demo_ready: true },
    { id: 8, name: 'Docs', public_id: 'docs-public', is_demo: false, demo_ready: false },
  ],
}

const dashboard = '/app/$org/$site/'

function renderBanner(status = 'receiving', item = membership) {
  const client = new QueryClient({ defaultOptions: { queries: { staleTime: Infinity }, mutations: { retry: false } } })
  client.setQueryData(['tracking-status', 8], { install_status: status })
  const view = render(
    <RemoveDemoBanner routeId={dashboard} currentSite={item.sites[1]} membership={item} />,
    { wrapper: ({ children }) => <QueryClientProvider client={client}>{children}</QueryClientProvider> },
  )
  return { ...view, client }
}

describe('RemoveDemoBanner', () => {
  beforeEach(() => {
    localStorage.clear()
    deleteSite.mockReset().mockResolvedValue(undefined)
  })
  afterEach(() => {
    cleanup()
    vi.restoreAllMocks()
  })

  it('offers removal after the first event and Keep persists the choice', () => {
    renderBanner()
    expect(screen.getByText('Your project is ready. Remove the demo project?')).toBeVisible()
    fireEvent.click(screen.getByRole('button', { name: 'Keep' }))
    expect(screen.queryByText('Your project is ready. Remove the demo project?')).not.toBeInTheDocument()
    expect(localStorage.getItem('supermetry:demo-banner:1:demo-public')).toBe('keep')
  })

  it('waits for the first event on the dashboard and stays off other project pages', async () => {
    const { client, rerender } = renderBanner('waiting')
    expect(screen.queryByRole('button', { name: 'Remove' })).not.toBeInTheDocument()
    act(() => { client.setQueryData(['tracking-status', 8], { install_status: 'quiet' }) })
    expect(await screen.findByRole('button', { name: 'Remove' })).toBeVisible()
    rerender(<RemoveDemoBanner routeId="/app/$org/$site/obs/logs" currentSite={membership.sites[1]} membership={membership} />)
    expect(screen.queryByRole('button', { name: 'Remove' })).not.toBeInTheDocument()
  })

  it('waits for a pixel view even when the tracker stays waiting', async () => {
    const { client } = renderBanner('waiting', {
      ...membership,
      sites: [membership.sites[0], { ...membership.sites[1], kind: 'pixel' }],
    })
    act(() => { client.setQueryData(['pixels', 8], [{ total: 0 }]) })
    expect(screen.queryByRole('button', { name: 'Remove' })).not.toBeInTheDocument()
    act(() => { client.setQueryData(['pixels', 8], [{ total: 0 }, { total: 1 }]) })
    expect(await screen.findByRole('button', { name: 'Remove' })).toBeVisible()
  })

  it('offers removal on Projects only to managers and keeps choices separate across organizations', () => {
    const { rerender } = renderBanner('waiting')
    const projects = (item: Membership) => <RemoveDemoBanner routeId="/app/$org/sites/" membership={item} />
    rerender(projects({ ...membership, role: 'viewer' }))
    expect(screen.queryByRole('button', { name: 'Remove' })).not.toBeInTheDocument()
    rerender(projects(membership))
    fireEvent.click(screen.getByRole('button', { name: 'Keep' }))
    rerender(projects({ ...membership, role: 'admin', org: { id: 2, slug: 'other', name: 'Other' } }))
    expect(screen.getByRole('button', { name: 'Remove' })).toBeVisible()
    rerender(projects(membership))
    expect(screen.queryByRole('button', { name: 'Remove' })).not.toBeInTheDocument()
  })

  it('shows again when the organization gets a new demo project', () => {
    const first = renderBanner()
    fireEvent.click(screen.getByRole('button', { name: 'Keep' }))

    first.unmount()
    const nextMembership: Membership = {
      ...membership,
      sites: [{ ...membership.sites[0], id: 9, public_id: 'new-demo-public' }, membership.sites[1]],
    }
    renderBanner('receiving', nextMembership)
    expect(screen.getByText('Your project is ready. Remove the demo project?')).toBeVisible()
  })

  it('still renders and hides when localStorage throws', () => {
    vi.spyOn(Storage.prototype, 'getItem').mockImplementation(() => { throw new Error('blocked') })
    vi.spyOn(Storage.prototype, 'setItem').mockImplementation(() => { throw new Error('blocked') })
    renderBanner()
    expect(screen.getByText('Your project is ready. Remove the demo project?')).toBeVisible()
    fireEvent.click(screen.getByRole('button', { name: 'Keep' }))
    expect(screen.queryByText('Your project is ready. Remove the demo project?')).not.toBeInTheDocument()
  })

  it('asks for identity confirmation when removing the demo', async () => {
    deleteSite.mockRejectedValueOnce({ code: 'reauth_required' })
    renderBanner()
    fireEvent.click(screen.getByRole('button', { name: 'Remove' }))
    expect(deleteSite).not.toHaveBeenCalled()
    fireEvent.click(screen.getByRole('button', { name: 'Remove demo' }))
    expect(await screen.findByLabelText('Password')).toBeVisible()
  })

  it('removes the demo from the real-project banner', async () => {
    renderBanner()
    fireEvent.click(screen.getByRole('button', { name: 'Remove' }))
    expect(deleteSite).not.toHaveBeenCalled()
    fireEvent.click(screen.getByRole('button', { name: 'Remove demo' }))
    await waitFor(() => expect(deleteSite).toHaveBeenCalledWith(7, 1))
  })

  it('hides tracker installation for demo projects', () => {
    render(
      <QueryClientProvider client={new QueryClient()}>
        <InstallationPage orgId={1} siteId={7} publicId="demo-public" isDemo />
      </QueryClientProvider>,
    )
    expect(screen.getByText("Demo projects don't accept real traffic.")).toBeVisible()
    expect(screen.queryByRole('button', { name: /copy tracking snippet/i })).not.toBeInTheDocument()
  })
})
