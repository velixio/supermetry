import '@testing-library/jest-dom/vitest'

import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'

const { del, get, patch, post } = vi.hoisted(() => ({ del: vi.fn(), get: vi.fn(), patch: vi.fn(), post: vi.fn() }))
vi.mock('@/lib/api', () => ({ api: { DELETE: del, GET: get, PATCH: patch, POST: post } }))

import { FunnelsPage } from './FunnelsPage'

type Funnel = { id: number; name: string; steps: { type: string; match: string; value: string }[] }
type OnFunnel = { params: { path: { funnel_id: number } }; body: Funnel }
const step = (value: string) => ({ type: 'page', match: 'exact', value })
const ok = (data?: unknown) => ({ data, response: new Response(null, { status: 200 }) })
const failed = (detail: string) => ({ error: { title: 'Error', status: 500, detail }, response: new Response(null, { status: 500 }) })
let saved: Funnel[]

beforeEach(() => {
  saved = []
  get.mockReset().mockImplementation(async () => ok([...saved]))
  post.mockReset().mockImplementation(async (path: string, { body }: { body: Funnel }) => {
    if (path.endsWith('/query')) return ok({ count_by: 'sessions', steps: [] })
    const funnel = { ...body, id: saved.length + 1 }
    saved.push(funnel)
    return ok(funnel)
  })
  patch.mockReset().mockImplementation(async (_: string, { params, body }: OnFunnel) => {
    saved = saved.map((funnel) => funnel.id === params.path.funnel_id ? { ...funnel, ...body } : funnel)
    return ok(saved.find((funnel) => funnel.id === params.path.funnel_id))
  })
  del.mockReset().mockImplementation(async (_: string, { params }: OnFunnel) => {
    saved = saved.filter((funnel) => funnel.id !== params.path.funnel_id)
    return { response: new Response(null, { status: 204 }) }
  })
})
afterEach(cleanup)

function renderPage(funnelId?: number) {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false }, mutations: { retry: false } } })
  render(<QueryClientProvider client={client}><FunnelsPage funnelId={funnelId} siteId={7} dateRange={{ from: '2026-10-01', to: '2026-10-07' }} /></QueryClientProvider>)
  return client
}
const button = (name: string) => screen.getByRole('button', { name })
const value = (index: number, text: string) => fireEvent.change(document.getElementById(`funnel-step-${index}`)!, { target: { value: text } })

it('shows the first report before opening the saved steps for editing', async () => {
  saved = [{ id: 7, name: 'Checkout', steps: [step('/cart'), step('/paid')] }]
  renderPage()
  expect(await screen.findByRole('region', { name: 'Funnel results' })).toBeVisible()
  expect(button('Checkout')).toHaveAttribute('aria-pressed', 'true')
  expect(screen.queryByLabelText('Funnel name')).toBeNull()
  expect(screen.queryByRole('button', { name: 'Add step' })).toBeNull()
  fireEvent.click(button('Edit'))
  expect(screen.getByLabelText('Funnel name')).toHaveFocus()
  expect(screen.getByLabelText('Funnel name')).toHaveValue('Checkout')
  expect(document.getElementById('funnel-step-1')).toHaveValue('/paid')
  expect(button('Save changes')).toBeVisible()
})

it('changes the funnel it has just saved, and starts another one on request', async () => {
  renderPage()
  await screen.findByRole('button', { name: 'Save funnel' })
  fireEvent.change(screen.getByLabelText('Funnel name'), { target: { value: 'Checkout' } })
  value(0, '/cart')
  fireEvent.click(button('Add step'))
  value(1, '/paid')
  const save = button('Save funnel')
  fireEvent.click(save)
  await screen.findByRole('button', { name: 'Checkout' })
  // The same button: the form has not been drawn anew, so the focus is not lost.
  await waitFor(() => expect(save).toHaveTextContent('Save changes'))
  expect(save).toBeInTheDocument()
  await waitFor(() => expect(save).toBeEnabled())
  fireEvent.click(save)
  await waitFor(() => expect(patch).toHaveBeenCalledTimes(1))
  expect(saved).toHaveLength(1)

  fireEvent.click(button('New funnel'))
  expect(screen.getByLabelText('Funnel name')).toHaveFocus()
  expect(screen.getByLabelText('Funnel name')).toHaveValue('')
  expect(document.getElementById('funnel-step-0')).toHaveValue('')
  expect(button('Checkout')).toHaveAttribute('aria-pressed', 'false')
  expect(button('Save funnel')).toBeVisible()
})

it('deletes a funnel after a question that names it', async () => {
  saved = [{ id: 1, name: 'Checkout', steps: [step('/cart'), step('/paid')] }]
  renderPage()
  fireEvent.click(await screen.findByRole('button', { name: 'Checkout' }))
  fireEvent.click(button('Delete Checkout'))
  expect(await screen.findByRole('alertdialog', { name: 'Delete the funnel "Checkout"?' })).toHaveTextContent('Visits and events stay')
  expect(del).not.toHaveBeenCalled()
  fireEvent.click(button('Delete funnel'))
  await waitFor(() => expect(screen.queryByRole('button', { name: 'Checkout' })).not.toBeInTheDocument())
  expect(screen.getByLabelText('Funnel name')).toHaveValue('')
  await waitFor(() => expect(screen.getByRole('heading', { level: 1 })).toHaveFocus())
})

it('says when the funnels or a result cannot be loaded, instead of showing none', async () => {
  get.mockResolvedValueOnce(failed('The list is not available'))
  renderPage()
  expect(await screen.findByText('The list is not available')).toBeVisible()
  expect(screen.queryByText('No funnels yet')).not.toBeInTheDocument()
  saved = [{ id: 1, name: 'Checkout', steps: [step('/cart'), step('/paid')] }]
  fireEvent.click(button('Retry'))
  post.mockResolvedValueOnce(failed('The result is not available'))
  fireEvent.click(await screen.findByRole('button', { name: 'Checkout' }))
  expect(await screen.findByText('The result is not available')).toBeVisible()
  fireEvent.click(button('Retry'))
  await waitFor(() => expect(screen.queryByText('The result is not available')).not.toBeInTheDocument())
})

it('shows a missing bookmark without opening another report', async () => {
  saved = [{ id: 1, name: 'Checkout', steps: [step('/cart'), step('/paid')] }]
  renderPage(2)
  expect(await screen.findByText('This funnel no longer exists.')).toBeVisible()
  expect(button('Checkout')).toHaveAttribute('aria-pressed', 'false')
  expect(post).not.toHaveBeenCalled()
  fireEvent.click(button('Checkout'))
  expect(button('Edit')).toBeVisible()
})

it('keeps the steps and save target when the open funnel disappears', async () => {
  saved = [
    { id: 1, name: 'Checkout', steps: [step('/cart'), step('/paid')] },
    { id: 2, name: 'Signup', steps: [step('/join'), step('/done')] },
  ]
  const client = renderPage(2)
  fireEvent.click(await screen.findByRole('button', { name: 'Edit' }))
  value(1, '/thanks')
  saved.pop()
  await client.refetchQueries({ queryKey: ['funnels', 7] })
  expect(await screen.findByText('This funnel no longer exists.')).toBeVisible()
  expect(document.getElementById('funnel-step-1')).toHaveValue('/thanks')
  expect(button('Save changes')).toBeDisabled()
  fireEvent.click(button('New funnel'))
  expect(screen.getByLabelText('Funnel name')).toHaveValue('')
})

it('keeps the first draft separate from a funnel added during a refresh', async () => {
  const client = renderPage()
  fireEvent.change(await screen.findByLabelText('Funnel name'), { target: { value: 'Draft' } })
  value(0, '/start')
  saved.push({ id: 1, name: 'Checkout', steps: [step('/cart'), step('/paid')] })
  await client.refetchQueries({ queryKey: ['funnels', 7] })
  expect(await screen.findByRole('button', { name: 'Checkout' })).toHaveAttribute('aria-pressed', 'false')
  expect(screen.getByLabelText('Funnel name')).toHaveValue('Draft')
  expect(document.getElementById('funnel-step-0')).toHaveValue('/start')
  expect(button('Save funnel')).toBeEnabled()
})

it('allows creating a replacement when the missing funnel was the last one', async () => {
  renderPage(2)
  expect(await screen.findByText('This funnel no longer exists.')).toBeVisible()
  fireEvent.click(button('Create funnel'))
  expect(screen.getByLabelText('Funnel name')).toHaveFocus()
  expect(button('Save funnel')).toBeVisible()
})
