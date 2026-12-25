import '@testing-library/jest-dom/vitest'

import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import type { ReactNode } from 'react'
import { afterEach, expect, it, vi } from 'vitest'

vi.mock('@tanstack/react-router', () => ({ Link: ({ children }: { children?: ReactNode }) => <a href="#">{children}</a> }))
const { privateRequest } = vi.hoisted(() => ({ privateRequest: vi.fn() }))
vi.mock('@/features/settings/privateApi', async (original) => ({
  ...await original<typeof import('@/features/settings/privateApi')>(),
  privateRequest,
}))
vi.mock('./adminApi', async (original) => ({
  ...await original<typeof import('./adminApi')>(),
  useAdminUser: () => ({ isPending: false, error: null, data: { id: 3, email: 'cara@example.test', name: 'Cara', active_sessions: 0, two_factor_exempt: false, memberships: [] } }),
}))

import { AdminUserDetailPage } from './AdminUserDetailPage'

afterEach(cleanup)

it.each([['an app', 'Authentication code', '123 456', '123456'], ['a recovery', 'Recovery code', 'Ab3_recovery-code', 'Ab3_recovery-code']])('starts a password reset with %s code', async (_, label, typed, sent) => {
  privateRequest.mockReset().mockResolvedValue({ sent: true })
  render(<QueryClientProvider client={new QueryClient()}><AdminUserDetailPage userId={3} adminTotpEnabled /></QueryClientProvider>)
  fireEvent.click(screen.getByRole('button', { name: 'Send password reset' }))
  fireEvent.change(await screen.findByLabelText('Your password'), { target: { value: 'admin-password' } })
  if (label === 'Recovery code') fireEvent.click(screen.getByRole('button', { name: 'Use a recovery code' }))
  fireEvent.change(screen.getByLabelText(label), { target: { value: typed } })
  fireEvent.click(screen.getByRole('button', { name: 'Confirm' }))
  await waitFor(() => expect(privateRequest).toHaveBeenCalledExactlyOnceWith('POST', '/api/private/admin/users/3/password-reset', { body: { password: 'admin-password', totp_code: sent } }))
})

it('does not ask an administrator without a password for one', async () => {
  const client = new QueryClient()
  client.setQueryData(['me'], { user: { id: 1, name: 'A', email: 'a@example.test', password_set: false }, memberships: [] })
  client.setQueryData(['auth-config'], { signup: 'invite' })
  render(<QueryClientProvider client={client}><AdminUserDetailPage userId={3} adminTotpEnabled /></QueryClientProvider>)
  fireEvent.click(screen.getByRole('button', { name: 'Send password reset' }))
  expect(await screen.findByText(/^Your account has no password/)).toBeVisible()
  expect(document.querySelector('input')).toBeNull()
  expect(screen.queryByRole('button', { name: 'Confirm' })).toBeNull()
})

it('drops the error after a change to a recovery code', async () => {
  privateRequest.mockReset().mockRejectedValue(new Error('code is invalid'))
  render(<QueryClientProvider client={new QueryClient()}><AdminUserDetailPage userId={3} adminTotpEnabled /></QueryClientProvider>)
  fireEvent.click(screen.getByRole('button', { name: 'Send password reset' }))
  fireEvent.change(await screen.findByLabelText('Your password'), { target: { value: 'pw' } })
  fireEvent.change(screen.getByLabelText('Authentication code'), { target: { value: '123456' } })
  fireEvent.click(screen.getByRole('button', { name: 'Confirm' }))
  expect(await screen.findByRole('alert')).toHaveTextContent('code is invalid')
  fireEvent.click(screen.getByRole('button', { name: 'Use a recovery code' }))
  await waitFor(() => expect(screen.queryByRole('alert')).toBeNull())
})

it.each([
  ['Cancel', { sent: true }, 'Send password reset'],
  ['Confirm', { sent: true }, 'Send password reset'],
  ['Confirm', { sent: false, reset_url: 'https://supermetry.example/reset/abc' }, 'Copy'],
])('gives the focus a place after the password reset closes with %s and %o', async (button, answer, focused) => {
  privateRequest.mockReset().mockResolvedValue(answer)
  render(<QueryClientProvider client={new QueryClient()}><AdminUserDetailPage userId={3} /></QueryClientProvider>)
  fireEvent.click(screen.getByRole('button', { name: 'Send password reset' }))
  fireEvent.change(await screen.findByLabelText('Your password'), { target: { value: 'pw' } })
  fireEvent.click(screen.getByRole('button', { name: button }))
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
  await waitFor(() => expect(screen.getByRole('button', { name: focused })).toHaveFocus())
})

it('returns the focus after the sessions were revoked', async () => {
  privateRequest.mockReset().mockResolvedValue({})
  render(<QueryClientProvider client={new QueryClient()}><AdminUserDetailPage userId={3} /></QueryClientProvider>)
  const opener = screen.getByRole('button', { name: 'Revoke sessions' })
  fireEvent.click(opener)
  fireEvent.click(await screen.findByRole('button', { name: 'Confirm' }))
  await waitFor(() => expect(screen.queryByRole('alertdialog')).toBeNull())
  await waitFor(() => expect(opener).toHaveFocus())
})

it('keeps the link shown before when a second password reset is cancelled', async () => {
  privateRequest.mockReset().mockResolvedValue({ sent: false, reset_url: 'https://supermetry.example/reset/abc' })
  render(<QueryClientProvider client={new QueryClient()}><AdminUserDetailPage userId={3} /></QueryClientProvider>)
  const opener = screen.getByRole('button', { name: 'Send password reset' })
  fireEvent.click(opener)
  fireEvent.change(await screen.findByLabelText('Your password'), { target: { value: 'pw' } })
  fireEvent.click(screen.getByRole('button', { name: 'Confirm' }))
  await waitFor(() => expect(screen.getByRole('button', { name: 'Copy' })).toHaveFocus())
  fireEvent.click(opener)
  fireEvent.click(await screen.findByRole('button', { name: 'Cancel' }))
  await waitFor(() => expect(opener).toHaveFocus())
  expect(screen.getByText('https://supermetry.example/reset/abc')).toBeVisible()
})

it('takes an expired link away and puts the focus on the message', async () => {
  privateRequest.mockReset().mockImplementation((method: string) => Promise.resolve(method === 'GET' ? { state: 'expired' } : { sent: false, reset_url: 'https://supermetry.example/reset/abc', reset_id: 'f00d' }))
  render(<QueryClientProvider client={new QueryClient()}><AdminUserDetailPage userId={3} /></QueryClientProvider>)
  fireEvent.click(screen.getByRole('button', { name: 'Send password reset' }))
  fireEvent.change(await screen.findByLabelText('Your password'), { target: { value: 'pw' } })
  fireEvent.click(screen.getByRole('button', { name: 'Confirm' }))
  expect(await screen.findByText(/This link no longer works/)).toHaveAttribute('role', 'status')
  expect(screen.queryByText('https://supermetry.example/reset/abc')).toBeNull()
  expect(screen.queryByRole('button', { name: 'Copy' })).toBeNull()
  await waitFor(() => expect(document.body).not.toHaveFocus())
})
