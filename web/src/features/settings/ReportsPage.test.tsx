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

    subscribed = true
    fireEvent.click(screen.getByRole('button', { name: 'Subscribe weekly' }))
    expect(await screen.findByRole('button', { name: 'Unsubscribe from weekly' })).toBeVisible()
    expect(screen.queryByRole('button', { name: 'Subscribe weekly' })).toBeNull()
    expect(screen.getByText('Not sent yet')).toBeVisible()
    fireEvent.click(screen.getByRole('button', { name: 'Unsubscribe from weekly' }))
    await waitFor(() => expect(privateRequest).toHaveBeenCalledWith('DELETE', '/api/private/sites/7/reports/3', { orgId: 1 }))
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

  it('offers to try again after an error', async () => {
    answer = () => Promise.reject(new Error('Down for a moment'))
    await mount()
    expect(await screen.findByText('Down for a moment')).toBeVisible()
    answer = () => Promise.resolve({ data: [], mail_enabled: true })
    fireEvent.click(screen.getByRole('button', { name: 'Retry' }))
    expect(await screen.findByRole('button', { name: 'Subscribe weekly' })).toBeVisible()
  })
})
