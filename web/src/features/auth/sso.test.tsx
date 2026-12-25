import '@testing-library/jest-dom/vitest'

import { StrictMode, type ReactNode } from 'react'
import { createMemoryHistory, createRootRoute, createRouter, RouterProvider } from '@tanstack/react-router'
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import { ApiProblem } from '@/lib/apiProblem'
import { sso } from '@/messages/sso'
import { InvitationPage, type InvitationPreview } from './InvitationPage'
import { ConfirmationResult } from './ConfirmationResult'

import { LoginForm } from './LoginForm'
import { providerURL, ssoErrorText, ssoReason } from './sso'
import { parseSSOSearch } from './ssoSearch'

afterEach(cleanup)
beforeEach(() => { window.scrollTo = vi.fn() })

function show(children: ReactNode) {
  const router = createRouter({ routeTree: createRootRoute({ component: () => children }), history: createMemoryHistory({ initialEntries: ['/'] }) })
  return render(<StrictMode><RouterProvider router={router} /></StrictMode>)
}

const base = { login: vi.fn(), next: '/app/acme?period=7d', onSuccess: vi.fn(), sso: { name: 'Example ID' } }

describe('what the server says in the address', () => {
  it('knows the outcomes and turns anything else into a plain failure', () => {
    expect(parseSSOSearch({ sso: 'code', next: '/app' })).toEqual({ sso: 'code' })
    expect(parseSSOSearch({ sso: 'other' })).toEqual({})
    expect(parseSSOSearch({ sso_error: 'taken' })).toEqual({ sso_error: 'taken' })
    for (const value of ['<b>', 'toString', '__proto__', 7, ['taken']]) expect(parseSSOSearch({ sso_error: value })).toEqual({ sso_error: 'server' })
  })

  it('does not advise a password where none works', () => {
    expect(ssoErrorText('exists', 'X')).toContain('Sign in with your password')
    expect(ssoErrorText('exists', 'X', 'off')).not.toContain('password')
    expect(ssoErrorText('no_account', 'X')).toContain('connect it under Account')
    for (const mode of ['off', 'administrators'] as const) expect(ssoErrorText('no_account', 'X', mode)).toBe(sso.errors.noAccountNoPassword('X'))
  })

  it.each([
    [new ApiProblem(429), 'rate_limited'],
    [new ApiProblem(409, { code: 'setup_required' }), 'setup'],
    [new ApiProblem(503, { code: 'sso_unavailable' }), 'unavailable'],
    [new ApiProblem(401, { code: 'sso_not_fresh' }), 'not_fresh'],
    [new ApiProblem(500), 'server'],
  ])('reads the reason of a refusal', (problem, reason) => expect(ssoReason(problem)).toBe(reason))

  it('opens only web addresses', () => {
    expect(providerURL({ url: 'https://id.example.com/a' })).toBe('https://id.example.com/a')
    for (const url of ['javascript:alert(1)', '/x', undefined]) expect(() => providerURL({ url })).toThrow()
  })
})

describe('sign-in page with a provider', () => {
  it('offers it as a link that keeps the next page, before the password form', async () => {
    show(<LoginForm {...base} />)
    expect(await screen.findByRole('link', { name: 'Continue with Example ID' })).toHaveAttribute('href', '/api/private/auth/oidc/start?next=%2Fapp%2Facme%3Fperiod%3D7d')
    expect(screen.getByLabelText('Password')).toBeInTheDocument()
  })

  it('has no trace of it without a provider', async () => {
    show(<LoginForm {...base} sso={undefined} passwordSignIn="off" />)
    expect(await screen.findByLabelText('Password')).toBeInTheDocument()
    expect(screen.queryByRole('link', { name: /Continue/ })).toBeNull()
  })

  it('shows no form when passwords are off', async () => {
    show(<LoginForm {...base} passwordSignIn="off" signup="open" />)
    await screen.findByRole('link', { name: 'Continue with Example ID' })
    expect(document.querySelector('input')).toBeNull()
    expect(screen.queryByRole('link', { name: /Forgot|Create an account/ })).toBeNull()
    expect(screen.queryByRole('button')).toBeNull()
  })

  it('keeps the form for administrators behind a button and says who it is for', async () => {
    show(<LoginForm {...base} passwordSignIn="administrators" />)
    expect(await screen.findByText(sso.administrators('Example ID'))).toBeInTheDocument()
    expect(document.querySelector('input')).toBeNull()
    fireEvent.click(screen.getByRole('button', { name: 'Sign in as an administrator' }))
    await waitFor(() => expect(screen.getByLabelText('Email')).toHaveFocus())
  })

  it('explains a refusal because passwords were turned off meanwhile', async () => {
    const login = vi.fn().mockResolvedValue({ ok: false, problem: new ApiProblem(403, { code: 'password_signin_off' }) })
    show(<LoginForm {...base} login={login} />)
    fireEvent.change(await screen.findByLabelText('Email'), { target: { value: 'a@example.test' } })
    fireEvent.change(screen.getByLabelText('Password'), { target: { value: 'pw' } })
    fireEvent.click(screen.getByRole('button', { name: 'Sign in' }))
    expect(await screen.findByRole('alert')).toHaveTextContent(sso.passwordOff('Example ID'))
  })

  it('asks for the code after the provider and starts again when the visit has ended', async () => {
    const onSuccess = vi.fn()
    const submitCode = vi.fn().mockRejectedValueOnce(new ApiProblem(401, { code: 'invalid_credentials' })).mockResolvedValueOnce('/app/x').mockRejectedValue(new ApiProblem(401, { code: 'sso_expired' }))
    show(<LoginForm {...base} codeAfterProvider submitCode={submitCode} onSuccess={onSuccess} />)
    const field = await screen.findByLabelText('Authentication code')
    fireEvent.change(field, { target: { value: '123 456' } })
    const verify = () => fireEvent.click(screen.getByRole('button', { name: 'Verify' }))
    verify()
    expect(await screen.findByRole('alert')).toHaveTextContent('not correct')
    verify()
    await waitFor(() => expect(onSuccess).toHaveBeenCalledExactlyOnceWith('/app/x'))
    expect(submitCode).toHaveBeenLastCalledWith('123456')
    await waitFor(() => expect(screen.getByRole('button', { name: 'Verify' })).toBeEnabled())
    verify()
    expect(await screen.findByRole('alert')).toHaveTextContent(sso.errors.expired('Example ID'))
    expect(screen.getByRole('link', { name: 'Continue with Example ID' })).toBeInTheDocument()
  })
})

describe('invitation page with a provider', () => {
  const preview: InvitationPreview = { org_name: 'Acme', org_slug: 'acme', email: 'new@example.test', role: 'editor', invited_by: 'Olive', expires_at: '2026-10-24T12:00:00Z', account_exists: false }
  const props = { token: 't', preview, previewFailed: false, loading: false, user: null, sso: { name: 'Example ID' }, accept: vi.fn(), signIn: vi.fn(), onJoined: vi.fn(), onNeedsSignIn: vi.fn(), onSignOut: vi.fn() }

  it('says which address counts, and why it cannot go on', async () => {
    const accept = vi.fn().mockRejectedValue(new ApiProblem(503, { code: 'sso_unavailable' }))
    show(<InvitationPage {...props} acceptAtProvider={accept} />)
    expect(await screen.findByText('At Example ID, use the account with the address new@example.test.')).toBeInTheDocument()
    expect(screen.getByLabelText('Password')).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Continue with Example ID' }))
    expect(await screen.findByRole('alert')).toHaveTextContent('Example ID cannot be reached')
    expect(screen.getByLabelText('Password')).not.toHaveAttribute('aria-invalid')
  })

  it('has no password fields when passwords are off', async () => {
    show(<InvitationPage {...props} acceptAtProvider={vi.fn()} passwordOff />)
    await screen.findByRole('button', { name: 'Continue with Example ID' })
    expect(document.querySelector('input')).toBeNull()
  })
})

describe('the tab of a confirmation', () => {
  it.each([
    [{ sso: 'confirmed' as const }, 'status', sso.done.confirmed],
    [{ sso_error: 'person' }, 'alert', sso.errors.person('Example ID')],
    // Opened again after its address was cleaned.
    [{}, 'status', sso.done.failed],
  ])('ends with %j', async (outcome, role, text) => {
    show(<ConfirmationResult outcome={outcome} name="Example ID" />)
    expect(await screen.findByRole(role)).toHaveTextContent(text)
    await waitFor(() => expect(screen.getByRole(role)).toHaveFocus())
  })

  it('takes the code', async () => {
    show(<ConfirmationResult outcome={{ sso: 'code' }} name="Example ID" submitCode={async () => '/sso/done'} />)
    fireEvent.change(await screen.findByLabelText('Authentication code'), { target: { value: '123456' } })
    fireEvent.click(screen.getByRole('button', { name: 'Verify' }))
    expect(await screen.findByRole('status')).toHaveTextContent(sso.done.confirmed)
  })
})
