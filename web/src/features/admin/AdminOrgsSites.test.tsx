import '@testing-library/jest-dom/vitest'

import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import type { ReactNode } from 'react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

const { privateRequest } = vi.hoisted(() => ({ privateRequest: vi.fn() }))
vi.mock('@/features/settings/privateApi', async (original) => ({
  ...await original<typeof import('@/features/settings/privateApi')>(),
  privateRequest,
}))

import { ApiProblem } from '@/lib/apiProblem'

import { AdminOrganizationsPage } from './AdminOrganizationsPage'
import { AdminSitesPage } from './AdminSitesPage'

const organization = { id: 4, name: 'Doomed Co', slug: 'doomed', member_count: 1, site_count: 1, site_limit: 10 }
const storage = {
  estimated_storage_bytes: 3_145_728,
  database_bytes: 2_097_152,
  replay_bytes: 1_048_576,
  measured_at: '2026-10-26T10:00:00Z',
  measurement_version: 1,
}
const deletedOrganization = {
  ...organization,
  deleted_at: '2026-10-26T10:00:00Z',
  restorable_until: '2026-11-02T10:00:00Z',
  deleted_by_kind: 'instance_admin' as const,
  deleted_by_user_id: 12,
  deleted_by_name: 'user12',
}
const site = {
  id: 11, org_id: 4, organization: 'Doomed Co', public_id: 'pub', name: 'Blog', retention_days: 365 as const, pageviews: 12,
  storage: { ...storage, hot_bytes: 1, retained_bytes: 2, auxiliary_bytes: 3, replay_recording_bytes: 4, replay_css_bytes: 5 },
}

function renderPage(node: ReactNode) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } })
  render(<QueryClientProvider client={client}>{node}</QueryClientProvider>)
  return client
}

beforeEach(() => {
  privateRequest.mockReset()
  vi.stubGlobal('fetch', vi.fn(async () => new Response(JSON.stringify({ retention_forever: false, default_retention_days: 90 }), { status: 200 })))
})
afterEach(() => {
  cleanup()
  vi.unstubAllGlobals()
})

describe('admin organizations', () => {
  it('moves focus to the details and deletes only after the name is typed', async () => {
    privateRequest.mockImplementation(async (method: string, path: string) => {
      if (method === 'GET' && path.startsWith('/api/private/admin/organizations?')) return { data: [organization] }
      if (method === 'GET') return { ...organization, members: [{ id: 1, email: 'o@example.test', name: 'O' }], sites: [site] }
      return undefined
    })
    renderPage(<AdminOrganizationsPage />)
    fireEvent.click(await screen.findByRole('button', { name: 'Details: Doomed Co' }))
    const heading = await screen.findByRole('heading', { name: /Doomed Co/ , level: 2 })
    await waitFor(() => expect(heading).toHaveFocus())
    expect(screen.getByText('No events yet')).toBeVisible()
    fireEvent.click(screen.getByRole('button', { name: 'Delete organization' }))
    const dialog = await screen.findByRole('alertdialog')
    expect(dialog).toHaveTextContent('restore it for 7 days')
    const confirm = within(dialog).getByRole('button', { name: 'Delete organization' })
    expect(confirm).toBeDisabled()
    fireEvent.change(within(dialog).getByLabelText('Type Doomed Co to confirm'), { target: { value: 'Doomed Co' } })
    fireEvent.click(confirm)
    await waitFor(() => expect(privateRequest).toHaveBeenCalledWith('DELETE', '/api/private/admin/organizations/4'))
    expect(await screen.findByText(/Doomed Co was deleted/)).toBeVisible()
  })

  it('identifies an admin-deleted organization and lets only the admin restore it', async () => {
    privateRequest.mockImplementation(async (method: string, path: string) => {
      if (method === 'GET' && path.startsWith('/api/private/admin/organizations?')) return { data: [deletedOrganization] }
      if (method === 'GET') return { ...deletedOrganization, members: [{ id: 1, email: 'o@example.test', name: 'O' }], sites: [site] }
      return undefined
    })
    renderPage(<AdminOrganizationsPage />)

    expect(await screen.findByText('Deleted by admin / user12')).toBeVisible()
    fireEvent.click(screen.getByRole('button', { name: 'Details: Doomed Co' }))
    await waitFor(() => expect(screen.getAllByText('Deleted by admin / user12')).toHaveLength(2))
    expect(screen.queryByRole('button', { name: 'Delete organization' })).not.toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Restore organization' }))

    await waitFor(() => expect(privateRequest).toHaveBeenCalledWith('POST', '/api/private/admin/organizations/4/restore'))
    expect(await screen.findByText('Doomed Co was restored.')).toBeVisible()
  })

  it('shows a deleted organization total and per-site storage breakdown with freshness', async () => {
    privateRequest.mockImplementation(async (method: string, path: string) => {
      if (method === 'GET' && path.startsWith('/api/private/admin/organizations?')) return { data: [{ ...deletedOrganization, storage }] }
      if (method === 'GET') return { ...deletedOrganization, storage, members: [], sites: [site] }
      return undefined
    })
    renderPage(<AdminOrganizationsPage />)

    const orgStorage = await screen.findByRole('button', { name: 'Doomed Co, 3 MiB. Show storage details' })
    expect(orgStorage).toHaveTextContent('3 MiB')
    fireEvent.click(orgStorage)
    expect(await screen.findByText('2 MiB')).toBeVisible()
    expect(screen.getByText('1 MiB')).toBeVisible()
    expect(screen.getByText(/Updated .*2026/)).toBeVisible()

    fireEvent.click(screen.getByRole('button', { name: 'Details: Doomed Co' }))
    const siteStorage = await screen.findByRole('button', { name: 'Blog, 3 MiB. Show storage details' })
    expect(siteStorage).toHaveTextContent('3 MiB')
  })

  it('shows a partial organization total as a lower bound with the unmeasured site count', async () => {
    privateRequest.mockResolvedValue({ data: [{ ...organization, storage: { ...storage, unmeasured_sites: 2 } }] })
    renderPage(<AdminOrganizationsPage />)
    const trigger = await screen.findByRole('button', { name: 'Doomed Co, At least 3 MiB. Show storage details' })
    expect(screen.queryByText('Calculating…')).not.toBeInTheDocument()
    fireEvent.click(trigger)
    expect(await screen.findByText(/2 projects are still being measured/)).toBeVisible()
  })

  it('does not render missing organization storage as zero', async () => {
    privateRequest.mockResolvedValue({ data: [{ ...organization, storage: null }] })
    renderPage(<AdminOrganizationsPage />)
    expect(await screen.findByText('Calculating…')).toBeVisible()
    expect(screen.queryByText('0 B')).not.toBeInTheDocument()
  })

  it('renders a measured zero organization snapshot as zero rather than calculating', async () => {
    privateRequest.mockResolvedValue({
      data: [{
        ...organization,
        storage: { ...storage, estimated_storage_bytes: 0, database_bytes: 0, replay_bytes: 0 },
      }],
    })
    renderPage(<AdminOrganizationsPage />)

    expect(await screen.findByRole('button', { name: 'Doomed Co, 0 B. Show storage details' })).toBeVisible()
    expect(screen.queryByText('Calculating…')).not.toBeInTheDocument()
  })
})

describe('admin sites', () => {
  it('shows total storage with an accessible database, replay, and freshness breakdown', async () => {
    privateRequest.mockResolvedValue({ data: [site] })
    renderPage(<AdminSitesPage />)

    const trigger = await screen.findByRole('button', { name: 'Blog, 3 MiB. Show storage details' })
    expect(trigger).toHaveTextContent('3 MiB')
    fireEvent.click(trigger)
    expect(await screen.findByText('Database')).toBeVisible()
    expect(screen.getByText('2 MiB')).toBeVisible()
    expect(screen.getByText('Replay')).toBeVisible()
    expect(screen.getByText('1 MiB')).toBeVisible()
    expect(screen.getByText(/Updated .*2026/)).toBeVisible()
  })

  it('does not render missing site storage as zero', async () => {
    privateRequest.mockResolvedValue({ data: [{ ...site, storage: null }] })
    renderPage(<AdminSitesPage />)
    expect(await screen.findByText('Calculating…')).toBeVisible()
    expect(screen.queryByText('0 B')).not.toBeInTheDocument()
  })

  type Change = { body: { retention_days: number; confirm_detail_removal?: boolean; seen_retention_days?: number; seen_detail_retention?: string } }
  /** A list that was loaded with `before`. The project has the state `after` when the first change comes. */
  const serveSite = (before: object, after = before) => {
    let stored: { retention_days: number; detail_retention?: string } = { ...site, ...before }
    let moved = false
    privateRequest.mockImplementation(async (method: string, _path: string, options?: Change) => {
      if (method === 'GET') return { data: [stored] }
      if (!moved) stored = { ...stored, ...after }
      moved = true
      const { body } = options!
      const { retention_days, detail_retention } = stored
      if ((body.confirm_detail_removal && (body.seen_retention_days !== retention_days || body.seen_detail_retention !== detail_retention))
        || (detail_retention === 'totals' && !body.confirm_detail_removal && body.retention_days < retention_days)) throw new ApiProblem(409, { code: 'detail_removal_confirmation_required', title: 'x' })
      stored = { ...stored, retention_days: body.retention_days }
      return { id: 11, retention_days: body.retention_days }
    })
  }
  const changes = () => privateRequest.mock.calls.filter(([method]) => method === 'PATCH').map(([, , options]) => (options as Change).body)
  const lower = async () => {
    fireEvent.change(await screen.findByLabelText('Retention for Blog'), { target: { value: '30' } })
    fireEvent.click(screen.getByRole('button', { name: /Save/ }))
    return screen.findByRole('alertdialog')
  }
  const confirmIn = (dialog: HTMLElement) => fireEvent.click(within(dialog).getByRole('button', { name: 'Lower retention' }))

  it('says what a shorter period deletes where only totals are kept, and confirms what was seen', async () => {
    serveSite({ detail_retention: 'totals' })
    renderPage(<AdminSitesPage />)
    const dialog = await lower()
    expect(screen.getByText('Totals only')).toBeInTheDocument()
    expect(dialog).toHaveTextContent('recordings of these days are deleted for good')
    confirmIn(dialog)
    expect(await screen.findByText('Retention updated for Blog.')).toBeVisible()
    expect(changes()).toEqual([{ retention_days: 30, confirm_detail_removal: true, seen_retention_days: 365, seen_detail_retention: 'totals' }])
    expect(screen.getByLabelText('Retention for Blog')).toHaveValue('30')
  })

  it('confirms the period and choice shown even if the list refreshes behind the dialog', async () => {
    serveSite({ detail_retention: 'keep' }, { detail_retention: 'totals', retention_days: 90 })
    const client = renderPage(<AdminSitesPage />)
    confirmIn(await lower())
    await waitFor(() => expect(screen.getByRole('alertdialog')).toHaveTextContent('Its retention period now: 90 days'))
    const dialog = screen.getByRole('alertdialog')
    serveSite({ detail_retention: 'keep', retention_days: 365 })
    await client.refetchQueries({ queryKey: ['admin', 'sites'] })
    expect(await screen.findByText('All visit details')).toBeInTheDocument()
    expect(dialog).toHaveTextContent('This project keeps totals only')
    expect(dialog).toHaveTextContent('Its retention period now: 90 days')
    confirmIn(dialog)
    await waitFor(() => expect(changes()).toEqual([{ retention_days: 30 }, { retention_days: 30, confirm_detail_removal: true, seen_retention_days: 90, seen_detail_retention: 'totals' }]))
  })

  it('asks again with the state of now when somebody has chosen totals only since the list was loaded', async () => {
    serveSite({ detail_retention: 'keep' }, { detail_retention: 'totals', retention_days: 90 })
    renderPage(<AdminSitesPage />)
    const first = await lower()
    expect(first).not.toHaveTextContent('totals only')
    confirmIn(first)
    await waitFor(() => expect(screen.getByRole('alertdialog')).toHaveTextContent('This project keeps totals only, so this also deletes'))
    const dialog = screen.getByRole('alertdialog')
    // A new dialog, so that it begins at its top, with the focus on Cancel.
    expect(dialog).not.toBe(first)
    await waitFor(() => expect(within(dialog).getByRole('button', { name: 'Cancel' })).toHaveFocus())
    expect(dialog).toHaveTextContent('changed meanwhile. Its retention period now: 90 days')
    // After Cancel, saving asks again: the list has the new state.
    fireEvent.click(within(dialog).getByRole('button', { name: 'Cancel' }))
    await waitFor(() => expect(screen.queryByRole('alertdialog')).not.toBeInTheDocument())
    expect(changes()).toHaveLength(1)
    fireEvent.click(screen.getByRole('button', { name: /Save/ }))
    const again = await screen.findByRole('alertdialog')
    expect(again).toHaveTextContent('This project keeps totals only, so this also deletes')
    expect(changes()).toHaveLength(1)
    confirmIn(again)
    await waitFor(() => expect(changes()).toEqual([{ retention_days: 30 }, { retention_days: 30, confirm_detail_removal: true, seen_retention_days: 90, seen_detail_retention: 'totals' }]))
  })

  it('asks nothing when the period is no longer a shorter one', async () => {
    serveSite({ detail_retention: 'totals' }, { retention_days: 7 })
    renderPage(<AdminSitesPage />)
    confirmIn(await lower())
    expect(await screen.findByText(/changed meanwhile. Its retention period now: 7 days/)).toBeVisible()
    await waitFor(() => expect(screen.queryByRole('alertdialog')).not.toBeInTheDocument())
    expect(changes()).toHaveLength(1)
  })

  it('asks before a longer period is saved that has become a shorter one', async () => {
    serveSite({ detail_retention: 'totals', retention_days: 7 }, { retention_days: 90 })
    renderPage(<AdminSitesPage />)
    fireEvent.change(await screen.findByLabelText('Retention for Blog'), { target: { value: '30' } })
    fireEvent.click(screen.getByRole('button', { name: /Save/ }))
    const dialog = await screen.findByRole('alertdialog')
    expect(dialog).toHaveTextContent('Its retention period now: 90 days')
    expect(changes()).toEqual([{ retention_days: 30 }])
  })

  it('asks the administrator to sign in again where the server wants it, and sends the same change', async () => {
    let denied = true
    privateRequest.mockImplementation(async (method: string) => {
      if (method === 'GET') return { data: [{ ...site, detail_retention: 'totals' }] }
      if (denied) { denied = false; throw new ApiProblem(403, { code: 'reauth_required', title: 'x' }) }
      return { id: 11, retention_days: 30 }
    })
    renderPage(<AdminSitesPage />)
    confirmIn(await lower())
    const reauth = await screen.findByRole('dialog', { name: 'Confirm it is you' })
    vi.stubGlobal('fetch', vi.fn().mockResolvedValue({ ok: true, status: 204 }))
    fireEvent.change(within(reauth).getByLabelText('Password'), { target: { value: 'pw' } })
    fireEvent.click(within(reauth).getByRole('button', { name: 'Confirm' }))
    expect(await screen.findByText('Retention updated for Blog.')).toBeVisible()
    const change = { retention_days: 30, confirm_detail_removal: true, seen_retention_days: 365, seen_detail_retention: 'totals' }
    expect(changes()).toEqual([change, change])
  })

  it('edits retention per row and confirms a reduction', async () => {
    privateRequest.mockImplementation(async (method: string) => (method === 'GET' ? { data: [site] } : { id: 11, retention_days: 30 }))
    renderPage(<AdminSitesPage />)
    const select = await screen.findByLabelText('Retention for Blog')
    await waitFor(() => expect(within(select).queryByRole('option', { name: 'Keep forever' })).not.toBeInTheDocument())
    fireEvent.change(select, { target: { value: '30' } })
    fireEvent.click(screen.getByRole('button', { name: 'Save: Retention for Blog' }))
    const dialog = await screen.findByRole('alertdialog', { name: 'Lower retention to 30 days?' })
    expect(privateRequest).not.toHaveBeenCalledWith('PATCH', expect.anything(), expect.anything())
    fireEvent.click(within(dialog).getByRole('button', { name: 'Lower retention' }))
    await waitFor(() => expect(privateRequest).toHaveBeenCalledWith('PATCH', '/api/private/admin/sites/11', { body: { retention_days: 30 } }))
    expect(await screen.findByText('Retention updated for Blog.')).toBeVisible()
  })
})
