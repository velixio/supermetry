import '@testing-library/jest-dom/vitest'

import { QueryClient, QueryClientProvider, useInfiniteQuery } from '@tanstack/react-query'
import { act, cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'

import { useLoadMore } from './useLoadMore'

type Page = { rows: string[]; next: string | null }
const load = vi.fn<(cursor: string) => Promise<Page>>()
let client: QueryClient

function List() {
  const pages = useInfiniteQuery({
    queryKey: ['rows'], initialPageParam: '', queryFn: ({ pageParam }) => load(pageParam), getNextPageParam: (last) => last.next ?? undefined,
  })
  const rows = pages.data?.pages.flatMap((page) => page.rows) ?? []
  const { list, loadMore } = useLoadMore<HTMLUListElement>(pages, rows.length, '')
  return (
    <main>
      <h1>Rows</h1>
      <input aria-label="Filter" />
      <ul ref={list}>{rows.map((row) => <li key={row} tabIndex={-1}>{row}</li>)}</ul>
      {pages.hasNextPage ? <button aria-disabled={pages.isFetchingNextPage} onClick={() => void loadMore()}>More</button> : null}
    </main>
  )
}

/** An answer that arrives when the test says so. */
function held() {
  let resolve!: (page: Page) => void
  let reject!: (error: Error) => void
  load.mockReturnValueOnce(new Promise((ok, no) => { resolve = ok; reject = no }))
  return { resolve, reject }
}
async function start(first: Page) {
  load.mockResolvedValueOnce(first)
  render(<QueryClientProvider client={client}><List /></QueryClientProvider>)
  return screen.findByRole('button', { name: 'More' })
}
function press(button: HTMLElement) {
  button.focus()
  fireEvent.click(button)
}

beforeEach(() => {
  load.mockReset()
  client = new QueryClient({ defaultOptions: { queries: { retry: false } } })
})
afterEach(cleanup)

it('leaves the focus where the person has moved it while the page loads', async () => {
  const button = await start({ rows: ['a'], next: 'x' })
  const next = held()
  press(button)
  screen.getByLabelText('Filter').focus()
  await act(async () => next.resolve({ rows: ['b'], next: null }))
  expect(await screen.findByText('b')).toBeVisible()
  expect(screen.getByLabelText('Filter')).toHaveFocus()
})

it('moves the focus also in a browser that does not focus a pressed button', async () => {
  const button = await start({ rows: ['a'], next: 'x' })
  load.mockResolvedValueOnce({ rows: ['b'], next: 'y' })
  fireEvent.click(button)
  await waitFor(() => expect(screen.getByText('b')).toHaveFocus())
})

it.each(['succeeds', 'fails'])('keeps the focus on the button when a refresh replaces the load and %s', async (how) => {
  const button = await start({ rows: ['a'], next: 'x' })
  held()
  press(button)
  await waitFor(() => expect(button).toHaveAttribute('aria-disabled', 'true'))
  const refresh = held()
  act(() => { void client.invalidateQueries({ queryKey: ['rows'] }) })
  await waitFor(() => expect(load).toHaveBeenCalledTimes(3))
  await act(async () => { if (how === 'fails') refresh.reject(new Error('down')); else refresh.resolve({ rows: ['a'], next: 'x' }) })
  await waitFor(() => expect(button).toHaveAttribute('aria-disabled', 'false'))
  await waitFor(() => expect(client.isFetching()).toBe(0))
  expect(button).toHaveFocus()
})

it('keeps the focus on the button when a page is empty but another one follows', async () => {
  const button = await start({ rows: ['a'], next: 'x' })
  load.mockResolvedValueOnce({ rows: [], next: 'y' }).mockResolvedValueOnce({ rows: ['b'], next: null })
  press(button)
  await waitFor(() => expect(load).toHaveBeenCalledTimes(2))
  await waitFor(() => expect(button).toHaveAttribute('aria-disabled', 'false'))
  expect(button).toHaveFocus()
  press(button)
  await waitFor(() => expect(screen.getByText('b')).toHaveFocus())
})

it('moves the focus to the title of the page when there is no row at all', async () => {
  const button = await start({ rows: [], next: 'x' })
  load.mockResolvedValueOnce({ rows: [], next: null })
  press(button)
  await waitFor(() => expect(screen.getByRole('heading', { name: 'Rows' })).toHaveFocus())
})
