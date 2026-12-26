import '@testing-library/jest-dom/vitest'

import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { toast } from 'sonner'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import { AuditPage, SharesPage } from './SettingsPages'
import { privateRequest } from './privateApi'

vi.mock('sonner', () => ({ toast: { error: vi.fn() } }))
vi.mock('@/lib/localTime', async (original) => ({ ...await original<typeof import('@/lib/localTime')>(), browserZone: () => 'Europe/Berlin' }))
vi.mock('./privateApi', async (importOriginal) => {
  const actual = await importOriginal<typeof import('./privateApi')>()
  return { ...actual, privateRequest: vi.fn() }
})

function renderPage(timezone = 'UTC') {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  render(
    <QueryClientProvider client={client}>
      <SharesPage siteId={10} orgId={2} timezone={timezone} />
    </QueryClientProvider>,
  )
}

describe('share settings expiry', () => {
  beforeEach(() => {
    vi.stubGlobal('ResizeObserver', class { observe() {} unobserve() {} disconnect() {} })
    Element.prototype.scrollIntoView = vi.fn()
    vi.useFakeTimers({ shouldAdvanceTime: true })
    vi.setSystemTime(new Date('2026-10-10T12:00:00Z'))
    vi.mocked(privateRequest).mockImplementation(async (method) => {
      if (method === 'GET') {
        return {
          data: [
            { id: 1, password_protected: false, expires_at: '2026-10-09T12:00:00Z' },
            { id: 2, password_protected: true, expires_at: '2026-11-09T12:00:00Z' },
          ],
        } as never
      }
      return { slug: 'shr_created' } as never
    })
  })

  afterEach(() => {
    cleanup()
    vi.useRealTimers()
    vi.clearAllMocks()
    vi.unstubAllGlobals()
  })

  it('only shares goal names after opting in and resets for the next link', async () => {
    renderPage()
    const toggle = await screen.findByRole('switch', { name: 'Show the names of goals' })
    expect(toggle).not.toBeChecked()
    expect(toggle).toHaveAccessibleDescription(/Goal rules stay private/)
    fireEvent.click(toggle)
    fireEvent.click(screen.getByRole('button', { name: 'Create link' }))
    await waitFor(() => expect(privateRequest).toHaveBeenCalledWith(
      'POST', '/api/private/sites/10/shares',
      { orgId: 2, body: expect.objectContaining({ config: expect.objectContaining({ show_goal_names: true }) }) },
    ))
    await waitFor(() => expect(toggle).not.toBeChecked())
  })

  it('shows and changes the setting on just one existing link without changing expiry', async () => {
    let show = true
    vi.mocked(privateRequest).mockImplementation(async (method) => {
      if (method === 'PATCH') show = false
      return { data: [{ id: 4, config: { sections: ['goals'], theme: 'system', show_goal_names: show } }] } as never
    })
    renderPage()
    const toggle = await screen.findByRole('switch', { name: /Show the names of goals.*link 4/i })
    expect(toggle).toBeChecked()
    expect(toggle).toHaveAccessibleDescription(/Goal rules stay private/)
    fireEvent.click(toggle)
    await waitFor(() => expect(privateRequest).toHaveBeenCalledWith(
      'PATCH', '/api/private/sites/10/shares/4', { orgId: 2, body: { show_goal_names: false } },
    ))
    await waitFor(() => expect(toggle).not.toBeChecked())
  })

  it('keeps focus and ignores repeated presses only for the link being saved', async () => {
    let finish!: () => void
    const saving = new Promise<void>((resolve) => { finish = resolve })
    const patches: string[] = []
    const enabled = new Set<number>()
    vi.mocked(privateRequest).mockImplementation(async (method, path) => {
      if (method === 'PATCH') {
        patches.push(path)
        if (path.endsWith('/4')) await saving
        enabled.add(path.endsWith('/4') ? 4 : 5)
      }
      return { data: [4, 5].map((id) => ({ id, config: { sections: ['goals'], theme: 'system', show_goal_names: enabled.has(id) } })) } as never
    })
    renderPage()
    const first = await screen.findByRole('switch', { name: /Show the names of goals.*link 4/i })
    const second = screen.getByRole('switch', { name: /Show the names of goals.*link 5/i })
    expect(first).toHaveAccessibleDescription(/^When this is on,/)
    first.focus()
    fireEvent.click(first)
    fireEvent.click(first)
    await waitFor(() => expect(patches).toHaveLength(1))
    expect(first).toBeEnabled()
    expect(first).toHaveFocus()
    fireEvent.click(second)
    await waitFor(() => expect(patches).toEqual(['/api/private/sites/10/shares/4', '/api/private/sites/10/shares/5']))
    await waitFor(() => expect(second).toBeChecked())
    fireEvent.click(first)
    finish()
    await waitFor(() => expect(first).toBeChecked())
    expect(patches).toHaveLength(2)
  })

  it('keeps the saved value and reports a failed change before allowing a retry', async () => {
    renderPage()
    const toggle = await screen.findByRole('switch', { name: /Show the names of goals.*link 2/i })
    vi.mocked(privateRequest).mockRejectedValueOnce(new Error('Save failed'))
    fireEvent.click(toggle)
    await waitFor(() => expect(toast.error).toHaveBeenCalledWith('Save failed'))
    expect(toggle).not.toBeChecked()
    fireEvent.click(toggle)
    await waitFor(() => expect(vi.mocked(privateRequest).mock.calls.filter(([method]) => method === 'PATCH')).toHaveLength(2))
  })

  it('shows days in the zone of the project', async () => {
    renderPage('Pacific/Kiritimati')
    expect(await screen.findByText(/Nov 10, 2026, 2:00\sAM/)).toBeVisible()
    expect(screen.getByText('Times in Pacific/Kiritimati')).toBeVisible()
  })

  it('defaults new links to 90 days and submits the selected expiry', async () => {
    renderPage()

    expect(await screen.findByRole('combobox', { name: 'Expiry' })).toHaveTextContent('90 days')
    fireEvent.click(screen.getByRole('button', { name: 'Create link' }))

    await waitFor(() =>
      expect(privateRequest).toHaveBeenCalledWith(
        'POST',
        '/api/private/sites/10/shares',
        { orgId: 2, body: expect.objectContaining({ password: '', expires_in_days: 90, config: expect.any(Object) }) },
      ),
    )
  })

  it('submits visible sections, locked scope, theme, date and confirmed embed policy', async () => {
    renderPage()

    await screen.findByRole('heading', { name: 'Share preview' })
    fireEvent.click(screen.getByRole('checkbox', { name: 'Sources' }))
    fireEvent.change(screen.getByLabelText('Locked country'), { target: { value: 'IN' } })
    fireEvent.click(screen.getByRole('combobox', { name: 'Theme' }))
    fireEvent.click(screen.getByRole('option', { name: 'Dark' }))
    fireEvent.click(screen.getByRole('switch', { name: 'Allow embedding' }))
    fireEvent.click(screen.getByRole('checkbox', { name: /allow embedding on any origin/i }))
    fireEvent.click(screen.getByRole('button', { name: 'Create link' }))

    await waitFor(() => expect(privateRequest).toHaveBeenCalledWith(
      'POST',
      '/api/private/sites/10/shares',
      { orgId: 2, body: expect.objectContaining({
        config: expect.objectContaining({
          sections: expect.not.arrayContaining(['sources']),
          filters: [{ dimension: 'country', operator: 'is', values: ['IN'] }],
          theme: 'dark',
          embed: { enabled: true, allowed_origins: [], confirm_wildcard: true },
        }),
      }) },
    ))
    const url = `${window.location.origin}/share/shr_created`
    const link = await screen.findByRole('link', { name: url })
    expect(link).toHaveAttribute('href', url)
    expect(link).toHaveAttribute('target', '_blank')
    expect(screen.getByText('Copy this link now. It is shown only once.')).toBeVisible()
    expect(await screen.findByRole('button', { name: 'Copy embed code' })).toBeVisible()
  })

  it('names the theme of a link instead of showing its identifier', async () => {
    vi.mocked(privateRequest).mockImplementation(async (_method, path) => (path.endsWith('/shares')
      ? { data: [{ id: 3, slug: 'shr_1', created_at: '2026-10-01T00:00:00Z', config: { sections: ['sources', 'pages'], filters: [], theme: 'system' } }] }
      : { data: [] }) as never)
    renderPage()
    expect(await screen.findByText('2 sections · system theme')).toBeVisible()
  })

  it('submits a saved segment as the locked scope', async () => {
    vi.mocked(privateRequest).mockImplementation(async (method, path) => {
      if (method === 'GET' && path.endsWith('/segments')) return [{ id: 17, name: 'Paid visitors' }] as never
      if (method === 'GET') return { data: [] } as never
      return { slug: 'shr_segment' } as never
    })
    renderPage()

    fireEvent.click(await screen.findByRole('combobox', { name: 'Saved segment' }))
    fireEvent.click(screen.getByRole('option', { name: 'Paid visitors' }))
    fireEvent.click(screen.getByRole('button', { name: 'Create link' }))

    await waitFor(() => expect(privateRequest).toHaveBeenCalledWith(
      'POST',
      '/api/private/sites/10/shares',
      { orgId: 2, body: expect.objectContaining({
        config: expect.objectContaining({ segment_id: 17, filters: [] }),
      }) },
    ))
  })

  it('revokes a link only after a question, and then marks it and takes its address away', async () => {
    let revoked: string | undefined
    vi.mocked(privateRequest).mockImplementation(async (method) => {
      if (method === 'GET') return { data: [
        { id: 7, password_protected: false, expires_at: '2026-11-09T12:00:00Z', created_at: '2026-10-08T12:00:00Z', revoked_at: revoked },
        { id: 6, password_protected: false, created_at: '2026-10-01T12:00:00Z' },
      ] } as never
      if (method === 'DELETE') revoked = '2026-10-10T12:00:00Z'
      return { slug: 'shr_created', share: { id: 7, password_protected: false } } as never
    })
    renderPage()
    expect(await screen.findByText(/^Created Oct 8, 2026, \d+:\d\d\s[AP]M$/)).toBeVisible()
    fireEvent.click(screen.getByRole('button', { name: 'Create link' }))
    expect(await screen.findByText(/\/share\/shr_created/)).toBeVisible()

    fireEvent.click(screen.getByRole('button', { name: 'Revoke link 7' }))
    expect(await screen.findByRole('alertdialog', { name: 'Revoke link 7?' })).toHaveTextContent('for everyone')
    expect(privateRequest).not.toHaveBeenCalledWith('DELETE', expect.anything(), expect.anything())
    fireEvent.click(screen.getByRole('button', { name: 'Revoke link' }))
    expect(await screen.findByText('Revoked')).toBeVisible()
    await waitFor(() => expect(screen.queryByRole('alertdialog')).not.toBeInTheDocument())
    expect(screen.queryByText(/\/share\/shr_created/)).not.toBeInTheDocument()
    expect(screen.queryByText('Expires Nov 9, 2026')).not.toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Revoke link 7' })).not.toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Extend 90 days: link 7' })).not.toBeInTheDocument()
    expect(screen.getByRole('button', { name: 'Revoke link 6' })).toBeVisible()
    await waitFor(() => expect(screen.getByRole('heading', { level: 1 })).toHaveFocus())
  })

  it('shows expired and dated expiry badges', async () => {
    renderPage()

    expect(await screen.findByText('Expired')).toBeVisible()
    expect(screen.getByText(/^Expires Nov 9, 2026, 12:00\sPM$/)).toBeVisible()
  })
})

it('the audit log of an organization has times and names their zone', async () => {
  vi.mocked(privateRequest).mockResolvedValue({ data: [{ id: 1, action: 'site.create', target_type: 'site', target_id: '5', created_at: '2026-10-09T23:30:00Z' }] } as never)
  render(<QueryClientProvider client={new QueryClient()}><AuditPage orgId={2} /></QueryClientProvider>)
  expect(await screen.findByRole('cell', { name: /Oct 9, 2026, 11:30\sPM/ })).toBeVisible()
  expect(screen.getByText('Times in UTC')).toBeVisible()
  cleanup()
})
