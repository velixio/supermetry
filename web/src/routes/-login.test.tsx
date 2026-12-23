import '@testing-library/jest-dom/vitest'

import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import {
  createMemoryHistory,
  createRootRoute,
  createRouter,
  RouterProvider,
} from '@tanstack/react-router'
import { QueryClientProvider } from '@tanstack/react-query'
import type { ReactNode } from 'react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import { loginRedirect } from './app.$org'
import { LoginForm } from '@/features/auth/LoginForm'
import { authResultMessage, createAuthApi } from '@/features/auth/api'
import { en } from '@/messages/en'
import { queryClient } from '@/lib/queryClient'
import { routeTree } from '@/routeTree.gen'

afterEach(() => {
  cleanup()
  queryClient.clear()
  vi.unstubAllGlobals()
})
beforeEach(() => {
  queryClient.clear()
  window.scrollTo = vi.fn()
})

function renderWithRouter(children: ReactNode) {
  const rootRoute = createRootRoute({ component: () => children })
  const router = createRouter({
    routeTree: rootRoute,
    history: createMemoryHistory({ initialEntries: ['/'] }),
  })
  return render(<RouterProvider router={router} />)
}

describe('login form', () => {
  it('uses the dashboard instead of an unavailable organization after sign in', async () => {
    let signedIn = false
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const request = input instanceof Request ? input : new Request(input, init)
      const path = new URL(request.url).pathname
      if (path === '/api/private/auth/config') {
        return new Response(
          '{"signup":"invite","setup_required":false,"homepage_url":"/"}',
          { status: 200, headers: { 'Content-Type': 'application/json' } },
        )
      }
      if (path === '/api/private/auth/login') {
        signedIn = true
        return new Response('{}', {
          status: 200,
          headers: { 'Content-Type': 'application/json' },
        })
      }
      if (path === '/api/private/me') {
        return new Response(
          signedIn
            ? '{"user":{"id":1,"name":"Owner","email":"owner@example.test"},"memberships":[{"org":{"id":1,"name":"Acme","slug":"acme"},"role":"owner","sites":[]}]}'
            : '{}',
          {
            status: signedIn ? 200 : 401,
            headers: { 'Content-Type': 'application/json' },
          },
        )
      }
      throw new Error(`Unexpected request: ${request.method} ${path}`)
    })
    vi.stubGlobal('fetch', fetchMock)
    const router = createRouter({
      routeTree,
      history: createMemoryHistory({
        initialEntries: ['/login?next=%2Fapp%2Fmissing%2Fsite'],
      }),
    })
    render(
      <QueryClientProvider client={queryClient}>
        <RouterProvider router={router} />
      </QueryClientProvider>,
    )

    fireEvent.change(await screen.findByLabelText(/email/i), {
      target: { value: 'owner@example.test' },
    })
    fireEvent.change(screen.getByLabelText(/password/i), {
      target: { value: 'pw-123456789' },
    })
    fireEvent.click(screen.getByRole('button', { name: /sign in/i }))

    await waitFor(() => expect(router.state.location.pathname).toBe('/app'))
    expect(router.state.location.pathname).not.toBe('/app/missing/site')
  })

  it('uses the dark auth surface by default', async () => {
    renderWithRouter(<LoginForm login={vi.fn()} next="/" onSuccess={vi.fn()} />)

    expect(await screen.findByRole('main')).toHaveClass('dark', 'bg-background', 'text-foreground')
  })

  it('turns auth network failures into a generic message', async () => {
    await expect(
      authResultMessage(() => Promise.reject(new Error('offline'))),
    ).resolves.toBe(en.auth.networkError)
  })

  it('explains password policy failures', async () => {
    await expect(
      authResultMessage(() => Promise.resolve({ ok: false, type: 'password-policy' })),
    ).resolves.toBe(en.auth.passwordPolicy)
  })

  it('maps auth problem statuses and types to useful messages', async () => {
    const { ApiProblem } = await import('@/lib/apiProblem')
    for (const [problem, message] of [
      [new ApiProblem(429), en.auth.rateLimited],
      [new ApiProblem(403, { type: 'https://supermetry.com/problems/origin-mismatch' }), en.auth.originMismatch],
      [new ApiProblem(503), en.auth.serverError],
      [new ApiProblem(400, { detail: 'setup is invalid or has already completed' }), en.auth.invalidToken],
    ] as const) {
      await expect(authResultMessage(() => Promise.resolve({ ok: false, problem }))).resolves.toBe(message)
    }
  })

  it('keeps authentication 401 problems in the login flow', async () => {
    const fetchMock = vi.fn().mockResolvedValue(
      new Response('{"type":"https://supermetry.com/problems/totp-required"}', {
        status: 401,
        headers: { 'Content-Type': 'application/problem+json' },
      }),
    )
    const auth = createAuthApi(fetchMock)

    const result = await auth('/api/private/auth/login', {
      email: 'o@example.test',
      password: 'pw-123456789',
    })

    expect(result).toMatchObject({ ok: false, type: 'https://supermetry.com/problems/totp-required', problem: { status: 401, type: 'https://supermetry.com/problems/totp-required' } })
    expect(fetchMock).toHaveBeenCalledOnce()
  })

  it('redirects to login with next on expiry and returns after login', async () => {
    const login = vi.fn().mockResolvedValue({ ok: true })
    const onSuccess = vi.fn()
    const redirect = loginRedirect('/app/acme/blog', '?period=30d')
    const next = new URL(redirect, window.location.origin).searchParams.get('next')
    renderWithRouter(
      <LoginForm
        login={login}
        next={next ?? '/'}
        onSuccess={onSuccess}
      />,
    )

    fireEvent.change(await screen.findByLabelText(/email/i), {
      target: { value: 'o@example.test' },
    })
    fireEvent.change(screen.getByLabelText(/password/i), {
      target: { value: 'pw-123456789' },
    })
    fireEvent.click(screen.getByRole('button', { name: /sign in/i }))

    await waitFor(() =>
      expect(onSuccess).toHaveBeenCalledWith('/app/acme/blog?period=30d'),
    )
  })

  it.each([['an app', 'Authentication code', ' 123 456 ', '123456'], ['a recovery', 'Recovery code', 'Ab3_recovery-code', 'Ab3_recovery-code']])('asks for a second factor and sends %s code on the next attempt', async (_, label, typed, sent) => {
    const login = vi
      .fn()
      .mockResolvedValueOnce({ ok: false, type: 'totp-required' })
      .mockResolvedValueOnce({ ok: true })
    renderWithRouter(<LoginForm login={login} next="/" onSuccess={vi.fn()} />)

    fireEvent.change(await screen.findByLabelText(/email/i), {
      target: { value: 'o@example.test' },
    })
    fireEvent.change(screen.getByLabelText(/password/i), {
      target: { value: 'pw-123456789' },
    })
    fireEvent.click(screen.getByRole('button', { name: /sign in/i }))

    // The focus moves right after the field appears.
    const codeField = await screen.findByLabelText('Authentication code')
    await waitFor(() => expect(codeField).toHaveFocus())
    // Only spaces: an error, no request.
    fireEvent.change(screen.getByLabelText('Authentication code'), { target: { value: '   ' } })
    fireEvent.click(screen.getByRole('button', { name: /verify/i }))
    expect(screen.getByRole('alert')).toHaveTextContent('Enter the six-digit code')
    expect(login).toHaveBeenCalledTimes(1)

    if (label === 'Recovery code') fireEvent.click(screen.getByRole('button', { name: 'Use a recovery code' }))
    const code = screen.getByLabelText(label)
    fireEvent.change(code, { target: { value: typed } })
    expect((code as HTMLInputElement).validity.valid).toBe(true)
    fireEvent.click(screen.getByRole('button', { name: /verify/i }))

    await waitFor(() => expect(login).toHaveBeenCalledTimes(2))
    // The server refuses fields it does not know.
    expect(login).toHaveBeenLastCalledWith({ email: 'o@example.test', password: 'pw-123456789', totp_code: sent })
  })

  it('drops the error after a change to a recovery code', async () => {
    const login = vi.fn().mockResolvedValueOnce({ ok: false, type: 'totp-required' }).mockResolvedValue({ ok: false, type: 'invalid-credentials' })
    renderWithRouter(<LoginForm login={login} next="/" onSuccess={vi.fn()} />)
    fireEvent.change(await screen.findByLabelText(/email/i), { target: { value: 'o@example.test' } })
    fireEvent.change(screen.getByLabelText(/password/i), { target: { value: 'pw' } })
    fireEvent.click(screen.getByRole('button', { name: /sign in/i }))
    fireEvent.change(await screen.findByLabelText('Authentication code'), { target: { value: '123456' } })
    fireEvent.click(screen.getByRole('button', { name: /verify/i }))
    expect(await screen.findByRole('alert')).toBeInTheDocument()
    fireEvent.click(screen.getByRole('button', { name: 'Use a recovery code' }))
    expect(screen.queryByRole('alert')).toBeNull()
  })

  it('rejects backslash-based external return URLs', async () => {
    const onSuccess = vi.fn()
    renderWithRouter(
      <LoginForm
        login={vi.fn().mockResolvedValue({ ok: true })}
        next="/\\evil.test"
        onSuccess={onSuccess}
      />,
    )

    fireEvent.change(await screen.findByLabelText(/email/i), {
      target: { value: 'o@example.test' },
    })
    fireEvent.change(screen.getByLabelText(/password/i), {
      target: { value: 'pw-123456789' },
    })
    fireEvent.click(screen.getByRole('button', { name: /sign in/i }))

    await waitFor(() => expect(onSuccess).toHaveBeenCalledWith('/'))
  })

  it('offers public signup only when signup is open', async () => {
    renderWithRouter(
      <LoginForm
        login={vi.fn()}
        next="/"
        onSuccess={vi.fn()}
        signup="open"
      />,
    )

    expect(await screen.findByRole('link', { name: 'Create an account' })).toHaveAttribute(
      'href',
      '/signup',
    )
  })

  it('does not offer public signup when signup is invite only', () => {
    renderWithRouter(
      <LoginForm
        login={vi.fn()}
        next="/"
        onSuccess={vi.fn()}
        signup="invite"
      />,
    )

    expect(screen.queryByRole('link', { name: 'Create an account' })).toBeNull()
  })
})
