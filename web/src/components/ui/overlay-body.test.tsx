import '@testing-library/jest-dom/vitest'
import { act, cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import type { ReactNode } from 'react'
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest'

import { Dialog, DialogContent, DialogDescription, DialogTitle } from './dialog'

afterEach(cleanup)

const wizard = (step: string, text = '') => (
  <Dialog open>
    <DialogContent step={step}>
      <DialogTitle>Wizard</DialogTitle>
      <DialogDescription>{text}</DialogDescription>
      <button>First</button>
      <button>Last</button>
    </DialogContent>
  </Dialog>
)
const body = () => screen.getByRole('dialog').querySelector('[data-slot=overlay-body]')!

it('starts a new step of an open dialog at the top and otherwise stays where it is', () => {
  const { rerender } = render(wizard('one'))
  body().scrollTop = 120
  rerender(wizard('one', 'more'))
  expect(body().scrollTop).toBe(120)
  rerender(wizard('two', 'more'))
  expect(body().scrollTop).toBe(0)
})

it('brings a control into view when the keyboard moves the focus inside the dialog, not when it opens', () => {
  const seen = vi.fn()
  Element.prototype.scrollIntoView = seen
  render(wizard('one'))
  expect(seen).not.toHaveBeenCalled()
  act(() => screen.getByRole('button', { name: 'Last' }).focus())
  seen.mockClear()
  act(() => screen.getByRole('button', { name: 'First' }).focus({ preventScroll: true }))
  expect(seen).toHaveBeenCalledExactlyOnceWith({ block: 'nearest' })
  expect(seen.mock.contexts[0]).toBe(screen.getByRole('button', { name: 'First' }))
})

describe('a dialog without controls', () => {
  const resized: (() => void)[] = []
  let height = 300
  beforeEach(() => {
    height = 300
    resized.length = 0
    vi.stubGlobal('ResizeObserver', class { constructor(callback: () => void) { resized.push(callback) } observe() {} disconnect() {} })
    vi.spyOn(Element.prototype, 'clientHeight', 'get').mockReturnValue(200)
    vi.spyOn(Element.prototype, 'scrollHeight', 'get').mockImplementation(() => height)
    vi.spyOn(Element.prototype, 'getClientRects').mockReturnValue([{}] as unknown as DOMRectList)
  })
  afterEach(() => { vi.restoreAllMocks(); vi.unstubAllGlobals() })

  const text = (children?: ReactNode) => (
    <Dialog open>
      <DialogContent>
        <DialogTitle>Shortcuts</DialogTitle>
        <DialogDescription>Long text</DialogDescription>
        {children}
      </DialogContent>
    </Dialog>
  )

  it('gives the focus to the scrolling area, named like the dialog', async () => {
    render(text())
    const area = screen.getByRole('group', { name: 'Shortcuts' })
    expect(area).toBe(body())
    expect(area).toHaveAttribute('tabindex', '0')
    await waitFor(() => expect(area).toHaveFocus())
  })

  it('is no tab stop when everything fits, and becomes one when the content grows', () => {
    height = 200
    render(text())
    expect(body()).toHaveAttribute('tabindex', '-1')
    expect(screen.queryByRole('group')).toBeNull()
    height = 300
    act(() => resized.forEach((callback) => callback()))
    expect(screen.getByRole('group', { name: 'Shortcuts' })).toHaveAttribute('tabindex', '0')
  })

  it('scrolls with the keys while the close button has the focus', () => {
    render(text())
    const close = screen.getByRole('button', { name: 'Close' })
    const press = (key: string) => { fireEvent.keyDown(close, { key }); return body().scrollTop }
    expect(press('ArrowDown')).toBe(40)
    expect(press('PageDown')).toBe(220)
    expect(press('Home')).toBeLessThanOrEqual(0)
    expect(press('Enter')).toBeLessThanOrEqual(0)
  })

  it('is no tab stop once a control can take the focus, and keeps the focus it has', async () => {
    const { rerender } = render(text(<button disabled>Save</button>))
    await waitFor(() => expect(body()).toHaveFocus())
    rerender(text(<button>Save</button>))
    await waitFor(() => expect(body()).toHaveAttribute('tabindex', '-1'))
    expect(body()).toHaveFocus()
  })
})

it('has a ring of its own only while it is a tab stop', () => {
  render(wizard('one'))
  expect(body().className).not.toContain('focus-visible:')
})
