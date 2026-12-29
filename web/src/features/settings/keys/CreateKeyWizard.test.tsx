import '@testing-library/jest-dom/vitest'

import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from 'vitest'

const { post } = vi.hoisted(() => ({ post: vi.fn() }))
vi.mock('@/lib/api', () => ({ api: { POST: post, GET: vi.fn(), DELETE: vi.fn() } }))

import { CreateKeyWizard } from './CreateKeyWizard'

beforeAll(() => {
  vi.stubGlobal('ResizeObserver', class { observe() {} unobserve() {} disconnect() {} })
  HTMLElement.prototype.scrollIntoView = vi.fn()
  HTMLElement.prototype.hasPointerCapture = vi.fn(() => false)
})

const sites = [{ id: 10, name: 'Marketing' }, { id: 20, name: 'Docs' }]

function renderWizard(initialPurpose?: 'mcp') {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  const onOpenChange = vi.fn()
  render(<QueryClientProvider client={client}><CreateKeyWizard open onOpenChange={onOpenChange} orgId={3} sites={sites} initialPurpose={initialPurpose} /></QueryClientProvider>)
  return { dialog: screen.getByRole('dialog', { name: 'Create API key' }), onOpenChange }
}

describe('CreateKeyWizard', () => {
  beforeEach(() => {
    vi.clearAllMocks()
    post.mockResolvedValue({ data: { id: 7, key: 'pnl_real_secret', expires_at: '2027-02-16T00:00:00Z' }, response: { ok: true, status: 201 } })
  })
  afterEach(cleanup)

  it('pre-fills scopes from the purpose and plain-words labels', () => {
    const { dialog } = renderWizard()
    fireEvent.click(within(dialog).getByRole('radio', { name: /CI or server/ }))
    fireEvent.click(within(dialog).getByRole('button', { name: 'Next' }))
    expect(within(dialog).getByText('Who can use this key')).toBeVisible()
    expect(within(dialog).getByRole('checkbox', { name: /Read analytics/ })).toBeChecked()
    expect(within(dialog).getByRole('checkbox', { name: /Export data/ })).toBeChecked()
    expect(within(dialog).getByRole('checkbox', { name: /Manage projects/ })).not.toBeChecked()
    expect(within(dialog).getByText('stats:read')).toBeVisible()
    expect(within(dialog).getByLabelText('Key name')).toHaveValue('CI or server')
  })

  it('defaults to 90 days and sends expires_in_days', async () => {
    const { dialog } = renderWizard()
    fireEvent.click(within(dialog).getByRole('button', { name: 'Next' }))
    expect(within(dialog).getByRole('combobox', { name: 'Expires' })).toHaveTextContent('In 90 days')
    fireEvent.click(within(dialog).getByRole('button', { name: 'Create key' }))
    await waitFor(() => expect(post).toHaveBeenCalledWith('/api/private/orgs/3/api-keys', expect.objectContaining({
      body: { name: 'Stats API', scopes: ['stats:read'], site_ids: null, expires_in_days: 90 },
    })))
  })

  it('warns in amber and sends never_expires for No expiry', async () => {
    const { dialog } = renderWizard()
    fireEvent.click(within(dialog).getByRole('button', { name: 'Next' }))
    fireEvent.click(within(dialog).getByRole('combobox', { name: 'Expires' }))
    fireEvent.click(await screen.findByRole('option', { name: 'No expiry' }))
    expect(within(dialog).getByRole('note')).toHaveTextContent(/stays valid until revoked/)
    fireEvent.click(within(dialog).getByRole('button', { name: 'Create key' }))
    await waitFor(() => expect(post).toHaveBeenCalledWith('/api/private/orgs/3/api-keys', expect.objectContaining({
      body: expect.objectContaining({ never_expires: true }),
    })))
  })

  it('says that a chosen date counts in UTC', async () => {
    const { dialog } = renderWizard()
    fireEvent.click(within(dialog).getByRole('button', { name: 'Next' }))
    fireEvent.click(within(dialog).getByRole('combobox', { name: 'Expires' }))
    fireEvent.click(await screen.findByRole('option', { name: 'On a date I choose' }))
    expect(within(dialog).getByLabelText('Expiry date')).toHaveAccessibleDescription('The key stops working at the start of this date (UTC).')
  })

  it('sends selected project ids', async () => {
    const { dialog } = renderWizard()
    fireEvent.click(within(dialog).getByRole('button', { name: 'Next' }))
    fireEvent.click(within(dialog).getByRole('radio', { name: 'Only these projects' }))
    fireEvent.click(within(dialog).getByRole('checkbox', { name: 'Docs' }))
    fireEvent.click(within(dialog).getByRole('button', { name: 'Create key' }))
    await waitFor(() => expect(post).toHaveBeenCalledWith('/api/private/orgs/3/api-keys', expect.objectContaining({
      body: expect.objectContaining({ site_ids: [20] }),
    })))
  })

  it('requires explicit projects, restricts scopes and keeps the secret out of client config', async () => {
    const { dialog } = renderWizard()
    fireEvent.click(within(dialog).getByRole('radio', { name: /MCP for an AI assistant/ }))
    fireEvent.click(within(dialog).getByRole('button', { name: 'Next' }))
    expect(within(dialog).queryByText('keys:manage')).toBeNull()
    expect(within(dialog).getByRole('combobox')).toHaveTextContent('In 30 days')
    fireEvent.click(within(dialog).getByRole('button', { name: 'Create key' }))
    expect(post).not.toHaveBeenCalled()
    fireEvent.click(within(dialog).getByRole('checkbox', { name: 'Docs' }))
    fireEvent.click(within(dialog).getByRole('checkbox', { name: /mcp:logs/ }))
    fireEvent.click(within(dialog).getByRole('button', { name: 'Create key' }))
    expect(await within(dialog).findByDisplayValue('pnl_real_secret')).toBeVisible()
    expect(post.mock.calls[0][1].body).toEqual({ name: 'MCP assistant', scopes: ['stats:read', 'mcp:only', 'mcp:logs'], site_ids: [20], expires_in_days: 30 })
    expect(within(dialog).getByRole('tabpanel')).toHaveTextContent('mcpServers')
    expect(within(dialog).getByRole('tabpanel')).not.toHaveTextContent('pnl_real_secret')
  })

  it('checks the selected project on the MCP server without cookies or redirects', async () => {
    const reply = (id: number, result: unknown) => Response.json({ id, jsonrpc: '2.0', result })
    const send = vi.spyOn(globalThis, 'fetch')
      .mockResolvedValueOnce(reply(1, { protocolVersion: '2025-06-18', capabilities: { tools: {} } }))
      .mockResolvedValueOnce(new Response(null, { status: 202 }))
      .mockResolvedValueOnce(reply(2, { tools: [{ name: 'get_connection_info' }, { name: 'get_site_context' }, { name: 'get_summary' }] }))
      .mockResolvedValueOnce(reply(3, { structuredContent: { status: 'connected', mcp_only: true, read_only: true, site_access: 'selected' } }))
      .mockResolvedValueOnce(reply(4, { structuredContent: { site: 20, timezone: 'Europe/Berlin', kind: 'web', last_complete_day: '2026-05-06' } }))
      .mockResolvedValueOnce(reply(5, { structuredContent: { report: { site: 20, timezone: 'Europe/Berlin', date_to: '2026-05-06' } } }))
    try {
      const { dialog } = renderWizard('mcp')
      fireEvent.click(within(dialog).getByRole('checkbox', { name: 'Docs' }))
      fireEvent.click(within(dialog).getByRole('button', { name: 'Create key' }))
      fireEvent.click(await within(dialog).findByRole('button', { name: 'Test connection' }))
      expect(await within(dialog).findByText(/Europe\/Berlin/)).toBeVisible()
      expect(send).toHaveBeenCalledTimes(6)
      expect(JSON.parse(String(send.mock.calls[5][1]?.body)).params).toEqual({ name: 'get_summary', arguments: { site: 20, date_from: '2026-05-06', date_to: '2026-05-06' } })
      for (const [url, options] of send.mock.calls) {
        expect(url).toBe(window.location.origin + '/api/public/v1/mcp')
        expect(options).toMatchObject({ credentials: 'omit', redirect: 'error', headers: { Authorization: 'Bearer pnl_real_secret' } })
        expect(options?.body).not.toContain('pnl_real_secret')
      }
    } finally { send.mockRestore() }
  })

  it('verifies an app connection without requesting optional analytics or logs', async () => {
    const reply = (id: number, result: unknown) => Response.json({ id, jsonrpc: '2.0', result })
    const send = vi.spyOn(globalThis, 'fetch')
      .mockResolvedValueOnce(reply(1, { protocolVersion: '2025-06-18', capabilities: { tools: {} } }))
      .mockResolvedValueOnce(new Response(null, { status: 202 }))
      .mockResolvedValueOnce(reply(2, { tools: [{ name: 'get_connection_info' }, { name: 'get_site_context' }] }))
      .mockResolvedValueOnce(reply(3, { structuredContent: { status: 'connected', mcp_only: true, read_only: true, site_access: 'selected' } }))
      .mockResolvedValueOnce(reply(4, { structuredContent: { site: 20, timezone: 'UTC', kind: 'app', last_complete_day: '2026-05-06' } }))
    try {
      const { dialog } = renderWizard('mcp')
      fireEvent.click(within(dialog).getByRole('checkbox', { name: 'Docs' }))
      fireEvent.click(within(dialog).getByRole('button', { name: 'Create key' }))
      fireEvent.click(await within(dialog).findByRole('button', { name: 'Test connection' }))
      expect(await within(dialog).findByText(/Connection works.*get_site_context/)).toBeVisible()
      expect(send).toHaveBeenCalledTimes(5)
    } finally { send.mockRestore() }
  })

  it('shows a failed JSON-RPC check without exposing the error payload', async () => {
    const send = vi.spyOn(globalThis, 'fetch').mockResolvedValueOnce(Response.json({
      id: 1, jsonrpc: '2.0', error: { code: -32001, message: 'private diagnostic text' },
    }))
    try {
      const { dialog } = renderWizard('mcp')
      fireEvent.click(within(dialog).getByRole('checkbox', { name: 'Docs' }))
      fireEvent.click(within(dialog).getByRole('button', { name: 'Create key' }))
      fireEvent.click(await within(dialog).findByRole('button', { name: 'Test connection' }))
      expect(await within(dialog).findByText(/Connection failed · initialize/)).toBeVisible()
      expect(dialog).not.toHaveTextContent('private diagnostic text')
      expect(send).toHaveBeenCalledTimes(1)
    } finally { send.mockRestore() }
  })

  it('removes the secret from the DOM once finished', async () => {
    const { dialog, onOpenChange } = renderWizard('mcp')
    fireEvent.click(within(dialog).getByRole('checkbox', { name: 'Docs' }))
    fireEvent.click(within(dialog).getByRole('button', { name: 'Create key' }))
    await within(dialog).findByDisplayValue('pnl_real_secret')
    fireEvent.click(within(dialog).getByRole('button', { name: 'I have copied the key' }))
    expect(onOpenChange).toHaveBeenCalledWith(false)
  })

  it('shows a server error on the access step', async () => {
    post.mockResolvedValue({ data: undefined, error: { detail: 'This key name is already in use' }, response: { ok: false, status: 409 } })
    const { dialog } = renderWizard()
    fireEvent.click(within(dialog).getByRole('button', { name: 'Next' }))
    fireEvent.click(within(dialog).getByRole('button', { name: 'Create key' }))
    expect(await within(dialog).findByText('This key name is already in use')).toBeVisible()
  })
})
