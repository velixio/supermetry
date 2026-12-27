import '@testing-library/jest-dom/vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import {
  cleanup,
  fireEvent,
  render,
  screen,
  waitFor,
  within,
} from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { renderWithRouter } from '@/features/onboarding/testUtils'
import { ApiProblem } from '@/lib/apiProblem'
import { MembersPage, InvitationsPage } from './SettingsPages'
import { privateRequest } from './privateApi'

vi.mock('./privateApi', () => ({ privateRequest: vi.fn() }))
const request = vi.mocked(privateRequest)
const sites = [{ id: 7, name: 'Docs' }]
function provider(children: React.ReactNode) {
  return render(
    <QueryClientProvider
      client={
        new QueryClient({
          defaultOptions: {
            queries: { retry: false },
            mutations: { retry: false },
          },
        })
      }
    >
      {children}
    </QueryClientProvider>,
  )
}
afterEach(() => {
  cleanup()
  vi.clearAllMocks()
})

describe('member permission requests', () => {
  it('sends only the role on role changes, preserving no-site and sensitive grants server-side', async () => {
    request.mockResolvedValue({
      data: [
        {
          user_id: 2,
          name: 'Alex',
          email: 'alex@example.test',
          role: 'viewer',
          site_ids: [],
          capabilities: ['profiles.read'],
          billing_admin: true,
        },
      ],
    })
    provider(<MembersPage orgId={1} actorRole="owner" sites={sites} />)
    fireEvent.change(
      await screen.findByRole('combobox', { name: 'Member role' }),
      { target: { value: 'editor' } },
    )
    expect(request).not.toHaveBeenCalledWith('PATCH', expect.anything(), expect.anything())
    fireEvent.click(screen.getByRole('button', { name: 'Save changes' }))
    await waitFor(() =>
      expect(request).toHaveBeenCalledWith(
        'PATCH',
        '/api/private/orgs/1/members/2',
        { orgId: 1, body: { role: 'editor' } },
      ),
    )
  })

  it.each(['site', 'capabilities'] as const)('omits stored billing grants when editing %s access', async (field) => {
    request.mockResolvedValue({ data: [{
      user_id: 2, name: 'Alex', email: 'alex@example.test', role: 'viewer',
      site_ids: [], capabilities: ['profiles.read'], billing_admin: true,
    }] })
    provider(<MembersPage orgId={1} actorRole="owner" sites={sites} />)
    await screen.findByRole('combobox', { name: 'Member role' })
    expect(screen.queryByText(/billing/i)).not.toBeInTheDocument()
    if (field === 'site') {
      fireEvent.change(screen.getByLabelText('Project access'), { target: { value: 'all' } })
      fireEvent.click(screen.getByRole('button', { name: 'Save changes' }))
    } else {
      fireEvent.click(screen.getByRole('checkbox', { name: /Read profiles/ }))
      fireEvent.click(screen.getByRole('button', { name: 'Save changes' }))
      // Removing a grant takes access away, so it needs confirmation.
      const dialog = await screen.findByRole('alertdialog', { name: 'Reduce access for Alex?' })
      fireEvent.click(within(dialog).getByRole('button', { name: 'Reduce access' }))
    }
    await waitFor(() => expect(request).toHaveBeenCalledWith(
      'PATCH', '/api/private/orgs/1/members/2',
      { orgId: 1, body: field === 'site' ? { site_ids: null } : { capabilities: [] } },
    ))
  })

  it('hides hosted badges on existing invitations and revokes without rewriting grants', async () => {
    request.mockResolvedValue({ data: [{
      id: 9, email: 'teammate@example.test', role: 'viewer', site_ids: [],
      capabilities: [], billing_admin: true, expires_at: '2026-10-24T12:00:00Z',
    }] })
    provider(<InvitationsPage orgId={1} actorRole="owner" sites={sites} now={Date.parse('2026-10-17T12:00:00Z')} />)
    await screen.findByText(/teammate@example.test/)
    expect(screen.queryByText(/billing/i)).not.toBeInTheDocument()
    expect(screen.getByText(/Expires /)).toBeVisible()
    fireEvent.click(screen.getByRole('button', { name: 'Revoke invitation for teammate@example.test' }))
    expect(request).not.toHaveBeenCalledWith('DELETE', expect.anything(), expect.anything())
    const dialog = await screen.findByRole('alertdialog', { name: 'Revoke the invitation for teammate@example.test?' })
    fireEvent.click(within(dialog).getByRole('button', { name: 'Revoke invitation' }))
    await waitFor(() => expect(request).toHaveBeenCalledWith(
      'DELETE', '/api/private/orgs/1/invitations/9', { orgId: 1 },
    ))
  })

  it.each(['owner', 'admin'] as const)('creates an invitation without billing fields as %s', async (actorRole) => {
    request.mockImplementation(async (method) =>
      method === 'GET' ? { data: [] } : ({ link: '/invite/example' } as never),
    )
    provider(<InvitationsPage orgId={1} actorRole={actorRole} sites={sites} />)
    expect(
      screen.queryByRole('option', { name: 'Owner' }),
    ).not.toBeInTheDocument()
    fireEvent.change(screen.getByRole('textbox', { name: 'Email' }), {
      target: { value: 'teammate@example.test' },
    })
    fireEvent.change(screen.getByLabelText('Project access'), {
      target: { value: 'none' },
    })
    expect(screen.queryByText(/billing/i)).not.toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Invite' }))
    await waitFor(() =>
      expect(request).toHaveBeenCalledWith(
        'POST',
        '/api/private/orgs/1/invitations',
        {
          orgId: 1,
          body: {
            email: 'teammate@example.test',
            role: 'viewer',
            site_ids: [],
            capabilities: [],
          },
        },
      ),
    )
  })

  it('does not read membership management APIs for a billing-only viewer', () => {
    provider(
      <>
        <MembersPage orgId={1} actorRole="viewer" sites={[]} />
        <InvitationsPage orgId={1} actorRole="viewer" sites={[]} />
      </>,
    )
    expect(request).not.toHaveBeenCalled()
  })

  it('marks the current user, removes another member after confirmation and confirms it', async () => {
    request.mockImplementation(async (method) => (method === 'GET' ? { data: [
      { user_id: 1, name: 'Me', email: 'me@example.test', role: 'owner', site_ids: null, capabilities: [], billing_admin: false },
      { user_id: 2, name: 'Alex', email: 'alex@example.test', role: 'viewer', site_ids: null, capabilities: [], billing_admin: false },
    ] } : undefined) as never)
    provider(<MembersPage orgId={1} orgName="Acme" actorRole="owner" sites={sites} currentUserId={1} />)
    expect(await screen.findByText('(you)')).toBeVisible()
    expect(screen.queryByRole('button', { name: 'Remove Me from the organization' })).not.toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Remove Alex from the organization' }))
    const dialog = await screen.findByRole('alertdialog', { name: 'Remove Alex?' })
    fireEvent.click(within(dialog).getByRole('button', { name: 'Remove member' }))
    await waitFor(() => expect(request).toHaveBeenCalledWith('DELETE', '/api/private/orgs/1/members/2', { orgId: 1 }))
    expect(await screen.findByText('Alex was removed.')).toBeVisible()
  })

  it('leads from a list with nobody else to the invitations', async () => {
    request.mockResolvedValue({ data: [{ user_id: 1, name: 'Me', email: 'me@example.test', role: 'owner', site_ids: null, capabilities: [], billing_admin: false }] } as never)
    await renderWithRouter(<MembersPage orgId={1} orgSlug="acme" orgName="Acme" actorRole="owner" sites={sites} currentUserId={1} />)
    expect(await screen.findByRole('link', { name: 'Invite teammate' })).toHaveAttribute('href', '/app/acme/settings/invites')
  })

  it('lets a viewer leave, and explains the last-owner rule', async () => {
    const { ApiProblem } = await import('@/lib/apiProblem')
    request.mockRejectedValueOnce(new ApiProblem(409, { detail: 'the last owner cannot leave' }))
    provider(<MembersPage orgId={1} orgName="Acme" actorRole="viewer" sites={[]} />)
    fireEvent.click(screen.getByRole('button', { name: 'Leave organization' }))
    const dialog = await screen.findByRole('alertdialog', { name: 'Leave Acme?' })
    fireEvent.click(within(dialog).getByRole('button', { name: 'Leave' }))
    expect(await within(dialog).findByRole('alert')).toHaveTextContent('Last owner:')
    expect(request).toHaveBeenCalledWith('DELETE', '/api/private/orgs/1/membership', { orgId: 1 })
  })

  it('confirms an invitation was created and resends with the same access', async () => {
    request.mockImplementation(async (method) => (method === 'GET'
      ? { data: [{ id: 9, email: 'late@example.test', role: 'editor', site_ids: [7], capabilities: ['replay.read'], billing_admin: false, expires_at: '2026-10-01T00:00:00Z' }] }
      : method === 'POST' ? { link: 'https://supermetry.example/invite?token=abc' } : undefined) as never)
    provider(<InvitationsPage orgId={1} actorRole="owner" sites={sites} now={Date.parse('2026-10-17T12:00:00Z')} />)
    fireEvent.change(screen.getByRole('textbox', { name: 'Email' }), { target: { value: 'new@example.test' } })
    fireEvent.click(screen.getByRole('button', { name: 'Invite' }))
    expect(await screen.findByText(/Invitation for new@example.test created/)).toHaveAttribute('role', 'status')
    expect(screen.getByRole('button', { name: 'Copy invitation link' })).toBeVisible()

    expect(await screen.findByText('Expired')).toBeVisible()
    // The names of the role and the permission, not their identifiers.
    expect(screen.getByText('late@example.test · Editor')).toBeVisible()
    expect(screen.getByText(/Watch replays/, { selector: 'p' })).toBeVisible()
    expect(document.body).not.toHaveTextContent('replay.read')
    expect(screen.queryByRole('button', { name: 'Revoke invitation for late@example.test' })).not.toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Resend invitation to late@example.test' }))
    await waitFor(() => expect(request).toHaveBeenCalledWith('POST', '/api/private/orgs/1/invitations', {
      orgId: 1, body: { email: 'late@example.test', role: 'editor', site_ids: [7], capabilities: ['replay.read'] },
    }))
    expect(await screen.findByText(/^Invitation for late@example.test created\. Copy its link/)).toBeVisible()
    expect(screen.queryByText(/sent to/)).not.toBeInTheDocument()
  })

  it.each([
    ['sent', 'Invitation sent to new@example.test.', false],
    ['not_configured', 'Invitation for new@example.test created. This server does not send email: copy the link and pass it on.', true],
    ['failed', 'Invitation for new@example.test created, but the email could not be sent. Copy the link and pass it on.', true],
  ])('says what happened to the email of an invitation: %s', async (email, text, shown) => {
    request.mockImplementation(async (method) => (method === 'GET' ? { data: [] } : { link: 'https://supermetry.example/invite?token=abc', email }) as never)
    provider(<InvitationsPage orgId={1} actorRole="owner" sites={sites} />)
    fireEvent.change(screen.getByRole('textbox', { name: 'Email' }), { target: { value: 'new@example.test' } })
    fireEvent.click(screen.getByRole('button', { name: 'Invite' }))
    expect(await screen.findByText(text)).toHaveAttribute('role', 'status')
    expect(screen.queryAllByText('https://supermetry.example/invite?token=abc')).toHaveLength(shown ? 1 : 0)
    expect(screen.getByRole('button', { name: 'Copy invitation link' })).toBeVisible()
  })

  describe('refreshing invitations', () => {
    const email = 'late@example.test'
    const link = '/invite/example'
    const row = { id: 9, email, role: 'viewer', site_ids: null, capabilities: [], billing_admin: false, expires_at: '2026-10-20T00:00:00Z' }
    const revoked_at = '2026-10-17T12:00:00Z'
    const invite = () => {
      fireEvent.change(screen.getByRole('textbox', { name: 'Email' }), { target: { value: email } })
      fireEvent.click(screen.getByRole('button', { name: 'Invite' }))
    }

    it('lists the invitation even when the answer to Invite is lost', async () => {
      request.mockResolvedValueOnce({ data: [] }).mockRejectedValueOnce(new Error('Failed to fetch')).mockResolvedValue({ data: [row] })
      provider(<InvitationsPage orgId={1} actorRole="owner" now={Date.parse(revoked_at)} />)
      await screen.findByText('No invitations yet.')
      invite()
      expect(await screen.findByText('Failed to fetch')).toBeVisible()
      expect(await screen.findByText('Pending')).toBeVisible()
      expect(screen.queryByRole('button', { name: 'Copy invitation link' })).not.toBeInTheDocument()
    })

    it('reveals an emailed link for manual copying when clipboard access fails', async () => {
      request.mockResolvedValueOnce({ data: [] }).mockResolvedValueOnce({ id: 10, link, email: 'sent' }).mockResolvedValue({ data: [] })
      provider(<InvitationsPage orgId={1} actorRole="owner" />)
      await screen.findByText('No invitations yet.')
      invite()
      const button = await screen.findByRole('button', { name: 'Copy invitation link' })
      expect(screen.queryByText(link)).toBeNull()
      fireEvent.click(button)
      expect(await screen.findByText(/Select the text/)).toBeVisible()
      expect(screen.getByText(link)).toBeVisible()
    })

    it('frees the form after Invite without waiting for the list', async () => {
      request.mockResolvedValueOnce({ data: [] }).mockResolvedValueOnce({ id: 10, link, email: 'sent' }).mockReturnValue(new Promise(() => {}))
      provider(<InvitationsPage orgId={1} actorRole="owner" now={Date.parse(revoked_at)} />)
      await screen.findByText('No invitations yet.')
      invite()
      const email = screen.getByRole<HTMLInputElement>('textbox', { name: 'Email' })
      await waitFor(() => expect(email).toHaveValue(''))
      expect(screen.getByRole('button', { name: 'Invite' })).toBeEnabled()
    })

    it('clears a failed Resend when Invite starts', async () => {
      request.mockResolvedValueOnce({ data: [row] }).mockRejectedValueOnce(new Error('Failed to fetch'))
        .mockResolvedValueOnce({ data: [row] }).mockResolvedValueOnce({ id: 10, link }).mockResolvedValue({ data: [row, { ...row, id: 10 }] })
      provider(<InvitationsPage orgId={1} actorRole="owner" now={Date.parse(revoked_at)} />)
      fireEvent.click(await screen.findByRole('button', { name: 'Resend invitation to late@example.test' }))
      expect(await screen.findByRole('alert')).toHaveTextContent('Failed to fetch')
      invite()
      expect(await screen.findByText(link)).toBeVisible()
      expect(screen.queryByText('Failed to fetch')).not.toBeInTheDocument()
    })

    const createAndRefresh = async (outcome: string, id?: number) => {
      const client = new QueryClient()
      request.mockResolvedValueOnce({ data: [] }).mockResolvedValueOnce({ id, link, email: outcome })
        .mockResolvedValueOnce({ data: [row] })
      render(
        <QueryClientProvider client={client}>
          <InvitationsPage orgId={1} actorRole="owner" now={Date.parse(revoked_at)} />
        </QueryClientProvider>,
      )
      await screen.findByText('No invitations yet.')
      invite()
      expect(await screen.findByText('Pending')).toBeVisible()
      expect(screen.getByText(link)).toBeVisible()
      const first = outcome === 'failed' ? row : { ...row, revoked_at }
      request.mockResolvedValueOnce({ data: [first, { ...row, id: 10 }] })
      await client.invalidateQueries({ queryKey: ['invitations', 1] })
    }

    it('drops the link after Resend in another tab revoked it without a mail server', async () => {
      await createAndRefresh('not_configured', row.id)
      expect(await screen.findByText('Revoked')).toBeVisible()
      expect(screen.queryByText(link)).not.toBeInTheDocument()
      expect(screen.queryByText(/pass it on/)).not.toBeInTheDocument()
      expect(screen.queryByRole('button', { name: 'Copy invitation link' })).not.toBeInTheDocument()
    })

    it('drops its own link when revoked even with a newer pending invitation after failed email', async () => {
      await createAndRefresh('failed', row.id)
      await waitFor(() => expect(screen.getAllByText('Pending')).toHaveLength(2))
      expect(screen.getByText(link)).toBeVisible()
      expect(screen.queryByText(/An older invitation/)).not.toBeInTheDocument()
      request.mockResolvedValueOnce(undefined).mockResolvedValue({ data: [{ ...row, revoked_at }, { ...row, id: 10 }] })
      fireEvent.click(screen.getAllByRole('button', { name: 'Revoke invitation for late@example.test' })[0]!)
      fireEvent.click(within(await screen.findByRole('alertdialog')).getByRole('button', { name: 'Revoke invitation' }))
      expect(await screen.findByText('Invitation for late@example.test revoked.')).toBeVisible()
      expect(request).toHaveBeenCalledWith('DELETE', '/api/private/orgs/1/invitations/9', { orgId: 1 })
      expect(screen.queryByText(link)).not.toBeInTheDocument()
      expect(screen.queryByText(/pass it on/)).not.toBeInTheDocument()
      expect(screen.queryByRole('button', { name: 'Copy invitation link' })).not.toBeInTheDocument()
    })

    it('keeps the link when a row is revoked but the server returned no id', async () => {
      await createAndRefresh('not_configured')
      expect(await screen.findByText('Revoked')).toBeVisible()
      expect(screen.getByText(link)).toBeVisible()
      expect(screen.getByRole('button', { name: 'Copy invitation link' })).toBeEnabled()
    })

    it('keeps the link without guessing which invitation it belongs to on older servers', async () => {
      await createAndRefresh('failed')
      await waitFor(() => expect(screen.getAllByText('Pending')).toHaveLength(2))
      expect(screen.getByText(link)).toBeVisible()
      expect(screen.queryByText(/An older invitation|old link/)).not.toBeInTheDocument()
    })
  })

  describe('sending an invitation again', () => {
    type Row = { id: number; email: string; role: string; revoked_at?: string }
    const link = 'https://supermetry.example/invite?token=new'
    const open = async (email: string | undefined, options: { serverRevokes?: boolean; refuse?: ApiProblem } = {}) => {
      const rows: Row[] = [{ id: 9, email: 'late@example.test', role: 'admin' }]
      request.mockImplementation((async (method: string) => {
        if (method === 'GET') return { data: rows.map((row) => ({ site_ids: null, capabilities: [], billing_admin: false, expires_at: '2026-10-20T00:00:00Z', ...row })) }
        if (method === 'POST') {
          if (options.serverRevokes) rows[0]!.revoked_at = '2026-10-17T11:00:00Z'
          rows.push({ id: 10, email: 'late@example.test', role: 'admin' })
          return { id: email ? 10 : undefined, link, email }
        }
        if (options.refuse) throw options.refuse
        rows[0]!.revoked_at = '2026-10-17T12:00:00Z'
      }) as never)
      provider(<InvitationsPage orgId={1} actorRole="owner" sites={sites} now={Date.parse('2026-10-17T12:00:00Z')} />)
      fireEvent.click(await screen.findByRole('button', { name: 'Resend invitation to late@example.test' }))
    }
    const deleted = () => request.mock.calls.filter(([method]) => method === 'DELETE').map(([, path]) => path)
    const old = '/api/private/orgs/1/invitations/9'

    it('keeps the old one after a failed email, and says that it is still open', async () => {
      await open('failed')
      expect(await screen.findByRole('group', { name: 'Invitation link' })).toHaveFocus()
      expect(await screen.findByText('Invitation for late@example.test created, but the email could not be sent. Copy the link and pass it on. An older invitation to this address is still open. You can revoke it in the list below.')).toBeVisible()
      expect(screen.getByText(link)).toBeVisible()
      fireEvent.click(screen.getByRole('button', { name: 'Copy invitation link' }))
      await waitFor(() => expect(screen.getByRole('button', { name: 'Copy invitation link' })).toBeEnabled())
      expect(deleted()).toEqual([])
      expect(screen.queryByText(/old link|sent to/)).not.toBeInTheDocument()
    })

    it('revokes the old one once the email is sent, also if the server was faster', async () => {
      await open('sent', { serverRevokes: true, refuse: new ApiProblem(404) })
      expect(await screen.findByText('Invitation sent to late@example.test. The old link no longer works.')).toBeVisible()
      expect(deleted()).toEqual([old])
      expect(screen.queryByRole('alert')).not.toBeInTheDocument()
    })

    it('does not call the old link dead when it could not be revoked', async () => {
      await open('sent', { refuse: new ApiProblem(500, { detail: 'No.' }) })
      expect(await screen.findByRole('alert')).toHaveTextContent('No.')
      expect(await screen.findByText(/^Invitation sent to late@example.test\. An older invitation to this address is still open/)).toBeVisible()
      expect(screen.queryByText(/old link/)).not.toBeInTheDocument()
    })

    it('without email, revokes the old one only when the new link is copied', async () => {
      Object.defineProperty(navigator, 'clipboard', { configurable: true, value: { writeText: vi.fn().mockResolvedValue(undefined) } })
      await open('not_configured')
      expect(await screen.findByText(/pass it on\. An older invitation to this address is still open/)).toBeVisible()
      expect(deleted()).toEqual([])
      fireEvent.click(screen.getByRole('button', { name: 'Copy invitation link' }))
      expect(await screen.findByText(/pass it on\. The old link no longer works\.$/)).toBeVisible()
      expect(deleted()).toEqual([old])
    })

    it('says and revokes nothing on its own when an older server does not tell about the email', async () => {
      await open(undefined)
      expect(await screen.findByText(/^Invitation for late@example.test created\. Copy its link if email is not set up\./)).toBeVisible()
      expect(screen.getByText(link)).toBeVisible()
      expect(deleted()).toEqual([])
      expect(screen.queryByText(/sent to/)).not.toBeInTheDocument()
    })
  })
})
