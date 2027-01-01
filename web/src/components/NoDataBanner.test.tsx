import '@testing-library/jest-dom/vitest'

import { act, cleanup, fireEvent, screen, waitFor } from '@testing-library/react'
import { QueryClient, QueryClientProvider, useQuery } from '@tanstack/react-query'
import { useEffect } from 'react'
import { afterEach, describe, expect, it, vi } from 'vitest'

const { privateRequest, copyText } = vi.hoisted(() => ({ privateRequest: vi.fn(), copyText: vi.fn() }))
vi.mock('@/lib/clipboard', () => ({ copyText }))
vi.mock('@/features/settings/privateApi', async (importOriginal) => ({
  ...(await importOriginal<typeof import('@/features/settings/privateApi')>()),
  privateRequest,
}))

import { EmptyState } from './EmptyState'
import { DashboardNoDataBanner, NoDataBanner } from './NoDataBanner'
import { renderWithRouter } from '@/test/renderWithRouter'

afterEach(() => {
  cleanup()
  vi.useRealTimers()
  privateRequest.mockReset()
})

function renderBanner(canManage = true, client = new QueryClient({ defaultOptions: { queries: { retry: false } } })) {
  renderWithRouter(
    <QueryClientProvider client={client}>
      <DashboardNoDataBanner canManage={canManage} siteId={7} orgId={3} href="/app/acme/docs/settings/installation">
        <EmptyState />
      </DashboardNoDataBanner>
    </QueryClientProvider>,
  )
  return client
}

function renderDashboard(canEdit: boolean, canManage = canEdit) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  renderWithRouter(
    <QueryClientProvider client={client}>
      <DashboardNoDataBanner
        canManage={canManage}
        mayBeNew
        siteId={7}
        orgId={3}
        href="/app/acme/docs/settings/installation"
        firstEvent={{ publicId: 'docs', canEdit, demoHref: '/app/acme/demo' }}
        setup={(fallback) => <>{fallback}<div>Checklist</div></>}
      >
        <div>Dashboard totals</div>
      </DashboardNoDataBanner>
    </QueryClientProvider>,
  )
  return client
}

describe('NoDataBanner', () => {
  it('keeps the dashboard mounted when the project status cannot be loaded, without asking in a loop', async () => {
    const mounted = vi.fn()
    const ask = vi.fn().mockRejectedValue(new Error('no status'))
    privateRequest.mockImplementation(ask)
    function Dashboard() {
      useQuery({ queryKey: ['tracking-status', 7], queryFn: () => ask() })
      useEffect(mounted, [])
      return <div>Dashboard totals</div>
    }
    renderWithRouter(
      <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
        <DashboardNoDataBanner mayBeNew canManage siteId={7} orgId={3} href="/install" firstEvent={{ publicId: 'docs', canEdit: true }}>
          <Dashboard />
        </DashboardNoDataBanner>
      </QueryClientProvider>,
    )
    expect(await screen.findByText('Dashboard totals')).toBeVisible()
    await act(() => new Promise((resolve) => setTimeout(resolve, 200)))
    expect(screen.getByText('Dashboard totals')).toBeVisible()
    expect(mounted).toHaveBeenCalledTimes(1)
    expect(ask.mock.calls.length).toBeLessThanOrEqual(2)
  })

  it('replaces the checklist and totals with the HTML install step until an event arrives', async () => {
    const snippet = '<script defer data-site="docs" src="http://localhost/custom.js"></script>'
    privateRequest.mockResolvedValueOnce({ install_status: 'waiting', allowed_hosts: ['docs.example.com'] })
      .mockResolvedValueOnce([]).mockResolvedValueOnce({ snippet })
    copyText.mockResolvedValue(true)
    const client = renderDashboard(true)
    expect(await screen.findByLabelText('HTML snippet')).toHaveTextContent(snippet)
    expect(screen.getByText('This snippet works only on this computer')).toBeVisible()
    expect(screen.getByText('Waiting for the first event')).toBeVisible()
    expect(screen.getByRole('link', { name: 'View installation steps' })).toHaveAttribute('href', '/app/acme/docs/settings/installation')
    expect(screen.getByRole('link', { name: 'Explore with demo data' })).toHaveAttribute('href', '/app/acme/demo')
    expect(screen.queryByText('Checklist')).toBeNull()
    expect(screen.queryByText('Dashboard totals')).toBeNull()
    fireEvent.click(screen.getByRole('button', { name: 'Copy snippet' }))
    expect(copyText).toHaveBeenCalledWith(snippet)
    privateRequest.mockResolvedValue({ install_status: 'receiving' })
    await act(async () => { await client.refetchQueries({ queryKey: ['tracking-status', 7] }) })
    expect(await screen.findByText('Dashboard totals')).toBeVisible()
    expect(screen.getByText('Checklist')).toBeVisible()
    expect(screen.queryByLabelText('HTML snippet')).toBeNull()
  })

  it.each(['viewer', 'editor'])('shows imported totals to a %s without requesting import details', async (role) => {
    privateRequest.mockResolvedValue({ install_status: 'waiting', has_completed_import: true })
    renderDashboard(role === 'editor', false)
    expect(await screen.findByText('Dashboard totals')).toBeVisible()
    expect(screen.queryByLabelText('HTML snippet')).toBeNull()
    expect(privateRequest).toHaveBeenCalledTimes(1)
  })

  it('refreshes totals when an import finishes while waiting for the first event', async () => {
    vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval'] })
    let completed = false
    privateRequest.mockImplementation((_method, path: string) => {
      if (path.endsWith('/snippet')) return Promise.resolve({ snippet: '<script defer src="/docs.js"></script>' })
      if (path.endsWith('/imports')) return Promise.resolve([{ status: 'running' }])
      return Promise.resolve({ install_status: 'waiting', has_completed_import: completed })
    })
    const client = renderDashboard(true)
    expect(await screen.findByLabelText('HTML snippet')).toBeVisible()
    const invalidate = vi.spyOn(client, 'invalidateQueries')
    completed = true
    await act(async () => { await vi.advanceTimersByTimeAsync(10_000) })
    expect(await screen.findByText('Dashboard totals')).toBeVisible()
    expect(screen.queryByLabelText('HTML snippet')).toBeNull()
    expect(invalidate).toHaveBeenCalledWith({ queryKey: ['stats', 7] })
  })

  it('displays and copies the installation page HTML without adding attributes', async () => {
    const snippet = '<script defer src="https://stats.example.com/js/docs.js"></script>'
    privateRequest.mockResolvedValueOnce({ install_status: 'waiting' })
      .mockResolvedValueOnce([]).mockResolvedValueOnce({ snippet, full_snippet: snippet })
    copyText.mockResolvedValue(true)
    renderDashboard(true)
    expect((await screen.findByLabelText('HTML snippet')).textContent).toBe(snippet)
    fireEvent.click(screen.getByRole('button', { name: 'Copy snippet' }))
    expect(copyText).toHaveBeenLastCalledWith(snippet)
  })

  it.each(['viewer', 'editor'])('keeps the dashboard and banner for a %s when import status is unknown', async (role) => {
    privateRequest.mockResolvedValue({ install_status: 'waiting' })
    renderDashboard(role === 'editor', false)
    expect(await screen.findByText('Dashboard totals')).toBeVisible()
    expect(screen.getByRole('link', { name: 'View installation steps' })).toBeVisible()
    expect(privateRequest).toHaveBeenCalledTimes(1)
  })

  it('shows viewers a waiting message without requesting the snippet or imports', async () => {
    privateRequest.mockResolvedValue({ install_status: 'waiting', has_completed_import: false })
    renderDashboard(false)
    expect(await screen.findByText('Waiting for the first event')).toBeVisible()
    expect(screen.queryByRole('link', { name: 'View installation steps' })).not.toBeInTheDocument()
    expect(screen.queryByText('Dashboard totals')).toBeNull()
    expect(screen.queryByRole('button', { name: 'Copy snippet' })).toBeNull()
    expect(privateRequest).toHaveBeenCalledTimes(1)
  })

  it('links an eventless site to its installation steps without reading the arrow aloud', async () => {
    renderWithRouter(<NoDataBanner href="/app/acme/docs/settings/installation" />)
    const link = await screen.findByRole('link', { name: 'View installation steps' })
    expect(link).toHaveAttribute('href', '/app/acme/docs/settings/installation')
    expect(screen.getByText('No events yet. Finish installing the tracker to see data here.')).toBeVisible()
  })

  it('appears only while the site waits for its first event', async () => {
    privateRequest.mockResolvedValue({ install_status: 'quiet' })
    renderBanner()
    await waitFor(() => expect(privateRequest).toHaveBeenCalled())
    expect(screen.queryByRole('link', { name: 'View installation steps' })).not.toBeInTheDocument()
    expect(privateRequest).toHaveBeenCalledTimes(1)
  })

  it('keeps the installation notice and range advice for completed imports', async () => {
    privateRequest.mockResolvedValueOnce({ install_status: 'waiting' }).mockResolvedValueOnce([{ status: 'completed' }])
    const client = renderBanner()
    expect(await screen.findByRole('link', { name: 'View installation steps' })).toBeVisible()
    await waitFor(() => expect(client.getQueryState(['site-imports', 7])?.status).toBe('success'))
    expect(screen.getByText('Widen the range or remove a filter.')).toBeVisible()
  })

  it('does not request imports for a viewer', async () => {
    privateRequest.mockResolvedValueOnce({ install_status: 'waiting' })
    renderBanner(false)
    expect(await screen.findByRole('link', { name: 'View installation steps' })).toBeVisible()
    expect(privateRequest).toHaveBeenCalledTimes(1)
    expect(screen.getByText('Widen the range or remove a filter.')).toBeVisible()
  })

  it('keeps range advice on import failure without retrying or showing an error', async () => {
    privateRequest.mockResolvedValueOnce({ install_status: 'waiting' }).mockRejectedValueOnce(new Error('Failed'))
    const client = renderBanner(true, new QueryClient({ defaultOptions: { queries: { retry: 2, retryDelay: 0 } } }))
    await waitFor(() => expect(client.getQueryState(['site-imports', 7])?.status).toBe('error'))
    expect(privateRequest).toHaveBeenCalledTimes(2)
    expect(screen.queryByRole('alert')).toBeNull()
    expect(screen.getByText('Widen the range or remove a filter.')).toBeVisible()
  })

  async function firstEvent(imports: { status: string }[] = []) {
    let resolveImports!: () => void
    const list = new Promise<{ status: string }[]>(resolve => { resolveImports = () => resolve(imports) })
    privateRequest.mockResolvedValueOnce({ install_status: 'waiting' }).mockReturnValueOnce(list)
    const client = renderBanner()
    expect(await screen.findByRole('link', { name: 'View installation steps' })).toBeVisible()
    expect(screen.getByText('Widen the range or remove a filter.')).toBeVisible()
    resolveImports()
    const text = imports.length === 0 ? 'Waiting for the first event' : 'Widen the range or remove a filter.'
    await waitFor(() => expect(client.getQueryState(['site-imports', 7])?.status).toBe('success'))
    expect(await screen.findByText(text)).toBeVisible()
    if (imports.length === 0) expect(screen.queryByText('Widen the range or remove a filter.')).toBeNull()
    vi.useFakeTimers({ toFake: ['Date', 'setInterval', 'clearInterval'] })
    const invalidate = vi.spyOn(client, 'invalidateQueries')
    privateRequest.mockResolvedValue({ install_status: 'receiving' })
    await act(async () => { await client.refetchQueries({ queryKey: ['tracking-status', 7] }) })
    expect(await screen.findByText('Your first event arrived. The dashboard is live.')).toBeVisible()
    expect(screen.getByText(text)).toBeVisible()
    expect(invalidate).toHaveBeenCalledWith({ queryKey: ['stats', 7] })
    expect(invalidate).toHaveBeenCalledTimes(1)
    return { client, invalidate }
  }

  it('refreshes every five seconds until this project has visitors', async () => {
    const { client, invalidate } = await firstEvent()
    const body = { metrics: ['visitors'] }
    act(() => {
      client.setQueryData(['stats', 8, body], { totals: { visitors: 1 } })
      client.setQueryData(['stats', 7, body], { totals: { visitors: 0 } })
      vi.advanceTimersByTime(9999)
    })
    expect(invalidate).toHaveBeenCalledTimes(2)
    act(() => vi.advanceTimersByTime(1))
    expect(invalidate).toHaveBeenCalledTimes(3)
    act(() => { client.setQueryData(['stats', 7, body], { totals: { visitors: 1 } }) })
    expect(screen.getByText('Widen the range or remove a filter.')).toBeVisible()
    act(() => vi.advanceTimersByTime(30_000))
    expect(invalidate).toHaveBeenCalledTimes(3)
  })

  it('does not take imported visitors for those of the first event', async () => {
    const { client, invalidate } = await firstEvent([{ status: 'completed' }])
    act(() => { client.setQueryData(['stats', 7, {}], { totals: { visitors: 200 } }) })
    act(() => vi.advanceTimersByTime(30_000))
    act(() => vi.advanceTimersByTime(10_000))
    expect(invalidate).toHaveBeenCalledTimes(7)
  })

  it('stops refreshing after thirty seconds even without visitors', async () => {
    const { invalidate } = await firstEvent()
    act(() => vi.advanceTimersByTime(29_999))
    expect(screen.getByText('Waiting for the first event')).toBeVisible()
    act(() => vi.advanceTimersByTime(1))
    expect(screen.getByText('Widen the range or remove a filter.')).toBeVisible()
    act(() => vi.advanceTimersByTime(10_000))
    expect(invalidate).toHaveBeenCalledTimes(7)
  })

  it('cancels refreshes on unmount', async () => {
    const { invalidate } = await firstEvent()
    cleanup()
    vi.advanceTimersByTime(30_000)
    expect(invalidate).toHaveBeenCalledTimes(1)
  })
})
