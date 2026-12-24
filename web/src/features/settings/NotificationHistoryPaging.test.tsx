import '@testing-library/jest-dom/vitest'

import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { act, cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'

const privateRequest = vi.hoisted(() => vi.fn())
vi.mock('./privateApi', () => ({ privateRequest }))
vi.mock('@/features/apps/alerts/IncidentList', () => ({ IncidentList: () => null, useIncidents: () => ({ data: undefined }) }))

import { NotificationHistoryPage } from './NotificationHistoryPage'
import { historyKeys, type HistoryFilters } from './notificationHistoryApi'

const at = '2026-10-12T10:00:00Z'
const answer = (ids: number[], next: string | null) => ({
  data: ids.map((id) => ({ id, alert_id: 8, site_id: 4, channel_id: 2, channel_kind: 'email', channel_name: `Row ${id}`, status: 'succeeded', attempts: 1, fired_at: at, created_at: at, updated_at: at })),
  next_cursor: next,
})
const row = (id: number) => screen.getByText(`Row ${id}`).closest('li')
const more = () => screen.findByRole('button', { name: 'Load more' })

let client: QueryClient
const page = (filters: HistoryFilters = {}) => (
  <QueryClientProvider client={client}><NotificationHistoryPage timezone="UTC" siteId={4} orgId={3} filters={filters} onFilters={() => undefined} /></QueryClientProvider>
)
async function press() {
  const button = await more()
  button.focus()
  fireEvent.click(button)
  return button
}
/** An answer that arrives when the test says so. */
function held() {
  let resolve!: (value: unknown) => void
  let reject!: (error: Error) => void
  privateRequest.mockReturnValueOnce(new Promise((ok, no) => { resolve = ok; reject = no }))
  return { resolve, reject }
}

beforeEach(() => {
  privateRequest.mockReset()
  client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
})
afterEach(cleanup)

it('moves the focus to the first new row, on a middle page and on the last one', async () => {
  privateRequest.mockResolvedValueOnce(answer([9, 8], 'a')).mockResolvedValueOnce(answer([7, 6], 'b')).mockResolvedValueOnce(answer([5], null))
  render(page())
  await press()
  await waitFor(() => expect(row(7)).toHaveFocus())
  await press()
  await waitFor(() => expect(row(5)).toHaveFocus())
  expect(screen.queryByRole('button', { name: 'Load more' })).toBeNull()
})

it('moves the focus to the last row when no older one is left', async () => {
  privateRequest.mockResolvedValueOnce(answer([9, 8], 'a')).mockResolvedValueOnce(answer([], null))
  render(page())
  await press()
  await waitFor(() => expect(row(8)).toHaveFocus())
})

it('keeps the focus on the button while a page loads, and asks only once', async () => {
  privateRequest.mockResolvedValueOnce(answer([9], 'a'))
  render(page())
  await more()
  const next = held()
  const button = await press()
  await waitFor(() => expect(button).toHaveAttribute('aria-disabled', 'true'))
  expect(button).toHaveTextContent('Loading…')
  expect(button).toHaveFocus()
  fireEvent.click(button)
  await act(async () => next.resolve(answer([8], null)))
  await waitFor(() => expect(row(8)).toHaveFocus())
  expect(privateRequest).toHaveBeenCalledTimes(2)
})

it('shows an error next to the button, which keeps the focus, until a new try runs', async () => {
  privateRequest.mockResolvedValueOnce(answer([9], 'a')).mockRejectedValueOnce(new Error('no connection'))
  render(page())
  const button = await press()
  const alert = await screen.findByRole('alert')
  expect(alert).toHaveTextContent('no connection')
  expect(alert.parentElement).toContainElement(button)
  expect(button).toHaveFocus()
  expect(row(9)).toBeVisible()

  const next = held()
  fireEvent.click(button)
  await waitFor(() => expect(screen.queryByRole('alert')).toBeNull())
  await act(async () => next.reject(new Error('no connection')))
  expect(await screen.findByRole('alert')).toHaveTextContent('no connection')
  expect(button).toHaveFocus()
})

it('leaves the error next to the button during a refresh, and removes it after one', async () => {
  privateRequest.mockResolvedValueOnce(answer([9], 'a')).mockRejectedValueOnce(new Error('no connection'))
  render(page())
  const button = await press()
  await screen.findByRole('alert')
  const refresh = held()
  act(() => { void client.invalidateQueries({ queryKey: historyKeys.site(4) }) })
  await waitFor(() => expect(client.isFetching()).toBe(1))
  expect(screen.getByRole('alert').parentElement).toContainElement(button)
  await act(async () => refresh.resolve(answer([9], 'a')))
  await waitFor(() => expect(screen.queryByRole('alert')).toBeNull())
})

it('shows the error of a refresh above the list', async () => {
  privateRequest.mockResolvedValueOnce(answer([9], 'a')).mockRejectedValueOnce(new Error('refresh failed'))
  render(page())
  const button = await more()
  await act(async () => { await client.invalidateQueries({ queryKey: historyKeys.site(4) }) })
  const alert = await screen.findByRole('alert')
  expect(alert).toHaveTextContent('refresh failed')
  expect(alert.parentElement).not.toBe(button.parentElement)
})

it('does not move the focus when the filters change while a page loads', async () => {
  privateRequest.mockResolvedValueOnce(answer([9], 'a'))
  const { rerender } = render(page())
  await more()
  const next = held()
  await press()
  privateRequest.mockResolvedValueOnce(answer([3, 2], null))
  rerender(page({ status: 'succeeded' }))
  await screen.findByText('Row 3')
  await act(async () => next.resolve(answer([8], null)))
  expect(row(3)).not.toHaveFocus()
  expect(row(2)).not.toHaveFocus()
})
