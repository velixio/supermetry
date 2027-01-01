import '@testing-library/jest-dom/vitest'
import { cleanup, fireEvent, render, screen } from '@testing-library/react'
import { afterEach, expect, it, vi } from 'vitest'

import { SearchField } from './SearchField'

afterEach(cleanup)

const field = (value: string, onSearch = vi.fn()) => <SearchField label="Search" placeholder="Search" value={value} onSearch={onSearch} />

it('keeps what is typed while a cleared search is still on its way', () => {
  const onSearch = vi.fn()
  const view = render(field('signup', onSearch))
  const input = screen.getByRole('searchbox')
  input.focus()
  fireEvent.input(input, { target: { value: '' } })
  expect(onSearch).toHaveBeenCalledWith('')
  fireEvent.input(input, { target: { value: 'pur' } })
  view.rerender(field('', onSearch))
  expect(input).toHaveValue('pur')
})

it('follows a search changed elsewhere', () => {
  const view = render(field('signup'))
  view.rerender(field('purchase'))
  expect(screen.getByRole('searchbox')).toHaveValue('purchase')
  view.rerender(field(''))
  expect(screen.getByRole('searchbox')).toHaveValue('')
})

it('clears a search that is still on its way', () => {
  const onSearch = vi.fn()
  const view = render(field('', onSearch))
  const input = screen.getByRole('searchbox')
  input.focus()
  fireEvent.input(input, { target: { value: 'signup' } })
  fireEvent.click(screen.getByRole('button'))
  fireEvent.input(input, { target: { value: '' } })
  expect(onSearch.mock.calls).toEqual([['signup'], ['']])
  view.rerender(field('signup', onSearch))
  view.rerender(field('', onSearch))
  expect(input).toHaveValue('')
})

it('keeps what is typed while two searches come back, then follows the address again', () => {
  const view = render(field(''))
  const input = screen.getByRole('searchbox')
  input.focus()
  for (const value of ['signup', 'purchase']) {
    fireEvent.input(input, { target: { value } })
    fireEvent.click(screen.getByRole('button'))
  }
  fireEvent.input(input, { target: { value: 'purchases' } })
  view.rerender(field('signup'))
  view.rerender(field('purchase'))
  expect(input).toHaveValue('purchases')
  input.blur()
  view.rerender(field('signup'))
  expect(input).toHaveValue('signup')
})
