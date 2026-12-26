import '@testing-library/jest-dom/vitest'

import { cleanup, fireEvent, render, screen } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

vi.mock('@/lib/localTime', async (original) => ({ ...await original<typeof import('@/lib/localTime')>(), browserZone: () => 'Europe/Berlin' }))
const asked = vi.hoisted(() => vi.fn())
const answer = vi.hoisted(() => ({ data: [] as object[] }))
vi.mock('./adminApi', async (original) => ({
  ...await original<typeof import('./adminApi')>(),
  useAdminAudit: (filters: unknown) => (asked(filters), { isPending: false, error: null, hasNextPage: true, isFetchingNextPage: false, fetchNextPage: vi.fn(), data: answer }),
}))

import { AdminAuditPage } from './AdminAuditPage'

const entry = { id: 1, action: 'admin.policy.update', actor: { kind: 'system' }, target_type: 'instance', target_id: 1, metadata: {}, created_at: '2026-10-12T08:00:00Z' }
beforeEach(() => { answer.data = [entry] })
afterEach(cleanup)

describe('AdminAuditPage', () => {
  it('lists entries and offers load more', () => {
    render(<AdminAuditPage />)
    expect(screen.getByText('admin.policy.update')).toBeVisible()
    expect(screen.getByRole('button', { name: 'Load more' })).toBeVisible()
  })

  it('shows who caused an entry, with the number for the filter', () => {
    answer.data = [
      { ...entry, id: 5, actor_user_id: 15, actor: { kind: 'user', name: 'Ann', email: 'ann@example.test' } },
      { ...entry, id: 4, actor_user_id: 14, actor: { kind: 'deleted_user' } },
      { ...entry, id: 3, actor_user_id: 13, actor: { kind: 'admin_api_key' } },
      { ...entry, id: 2, actor: { kind: 'unknown' } },
      { ...entry, id: 1 },
      { ...entry, id: 0, metadata: { method: 'command_line', printed: true } },
    ]
    render(<AdminAuditPage />)
    const rows = screen.getAllByRole('listitem').map((row) => [...row.querySelectorAll('p, span')].map((part) => part.textContent!.replace(/ · [^·]*$/, '')).slice(1))
    expect(rows).toEqual([
      ['Ann', 'ann@example.test', 'user #15 · instance #1'],
      ['Deleted user 14', 'instance #1'],
      ['API key of the server administration', 'user #13 · instance #1'],
      ['Unknown person', 'instance #1'],
      ['System', 'instance #1'],
      ['Command line of the server', 'instance #1'],
    ])
  })

  it('names the target of an entry where the entries tell it', () => {
    const by = { actor_user_id: 15, actor: { kind: 'user', name: 'Ann', email: 'ann@example.test' } }
    answer.data = [
      { ...entry, ...by, id: 5, target_type: 'user', target_id: 15 },
      { ...entry, ...by, id: 4, target_type: 'user', target_id: 16 },
      { ...entry, id: 3, target_type: 'update_job', target_id: 2, metadata: { from_version: 'v0.2.0', target_version: 'v0.2.1' } },
      { ...entry, id: 2, target_type: 'organization', target_id: 3, metadata: { slug: 'acme' } },
      { ...entry, id: 1, metadata: { place: '/data/replays' } },
    ]
    render(<AdminAuditPage />)
    const targets = screen.getAllByRole('listitem').map((row) => row.querySelector('div + span')!.textContent!.replace(/ · [^·]*$/, '').replace(/[⁨⁩]/g, ''))
    expect(targets).toEqual(['user #15 · user #15 (Ann)', 'user #15 · user #16', 'update_job #2 (v0.2.0 → v0.2.1)', 'organization #3 (acme)', 'instance #1 (/data/replays)'])
  })

  it('filters by times on the clocks of the reader, but not by one that they skip', () => {
    render(<AdminAuditPage />)
    const from = screen.getByLabelText('From')
    const filter = () => fireEvent.click(screen.getByRole('button', { name: 'Filter' }))
    fireEvent.change(screen.getByLabelText('To'), { target: { value: '2030-10-27T02:30' } })
    fireEvent.change(from, { target: { value: '2030-03-31T02:30' } })
    asked.mockClear()
    filter()
    expect(from).toHaveAccessibleDescription(/^This time does not exist/)
    expect(asked).not.toHaveBeenCalledWith(expect.objectContaining({ to: expect.anything() }))
    fireEvent.change(from, { target: { value: '20266-05-06T10:00' } })
    asked.mockClear()
    filter()
    fireEvent.submit(from.closest('form')!)
    expect(from).toHaveAccessibleDescription(/^Enter a full date and time/)
    expect(asked).not.toHaveBeenCalledWith(expect.objectContaining({ to: expect.anything() }))
    fireEvent.change(from, { target: { value: '2030-03-31T03:00' } })
    filter()
    expect(asked).toHaveBeenLastCalledWith({ from: '2030-03-31T01:00:00.000Z', to: '2030-10-27T00:30:00.000Z' })
    expect(screen.getByLabelText('To')).toHaveAccessibleDescription(/^This time comes twice/)
    fireEvent.click(screen.getByRole('button', { name: /Clear/ }))
    expect(from).toHaveValue('')
    expect(asked).toHaveBeenLastCalledWith({})
  })
})
