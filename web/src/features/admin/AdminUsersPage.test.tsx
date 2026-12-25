import '@testing-library/jest-dom/vitest'

import { cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import type { ReactNode } from 'react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

vi.mock('@tanstack/react-router', () => ({ Link: ({ children }: { children?: ReactNode }) => <a href="#">{children}</a> }))
const mutate = vi.fn()
const { privateRequest } = vi.hoisted(() => ({ privateRequest: vi.fn() }))
vi.mock('@/features/settings/privateApi', async (original) => ({
  ...await original<typeof import('@/features/settings/privateApi')>(),
  privateRequest,
}))
vi.mock('./adminApi', async (original) => ({
  ...await original<typeof import('./adminApi')>(),
  useAdminUsers: () => ({ isPending: false, error: null, data: { data: [
    { id: 1, email: 'root@example.test', name: 'Root', instance_admin: true, disabled: false, password_reset_required: false, totp_enabled: true, created_at: '2026-10-01T00:00:00Z', last_login_at: '2026-10-12T08:00:00Z', memberships: [] },
    { id: 2, email: 'sam@example.test', name: 'Sam', instance_admin: false, disabled: true, password_reset_required: true, totp_enabled: false, created_at: '2026-10-02T00:00:00Z', memberships: [] },
    { id: 3, email: 'cara@example.test', name: 'Cara', instance_admin: false, disabled: false, password_reset_required: false, totp_enabled: false, created_at: '2026-10-02T00:00:00Z', memberships: [] },
  ] } }),
  useUpdateAdminUser: () => ({ mutate, isPending: false, error: null, reset: vi.fn() }),
}))

import { AdminUsersPage } from './AdminUsersPage'

function renderPage(node: ReactNode) {
  return render(<QueryClientProvider client={new QueryClient({ defaultOptions: { mutations: { retry: false } } })}>{node}</QueryClientProvider>)
}

describe('AdminUsersPage', () => {
  beforeEach(() => {
    mutate.mockClear()
    privateRequest.mockReset()
  })
  afterEach(cleanup)

  it('shows text status badges and a never-signed-in marker', () => {
    renderPage(<AdminUsersPage currentUserId={1} />)
    expect(screen.getByRole('heading', { level: 1, name: 'Users' })).toBeVisible()
    expect(screen.getByText('Instance admin')).toBeVisible()
    expect(screen.getByText('Disabled')).toBeVisible()
    expect(screen.getAllByText('Never').length).toBeGreaterThan(0)
  })

  it('does not let admins disable themselves and enables a disabled user without confirmation', () => {
    renderPage(<AdminUsersPage currentUserId={1} />)
    expect(screen.getByRole('button', { name: 'Disable root@example.test' })).toBeDisabled()
    fireEvent.click(screen.getByRole('button', { name: 'Enable sam@example.test' }))
    expect(mutate).toHaveBeenCalledWith({ id: 2, patch: { disabled: false } }, expect.anything())
  })

  it('asks in a dialog, not window.confirm, before removing instance admin rights', async () => {
    const confirm = vi.spyOn(window, 'confirm')
    renderPage(<AdminUsersPage currentUserId={2} />)
    fireEvent.click(screen.getByRole('button', { name: 'Remove instance admin: root@example.test' }))
    const dialog = await screen.findByRole('alertdialog', { name: 'Remove instance admin from root@example.test?' })
    expect(mutate).not.toHaveBeenCalled()
    fireEvent.click(within(dialog).getByRole('button', { name: 'Confirm' }))
    expect(mutate).toHaveBeenCalledWith({ id: 1, patch: { instance_admin: false } }, expect.anything())
    expect(confirm).not.toHaveBeenCalled()
    confirm.mockRestore()
  })

  it('creates a user and shows the one-time link when mail is off', async () => {
    privateRequest.mockResolvedValue({ id: 9, email: 'new@example.test', name: 'new', instance_admin: false, disabled: false, password_reset_required: true, totp_enabled: false, created_at: '2026-10-17T00:00:00Z', memberships: [], reset_url: 'https://supermetry.example/reset/abc' })
    renderPage(<AdminUsersPage currentUserId={1} />)
    fireEvent.click(screen.getByRole('button', { name: 'Add user' }))
    const dialog = await screen.findByRole('dialog', { name: 'Add a user' })
    fireEvent.change(within(dialog).getByLabelText('Email'), { target: { value: 'new@example.test' } })
    fireEvent.change(within(dialog).getByLabelText('Organization name'), { target: { value: 'New Co' } })
    fireEvent.click(within(dialog).getByRole('button', { name: 'Create user' }))
    await waitFor(() => expect(privateRequest).toHaveBeenCalledWith('POST', '/api/private/admin/users', { body: { email: 'new@example.test', org_name: 'New Co', send_reset: true } }))
    expect(await screen.findByRole('dialog', { name: 'One-time password link' })).toHaveTextContent('https://supermetry.example/reset/abc')
    expect(screen.getByText('User new@example.test created.')).toHaveAttribute('role', 'status')
  })

  it('keeps the one-time link open on Escape and takes it away once it was used', async () => {
    let state = 'open'
    privateRequest.mockImplementation((method: string) => Promise.resolve(method === 'GET' ? { state } : { id: 9, email: 'new@example.test', reset_url: 'https://supermetry.example/reset/abc', reset_id: 'f00d' }))
    const client = new QueryClient()
    render(<QueryClientProvider client={client}><AdminUsersPage currentUserId={1} /></QueryClientProvider>)
    fireEvent.click(screen.getByRole('button', { name: 'Add user' }))
    fireEvent.change(await screen.findByLabelText('Email'), { target: { value: 'new@example.test' } })
    fireEvent.click(screen.getByRole('button', { name: 'Create user' }))
    const dialog = await screen.findByRole('dialog', { name: 'One-time password link' })
    await waitFor(() => expect(privateRequest).toHaveBeenCalledWith('GET', '/api/private/admin/users/9/password-reset/f00d'))
    fireEvent.keyDown(dialog, { key: 'Escape' })
    expect(dialog).toHaveTextContent('https://supermetry.example/reset/abc')
    expect(dialog).toHaveAccessibleDescription('Email is off. Share this one-time link.')
    state = 'used'
    await client.invalidateQueries({ queryKey: ['admin', 'password-link'] })
    expect(await within(dialog).findByText('This link was used. The password is set.')).toBeVisible()
    expect(dialog).not.toHaveTextContent('https://supermetry.example/reset/abc')
    expect(dialog).not.toHaveTextContent('Share this one-time link.')
    expect(dialog).not.toHaveAttribute('aria-describedby')
    fireEvent.keyDown(dialog, { key: 'Escape' })
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
  })

  it.each([['Authentication code', '123 456', '123456'], ['Recovery code', 'Ab3_recovery-code', 'Ab3_recovery-code']])('signs in as a user after re-entering the admin password and the %s', async (label, typed, sent) => {
    privateRequest.mockResolvedValue(undefined)
    const onImpersonated = vi.fn()
    renderPage(<AdminUsersPage currentUserId={1} adminTotpEnabled onImpersonated={onImpersonated} />)
    expect(screen.getByRole('button', { name: 'Sign in as user: root@example.test' })).toBeDisabled()
    expect(screen.getByRole('button', { name: 'Sign in as user: sam@example.test' })).toBeDisabled()
    fireEvent.click(screen.getByRole('button', { name: 'Sign in as user: cara@example.test' }))
    const dialog = await screen.findByRole('dialog', { name: 'Sign in as cara@example.test?' })
    expect(dialog).toHaveTextContent('1-hour session')
    fireEvent.change(within(dialog).getByLabelText('Your password'), { target: { value: 'admin-password' } })
    if (label === 'Recovery code') fireEvent.click(within(dialog).getByRole('button', { name: 'Use a recovery code' }))
    fireEvent.change(within(dialog).getByLabelText(label), { target: { value: typed } })
    fireEvent.click(within(dialog).getByRole('button', { name: 'Sign in as user' }))
    await waitFor(() => expect(onImpersonated).toHaveBeenCalled())
    expect(privateRequest).toHaveBeenCalledWith('POST', '/api/private/admin/users/3/impersonate', { body: { password: 'admin-password', totp_code: sent } })
  })

  it('does not ask an administrator without a password for one', async () => {
    const client = new QueryClient()
    client.setQueryData(['me'], { user: { id: 1, password_set: false }, memberships: [] })
    client.setQueryData(['auth-config'], { signup: 'invite' })
    render(<QueryClientProvider client={client}><AdminUsersPage currentUserId={1} adminTotpEnabled /></QueryClientProvider>)
    fireEvent.click(screen.getByRole('button', { name: 'Sign in as user: cara@example.test' }))
    const dialog = await screen.findByRole('dialog')
    expect(within(dialog).getByText(/^Your account has no password/)).toBeVisible()
    expect(dialog.querySelector('input')).toBeNull()
    expect(within(dialog).queryByRole('button', { name: /^Sign in as/ })).toBeNull()
  })

  it.each(['Cancel', 'Escape'])('returns the focus to the button of the user after %s', async (way) => {
    renderPage(<AdminUsersPage currentUserId={1} />)
    const opener = screen.getByRole('button', { name: 'Sign in as user: cara@example.test' })
    fireEvent.click(opener)
    const dialog = await screen.findByRole('dialog', { name: 'Sign in as cara@example.test?' })
    if (way === 'Cancel') fireEvent.click(within(dialog).getByRole('button', { name: 'Cancel' }))
    else fireEvent.keyDown(dialog, { key: 'Escape' })
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
    await waitFor(() => expect(opener).toHaveFocus())
  })

  it('moves the focus to the title when the button of the user is disabled in the meantime', async () => {
    renderPage(<AdminUsersPage currentUserId={1} />)
    const opener = screen.getByRole('button', { name: 'Sign in as user: cara@example.test' })
    fireEvent.click(opener)
    fireEvent.keyDown(await screen.findByRole('dialog'), { key: 'Escape' })
    opener.setAttribute('disabled', '')
    await waitFor(() => expect(screen.getByRole('heading', { level: 1, name: 'Users' })).toHaveFocus())
  })

  it.each(['Add user', 'Disable cara@example.test', 'Remove instance admin: root@example.test'])('returns the focus to "%s" after its dialog', async (name) => {
    renderPage(<AdminUsersPage currentUserId={2} />)
    const opener = screen.getByRole('button', { name })
    fireEvent.click(opener)
    fireEvent.click(await screen.findByRole('button', { name: 'Cancel' }))
    await waitFor(() => expect(opener).toHaveFocus())
  })

  it('returns the focus after a user was added', async () => {
    privateRequest.mockResolvedValue({ id: 9, email: 'new@example.test' })
    renderPage(<AdminUsersPage currentUserId={1} />)
    const opener = screen.getByRole('button', { name: 'Add user' })
    fireEvent.click(opener)
    const dialog = await screen.findByRole('dialog')
    fireEvent.change(within(dialog).getByLabelText('Email'), { target: { value: 'new@example.test' } })
    fireEvent.submit(dialog.querySelector('form')!)
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
    await waitFor(() => expect(opener).toHaveFocus())
  })

  it('drops the error after a change to a recovery code', async () => {
    privateRequest.mockRejectedValue(new Error('code is invalid'))
    renderPage(<AdminUsersPage currentUserId={1} adminTotpEnabled onImpersonated={vi.fn()} />)
    fireEvent.click(screen.getByRole('button', { name: 'Sign in as user: cara@example.test' }))
    const dialog = within(await screen.findByRole('dialog'))
    fireEvent.change(dialog.getByLabelText('Your password'), { target: { value: 'pw' } })
    fireEvent.change(dialog.getByLabelText('Authentication code'), { target: { value: '123456' } })
    fireEvent.click(dialog.getByRole('button', { name: 'Sign in as user' }))
    expect(await dialog.findByRole('alert')).toHaveTextContent('code is invalid')
    fireEvent.click(dialog.getByRole('button', { name: 'Use a recovery code' }))
    await waitFor(() => expect(dialog.queryByRole('alert')).toBeNull())
  })
})
