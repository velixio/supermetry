import '@testing-library/jest-dom/vitest'

import { cleanup, fireEvent, render, screen } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'

vi.mock('@/lib/localTime', async (original) => ({ ...await original<typeof import('@/lib/localTime')>(), browserZone: () => 'Europe/Berlin' }))
const asked = vi.hoisted(() => vi.fn())
vi.mock('./adminApi', async (original) => ({
  ...await original<typeof import('./adminApi')>(),
  useAdminAudit: (filters: unknown) => (asked(filters), { isPending: false, error: null, hasNextPage: true, isFetchingNextPage: false, fetchNextPage: vi.fn(), data: { data: [{ id: 1, action: 'admin.policy.update', target_type: 'instance', target_id: 1, metadata: {}, created_at: '2026-10-12T08:00:00Z' }] } }),
}))

import { AdminAuditPage } from './AdminAuditPage'

afterEach(cleanup)

describe('AdminAuditPage', () => {
  it('lists entries and offers load more', () => {
    render(<AdminAuditPage />)
    expect(screen.getByText('admin.policy.update')).toBeVisible()
    expect(screen.getByRole('button', { name: 'Load more' })).toBeVisible()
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
