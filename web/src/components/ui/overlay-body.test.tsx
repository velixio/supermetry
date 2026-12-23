import '@testing-library/jest-dom/vitest'
import { act, cleanup, render, screen } from '@testing-library/react'
import { afterEach, expect, it, vi } from 'vitest'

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
