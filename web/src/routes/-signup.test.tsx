import '@testing-library/jest-dom/vitest'

import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import {
  createMemoryHistory,
  createRootRoute,
  createRouter,
  RouterProvider,
} from '@tanstack/react-router'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'
import type { ReactNode } from 'react'

import { queryClient as appQueryClient } from '@/lib/queryClient'

import { SignupPageContent } from '@/features/auth/SignupPageContent'
import { en } from '@/messages/en'
import { routePagesAuth } from '@/messages/routePagesAuth'
import { routeTree } from '../routeTree.gen'

afterEach(() => {
  cleanup()
  vi.unstubAllGlobals()
})
beforeEach(() => {
  window.scrollTo = vi.fn()
})

function renderWithRouter(children: ReactNode) {
  const rootRoute = createRootRoute({
    component: () => children,
  })
  const router = createRouter({
    routeTree: rootRoute,
    history: createMemoryHistory({ initialEntries: ['/'] }),
  })
  return render(<RouterProvider router={router} />)
}

describe('signup page', () => {
  it('shows a login link when public signup is invite only', async () => {
    renderWithRouter(
      <SignupPageContent
        signup="invite"
        submit={vi.fn()}
        onSuccess={vi.fn()}
      />,
    )

    expect(await screen.findByText(/signups are invite-only/i)).toBeVisible()
    expect(screen.getByRole('main')).toHaveClass('dark', 'bg-background', 'text-foreground')
    expect(screen.getByRole('link', { name: /sign in/i })).toHaveAttribute('href', '/login')
  })

  it('submits the public signup form and redirects to onboarding', async () => {
    const submit = vi.fn().mockResolvedValue({ ok: true })
    const onSuccess = vi.fn()
    renderWithRouter(
      <SignupPageContent
        signup="open"
        submit={submit}
        onSuccess={onSuccess}
      />,
    )

    fireEvent.change(await screen.findByLabelText('Name'), { target: { value: 'Owner' } })
    fireEvent.change(screen.getByLabelText('Email'), { target: { value: 'owner@example.test' } })
    fireEvent.change(screen.getByLabelText('Password'), { target: { value: 'pw-123456789' } })
    fireEvent.change(screen.getByLabelText('Organization name'), { target: { value: 'Acme' } })
    fireEvent.click(screen.getByRole('button', { name: 'Create account' }))

    await waitFor(() => expect(onSuccess).toHaveBeenCalledWith('/'))
    expect(submit).toHaveBeenCalledWith({
      email: 'owner@example.test',
      name: 'Owner',
      password: 'pw-123456789',
      org_name: 'Acme',
    })
  })

  it('shows the password policy and its server rejection clearly', async () => {
    renderWithRouter(
      <SignupPageContent
        signup="open"
        submit={vi.fn().mockResolvedValue({ ok: false, type: 'password-policy' })}
        onSuccess={vi.fn()}
      />,
    )

    const password = await screen.findByLabelText('Password')
    expect(password).toHaveAttribute('minlength', '6')
    expect(screen.getByText(en.auth.passwordPolicy)).toBeVisible()

    fireEvent.change(screen.getByLabelText('Name'), { target: { value: 'Owner' } })
    fireEvent.change(screen.getByLabelText('Email'), { target: { value: 'owner@example.test' } })
    fireEvent.change(password, { target: { value: 'password123' } })
    fireEvent.change(screen.getByLabelText('Organization name'), { target: { value: 'Acme' } })
    fireEvent.submit(password.closest('form')!)

		await waitFor(() => expect(screen.getAllByText(en.auth.passwordPolicy)).toHaveLength(2))
  })

  it('points to the setup link when the server has no account yet', async () => {
    renderWithRouter(
      <SignupPageContent
        signup="open"
        submit={vi.fn().mockResolvedValue({ ok: false, type: 'https://supermetry.com/problems/setup-required' })}
        onSuccess={vi.fn()}
      />,
    )

    fireEvent.submit((await screen.findByRole('button', { name: 'Create account' })).closest('form')!)
    expect(await screen.findByText(routePagesAuth.setupHelp.signupNote)).toBeVisible()
  })

  it('clears the previous account cache before navigating after signup', async () => {
    appQueryClient.setQueryData(['previous-account-private-data'], { id: 'old' })
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const request = input instanceof Request ? input : new Request(input, init)
      const path = new URL(request.url).pathname
      if (path === '/api/private/auth/config') {
        return new Response('{"signup":"open","setup_required":false}', {
          status: 200,
          headers: { 'Content-Type': 'application/json' },
        })
      }
      if (path === '/api/private/auth/signup') {
        return new Response('{"authenticated":true}', {
          status: 201,
          headers: { 'Content-Type': 'application/json' },
        })
      }
      if (path === '/api/private/me') {
        return new Response(
          '{"user":{"id":1,"name":"Owner","email":"owner@example.test"},"memberships":[{"org":{"id":1,"name":"Acme","slug":"acme"},"role":"owner","sites":[]}]}',
          { status: 200, headers: { 'Content-Type': 'application/json' } },
        )
      }
      throw new Error(`Unexpected request: ${request.method} ${path}`)
    })
    vi.stubGlobal('fetch', fetchMock)
    const router = createRouter({
      routeTree,
      history: createMemoryHistory({ initialEntries: ['/signup'] }),
    })
    const queryClient = new QueryClient({
      defaultOptions: { queries: { retry: false } },
    })
    render(
      <QueryClientProvider client={queryClient}>
        <RouterProvider router={router} />
      </QueryClientProvider>,
    )

    fireEvent.change(await screen.findByLabelText('Name'), { target: { value: 'Owner' } })
    fireEvent.change(screen.getByLabelText('Email'), { target: { value: 'owner@example.test' } })
    fireEvent.change(screen.getByLabelText('Password'), { target: { value: 'pw-123456789' } })
    fireEvent.change(screen.getByLabelText('Organization name'), { target: { value: 'Acme' } })
    fireEvent.click(screen.getByRole('button', { name: 'Create account' }))

    await waitFor(() => expect(router.state.location.pathname).toBe('/'))
    expect(appQueryClient.getQueryData(['previous-account-private-data'])).toBeUndefined()
  })
})
