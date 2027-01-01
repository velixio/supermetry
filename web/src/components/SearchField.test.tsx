import '@testing-library/jest-dom/vitest'
import { act, cleanup, fireEvent, render, screen } from '@testing-library/react'
import { afterEach, expect, it, vi } from 'vitest'

import { SearchField } from './SearchField'

afterEach(() => {
  cleanup()
  vi.useRealTimers()
})

function open(value: string) {
  const onSearch = vi.fn()
  const field = (next: string) => <SearchField label="Search" placeholder="Search" value={next} onSearch={onSearch} />
  const view = render(field(value))
  const input = screen.getByRole('searchbox')
  const type = (text: string) => fireEvent.input(input, { target: { value: text } })
  return {
    input,
    onSearch,
    type,
    submit: (text: string) => { type(text); fireEvent.click(screen.getByRole('button')) },
    arrive: (next: string) => view.rerender(field(next)),
  }
}

it('keeps what is typed while a cleared search is still on its way, also after leaving the field', () => {
  const page = open('signup')
  page.input.focus()
  page.type('')
  expect(page.onSearch).toHaveBeenCalledWith('')
  page.type('pur')
  page.input.blur()
  page.arrive('')
  expect(page.input).toHaveValue('pur')
})

it('follows a search changed elsewhere, also over text that was not sent', () => {
  const page = open('signup')
  page.input.focus()
  page.type('draft')
  page.arrive('purchase')
  expect(page.input).toHaveValue('purchase')
  page.arrive('')
  expect(page.input).toHaveValue('')
})

it('clears a search that is still on its way and does not bring it back', () => {
  const page = open('')
  page.submit('signup')
  page.type('')
  expect(page.onSearch.mock.calls).toEqual([['signup'], ['']])
  page.arrive('signup')
  expect(page.input).toHaveValue('')
  page.arrive('')
  expect(page.input).toHaveValue('')
})

it('keeps what is typed while two searches come back, then follows the address again', () => {
  const page = open('')
  page.submit('signup')
  page.submit('purchase')
  page.type('purchases')
  page.arrive('signup')
  page.arrive('purchase')
  expect(page.input).toHaveValue('purchases')
  page.arrive('signup')
  expect(page.input).toHaveValue('signup')
})

it('forgets skipped searches when the last one arrives', () => {
  const page = open('')
  for (const text of ['signup', 'purchase', 'signup']) page.submit(text)
  page.arrive('signup')
  page.arrive('purchase')
  expect(page.input).toHaveValue('purchase')
})

it('shows the address when the last search never changed it', () => {
  vi.useFakeTimers()
  const page = open('')
  page.submit('signup')
  page.type('')
  page.arrive('signup')
  act(() => { vi.advanceTimersByTime(1_000) })
  expect(page.input).toHaveValue('signup')
})
