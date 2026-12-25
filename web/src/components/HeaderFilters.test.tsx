import '@testing-library/jest-dom/vitest'

import { cleanup, render, screen } from '@testing-library/react'
import { afterEach, beforeEach, describe, expect, it } from 'vitest'

import { HeaderFilters } from './HeaderFilters'
import { HeaderToolbarContext } from './HeaderToolbar'

const windowWidth = window.innerWidth
beforeEach(() => { window.innerWidth = 1280 })
afterEach(() => {
  cleanup()
  document.body.innerHTML = ''
  window.innerWidth = windowWidth
})

function mount(chips: boolean) {
  const header = document.createElement('div')
  document.body.append(header)
  const page = (withChips: boolean) => (
    <HeaderToolbarContext.Provider value={{ node: header }}>
      <HeaderFilters
        rowRef={null}
        lead={<button type="button">Date</button>}
        controls={<button type="button">Add filter</button>}
        chips={withChips ? <button type="button">Chip</button> : null}
        trailing={<button type="button">Export</button>}
      />
    </HeaderToolbarContext.Provider>
  )
  const { rerender } = render(page(chips))
  return { header, show: (withChips: boolean) => rerender(page(withChips)) }
}

const controls = ['Date', 'Add filter', 'Export']

describe('HeaderFilters', () => {
  it('has no row without filters', () => {
    const { header } = mount(false)
    for (const name of controls) expect(header).toContainElement(screen.getByRole('button', { name }))
    expect(screen.queryByRole('group', { name: 'Filters' })).toBeNull()
  })

  it('gives the filters a row from the first render, and leaves the controls and the focus where they are', () => {
    const { header, show } = mount(true)
    const add = screen.getByRole('button', { name: 'Add filter' })
    add.focus()
    for (const withChips of [true, false, true]) {
      show(withChips)
      for (const name of controls) expect(header).toContainElement(screen.getByRole('button', { name }))
      expect(screen.queryAllByRole('group', { name: 'Filters' })).toHaveLength(withChips ? 1 : 0)
      expect(add).toHaveFocus()
    }
    expect(screen.getByRole('group', { name: 'Filters' })).toContainElement(screen.getByRole('button', { name: 'Chip' }))
  })
})
