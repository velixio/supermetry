import '@testing-library/jest-dom/vitest'

import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { afterEach, beforeAll, describe, expect, it, vi } from 'vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import type { ReactNode } from 'react'

import { AppProjectForm } from './AppProjectForm'
import { SiteForm } from './SiteForm'
import { SitesPage, siteActions } from './SitesPage'
import { detailRetention } from '@/messages/detailRetention'
import { ApiProblem } from '@/lib/apiProblem'
import { renderWithRouter } from '@/test/renderWithRouter'
import { settle } from '@/test/settle'
// The form loads the list of time zones when it is opened. Loaded here, it does not count against the first test.
import './TimezoneList'
import { timeZones } from './TimezoneSelect'

afterEach(() => {
  cleanup()
  vi.restoreAllMocks()
})

async function renderSites(node: ReactNode) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  const { router } = renderWithRouter(
    <QueryClientProvider client={client}>
      {node}
    </QueryClientProvider>,
  )
  await settle({ router, client })
}

describe('SiteForm', () => {
  beforeAll(() => {
    Element.prototype.scrollIntoView ??= vi.fn()
  })

  it('needs only a domain and a time zone, deriving the name and using the default retention', async () => {
    expect(timeZones()).toContain('Asia/Tokyo')
    // The browser knows more than 400 zones, and each of them is a row. A few are enough to search in.
    vi.spyOn(Intl, 'supportedValuesOf').mockReturnValue(['America/New_York', 'Asia/Tokyo', 'Europe/Berlin'])
    const onSubmit = vi.fn().mockResolvedValue(undefined)
    render(<SiteForm submitLabel="Add project" onSubmit={onSubmit} retention={{ defaultDays: 90, forever: false }} />)

    fireEvent.change(screen.getByLabelText('Domain'), { target: { value: 'https://www.shop.supermetry.com/' } })
    fireEvent.click(screen.getByRole('combobox', { name: 'Time zone' }))
    fireEvent.change(await screen.findByLabelText('Search time zones…'), { target: { value: 'tokyo' } })
    fireEvent.click(await screen.findByRole('option', { name: 'Asia/Tokyo' }))
    expect(screen.getByRole('combobox', { name: 'Time zone' })).toHaveTextContent('Asia/Tokyo')
    fireEvent.click(screen.getByRole('button', { name: 'Add project' }))

    await waitFor(() => expect(onSubmit).toHaveBeenCalledWith({
      name: 'shop.supermetry.com',
      hosts: ['www.shop.supermetry.com', 'shop.supermetry.com'],
      timezone: 'Asia/Tokyo',
    }))
    // The server applies the instance default retention when the user did not choose one.
    expect(onSubmit.mock.calls[0][0]).not.toHaveProperty('retention_days')
  })

  it('adds the name with or without www. to the hosts, shows the list and lets the person take it out', async () => {
    const onSubmit = vi.fn().mockResolvedValue(undefined)
    render(<SiteForm submitLabel="Add project" onSubmit={onSubmit} />)
    expect(screen.queryByRole('group', { name: 'Events are accepted from' })).not.toBeInTheDocument()
    const domain = screen.getByLabelText('Domain')
    fireEvent.change(domain, { target: { value: 'https://example.com/shop' } })
    const list = screen.getByRole('group', { name: 'Events are accepted from' })
    expect(within(list).getAllByRole('listitem').map((item) => item.textContent)).toEqual(['example.com', 'www.example.com'])
    fireEvent.click(screen.getByRole('button', { name: 'Add project' }))
    await waitFor(() => expect(onSubmit).toHaveBeenLastCalledWith(expect.objectContaining({ hosts: ['example.com', 'www.example.com'] })))

    fireEvent.click(within(list).getByRole('checkbox', { name: 'www.example.com' }))
    await waitFor(() => expect(screen.getByRole('button', { name: 'Add project' })).toBeEnabled())
    fireEvent.click(screen.getByRole('button', { name: 'Add project' }))
    await waitFor(() => expect(onSubmit).toHaveBeenLastCalledWith(expect.objectContaining({ hosts: ['example.com'] })))

    for (const value of ['localhost', '192.168.1.20', '*.example.com']) {
      fireEvent.change(domain, { target: { value } })
      expect(screen.queryByRole('group', { name: 'Events are accepted from' })).not.toBeInTheDocument()
    }
  })

  it('summarizes the current retention and currency only while advanced options are closed', async () => {
    const { rerender } = render(<SiteForm submitLabel="Add project" onSubmit={vi.fn()} />)
    const summary = screen.getByText('Advanced options')
    expect(summary).toHaveTextContent('Raw data · 30 days · No revenue currency set')
    rerender(<SiteForm submitLabel="Add project" onSubmit={vi.fn()} retention={{ defaultDays: 90, forever: true }} />)
    expect(summary).toHaveTextContent('Raw data · 90 days')
    fireEvent.click(summary)
    await waitFor(() => expect(summary).not.toHaveTextContent('Raw data'))
    fireEvent.change(screen.getByLabelText('Raw data retention'), { target: { value: '0' } })
    fireEvent.change(screen.getByLabelText('Revenue currency (optional)'), { target: { value: 'eur' } })
    fireEvent.click(summary)
    await waitFor(() => expect(summary).toHaveTextContent('Raw data · Keep forever · Revenue in EUR (permanent)'))
  })

  it('keeps retention and the permanent currency under advanced options', async () => {
    const onSubmit = vi.fn().mockResolvedValue(undefined)
    render(<SiteForm submitLabel="Add project" onSubmit={onSubmit} retention={{ defaultDays: 90, forever: false }} />)
    const retention = screen.getByLabelText('Raw data retention')
    expect(retention).toHaveValue('90')
    expect([...(retention as HTMLSelectElement).options].map((option) => option.value)).toEqual(['7', '30', '90', '365'])
    fireEvent.change(screen.getByLabelText('Domain'), { target: { value: 'shop.supermetry.com, checkout.supermetry.com' } })
    fireEvent.change(retention, { target: { value: '365' } })
    fireEvent.change(screen.getByLabelText('Revenue currency (optional)'), { target: { value: 'eur' } })
    fireEvent.click(screen.getByRole('button', { name: 'Add project' }))
    await waitFor(() => expect(onSubmit).toHaveBeenCalledWith(expect.objectContaining({
      hosts: ['shop.supermetry.com', 'checkout.supermetry.com', 'www.shop.supermetry.com', 'www.checkout.supermetry.com'],
      retention_days: 365,
      revenue_currency: 'EUR',
    })))
  })

  it('keeps and submits a permitted choice made before retention settings arrive', async () => {
    const onSubmit = vi.fn().mockResolvedValue(undefined)
    const { rerender } = render(<SiteForm submitLabel="Add project" onSubmit={onSubmit} />)
    fireEvent.change(screen.getByLabelText('Domain'), { target: { value: 'shop.example.com' } })
    fireEvent.change(screen.getByLabelText('Raw data retention'), { target: { value: '7' } })
    rerender(<SiteForm submitLabel="Add project" onSubmit={onSubmit} retention={{ defaultDays: 90, forever: false }} />)
    expect(screen.getByLabelText('Raw data retention')).toHaveValue('7')
    fireEvent.click(screen.getByRole('button', { name: 'Add project' }))
    await waitFor(() => expect(onSubmit).toHaveBeenCalledWith(expect.objectContaining({ retention_days: 7 })))
  })

  it('shows the loaded default and hides keep forever until the settings allow it', () => {
    const onSubmit = vi.fn()
    const { rerender } = render(<SiteForm submitLabel="Add project" onSubmit={onSubmit} />)
    expect(screen.queryByRole('option', { name: 'Keep forever' })).not.toBeInTheDocument()
    rerender(<SiteForm submitLabel="Add project" onSubmit={onSubmit} retention={{ defaultDays: 90, forever: false }} />)
    expect(screen.getByLabelText('Raw data retention')).toHaveValue('90')
    expect(screen.queryByRole('option', { name: 'Keep forever' })).not.toBeInTheDocument()
  })

  it('updates the deletion hint and omits a choice the instance no longer allows', async () => {
    const onSubmit = vi.fn().mockResolvedValue(undefined)
    const form = (forever: boolean) => <SiteForm submitLabel="Add project" onSubmit={onSubmit} retention={{ defaultDays: 90, forever }} />
    const { rerender } = render(form(true))
    fireEvent.change(screen.getByLabelText('Domain'), { target: { value: 'shop.example.com' } })
    const retention = screen.getByLabelText('Raw data retention')
    fireEvent.change(retention, { target: { value: '0' } })
    expect(retention).toHaveAccessibleDescription(detailRetention.newProjectForever)
    rerender(form(false))
    expect(retention).toHaveValue('90')
    expect(retention).toHaveAccessibleDescription(detailRetention.newProject)
    fireEvent.click(screen.getByRole('button', { name: 'Add project' }))
    await waitFor(() => expect(onSubmit).toHaveBeenCalledOnce())
    expect(onSubmit.mock.calls[0][0]).not.toHaveProperty('retention_days')
  })

  it('offers keep forever only when the instance allows it', () => {
    render(<SiteForm submitLabel="Add project" onSubmit={vi.fn()} retention={{ defaultDays: 30, forever: true }} />)
    expect(screen.getByRole('option', { name: 'Keep forever' })).toBeInTheDocument()
  })

  it('says that everything is kept for ever when that is chosen, and what a shorter period deletes', () => {
    render(<><SiteForm submitLabel="Add project" onSubmit={vi.fn()} retention={{ defaultDays: 30, forever: true }} /><AppProjectForm submitLabel="Create app" onSubmit={vi.fn()} retention={{ defaultDays: 30, forever: true }} /></>)
    for (const id of ['site-retention', 'app-retention']) {
      const period = document.getElementById(id)!
      expect(period).toHaveAccessibleDescription(/^Visits, events and recordings of older days are deleted for good/)
      fireEvent.change(period, { target: { value: '0' } })
      expect(period).toHaveAccessibleDescription(/^Everything is kept for ever/)
    }
  })

  it('shows a server error next to the field it concerns and focuses it', async () => {
    const onSubmit = vi.fn().mockRejectedValue(new ApiProblem(400, { code: 'site_currency_invalid', detail: 'invalid site: revenue currency must be three uppercase letters' }))
    render(<SiteForm submitLabel="Add project" onSubmit={onSubmit} />)
    fireEvent.change(screen.getByLabelText('Domain'), { target: { value: 'shop.supermetry.com' } })
    fireEvent.click(screen.getByRole('button', { name: 'Add project' }))
    const currency = screen.getByLabelText('Revenue currency (optional)')
    await waitFor(() => expect(currency).toHaveAttribute('aria-invalid', 'true'))
    expect(screen.getByLabelText('Domain')).not.toHaveAttribute('aria-invalid')
    await waitFor(() => expect(currency).toHaveFocus())
  })
})

describe('SitesPage', () => {
  const site = {
    id: 7,
    name: 'Docs',
    public_id: 'docs-public',
    timezone: 'UTC',
  }

  it('filters actions using the organization role', () => {
    expect(siteActions('owner')).toEqual(['edit', 'installation', 'delete'])
    expect(siteActions('editor')).toEqual(['edit', 'installation'])
    expect(siteActions('viewer')).toEqual(['installation'])
  })

  it('confirms deletion before calling the private API', async () => {
    const onDelete = vi.fn().mockResolvedValue(undefined)
    await renderSites(<SitesPage org="acme" role="owner" sites={[site]} onDelete={onDelete} />)

    fireEvent.click(await screen.findByRole('button', { name: 'Delete Docs' }))
    expect(screen.getByRole('alertdialog')).toBeVisible()
    expect(onDelete).not.toHaveBeenCalled()
    fireEvent.click(screen.getByRole('button', { name: 'Delete project' }))
    await waitFor(() => expect(onDelete).toHaveBeenCalledWith(7))
  })

  it.each([
    [false, 'The project stops collecting data now. You can restore it for 7 days; after that its data is permanently deleted.'],
    [true, 'The demo project and its data are deleted now.'],
  ])('shows the correct deletion consequence when demo is %s', async (isDemo, copy) => {
    await renderSites(
      <SitesPage org="acme" role="owner" sites={[{ ...site, is_demo: isDemo }]} onDelete={vi.fn()} />,
    )
    fireEvent.click(await screen.findByRole('button', { name: 'Delete Docs' }))
    expect(screen.getByText(copy)).toBeVisible()
  })

  it('guides an empty organization to add its first site', async () => {
    await renderSites(<SitesPage org="acme" role="owner" sites={[]} onDelete={vi.fn()} />)
    expect(await screen.findByRole('link', { name: 'Add your first project' })).toHaveAttribute(
      'href',
      '/app/acme/sites/new',
    )
  })

  it.each([
    ['waiting', undefined, 'Waiting'],
    ['receiving', '2026-10-12T09:00:00Z', 'Receiving'],
    ['quiet', '2026-10-10T09:00:00Z', 'Quiet'],
  ] as const)('shows %s tracker status', async (installStatus, lastSeenAt, label) => {
    await renderSites(
      <SitesPage
        org="acme"
        role="viewer"
        sites={[{ ...site, install_status: installStatus, last_seen_at: lastSeenAt }]}
        onDelete={vi.fn()}
      />,
    )
    expect(await screen.findByText(label)).toBeVisible()
  })
})
