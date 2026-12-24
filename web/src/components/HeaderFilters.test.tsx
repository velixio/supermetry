import '@testing-library/jest-dom/vitest'

import { act, cleanup, fireEvent, render, screen } from '@testing-library/react'
import { useState } from 'react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import { HeaderFilters } from './HeaderFilters'
import { HeaderToolbarContext } from './HeaderToolbar'

const windowWidth = window.innerWidth
let room: number
let chips: number
let observers: (() => void)[]

beforeEach(() => {
  window.innerWidth = 1280
  room = 600
  chips = 0
  observers = []
  // The header has `room`; the date takes 150, the controls at the end 200, the filters 200 and 100 for each chip.
  vi.spyOn(HTMLElement.prototype, 'clientWidth', 'get').mockImplementation(() => room)
  vi.spyOn(HTMLElement.prototype, 'offsetWidth', 'get').mockImplementation(function (this: HTMLElement) {
    return this.dataset.testid === 'filters-trailing' ? 200 : this.textContent?.includes('Add filter') ? 200 + 100 * chips : 150
  })
  vi.stubGlobal('ResizeObserver', class {
    constructor(private callback: () => void) {}
    observe() { observers.push(this.callback) }
    disconnect() { observers = observers.filter((item) => item !== this.callback) }
  })
})
afterEach(() => {
  cleanup()
  vi.restoreAllMocks()
  vi.unstubAllGlobals()
  document.body.innerHTML = ''
  window.innerWidth = windowWidth
})

const resize = () => act(() => { for (const notify of [...observers]) notify() })

function Counter() {
  const [count, setCount] = useState(0)
  return <button type="button" onClick={() => setCount(count + 1)}>Add filter {count}</button>
}

function mount() {
  const header = document.createElement('div')
  document.body.append(header)
  render(
    <HeaderToolbarContext.Provider value={{ node: header }}>
      <HeaderFilters rowRef={null} lead={<button type="button">Date</button>} trailing={<button type="button">Export</button>}><Counter /></HeaderFilters>
    </HeaderToolbarContext.Provider>,
  )
  return header
}

describe('HeaderFilters', () => {
  it('keeps everything in the header while it fits', () => {
    const header = mount()
    for (const name of ['Date', 'Add filter 0', 'Export']) expect(header).toContainElement(screen.getByRole('button', { name }))
    expect(screen.queryByRole('group', { name: 'Filters' })).toBeNull()
  })

  it('gives the filters a row of their own when a chip does not fit, with the same focus and state, and takes them back', () => {
    const header = mount()
    const add = screen.getByRole('button', { name: 'Add filter 0' })
    fireEvent.click(add)
    add.focus()
    chips = 1
    resize()
    const row = screen.getByRole('group', { name: 'Filters' })
    expect(row).toContainElement(screen.getByRole('button', { name: 'Add filter 1' }))
    expect(add).toHaveFocus()
    for (const name of ['Date', 'Export']) expect(header).toContainElement(screen.getByRole('button', { name }))

    chips = 0
    resize()
    expect(header).toContainElement(screen.getByRole('button', { name: 'Add filter 1' }))
    expect(add).toHaveFocus()
    expect(screen.queryByRole('group', { name: 'Filters' })).toBeNull()
  })

  it('moves the date too when the header has room only for the controls at its end', () => {
    room = 300
    const header = mount()
    const row = screen.getByRole('group', { name: 'Filters' })
    for (const name of ['Date', 'Add filter 0']) expect(row).toContainElement(screen.getByRole('button', { name }))
    expect(header).toContainElement(screen.getByRole('button', { name: 'Export' }))
  })
})
