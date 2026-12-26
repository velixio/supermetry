import '@testing-library/jest-dom/vitest'

import { cleanup, fireEvent, screen, waitFor } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

const { privateRequest } = vi.hoisted(() => ({ privateRequest: vi.fn() }))
vi.mock('@/features/settings/privateApi', () => ({ privateRequest }))

import { renderSettled } from '@/features/apps/testing'

import { IssueWebhooks } from './IssueWebhooks'

const channels = { data: [{ id: 5, name: 'Ops hook', kind: 'webhook' }, { id: 6, name: 'Team chat', kind: 'slack' }] }

function mock(chosen = [5]) {
  privateRequest.mockImplementation((method: string, path: string, options?: { body?: unknown }) => {
    if (path.endsWith('/channels')) return Promise.resolve(channels)
    if (method === 'PUT') return Promise.resolve(options?.body)
    return Promise.resolve({ channel_ids: chosen, kinds: ['created'] })
  })
}

describe('IssueWebhooks', () => {
  beforeEach(() => vi.clearAllMocks())
  afterEach(cleanup)

  it('loads the setting and saves the chosen channels and events', async () => {
    mock()
    await renderSettled(<IssueWebhooks orgId={1} siteId={7} canEdit />)
    const hook = await screen.findByRole('checkbox', { name: /Ops hook/ })
    await waitFor(() => expect(hook).toBeChecked())
    expect(screen.getByRole('checkbox', { name: 'New issue' })).toBeChecked()
    expect(screen.getByRole('checkbox', { name: 'Team chat (Slack)' })).toBeInTheDocument()
    fireEvent.click(screen.getByRole('checkbox', { name: /Team chat/ }))
    fireEvent.click(screen.getByRole('checkbox', { name: 'Resolved' }))
    fireEvent.click(screen.getByRole('button', { name: 'Save webhooks' }))
    await waitFor(() => expect(privateRequest).toHaveBeenCalledWith('PUT', '/api/private/sites/7/app/issue-webhooks',
      { orgId: 1, body: { channel_ids: [5, 6], kinds: ['created', 'resolved'] } }))
    expect(await screen.findByRole('status')).toHaveTextContent('Saved.')
  })

  it('says when a chosen channel was deleted, and saves without it', async () => {
    mock([5, 9])
    await renderSettled(<IssueWebhooks orgId={1} siteId={7} canEdit />)
    expect(await screen.findByText('1 selected channel is no longer available. It is removed when you save.')).toBeVisible()
    fireEvent.click(screen.getByRole('button', { name: 'Save webhooks' }))
    await waitFor(() => expect(privateRequest).toHaveBeenCalledWith('PUT', '/api/private/sites/7/app/issue-webhooks',
      { orgId: 1, body: { channel_ids: [5], kinds: ['created'] } }))
    await waitFor(() => expect(screen.queryByText(/no longer available/)).not.toBeInTheDocument())
  })

  it('names a channel that was deleted after the list was loaded, once the server refuses it', async () => {
    let list = channels.data
    privateRequest.mockImplementation((method: string, path: string) => {
      if (path.endsWith('/channels')) return Promise.resolve({ data: list })
      return method === 'PUT' ? Promise.reject(new Error('Unknown channel')) : Promise.resolve({ channel_ids: [5, 6], kinds: ['created'] })
    })
    await renderSettled(<IssueWebhooks orgId={1} siteId={7} canEdit />)
    await waitFor(() => expect(screen.getByRole('checkbox', { name: /Team chat/ })).toBeChecked())
    list = list.slice(0, 1)
    fireEvent.click(screen.getByRole('button', { name: 'Save webhooks' }))
    expect(await screen.findByText('1 selected channel is no longer available. It is removed when you save.')).toBeVisible()
    expect(screen.getByText('Unknown channel')).toBeVisible()
  })

  it('is read-only for viewers', async () => {
    mock([5, 9])
    await renderSettled(<IssueWebhooks orgId={1} siteId={7} canEdit={false} />)
    expect(await screen.findByRole('checkbox', { name: /Ops hook/ })).toBeDisabled()
    expect(screen.queryByText(/no longer available/)).not.toBeInTheDocument()
    expect(screen.queryByRole('button', { name: 'Save webhooks' })).not.toBeInTheDocument()
  })
})
