import '@testing-library/jest-dom/vitest'

import { cleanup, fireEvent, render, screen } from '@testing-library/react'
import { useState } from 'react'
import { afterEach, describe, expect, it, vi } from 'vitest'

import { readLocalTime } from '@/lib/localTime'

import { LocalTimeInput } from './LocalTimeInput'

afterEach(cleanup)

const send = vi.fn()
function Form({ stored = '' }: { stored?: string }) {
  const [value, setValue] = useState(stored)
  return (
    <form onSubmit={(event) => { event.preventDefault(); send(readLocalTime(value, 'UTC')) }}>
      <label htmlFor="at">At</label>
      <LocalTimeInput id="at" value={value} zone="UTC" unchanged={value === stored} onChange={setValue} />
      <button type="submit">Send</button>
    </form>
  )
}

/** jsdom has no fields for day, month and year, so the state of a half filled input is given by hand. */
function halfFilled(input: HTMLElement, half: boolean) {
  const validity = Object.create(Object.getPrototypeOf((input as HTMLInputElement).validity), { badInput: { value: half } })
  Object.defineProperty(input, 'validity', { configurable: true, value: validity })
}

describe('LocalTimeInput', () => {
  it('waits with the error for half a date until the field is left, and does not send it as an empty one', () => {
    send.mockClear()
    render(<Form />)
    const at = screen.getByLabelText('At')
    halfFilled(at, true)
    fireEvent.keyUp(at, { key: '2' })
    expect(at).not.toHaveAttribute('aria-invalid')
    expect(at).not.toHaveAccessibleDescription()
    fireEvent.click(screen.getByRole('button', { name: 'Send' }))
    expect(send).not.toHaveBeenCalled()
    fireEvent.blur(at)
    expect(at).toHaveAttribute('aria-invalid', 'true')
    expect(at).toHaveAccessibleDescription('Enter a full date and time, with a year of four digits.')

    halfFilled(at, false)
    fireEvent.keyUp(at, { key: 'Delete' })
    expect(at).not.toHaveAttribute('aria-invalid')
    fireEvent.click(screen.getByRole('button', { name: 'Send' }))
    expect(send).toHaveBeenCalledExactlyOnceWith({ iso: null })
  })

  it('keeps the error of half a date for someone who sends by Enter and leaves by Tab', () => {
    send.mockClear()
    render(<Form />)
    const at = screen.getByLabelText('At')
    const name = 'Enter a full date and time, with a year of four digits.'
    halfFilled(at, true)
    fireEvent.keyUp(at, { key: '2' })
    // A browser tries to send the form at the press, and the key comes up afterwards.
    fireEvent.click(screen.getByRole('button', { name: 'Send' }))
    fireEvent.invalid(at)
    expect(at).toHaveAccessibleDescription(name)
    for (const key of ['Enter', 'Shift', 'Tab']) {
      fireEvent.keyUp(at, { key })
      expect(at, key).toHaveAccessibleDescription(name)
    }
    fireEvent.blur(at)
    // Shift+Tab: the key comes up in the field that has just got the focus.
    fireEvent.keyUp(at, { key: 'Tab' })
    expect(at).toHaveAccessibleDescription(name)
    expect(send).not.toHaveBeenCalled()
  })

  it('does not take a year of more than four digits', () => {
    send.mockClear()
    render(<Form />)
    const at = screen.getByLabelText('At')
    fireEvent.change(at, { target: { value: '20266-05-06T10:00' } })
    expect(at).not.toHaveAttribute('aria-invalid')
    fireEvent.click(screen.getByRole('button', { name: 'Send' }))
    expect(at).toHaveAccessibleDescription(/four digits/)
    expect(send).not.toHaveBeenCalled()
  })

  it('leaves a stored value alone that it could not take', () => {
    render(<Form stored="20266-05-06T10:00" />)
    fireEvent.blur(screen.getByLabelText('At'))
    expect(screen.getByLabelText('At')).not.toHaveAttribute('aria-invalid')
  })
})
