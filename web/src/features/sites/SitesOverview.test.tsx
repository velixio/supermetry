import '@testing-library/jest-dom/vitest'

import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { act, cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { useState, type ComponentProps } from 'react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

const { privateRequest, heartbeatDemo } = vi.hoisted(() => ({ privateRequest: vi.fn(), heartbeatDemo: vi.fn() }))
vi.mock('@/features/demo/api', () => ({ heartbeatDemo }))
vi.mock('@/features/settings/privateApi', () => ({ privateRequest }))

import { createMemoryHistory, createRootRoute, createRoute, createRouter, RouterProvider } from '@tanstack/react-router'
import { SitesOverviewLanding } from './SitesOverviewLanding'
import { parseSitesOverviewSearch } from './overviewSearch'
import { listSitesOverview } from './api'
import { SitesOverview, sitesOverviewKey, type OverviewSite } from './SitesOverview'
import { ApiProblem } from '@/lib/apiProblem'
import { renderWithRouter } from '@/test/renderWithRouter'
import { settle } from '@/test/settle'

const site: OverviewSite = {
  id: 7,
  org_id: 3,
  public_id: 'docs-public',
  name: 'Docs',
  domain: 'docs.supermetry.com',
  timezone: 'Asia/Kathmandu',
  organization: { id: 3, name: 'Acme', slug: 'acme' },
  role: 'owner',
  created_at: '2026-10-01T08:00:00Z',
  visitors: 120,
  previous_visitors: 100,
  change_percent: 20,
  sparkline: [{ start: '2026-10-12T08:00:00Z', visitors: 4 }, { start: '2026-10-12T09:00:00Z', visitors: 9 }],
  live_visitors: 3,
  last_event_at: '2026-10-12T09:00:00Z',
  install_status: 'receiving',
  tracking_snippet: '<script data-site="docs-public"></script>',
}

type OverviewProps = ComponentProps<typeof SitesOverview>

function renderOverview(props: Partial<OverviewProps> = {}, Overview: (props: OverviewProps) => React.ReactNode = SitesOverview) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } })
  const view = renderWithRouter(
    <QueryClientProvider client={client}>
      <Overview
        canAdd
        orgs={[{ id: 3, name: 'Acme', slug: 'acme' }]}
        period="24h"
        query=""
        sort="visitors"
        view="cards"
        onSearchChange={vi.fn()}
        onPeriodChange={vi.fn()}
        onSortChange={vi.fn()}
        onOrgChange={vi.fn()}
        onViewChange={vi.fn()}
        {...props}
      />
    </QueryClientProvider>,
  )
  return { ...view, client, loaded: () => settle({ router: view.router, client }) }
}

describe('sites overview', () => {
  beforeEach(() => {
    privateRequest.mockReset()
    heartbeatDemo.mockReset().mockResolvedValue(undefined)
    Element.prototype.scrollIntoView = vi.fn()
    Element.prototype.hasPointerCapture = vi.fn(() => false)
    Element.prototype.releasePointerCapture = vi.fn()
  })
  afterEach(() => {
    cleanup()
    vi.useRealTimers()
    vi.restoreAllMocks()
  })

  it('keeps only displayed demos active while visible', async () => {
    vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval'] })
    const visibility = vi.spyOn(document, 'visibilityState', 'get').mockReturnValue('visible')
    privateRequest.mockResolvedValue({ data: [
      site,
      { ...site, id: 8, name: 'Docs demo', is_demo: true },
      { ...site, id: 9, name: 'Shop', domain: 'shop.example', is_demo: true },
    ] })
    const { loaded, unmount } = renderOverview({ query: 'docs', view: 'table' })
    await loaded()
    expect(heartbeatDemo.mock.calls).toEqual([[8, 3]])
    await act(async () => { await vi.advanceTimersByTimeAsync(30_000) })
    expect(heartbeatDemo.mock.calls).toEqual([[8, 3], [8, 3]])
    visibility.mockReturnValue('hidden')
    fireEvent(document, new Event('visibilitychange'))
    await act(async () => { await vi.advanceTimersByTimeAsync(60_000) })
    expect(heartbeatDemo).toHaveBeenCalledTimes(2)
    visibility.mockReturnValue('visible')
    fireEvent(document, new Event('visibilitychange'))
    expect(heartbeatDemo.mock.calls).toEqual([[8, 3], [8, 3], [8, 3]])
    unmount()
    await act(async () => { await vi.advanceTimersByTimeAsync(30_000) })
    expect(heartbeatDemo).toHaveBeenCalledTimes(3)
  })

  it.each([400, 401, 403, 422, 429, 503])('handles a demo heartbeat response of %i', async (status) => {
    vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval'] })
    heartbeatDemo.mockRejectedValueOnce({ status })
    privateRequest.mockResolvedValue({ data: [site, {
      ...site, id: 9, org_id: 4, organization: { id: 4, slug: 'beta', name: 'Beta' }, is_demo: true,
    }] })
    await renderOverview().loaded()
    expect(heartbeatDemo).toHaveBeenCalledWith(9, 4)
    await act(async () => { await vi.advanceTimersByTimeAsync(30_000) })
    expect(heartbeatDemo).toHaveBeenCalledTimes(status === 429 || status === 503 ? 2 : 1)
  })

  it('shows the role for a single organization in table view', async () => {
    privateRequest.mockResolvedValue({ data: [site] })
    await renderOverview({ view: 'table' }).loaded()
    expect(screen.getByRole('columnheader', { name: 'Role' })).toBeVisible()
    expect(screen.getByRole('cell', { name: 'Owner' })).toBeVisible()
  })

  it.each([20, 21])('uses all %i projects before filtering to decide whether to refresh', async (total) => {
    vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval'] })
    const others = Array.from({ length: total - 1 }, (_, i) => ({ ...site, id: i + 10, name: 'Shop', domain: 'shop.example' }))
    privateRequest.mockResolvedValue({ data: [site, ...others] })
    await renderOverview({ query: 'docs' }).loaded()
    expect(screen.getAllByTestId('site-overview-card')).toHaveLength(1)
    await act(async () => { await vi.advanceTimersByTimeAsync(59_999) })
    expect(privateRequest).toHaveBeenCalledTimes(1)
    await act(async () => { await vi.advanceTimersByTimeAsync(1) })
    expect(privateRequest).toHaveBeenCalledTimes(total === 20 ? 2 : 1)
  })

  it('refreshes live counts through the same overview request only while visible', async () => {
    vi.useFakeTimers({ toFake: ['setInterval', 'clearInterval'] })
    const visibility = vi.spyOn(document, 'visibilityState', 'get').mockReturnValue('visible')
    privateRequest.mockResolvedValueOnce({ data: [site] })
      .mockResolvedValue({ data: [{ ...site, live_visitors: 12 }] })
    const { loaded } = renderOverview({ period: '7d' })
    await loaded()
    const link = screen.getByRole('link', { name: /Docs.*3 live/i })
    await act(async () => { await vi.advanceTimersByTimeAsync(60_000) })
    expect(privateRequest).toHaveBeenCalledTimes(2)
    expect(privateRequest).toHaveBeenLastCalledWith('GET', '/api/private/sites/overview?period=7d&limit=200')
    expect(link).toHaveAccessibleName(/Docs.*12 live/i)
    visibility.mockReturnValue('hidden')
    fireEvent(document, new Event('visibilitychange'))
    await act(async () => { await vi.advanceTimersByTimeAsync(120_000) })
    expect(privateRequest).toHaveBeenCalledTimes(2)
    expect(heartbeatDemo).not.toHaveBeenCalled()
  })

  it('loads all readable sites through one bounded request', async () => {
    privateRequest.mockResolvedValue({ data: [site], next_cursor: null })
    await expect(listSitesOverview('24h')).resolves.toEqual({ data: [site], next_cursor: null })
    expect(privateRequest).toHaveBeenCalledWith('GET', '/api/private/sites/overview?period=24h&limit=200')
  })

  it('waits for all pages before filtering and sorting the results', async () => {
    let finish = (_page: { data: OverviewSite[] }) => {}
    privateRequest.mockResolvedValueOnce({ data: [site], next_cursor: 'next' })
      .mockResolvedValueOnce({ data: [{ ...site, id: 8, name: 'Docs B' }], next_cursor: 'last' })
      .mockImplementationOnce(() => new Promise((resolve) => { finish = resolve }))
    const { loaded } = renderOverview({ period: '7d', query: 'docs', org: 'acme' })
    await waitFor(() => expect(privateRequest).toHaveBeenCalledTimes(3))
    expect(privateRequest).toHaveBeenNthCalledWith(2, 'GET', '/api/private/sites/overview?period=7d&limit=200&cursor=next')
    expect(privateRequest).toHaveBeenNthCalledWith(3, 'GET', '/api/private/sites/overview?period=7d&limit=200&cursor=last')
    expect(screen.getByRole('status', { name: 'Loading projects' })).toBeVisible()
    finish({ data: [
      { ...site, id: 9, name: 'Docs C', visitors: 500 },
      { ...site, id: 10, name: 'Shop', domain: 'shop.example' },
      { ...site, id: 11, name: 'Docs D', organization: { id: 4, name: 'Beta', slug: 'beta' } },
    ] })
    await loaded()
    expect(screen.getAllByTestId('site-overview-card').map((card) => card.querySelector('a')?.textContent)).toEqual([
      'Docs C', 'Docs', 'Docs B',
    ])
  })

  it('clears both landing filters in one navigation and keeps period and sort', async () => {
    privateRequest.mockResolvedValue({ data: [site] })
    const root = createRootRoute()
    const app = createRoute({ getParentRoute: () => root, path: 'app' })
    const index = createRoute({
      getParentRoute: () => app, path: '/', validateSearch: parseSitesOverviewSearch,
      component: () => <SitesOverviewLanding me={{
        user: { id: 1, name: 'Owner', email: 'owner@example.test' },
        memberships: [{ org: site.organization, role: 'owner', sites: [site] }],
        preferences: { landing_page: 'overview', sites_view: 'cards' },
      }} />,
    })
    const history = createMemoryHistory({ initialEntries: ['/app?org=acme&q=missing&period=7d&sort=name'] })
    const router = createRouter({ routeTree: root.addChildren([app.addChildren([index])]), history })
    render(<QueryClientProvider client={new QueryClient()}><RouterProvider router={router} /></QueryClientProvider>)
    fireEvent.click(await screen.findByRole('button', { name: 'Clear filters' }))
    await waitFor(() => expect(router.state.location.search).toEqual({ period: '7d', sort: 'name' }))
    expect(await screen.findByText('Docs')).toBeVisible()
  })

  async function openDelete(is_demo: boolean) {
    privateRequest.mockResolvedValue({ data: [{ ...site, is_demo }] })
    const { client, loaded } = renderOverview()
    await loaded()
    fireEvent.keyDown(screen.getByRole('button', { name: 'Actions for Docs' }), { key: 'ArrowDown' })
    fireEvent.click(await screen.findByRole('menuitem', { name: 'Delete project' }))
    return { client, dialog: await screen.findByRole('alertdialog') }
  }

  it('warns that demo deletion is immediate without promising recovery', async () => {
    const { dialog } = await openDelete(true)
    expect(dialog).toHaveAccessibleDescription('The demo project and its data are deleted now.')
  })

  it('refreshes membership after deleting the demo from its card', async () => {
    const { client } = await openDelete(true)
    client.setQueryData(['me'], { memberships: [] })
    privateRequest.mockResolvedValueOnce(undefined).mockResolvedValue({ data: [] })
    fireEvent.click(screen.getByRole('button', { name: 'Delete project' }))
    await waitFor(() => expect(client.getQueryState(['me'])?.isInvalidated).toBe(true))
  })

  it('retries the same deletion after identity confirmation', async () => {
    const { dialog } = await openDelete(false)
    expect(dialog).toHaveAccessibleDescription(/restore it for 7 days/)
    privateRequest.mockRejectedValueOnce(new ApiProblem(403, { code: 'reauth_required' }))
      .mockResolvedValueOnce(undefined).mockResolvedValue({ data: [] })
    vi.stubGlobal('fetch', vi.fn().mockResolvedValue(new Response(null, { status: 204 })))
    try {
      fireEvent.click(screen.getByRole('button', { name: 'Delete project' }))
      fireEvent.change(await screen.findByLabelText('Password'), { target: { value: 'pw' } })
      fireEvent.click(screen.getByRole('button', { name: 'Confirm' }))
      await waitFor(() => expect(screen.queryByRole('alertdialog')).toBeNull())
      const deletion = ['DELETE', '/api/private/sites/7', { orgId: 3 }]
      expect(privateRequest.mock.calls.filter(([method]) => method === 'DELETE')).toEqual([deletion, deletion])
    } finally {
      vi.unstubAllGlobals()
    }
  })

  it('renders figures, an accessible sparkline, and keyboard actions', async () => {
    privateRequest.mockResolvedValue({ data: [site] })
    await renderOverview().loaded()

    expect((await screen.findByRole('link', { name: /Docs.*120 visitors.*3 live/i })).getAttribute('href')).toMatch(/^\/app\/acme\/docs-public/)
    expect(screen.getByRole('img', { name: /Traffic for Docs/i })).toHaveAccessibleDescription(/Low 4.*peak 9/i)
    fireEvent.keyDown(screen.getByRole('button', { name: 'Actions for Docs' }), { key: 'ArrowDown' })
    expect(await screen.findByRole('menuitem', { name: 'Open dashboard' })).toBeVisible()
    expect(screen.getByText('Receiving')).toBeVisible()
  })

  it.each([
    [20, '+20% vs previous period', 'text-success'],
    [-5.8, '-5.8% vs previous period', 'text-destructive'],
    [0, '0% vs previous period', 'text-muted-foreground'],
    [null, 'No previous-period comparison', 'text-muted-foreground'],
  ] as const)('groups a %s comparison with visitors before the chart and status', async (change_percent, label, tone) => {
    privateRequest.mockResolvedValue({ data: [{ ...site, change_percent }] })
    await renderOverview().loaded()

    const card = await screen.findByTestId('site-overview-card')
    expect(card).not.toHaveTextContent(/owner|created/i)
    const change = screen.getByText(label)
    expect(change).toHaveClass(tone)
    expect(screen.getByText('120').nextElementSibling).toBe(change)
    const chart = screen.getByRole('img', { name: 'Traffic for Docs' })
    expect(change.compareDocumentPosition(chart) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy()
    const status = screen.getByText('Receiving')
    expect(chart.compareDocumentPosition(status) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy()
    expect(status.querySelector('[aria-hidden="true"]')).toHaveClass('bg-success')
  })

  it('keeps quiet and issue highlights without repeating the visitor comparison', async () => {
    const highlights = [
      { kind: 'quiet', hours: 26 },
      { kind: 'new_issues', count: 1 },
      { kind: 'visitors_change', percent: -12.4 },
    ] as const
    privateRequest.mockResolvedValue({ data: [{ ...site, change_percent: -12.4, highlights }] })
    await renderOverview().loaded()

    const line = await screen.findByTestId('project-highlights')
    expect(line).toHaveTextContent(/^No events for 26 hours · 1 new issue$/)
    expect(screen.getByText('-12.4% vs previous period')).toBeVisible()
    expect(line).toHaveClass('text-sm', 'text-muted-foreground')
    expect(screen.getByText('No events for 26 hours')).toHaveClass('text-warning')
    expect(screen.getByText('1 new issue')).not.toHaveClass('text-warning')
    expect(screen.getByRole('link', { name: /Docs.*3 live.*-12.4% vs previous period.*No events for 26 hours · 1 new issue$/i })).toBeVisible()
  })

  it.each(['cards', 'table'] as const)('shows app activity and install steps in %s while sorting by visitors', async (view) => {
    privateRequest.mockResolvedValue({ data: [
      { ...site, id: 8, name: 'New', slug: 'new', visitors: 0, last_event_at: null, install_status: 'waiting' },
      { ...site, id: 9, name: 'Desk', kind: 'app', visitors: 5, previous_visitors: 4, change_percent: 25, app: { events: 150, crashes: 2, series: [20, 130] } },
      site,
    ] })
    await renderOverview({ view }).loaded()

    const rows = view === 'cards' ? await screen.findAllByTestId('site-overview-card') : (await screen.findAllByRole('row')).slice(1)
    expect(rows.map((row) => within(row).getAllByRole('link')[0].textContent)).toEqual(['Docs', 'Desk', 'New'])
    const [, app, waiting] = rows
    expect(app).toHaveTextContent(/Visitors\s*5.*\+25% vs previous period.*Crashes\s*2/)
    expect(app).not.toHaveTextContent(/Events|Errors|Live|comparison/)
    expect(within(app).getByRole('img', { name: 'Traffic for Desk' })).toHaveAccessibleDescription('Low 4 visitors; peak 9 visitors across 2 traffic buckets.')
    expect(waiting).toHaveTextContent('No event yet.')
    expect(within(waiting).getByRole('link', { name: 'Open install steps' })).toHaveAttribute('href', '/app/acme/new/settings/installation')
    expect(within(waiting).queryByRole('img')).toBeNull()
    expect(waiting).not.toHaveTextContent(/Visitors|Live|previous period/)
  })

  it.each(['cards', 'table'] as const)('links editors to installation in %s', async (view) => {
    privateRequest.mockResolvedValue({ data: [{ ...site, kind: 'app', role: 'editor', last_event_at: null, has_data: false }] })
    await renderOverview({ view }).loaded()
    expect(await screen.findByText('No event yet.')).toBeVisible()
    expect(screen.getByRole('link', { name: 'Open install steps' })).toHaveAttribute('href', '/app/acme/docs-public/settings/installation')
  })

  it('only shows the empty sentence for a viewer', async () => {
    const role = 'viewer'
    privateRequest.mockResolvedValue({ data: [{ ...site, kind: 'app', role, last_event_at: null, has_data: false }] })
    await renderOverview().loaded()
    expect(await screen.findByText('No event yet.')).toBeVisible()
    expect(screen.queryByRole('link', { name: 'Open install steps' })).toBeNull()
  })

  it.each(['cards', 'table'] as const)('recognizes activity without a web timestamp in %s', async (view) => {
    const active = { ...site, has_data: true, last_event_at: null, install_status: 'waiting' }
    privateRequest.mockResolvedValue({ data: [
      { ...active, kind: 'app', visitors: 0, previous_visitors: 0, change_percent: null, app: { events: 5, crashes: 1, series: [5] } },
      { ...active, id: 8, name: 'Badge', kind: 'pixel' },
    ] })
    await renderOverview({ view }).loaded()
    const chart = await screen.findByRole('img', { name: 'Docs · Errors' })
    expect(chart).toBeVisible()
    expect(chart).toHaveAccessibleDescription('5')
    const row = screen.getByText('Docs').closest(view === 'cards' ? '[data-testid="site-overview-card"]' : 'tr')
    expect(row).toHaveTextContent(/Errors\s*5.*Crashes\s*1/)
    expect(row).not.toHaveTextContent(/Visitors|Live|comparison/)
    expect(screen.getAllByRole('img')).toHaveLength(2)
    expect(screen.queryByText('No event yet.')).toBeNull()
    expect(screen.queryByText('Open install steps')).toBeNull()
  })

  it('keeps the visitor highlight only on the web card without a comparison', async () => {
    const highlights = [{ kind: 'visitors_change', percent: 20 }]
    privateRequest.mockResolvedValue({ data: [
      { ...site, kind: 'app', app: { events: 5, crashes: 1, series: [5] }, highlights },
      { ...site, id: 8, name: 'Web', kind: 'web', change_percent: null, highlights },
    ] })
    await renderOverview().loaded()
    expect(await screen.findByTestId('project-highlights')).toHaveTextContent('Visitors up 20%')
  })

  it('shows visitors for an app with traffic only in the current period and no errors', async () => {
    privateRequest.mockResolvedValue({ data: [{ ...site, kind: 'app', previous_visitors: 0, change_percent: null,
      app: { events: 0, crashes: 0, series: [0, 0] } }] })
    await renderOverview().loaded()
    expect(await screen.findByRole('link', { name: /Docs.*Visitors.*120.*No previous-period comparison.*Crashes.*0/ })).toBeVisible()
    expect(screen.getByRole('img', { name: 'Traffic for Docs' })).toHaveAccessibleDescription(/Low 4 visitors; peak 9 visitors/)
  })

  it.each(['cards', 'table'] as const)('keeps previous visitors and the source for an app in %s', async (view) => {
    privateRequest.mockResolvedValue({ data: [{ ...site, kind: 'app', visitors: 0, change_percent: -100,
      sparkline: [{ ...site.sparkline[0], visitors: 0 }], app: { events: 0, crashes: 0, series: [0] },
      highlights: [{ kind: 'visitors_change', percent: -100 }, { kind: 'top_source', name: 'example.com', share: 0.5 }] }] })
    await renderOverview({ view }).loaded()
    expect(await screen.findByTestId('project-highlights')).toHaveTextContent('example.com')
    expect(screen.getByTestId('project-highlights')).not.toHaveTextContent(/Visitors/)
    expect(screen.getByRole('img', { name: 'Traffic for Docs' })).toBeVisible()
    expect(screen.getByText('-100% vs previous period')).toBeVisible()
    if (view === 'cards') expect(screen.getByRole('link', { name: /Docs.*Visitors.*0.*-100%.*Crashes.*0.*example.com/ })).toBeVisible()
  })

  it('omits visitor facts from the errors-only app card and its accessible name', async () => {
    privateRequest.mockResolvedValue({ data: [{ ...site, kind: 'app', visitors: 0, previous_visitors: 0, change_percent: null, app: { events: 5, crashes: 1, series: [5] },
      highlights: [{ kind: 'visitors_change', percent: 107.7 }, { kind: 'top_source', name: 'example.com', share: 0.5 }] }] })
    await renderOverview().loaded()
    const link = await screen.findByRole('link', { name: /Docs.*Errors.*5.*Crashes.*1/ })
    expect(link).not.toHaveAccessibleName(/visitors/i)
    expect(screen.queryByTestId('project-highlights')).toBeNull()
  })

  it('shows the last event in the zone of the project, like the day it was created', async () => {
    privateRequest.mockResolvedValue({ data: [{ ...site, created_at: '2026-10-01T18:20:00Z', last_event_at: '2026-10-12T18:20:00Z' }] })
    await renderOverview({ view: 'table' }).loaded()
    const row = screen.getByRole('row', { name: /Docs/ })
    expect(row).toHaveTextContent('Oct 2, 2026')
    expect(row).toHaveTextContent(/Oct 13, 2026, 12:05/)
  })

  it('words every highlight kind and shows the line in the table view', async () => {
    privateRequest.mockResolvedValue({ data: [{ ...site, highlights: [{ kind: 'top_source', name: 'google.com', share: 0.41 }, { kind: 'crash_free_drop', points: 1.4 }] }, { ...site, id: 8, name: 'Calm', highlights: [{ kind: 'steady' }] }] })
    await renderOverview({ view: 'table' }).loaded()

    const lines = await screen.findAllByTestId('project-highlights')
    expect(lines.map((line) => line.textContent)).toEqual(['Most visitors came from google.com · Crash-free users down 1.4 points', 'Steady: no big changes'])
  })

  it('renders no line for a project without highlights', async () => {
    privateRequest.mockResolvedValue({ data: [site] })
    await renderOverview().loaded()
    await screen.findByRole('link', { name: /Docs/ })
    expect(screen.queryByTestId('project-highlights')).toBeNull()
  })

  it('links to the readable slug and still uses the public id when a site has none', async () => {
    privateRequest.mockResolvedValue({ data: [{ ...site, slug: 'docs-example-com' }, { ...site, id: 8, public_id: 'shop-public', name: 'Shop' }] })
    await renderOverview().loaded()

    expect((await screen.findByRole('link', { name: /Docs.*120 visitors/i })).getAttribute('href')).toMatch(/^\/app\/acme\/docs-example-com/)
    expect(screen.getByRole('link', { name: /Shop.*120 visitors/i }).getAttribute('href')).toMatch(/^\/app\/acme\/shop-public/)
  })

  it('links an app with the app dashboard search, not the web metric params', async () => {
    privateRequest.mockResolvedValue({ data: [{ ...site, id: 9, public_id: 'desk-public', name: 'Desk', kind: 'app' }, { ...site, kind: 'web' }] })
    await renderOverview().loaded()
    const app = (await screen.findByRole('link', { name: /Desk.*120 visitors/i })).getAttribute('href') ?? ''
    expect(app).toContain('period=30d')
    expect(app).not.toMatch(/metric=|compare=|include_imported=/)
    expect(screen.getByRole('link', { name: /Docs.*120 visitors/i }).getAttribute('href')).toContain('metric=visitors')
  })

  it('shows loading, error, and filtered-empty states', async () => {
    privateRequest.mockImplementation(() => new Promise(() => undefined))
    const loading = renderOverview()
    expect(await screen.findByRole('status', { name: 'Loading projects' })).toBeVisible()
    loading.unmount()

    privateRequest.mockRejectedValue(new Error('overview unavailable'))
    const error = renderOverview()
    expect(await screen.findByRole('alert')).toHaveTextContent('overview unavailable')
    error.unmount()

    privateRequest.mockResolvedValue({ data: [site] })
    await renderOverview({ query: 'missing' }).loaded()
    expect(await screen.findByText('No projects match these filters.')).toBeVisible()
  })

  it('keeps the loaded projects when a refresh fails and offers a retry', async () => {
    privateRequest.mockResolvedValue({ data: [site] })
    const { client, loaded } = renderOverview()
    await loaded()
    expect(screen.getByTestId('site-overview-card')).toBeVisible()

    privateRequest.mockRejectedValue(new Error('Choose a shorter period or add a filter.'))
    void client.invalidateQueries({ queryKey: ['sites', 'overview'] })
    await loaded()
    const note = 'The projects could not be refreshed. You see the last loaded numbers.'
    expect(screen.getByText(note)).toBeVisible()
    expect(screen.getByTestId('site-overview-card')).toBeVisible()
    expect(screen.queryByText(/shorter period/)).toBeNull()

    privateRequest.mockResolvedValue({ data: [{ ...site, name: 'Refreshed' }] })
    fireEvent.click(screen.getByRole('button', { name: 'Retry' }))
    await loaded()
    expect(screen.getByText('Refreshed')).toBeVisible()
    expect(screen.queryByText(note)).toBeNull()
  })

  it('removes the loaded projects when a refresh is refused, also after a later failure', async () => {
    privateRequest.mockResolvedValue({ data: [site] })
    const { client, loaded } = renderOverview()
    client.setQueryData(sitesOverviewKey('7d'), { data: [site] })
    await loaded()
    expect(screen.getByTestId('site-overview-card')).toBeVisible()

    for (const problem of [new ApiProblem(403, { detail: 'Access refused' }), new Error('overview unavailable')]) {
      privateRequest.mockRejectedValue(problem)
      void client.invalidateQueries({ queryKey: ['sites', 'overview'] })
      await loaded()
      expect(screen.getByRole('alert')).toHaveTextContent(problem.message)
      expect(screen.queryByTestId('site-overview-card')).toBeNull()
      expect(client.getQueryData(sitesOverviewKey('7d'))).toBeUndefined()
    }
  })

  it('shows a refusal that arrives for a period already left, and loads again with Retry', async () => {
    let refuse = (_problem: Error) => {}
    privateRequest.mockImplementation((_method: string, url: string) => url.includes('period=30d')
      ? new Promise((_resolve, reject) => { refuse = reject })
      : Promise.resolve({ data: [site] }))
    const { client, loaded } = renderOverview({}, (props) => {
      const [period, setPeriod] = useState<OverviewProps['period']>('7d')
      return <>
        <button onClick={() => setPeriod('30d')}>to 30 days</button>
        <button onClick={() => setPeriod('7d')}>back to 7 days</button>
        <SitesOverview {...props} period={period} />
      </>
    })
    await loaded()
    expect(screen.getByTestId('site-overview-card')).toBeVisible()
    fireEvent.click(screen.getByText('to 30 days'))
    await waitFor(() => expect(client.isFetching()).toBe(1))
    fireEvent.click(screen.getByText('back to 7 days'))
    // Only the request for 30 days is still running.
    await waitFor(() => expect(client.isFetching({ queryKey: sitesOverviewKey('7d') })).toBe(0))
    expect(client.isFetching()).toBe(1)
    expect(screen.getByTestId('site-overview-card')).toBeVisible()

    refuse(new ApiProblem(403, { detail: 'Access refused' }))
    await loaded()
    expect(screen.getByRole('alert')).toHaveTextContent('Access refused')
    expect(screen.queryByTestId('site-overview-card')).toBeNull()
    fireEvent.click(screen.getByRole('button', { name: 'Retry' }))
    await loaded()
    expect(screen.getByTestId('site-overview-card')).toBeVisible()
  })

  it('keeps the refusal in a second view when Retry in the first one is refused', async () => {
    privateRequest.mockRejectedValue(new ApiProblem(403, { detail: 'Access refused' }))
    const { loaded } = renderOverview({}, (props) => <><SitesOverview {...props} period="7d" /><SitesOverview {...props} period="30d" /></>)
    await loaded()
    expect(screen.getAllByRole('alert')).toHaveLength(2)
    const requests = privateRequest.mock.calls.length
    fireEvent.click(screen.getAllByRole('button', { name: 'Retry' })[0])
    await loaded()
    expect(privateRequest.mock.calls.length).toBe(requests + 1)
    expect(screen.getAllByRole('alert')).toHaveLength(2)
    expect(screen.queryByRole('status', { name: 'Loading projects' })).toBeNull()
  })

  it('switches view through the remembered-preference callback and handles 100 sites', async () => {
    const onViewChange = vi.fn()
    privateRequest.mockResolvedValue({ data: Array.from({ length: 100 }, (_, index) => ({ ...site, id: index + 1, public_id: `site-${index + 1}`, name: `Project ${index + 1}` })) })
    await renderOverview({ onViewChange }).loaded()
    expect(await screen.findAllByTestId('site-overview-card')).toHaveLength(100)
    fireEvent.click(screen.getByRole('radio', { name: 'Table view' }))
    expect(onViewChange).toHaveBeenCalledWith('table')
  })

  it('uses the chosen search, organization, period, and sort callbacks', async () => {
    privateRequest.mockResolvedValue({ data: [site] })
    const onSearchChange = vi.fn()
    const onPeriodChange = vi.fn()
    await renderOverview({ onSearchChange, onPeriodChange }).loaded()
    fireEvent.change(await screen.findByLabelText('Search projects'), { target: { value: 'docs' } })
    fireEvent.click(screen.getByLabelText('Period'))
    fireEvent.click(await screen.findByRole('option', { name: '7 days' }))
    expect(onSearchChange).toHaveBeenCalledWith('docs')
    expect(onPeriodChange).toHaveBeenCalledWith('7d')
  })
})
