import '@testing-library/jest-dom/vitest'

import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import type { ReactNode } from 'react'

import { DeleteOrgDialog } from './DeleteOrgDialog'

afterEach(cleanup)

function renderDialog(node: ReactNode) {
  render(<QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>{node}</QueryClientProvider>)
}

describe('DeleteOrgDialog', () => {
  it('explains the grace period and navigates to account after scheduling', async () => {
    const remove = vi.fn().mockResolvedValue({ scheduled: true, purge_at: '2026-10-18T08:00:00Z' })
    const navigate = vi.fn()
    renderDialog(<DeleteOrgDialog orgId={4} orgName="Acme" hasNonDemoSites totpEnabled remove={remove} navigate={navigate} />)

    fireEvent.click(screen.getByRole('button', { name: 'Delete organization' }))
    expect(screen.getByText(/restore it for 7 days/i)).toBeVisible()
    fireEvent.change(screen.getByLabelText('Current password'), { target: { value: 'secret' } })
    fireEvent.change(screen.getByLabelText('Authentication code'), { target: { value: '123456' } })
    fireEvent.click(screen.getByRole('button', { name: 'Confirm deletion' }))

    await waitFor(() => expect(remove).toHaveBeenCalledWith(4, { password: 'secret', totp_code: '123456' }))
    expect(navigate).toHaveBeenCalledWith('/app/account')
  })

  it('sends a recovery code', async () => {
    const remove = vi.fn().mockResolvedValue({ scheduled: false, purge_at: null })
    renderDialog(<DeleteOrgDialog orgId={4} orgName="Acme" hasNonDemoSites totpEnabled remove={remove} navigate={vi.fn()} />)
    fireEvent.click(screen.getByRole('button', { name: 'Delete organization' }))
    fireEvent.change(screen.getByLabelText('Current password'), { target: { value: 'secret' } })
    fireEvent.click(screen.getByRole('button', { name: 'Use a recovery code' }))
    fireEvent.change(screen.getByLabelText('Recovery code'), { target: { value: 'Ab3_recovery-code' } })
    fireEvent.click(screen.getByRole('button', { name: 'Confirm deletion' }))
    await waitFor(() => expect(remove).toHaveBeenCalledExactlyOnceWith(4, { password: 'secret', totp_code: 'Ab3_recovery-code' }))
  })

  it('drops the error after a change to a recovery code', async () => {
    renderDialog(<DeleteOrgDialog orgId={4} orgName="Acme" hasNonDemoSites totpEnabled remove={vi.fn().mockRejectedValue(new Error('code is invalid'))} navigate={vi.fn()} />)
    fireEvent.click(screen.getByRole('button', { name: 'Delete organization' }))
    fireEvent.change(screen.getByLabelText('Current password'), { target: { value: 'secret' } })
    fireEvent.change(screen.getByLabelText('Authentication code'), { target: { value: '123456' } })
    fireEvent.click(screen.getByRole('button', { name: 'Confirm deletion' }))
    expect(await screen.findByRole('alert')).toHaveTextContent('code is invalid')
    fireEvent.click(screen.getByRole('button', { name: 'Use a recovery code' }))
    await waitFor(() => expect(screen.queryByRole('alert')).toBeNull())
  })

  it('explains the grace period when only a project deleted before is left', async () => {
    const loadDeletedSites = vi.fn().mockResolvedValue([{ id: 7, name: 'Docs', deleted_at: '2026-10-11T08:00:00Z', purge_at: '2026-10-18T08:00:00Z' }])
    renderDialog(<DeleteOrgDialog orgId={4} orgName="Acme" hasNonDemoSites={false} totpEnabled={false} loadDeletedSites={loadDeletedSites} navigate={vi.fn()} />)

    fireEvent.click(screen.getByRole('button', { name: 'Delete organization' }))
    expect(await screen.findByText(/restore it for 7 days/i)).toBeVisible()
    expect(loadDeletedSites).toHaveBeenCalledWith(4)
  })

  it.each([
    ['loads', () => new Promise<never>(() => {})],
    ['cannot be loaded', () => Promise.reject(new Error('offline'))],
  ])('names both cases while the list of deleted projects %s', async (_, load) => {
    const loadDeletedSites = vi.fn(load)
    renderDialog(<DeleteOrgDialog orgId={4} orgName="Acme" hasNonDemoSites={false} totpEnabled={false} loadDeletedSites={loadDeletedSites} navigate={vi.fn()} />)

    fireEvent.click(screen.getByRole('button', { name: 'Delete organization' }))
    await waitFor(() => expect(loadDeletedSites).toHaveBeenCalled())
    expect(await screen.findByText(/can still be restored, you can restore the organization for 7 days; otherwise/i)).toBeVisible()
  })

  it('explains immediate deletion and navigates home', async () => {
    const remove = vi.fn().mockResolvedValue({ scheduled: false, purge_at: null })
    const navigate = vi.fn()
    renderDialog(<DeleteOrgDialog orgId={4} orgName="Acme" hasNonDemoSites={false} totpEnabled={false} remove={remove} loadDeletedSites={vi.fn().mockResolvedValue([])} navigate={navigate} />)

    fireEvent.click(screen.getByRole('button', { name: 'Delete organization' }))
    expect(await screen.findByText(/demo project data are deleted now/i)).toBeVisible()
    fireEvent.change(screen.getByLabelText('Current password'), { target: { value: 'secret' } })
    fireEvent.click(screen.getByRole('button', { name: 'Confirm deletion' }))

    await waitFor(() => expect(navigate).toHaveBeenCalledWith('/app'))
  })
})
