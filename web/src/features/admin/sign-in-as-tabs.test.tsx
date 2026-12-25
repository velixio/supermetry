import '@testing-library/jest-dom/vitest'

import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { act, cleanup, fireEvent, render, screen, waitFor, within } from '@testing-library/react'
import type { ReactNode } from 'react'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'

const loadPage = vi.hoisted(() => vi.fn())
vi.mock('@tanstack/react-router', () => ({ Link: ({ children }: { children?: ReactNode }) => <a href="#">{children}</a> }))
vi.mock('@/lib/returnFocus', async (original) => ({ ...await original<typeof import('@/lib/returnFocus')>(), loadPage }))

import { ImpersonationBanner } from '@/components/ImpersonationBanner'
import { createApi } from '@/lib/api'
import type { Me } from '@/lib/me'
import { createSessionLifecycle, installSessionLifecycle, resetAfterLogin, SessionBoundary, watchSessionChanges } from '@/lib/session-lifecycle'

import { AdminUsersPage } from './AdminUsersPage'

const admin = { id: 1, email: 'root@example.test', name: 'Root' }
const cara = { id: 3, email: 'cara@example.test', name: 'Cara' }

/** One browser and its server: all tabs share the cookies, so the last sign-in counts for every request. */
let signedIn: typeof admin | undefined
let saved: { by?: string; name: string }[] = []
let slow: ((answer: Response) => void) | undefined
let letIn: Promise<void> | undefined
let patchArrives: Promise<void> | undefined

const sign = (user: typeof admin | undefined) => {
  signedIn = user
  document.cookie = user ? `supermetry_csrf=token-${user.id}; path=/` : 'supermetry_csrf=; path=/; max-age=0'
}
const json = (body: unknown) => new Response(JSON.stringify(body), { headers: { 'Content-Type': 'application/json' } })
const server = vi.fn<typeof globalThis.fetch>(async (input, init) => {
  const request = new Request(input instanceof Request ? input : new URL(String(input), window.location.origin), init)
  const { pathname } = new URL(request.url)
  if (pathname === '/api/private/slow') return new Promise((resolve) => { slow = resolve })
  if (pathname === '/api/private/auth/logout') { sign(undefined); return new Response(null, { status: 204 }) }
  if (pathname.endsWith('/impersonate')) {
    await letIn
    sign(cara)
    return new Response(null, { status: 204 })
  }
  if (pathname.startsWith('/api/private/admin/users')) {
    return json({ data: [admin, cara].map((user) => ({ ...user, instance_admin: user === admin, disabled: false, password_reset_required: false, totp_enabled: false, created_at: '2026-10-01T00:00:00Z', memberships: [] })) })
  }
  if (request.method === 'PATCH') {
    // The request left the browser with the cookie and the token of its session.
    const sender = signedIn
    await patchArrives
    if (request.headers.get('X-CSRF-Token') !== `token-${sender?.id}`) return new Response(null, { status: 403 })
    saved.push({ by: sender?.email, name: (await request.json() as { name: string }).name })
  }
  return json({ user: signedIn })
})

/** Another tab of the same browser, with the page of a person, a half filled form and a live stream. */
async function otherTab(user: typeof admin, { asleep = false } = {}) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
  client.setQueryData(['me'], { user })
  const left = vi.fn()
  const session = createSessionLifecycle({ client, fetch: server, origin: window.location.origin, cookie: () => document.cookie, replace: left, broadcast: vi.fn() })
  const channel = new BroadcastChannel('supermetry-session-change')
  // A browser keeps the messages for a tab that is asleep, and hands them over before anything the person does there.
  let kept: (() => void)[] | undefined = asleep ? [] : undefined
  const changed = () => { act(() => session.sessionReplaced()) }
  const unwatch = watchSessionChanges(window, () => { if (kept) kept.push(changed); else changed() }, channel,
    () => { act(() => { session.checkSession() }) }, undefined, () => { act(() => session.sessionChanged()) })
  // The page has loaded its account, so it knows whose session it shows.
  await session.fetch('/api/private/me')
  const streamEnded = vi.fn()
  session.registerPrivateTask(streamEnded)
  const api = createApi({ fetch: session.fetch, onUnauthorized: null })
  const view = render(<SessionBoundary session={session}><p>{`Page of ${user.email}`}</p><input aria-label="Name of the other tab" defaultValue="Half a na" /></SessionBoundary>)
  close.push(() => { unwatch(); channel.close(); view.unmount() })
  return {
    client, left, streamEnded, session,
    wake: () => { const messages = kept ?? []; kept = undefined; messages.forEach((message) => message()) },
    save: () => api.PATCH('/api/private/me' as never, { body: { name: 'Half a name' } } as never) as Promise<unknown>,
    form: () => screen.queryByLabelText('Name of the other tab'),
  }
}

const close: (() => void)[] = []
beforeEach(() => {
  vi.stubGlobal('fetch', server)
  installSessionLifecycle()
  saved = []
  slow = letIn = patchArrives = undefined
  sign(admin)
  resetAfterLogin()
  loadPage.mockReset()
})
afterEach(() => { close.splice(0).forEach((end) => end()); cleanup() })

const usersPage = () => render(<QueryClientProvider client={new QueryClient()}><AdminUsersPage currentUserId={1} /></QueryClientProvider>)
async function signInAsCara() {
  fireEvent.click(await screen.findByRole('button', { name: 'Sign in as user: cara@example.test' }))
  const dialog = await screen.findByRole('dialog')
  fireEvent.change(within(dialog).getByLabelText('Your password'), { target: { value: 'admin-password' } })
  fireEvent.click(within(dialog).getByRole('button', { name: 'Sign in as user' }))
}
/** Long enough for a message to the other tabs. */
const settle = () => act(() => new Promise((resolve) => setTimeout(resolve, 50)))

it('other tabs leave when the administrator signs in as a user', async () => {
  const other = await otherTab(admin)
  const running = other.session.fetch('/api/private/slow').then((response) => response.json())
  running.catch(() => undefined)
  usersPage()
  await signInAsCara()
  await waitFor(() => expect(loadPage).toHaveBeenCalledWith('/app'))
  await settle()

  expect.soft(other.client.getQueryData(['me']), 'cached queries').toBeUndefined()
  expect.soft(other.form(), 'open form').toBeNull()
  expect.soft(other.streamEnded, 'live stream').toHaveBeenCalledOnce()
  await other.save().catch(() => undefined)
  expect.soft(saved, 'a save from the old page').toEqual([])
  slow!(json({ user: admin }))
  await expect.soft(running, 'an answer that comes late').rejects.toMatchObject({ name: 'AbortError' })
  expect.soft(other.left, 'the page').toHaveBeenCalledExactlyOnceWith('/login')
})

it('other tabs leave also when the list of users is gone before the answer', async () => {
  const other = await otherTab(admin)
  let open = () => {}
  letIn = new Promise((resolve) => { open = resolve })
  const page = usersPage()
  await signInAsCara()
  page.unmount()
  open()
  await waitFor(() => expect(other.left).toHaveBeenCalledExactlyOnceWith('/login'))
  expect(loadPage).toHaveBeenCalledWith('/app')
})

it('a tab that was asleep with an open form leaves when it wakes, and sends nothing', async () => {
  const other = await otherTab(admin, { asleep: true })
  usersPage()
  await signInAsCara()
  await waitFor(() => expect(loadPage).toHaveBeenCalled())
  await settle()
  expect(other.form()).toBeInTheDocument()
  other.wake()
  expect(other.session.getCovered()).toBe(true)
  await expect(other.save()).rejects.toMatchObject({ name: 'AbortError' })
  expect(other.form()).toBeNull()
  expect(other.client.getQueryData(['me'])).toBeUndefined()
  expect(other.left).toHaveBeenCalledExactlyOnceWith('/login')
  expect(saved).toEqual([])
})

it.each(['a save', 'a look at the tab'])('a tab that never hears of the change finds out by itself: %s', async (how) => {
  const other = await otherTab(admin, { asleep: true })
  usersPage()
  await signInAsCara()
  await waitFor(() => expect(loadPage).toHaveBeenCalled())
  await settle()
  expect(other.left).not.toHaveBeenCalled()
  if (how === 'a save') await expect(other.save()).rejects.toMatchObject({ name: 'AbortError' })
  else act(() => { window.dispatchEvent(new Event('focus')) })
  await waitFor(() => expect(other.left).toHaveBeenCalledExactlyOnceWith('/login'))
  expect(other.form()).toBeNull()
  expect(other.client.getQueryData(['me'])).toBeUndefined()
  expect(saved).toEqual([])
})

it('a page that the browser had put aside leaves when it is shown again', async () => {
  const other = await otherTab(admin)
  act(() => { window.dispatchEvent(new PageTransitionEvent('pageshow', { persisted: true })) })
  expect(other.left).toHaveBeenCalledExactlyOnceWith('/login')
  expect(other.form()).toBeNull()
})

it('a save that is under way during the change stays with the administrator, and its answer changes nothing', async () => {
  const other = await otherTab(admin)
  let arrive = () => {}
  patchArrives = new Promise((resolve) => { arrive = resolve })
  usersPage()
  const answered = vi.fn()
  const save = other.save().then(answered)
  save.catch(() => undefined)
  await settle()
  await signInAsCara()
  await waitFor(() => expect(other.left).toHaveBeenCalledExactlyOnceWith('/login'))
  arrive()
  await expect(save).rejects.toMatchObject({ name: 'AbortError' })
  expect(answered).not.toHaveBeenCalled()
  expect(saved).toEqual([{ by: admin.email, name: 'Half a name' }])
  expect(other.client.getQueryData(['me'])).toBeUndefined()
})

it('other tabs stay when the sign-in is refused', async () => {
  const other = await otherTab(admin)
  usersPage()
  await screen.findByRole('button', { name: 'Sign in as user: cara@example.test' })
  const answer = server.getMockImplementation()!
  server.mockImplementation((input, init) => String(input instanceof Request ? input.url : input).endsWith('/impersonate') ? Promise.resolve(new Response(null, { status: 403 })) : answer(input, init))
  try {
    await signInAsCara()
    await settle()
  } finally { server.mockImplementation(answer) }
  expect(loadPage).not.toHaveBeenCalled()
  expect(other.left).not.toHaveBeenCalled()
  expect(other.form()).toBeInTheDocument()
})

it('other tabs leave when the administrator returns to the own account', async () => {
  sign(cara)
  const other = await otherTab(cara)
  render(<ImpersonationBanner me={{ user: cara, memberships: [], impersonated_by_email: admin.email } as unknown as Me} />)
  fireEvent.click(screen.getByRole('button', { name: /End/ }))
  await waitFor(() => expect(other.left).toHaveBeenCalledExactlyOnceWith('/login'))
  expect(other.client.getQueryData(['me'])).toBeUndefined()
  expect(other.form()).toBeNull()
  expect(other.streamEnded).toHaveBeenCalledOnce()
  sign(admin)
  await other.save().catch(() => undefined)
  expect(saved).toEqual([])
})
