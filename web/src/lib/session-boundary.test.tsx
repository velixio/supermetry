import '@testing-library/jest-dom/vitest'
import { act, cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { QueryClient } from '@tanstack/react-query'
import { afterEach, describe, expect, it, vi } from 'vitest'
import { Dialog, DialogContent, DialogTitle } from '@/components/ui/dialog'
import { createSessionLifecycle, SessionBoundary, watchSessionChanges } from './session-lifecycle'

afterEach(cleanup)
it('unmounts private content, shows honest failure and supports retry', async () => {
  const fetch = vi.fn<typeof globalThis.fetch>()
    .mockRejectedValueOnce(new Error('offline'))
    .mockResolvedValueOnce(new Response(null, { status: 204 }))
  const session = createSessionLifecycle({ client: new QueryClient(), fetch, origin: window.location.origin, cookie: () => '', replace: vi.fn(), broadcast: vi.fn() })
  render(<SessionBoundary session={session}><div>Private account data</div></SessionBoundary>)
  expect(screen.getByText('Private account data')).toBeInTheDocument()
  await act(() => session.requestLogout())
  expect(screen.queryByText('Private account data')).not.toBeInTheDocument()
  expect(screen.getByRole('heading', { name: 'Log out could not be confirmed' })).toBeInTheDocument()
  await act(async () => { fireEvent.click(screen.getByRole('button', { name: 'Retry log out' })) })
  expect(fetch).toHaveBeenCalledTimes(2)
  expect(screen.getByRole('heading', { name: 'Logging out…' })).toBeInTheDocument()
})
it('returns to a fresh app after failed logout', async () => {
  const session = createSessionLifecycle({ client: new QueryClient(), fetch: vi.fn().mockRejectedValue(new Error('offline')), origin: window.location.origin, cookie: () => '', replace: vi.fn(), broadcast: vi.fn() })
  render(<SessionBoundary session={session}><div>Private account data</div></SessionBoundary>)
  await act(() => session.requestLogout())
  fireEvent.click(screen.getByRole('button', { name: 'Return to app' }))
  expect(screen.getByText('Private account data')).toBeInTheDocument()
})
describe('while the page asks who signed in', () => {
  const me = (id: number) => Response.json({ user: { id } })
  async function open(children: React.ReactNode) {
    const jar = { cookie: 'supermetry_csrf=first' }
    const fetch = vi.fn<typeof globalThis.fetch>().mockResolvedValueOnce(me(1))
    const replace = vi.fn()
    const session = createSessionLifecycle({ client: new QueryClient(), fetch, origin: window.location.origin, cookie: () => jar.cookie, replace, broadcast: vi.fn() })
    await session.fetch('/api/private/me')
    let answer!: (response: Response) => void
    fetch.mockReturnValueOnce(new Promise((resolve) => { answer = resolve }))
    const view = render(<SessionBoundary session={session}>{children}</SessionBoundary>)
    const ask = () => act(async () => { jar.cookie = 'supermetry_csrf=second'; session.checkSession() })
    return { ...view, replace, ask, answer: (id: number) => act(async () => answer(me(id))) }
  }
  const cover = () => document.querySelector('[data-slot=session-cover]')

  it('covers it, keeps what is typed, and gives the focus back', async () => {
    const onBlur = vi.fn()
    const { container, ask, answer } = await open(<input aria-label="Name" onBlur={onBlur} />)
    const input = screen.getByLabelText<HTMLInputElement>('Name')
    fireEvent.change(input, { target: { value: 'typed' } })
    input.focus()
    await ask()
    expect(cover()).toBeInTheDocument()
    expect(cover()).not.toHaveAttribute('inert')
    expect(container).toHaveAttribute('inert')
    expect(input).not.toHaveFocus()
    // The usual quick case says nothing.
    expect(screen.getByRole('status')).toBeEmptyDOMElement()
    await waitFor(() => expect(screen.getByRole('status')).toHaveTextContent('Checking who is signed in…'))
    await answer(1)
    expect(cover()).toBeNull()
    expect(container).not.toHaveAttribute('inert')
    expect(screen.getByLabelText('Name')).toBe(input)
    expect(input).toHaveValue('typed')
    expect(input).toHaveFocus()
    expect(onBlur).not.toHaveBeenCalled()
  })
  it('covers an open dialog too, which stays open at Escape and at a press on the cover', async () => {
    const { ask, answer } = await open(<Dialog defaultOpen><DialogContent><DialogTitle>Edit</DialogTitle><input aria-label="Name" /></DialogContent></Dialog>)
    fireEvent.change(screen.getByLabelText('Name'), { target: { value: 'typed' } })
    await ask()
    expect(screen.getByRole('dialog', { hidden: true }).closest('[inert]')).not.toBeNull()
    fireEvent.keyDown(document.body, { key: 'Escape' })
    fireEvent.pointerDown(cover()!)
    fireEvent.click(cover()!)
    const added = document.body.appendChild(document.createElement('div'))
    await waitFor(() => expect(added).toHaveAttribute('inert'))
    await answer(1)
    expect(added).not.toHaveAttribute('inert')
    added.remove()
    expect(screen.getByRole('dialog')).toBeInTheDocument()
    expect(screen.getByLabelText('Name')).toHaveValue('typed')
    fireEvent.keyDown(document.body, { key: 'Escape' })
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull())
  })
  it('never shows it again when somebody else signed in', async () => {
    const { ask, answer, replace } = await open(<div>Private account data</div>)
    await ask()
    await answer(2)
    expect(screen.queryByText('Private account data')).toBeNull()
    expect(replace).toHaveBeenCalledExactlyOnceWith('/login')
  })
})
it('watches cross-tab and bfcache events without reacting to theme preferences', () => {
  const changed = vi.fn()
  const channel = new EventTarget() as BroadcastChannel
  const stop = watchSessionChanges(window, changed, channel)
  window.dispatchEvent(new StorageEvent('storage', { key: 'supermetry-theme', newValue: 'dark' }))
  window.dispatchEvent(new PageTransitionEvent('pageshow', { persisted: false }))
  expect(changed).not.toHaveBeenCalled()
  window.dispatchEvent(new StorageEvent('storage', { key: 'supermetry-session-change', newValue: 'unique-id' }))
  channel.dispatchEvent(new MessageEvent('message', { data: 'changed' }))
  window.dispatchEvent(new PageTransitionEvent('pageshow', { persisted: true }))
  expect(changed).toHaveBeenCalledTimes(3)
  stop()
  channel.dispatchEvent(new MessageEvent('message', { data: 'changed' }))
  expect(changed).toHaveBeenCalledTimes(3)
})
