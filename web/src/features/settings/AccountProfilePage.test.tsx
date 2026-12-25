import '@testing-library/jest-dom/vitest'
import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { apiProblem } from '@/lib/apiProblem'
import { AccountProfilePage } from './AccountProfilePage'

afterEach(cleanup)

Element.prototype.scrollIntoView = () => undefined
Element.prototype.hasPointerCapture = () => false

describe('account profile self-service', () => {
  it('updates identity and confirms account deletion', async () => {
    const request = vi.fn().mockResolvedValue({ name: 'Updated', email: 'owner@example.test' })
    const onDeleted = vi.fn()
    render(
      <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
        <AccountProfilePage name="Owner" email="owner@example.test" totpEnabled preferences={{ landing_page: 'overview', sites_view: 'cards' }} request={request} onDeleted={onDeleted} />
      </QueryClientProvider>,
    )

    fireEvent.change(screen.getByLabelText('Display name'), { target: { value: 'Updated' } })
    fireEvent.click(screen.getByRole('button', { name: 'Save name' }))
    await waitFor(() => expect(request).toHaveBeenCalledWith('PATCH', '/api/private/me', { name: 'Updated' }))

    const landing = screen.getByRole('combobox', { name: 'After sign in' })
    fireEvent.keyDown(landing, { key: 'l' })
    fireEvent.keyDown(landing, { key: 'ArrowDown' })
    expect(request).not.toHaveBeenCalledWith('PATCH', '/api/private/me', expect.objectContaining({ preferences: expect.anything() }))
    fireEvent.click(await screen.findByRole('option', { name: 'Last visited project' }))
    await waitFor(() => expect(request).toHaveBeenCalledWith('PATCH', '/api/private/me', {
      preferences: { landing_page: 'last_site' },
    }))

    fireEvent.change(screen.getByLabelText('New email'), { target: { value: 'new@example.test' } })
    fireEvent.change(screen.getByLabelText('Email change password'), { target: { value: 'pw-123456789' } })
    fireEvent.click(screen.getByRole('button', { name: 'Send confirmation' }))
    await waitFor(() => expect(request).toHaveBeenCalledWith('POST', '/api/private/me/email', { new_email: 'new@example.test', password: 'pw-123456789' }))

    fireEvent.change(screen.getByLabelText('Current password'), { target: { value: 'pw-123456789' } })
    expect(screen.getByLabelText('New password')).toHaveAttribute('minlength', '6')
    fireEvent.change(screen.getByLabelText('New password'), { target: { value: 'new-password-1' } })
    fireEvent.click(screen.getByRole('button', { name: 'Change password' }))
    await waitFor(() => expect(request).toHaveBeenCalledWith('POST', '/api/private/me/password', { current_password: 'pw-123456789', new_password: 'new-password-1' }))

    fireEvent.change(screen.getByLabelText('Delete account password'), { target: { value: 'new-password-1' } })
    fireEvent.change(screen.getByLabelText('Authentication code'), { target: { value: '123456' } })
    fireEvent.click(screen.getByRole('button', { name: 'Delete account' }))
    expect(await screen.findByText('Delete your account?')).toBeVisible()
    fireEvent.click(screen.getByRole('button', { name: 'Permanently delete account' }))
    await waitFor(() => expect(request).toHaveBeenCalledWith('DELETE', '/api/private/me', { password: 'new-password-1', totp_code: '123456' }))
    expect(onDeleted).toHaveBeenCalledOnce()
  })

  it('deletes the account with a recovery code', async () => {
    const request = vi.fn().mockResolvedValue(undefined)
    render(
      <QueryClientProvider client={new QueryClient()}>
        <AccountProfilePage name="Owner" email="owner@example.test" totpEnabled request={request} onDeleted={vi.fn()} />
      </QueryClientProvider>,
    )
    fireEvent.change(screen.getByLabelText('Delete account password'), { target: { value: 'pw-123456789' } })
    fireEvent.click(screen.getByRole('button', { name: 'Use a recovery code' }))
    fireEvent.change(screen.getByLabelText('Recovery code'), { target: { value: 'Ab3_recovery-code' } })
    fireEvent.click(screen.getByRole('button', { name: 'Delete account' }))
    fireEvent.click(await screen.findByRole('button', { name: 'Permanently delete account' }))
    await waitFor(() => expect(request).toHaveBeenCalledExactlyOnceWith('DELETE', '/api/private/me', { password: 'pw-123456789', totp_code: 'Ab3_recovery-code' }))
  })

  function renderPage(request: (method: 'PATCH' | 'POST' | 'DELETE', path: string, body: Record<string, unknown>) => Promise<unknown>, onDeleted = vi.fn()) {
    render(
      <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } })}>
        <AccountProfilePage name="Owner" email="owner@example.test" totpEnabled={false} request={request} onDeleted={onDeleted} />
      </QueryClientProvider>,
    )
  }

  it('keeps a password-change error next to the password and confirms other saves', async () => {
    const request = vi.fn(async (_method: string, path: string) => {
      if (path === '/api/private/me/password') throw new Error('The current password is incorrect.')
      return {}
    })
    renderPage(request)
    fireEvent.change(screen.getByLabelText('Current password'), { target: { value: 'wrong-password' } })
    fireEvent.change(screen.getByLabelText('New password'), { target: { value: 'new-password-1' } })
    fireEvent.click(screen.getByRole('button', { name: 'Change password' }))
    const current = screen.getByLabelText('Current password')
    await waitFor(() => expect(current).toHaveAttribute('aria-invalid', 'true'))
    expect(current).toHaveAccessibleDescription('The current password is incorrect.')
    // Other forms stay usable and show no error.
    expect(screen.getByRole('button', { name: 'Save name' })).toBeEnabled()
    expect(screen.getAllByRole('alert')).toHaveLength(1)

    fireEvent.click(screen.getByRole('button', { name: 'Save name' }))
    expect(await screen.findByText('Display name saved.')).toHaveAttribute('role', 'status')
  })

  it('says how long to wait when too many email changes were asked for', async () => {
    const limited = apiProblem(new Response(null, { status: 429, headers: { 'Retry-After': '1500' } }), { code: 'rate_limited', detail: 'retry after the indicated delay' })
    renderPage(vi.fn().mockRejectedValue(limited))
    fireEvent.change(screen.getByLabelText('New email'), { target: { value: 'new@example.test' } })
    fireEvent.change(screen.getByLabelText('Email change password'), { target: { value: 'pw-123456789' } })
    fireEvent.click(screen.getByRole('button', { name: 'Send confirmation' }))
    expect(await screen.findByRole('alert')).toHaveTextContent('Too many attempts. Try again in 25 minutes.')
  })

  it('confirms a password change', async () => {
    renderPage(vi.fn().mockResolvedValue({}))
    fireEvent.change(screen.getByLabelText('Current password'), { target: { value: 'pw-123456789' } })
    fireEvent.change(screen.getByLabelText('New password'), { target: { value: 'new-password-1' } })
    fireEvent.click(screen.getByRole('button', { name: 'Change password' }))
    expect(await screen.findByText('Password changed. Your other sessions were signed out.')).toBeVisible()
    expect(screen.getByLabelText('Current password')).toHaveAttribute('autocomplete', 'current-password')
    expect(screen.getByLabelText('New password')).toHaveAttribute('autocomplete', 'new-password')
  })

  it('shows an account deletion error inside the open dialog', async () => {
    const request = vi.fn().mockRejectedValue(new Error('Password is incorrect.'))
    const onDeleted = vi.fn()
    renderPage(request, onDeleted)
    fireEvent.change(screen.getByLabelText('Delete account password'), { target: { value: 'wrong' } })
    fireEvent.click(screen.getByRole('button', { name: 'Delete account' }))
    const dialog = await screen.findByRole('alertdialog', { name: 'Delete your account?' })
    fireEvent.click(within(dialog).getByRole('button', { name: 'Permanently delete account' }))
    expect(await within(dialog).findByRole('alert')).toHaveTextContent('Password is incorrect.')
    expect(onDeleted).not.toHaveBeenCalled()
  })
})
