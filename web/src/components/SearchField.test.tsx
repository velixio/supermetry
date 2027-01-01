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
