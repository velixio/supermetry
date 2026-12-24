import '@testing-library/jest-dom/vitest'

import { QueryClient } from '@tanstack/react-query'
import { cleanup, fireEvent, screen, waitFor } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

const { privateRequest, user } = vi.hoisted(() => ({ privateRequest: vi.fn(), user: { id: 5, name: 'Ada', email: 'ada@example.test', instance_admin: false } }))
vi.mock('./privateApi', () => ({ privateRequest }))
vi.mock('@/lib/me', () => ({ useMe: () => ({ data: { user } }) }))

import { renderWithRouter } from '@/features/onboarding/testUtils'

import { ReportsPage } from './ReportsPage'

let answer: () => Promise<unknown>
const mount = () => renderWithRouter(<ReportsPage siteId={7} orgId={1} timezone="Asia/Kolkata" />, new QueryClient({ defaultOptions: { queries: { retry: false } } }))

const changes = () => privateRequest.mock.calls.map(([method]) => method as string).filter((method) => method !== 'GET')

describe('ReportsPage', () => {
  beforeEach(() => {
    user.instance_admin = false
    privateRequest.mockImplementation((method: string) => method === 'GET' ? answer() : Promise.resolve())
  })
  afterEach(() => { cleanup(); vi.clearAllMocks() })

  it('says who gets the report and when, and offers each subscription once', async () => {
    let subscribed = false
    answer = () => Promise.resolve({ data: subscribed ? [{ id: 3, user_id: 5, cadence: 'weekly' }] : [], mail_enabled: true })
    await mount()
    expect(await screen.findByText(/ada@example\.test/)).toBeVisible()
    expect(screen.getByText('Every Monday from 08:00 (Asia/Kolkata), about the week before.')).toBeVisible()
    expect(screen.queryByText(/cannot send email/)).toBeNull()

    const subscribe = screen.getByRole('button', { name: 'Subscribe weekly' })
    const unsubscribe = screen.getByRole('button', { name: 'Unsubscribe from weekly' })
    expect(unsubscribe).toHaveAttribute('aria-disabled', 'true')
    fireEvent.click(unsubscribe)
    expect(changes()).toEqual([])

    subscribed = true
    subscribe.focus()
    fireEvent.click(subscribe)
    expect(await screen.findByText('Subscribed · Not sent yet')).toBeVisible()
    expect(subscribe).toHaveFocus()
    expect(subscribe).toHaveAttribute('aria-disabled', 'true')
    // The second click of a double click comes when the answer is already there.
    fireEvent.click(subscribe)
    expect(changes()).toEqual(['POST'])

    subscribed = false
    unsubscribe.focus()
    fireEvent.click(unsubscribe)
    await waitFor(() => expect(privateRequest).toHaveBeenCalledWith('DELETE', '/api/private/sites/7/reports/3', { orgId: 1 }))
    await waitFor(() => expect(unsubscribe).toHaveAttribute('aria-disabled', 'true'))
    expect(unsubscribe).toHaveFocus()
    fireEvent.click(unsubscribe)
    expect(changes()).toEqual(['POST', 'DELETE'])
  })

  it('says that the server cannot send email, with a link for its administrator', async () => {
    answer = () => Promise.resolve({ data: [], mail_enabled: false })
    await mount()
    expect(await screen.findByText(/This server cannot send email yet/)).toBeVisible()
    expect(screen.queryByRole('link', { name: 'Set up email' })).toBeNull()
    cleanup()
    user.instance_admin = true
    await mount()
    expect(await screen.findByRole('link', { name: 'Set up email' })).toHaveAttribute('href', '/app/admin/email')
  })

  it('lists other subscribers by address, or without a name', async () => {
    answer = () => Promise.resolve({ data: [{ id: 8, user_id: 9, cadence: 'monthly', email: 'bob@example.test' }, { id: 9, user_id: 10, cadence: 'weekly' }], mail_enabled: true })
    await mount()
    expect(await screen.findByRole('button', { name: 'Remove bob@example.test, Monthly' })).toBeVisible()
    expect(screen.getByRole('button', { name: 'Remove Another member, Weekly' })).toBeVisible()
    expect(screen.getByRole('button', { name: 'Subscribe monthly' })).toBeVisible()
  })

  it('keeps the row and the focus after Remove, so that a second click cannot reach the next person', async () => {
    let list = [{ id: 8, user_id: 9, cadence: 'monthly', email: 'bob@example.test' }, { id: 9, user_id: 10, cadence: 'weekly', email: 'eve@example.test' }]
    answer = () => Promise.resolve({ data: list, mail_enabled: true })
    await mount()
    const remove = await screen.findByRole('button', { name: 'Remove bob@example.test, Monthly' })
    list = list.slice(1)
    remove.focus()
    fireEvent.click(remove)
    expect(await screen.findByText(/bob@example\.test · Monthly · No longer gets reports/)).toBeVisible()
    expect(remove).toHaveFocus()
    expect(remove).toHaveAttribute('aria-disabled', 'true')
    fireEvent.click(remove)
    expect(changes()).toEqual(['DELETE'])
    expect(screen.getByRole('button', { name: 'Remove eve@example.test, Weekly' })).not.toHaveAttribute('aria-disabled')
  })

  it('does not show a removed person as subscribed after leaving and coming back', async () => {
    let list = [{ id: 8, user_id: 9, cadence: 'monthly', email: 'bob@example.test' }, { id: 9, user_id: 10, cadence: 'weekly', email: 'eve@example.test' }]
    answer = () => Promise.resolve({ data: list, mail_enabled: true })
    const client = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: 30_000 } } })
    const open = () => renderWithRouter(<ReportsPage siteId={7} orgId={1} timezone="Asia/Kolkata" />, client)
    const first = await open()
    fireEvent.click(await screen.findByRole('button', { name: 'Remove bob@example.test, Monthly' }))
    list = list.slice(1)
    await screen.findByText(/No longer gets reports/)
    first.unmount()
    // Not even while the list is loaded again.
    answer = () => new Promise(() => {})
    const loads = privateRequest.mock.calls.length
    await open()
    expect(await screen.findByRole('button', { name: 'Remove eve@example.test, Weekly' })).toBeVisible()
    expect(screen.queryByText(/bob@example\.test/)).toBeNull()
    expect(privateRequest.mock.calls.length).toBe(loads + 1)
  })

  it('loads the list again when a removal is answered after leaving and coming back', async () => {
    let list = [{ id: 8, user_id: 9, cadence: 'monthly', email: 'bob@example.test' }, { id: 9, user_id: 10, cadence: 'weekly', email: 'eve@example.test' }]
    let removed = () => {}
    privateRequest.mockImplementation((method: string) => method === 'GET'
      ? Promise.resolve({ data: list, mail_enabled: true })
      : new Promise<void>((resolve) => { removed = resolve }))
    const client = new QueryClient({ defaultOptions: { queries: { retry: false, staleTime: 30_000 } } })
    const open = () => renderWithRouter(<ReportsPage siteId={7} orgId={1} timezone="Asia/Kolkata" />, client)
    const first = await open()
    fireEvent.click(await screen.findByRole('button', { name: 'Remove bob@example.test, Monthly' }))
    await waitFor(() => expect(privateRequest).toHaveBeenCalledWith('DELETE', expect.anything(), expect.anything()))
    first.unmount()
    await open()
    expect(await screen.findByText(/bob@example\.test/)).toBeVisible()
    list = list.slice(1)
    removed()
    await waitFor(() => expect(screen.queryByText(/bob@example\.test/)).toBeNull())
    expect(screen.getByText(/eve@example\.test/)).toBeVisible()
  })

  it('offers to try again after an error', async () => {
    answer = () => Promise.reject(new Error('Down for a moment'))
    await mount()
    expect(await screen.findByText('Down for a moment')).toBeVisible()
    answer = () => Promise.resolve({ data: [], mail_enabled: true })
    fireEvent.click(screen.getByRole('button', { name: 'Retry' }))
    expect(await screen.findByRole('button', { name: 'Subscribe weekly' })).toBeVisible()
  })
})
