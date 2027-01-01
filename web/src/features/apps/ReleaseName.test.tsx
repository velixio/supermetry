import '@testing-library/jest-dom/vitest'
import { cleanup, render, screen } from '@testing-library/react'
import { afterEach, expect, it, vi } from 'vitest'

import { CutName, ReleaseName } from './ReleaseName'

const widths = (text: number, box: number) => {
  vi.spyOn(HTMLElement.prototype, 'scrollWidth', 'get').mockReturnValue(text)
  vi.spyOn(HTMLElement.prototype, 'clientWidth', 'get').mockReturnValue(box)
}
afterEach(() => { cleanup(); vi.restoreAllMocks() })

it.each(['com.example.shop@12.4.0', 'My Shop App 1.2.3 (45)'])('shows %s as one plain text while it fits', (name) => {
  widths(150, 150)
  const { container } = render(<ReleaseName name={name} />)
  expect(screen.getByText(name, { normalizer: (text) => text }).childNodes).toHaveLength(1)
  expect(container.querySelector('[data-text]')).toBeNull()
  expect(screen.queryByRole('button')).toBeNull()
})

it('measures a short name of wide letters too', () => {
  widths(210, 176)
  render(<ReleaseName name={'W'.repeat(16)} />)
  expect(screen.getByRole('button', { name: 'W'.repeat(16) })).toBeInTheDocument()
})

it('keeps the whole text of a cut name once, and draws the pieces apart from it', () => {
  widths(400, 176)
  const name = 'com.example.shop@12.4.0 (c0ffee12)'
  const { container } = render(<ReleaseName name={name} />)
  expect(screen.getByRole('button', { name }).textContent).toBe(name)
  expect([...container.querySelectorAll('[aria-hidden=true] > *')].map((part) => part.getAttribute('data-text'))).toEqual(['com.example.shop', '@12.4.0 (c0ff', 'ee12)'])
})

it('bounds both the release and its popover trigger to a narrow sample card', () => {
  widths(400, 120)
  const name = 'com.example.shop@12.4.0'
  render(<ReleaseName name={name} />)
  expect(screen.getByRole('button', { name })).toHaveClass('max-sm:max-w-[min(11rem,100%)]')
  expect(screen.getByText(name).parentElement).toHaveClass('max-sm:max-w-[min(11rem,100%)]', 'min-w-0')
  expect(screen.getByText(name).nextElementSibling).toHaveClass('max-sm:justify-end')
})

it('observes the available width even when the release initially fits', () => {
  widths(190, 220)
  const observe = vi.spyOn(ResizeObserver.prototype, 'observe')
  const name = 'com.example.shop@12.4.0'
  render(<CutName name={name} className="max-w-60 max-sm:max-w-full" />)
  const text = screen.getByText(name)
  expect(observe).toHaveBeenCalledWith(text)
  expect(observe).toHaveBeenCalledWith(text.parentElement)
})
