import '@testing-library/jest-dom/vitest'

import { cleanup, render, screen } from '@testing-library/react'
import { afterEach, expect, it, vi } from 'vitest'

import { FilterChip } from './FilterBar'

afterEach(() => { cleanup(); vi.restoreAllMocks() })

/** Chips stand in rows that scroll sideways. */
it.each([[true, 1], [false, 0]])('comes into view as a whole on keyboard focus, but does not move under the mouse (keyboard: %s)', (keyboard, times) => {
  render(<FilterChip filter={{ dimension: 'page', operator: 'is', values: ['/pricing'] }} text="Page is /pricing" label="Remove filter: Page is /pricing" variant="secondary" onRemove={() => {}} />)
  const chip = screen.getByRole('button', { name: 'Remove filter: Page is /pricing' })
  const scroll = vi.fn()
  chip.scrollIntoView = scroll
  const matches = chip.matches.bind(chip)
  chip.matches = (selector: string) => (selector === ':focus-visible' ? keyboard : matches(selector))
  chip.focus()
  expect(scroll).toHaveBeenCalledTimes(times)
  if (times) expect(scroll).toHaveBeenCalledWith({ block: 'nearest', inline: 'nearest' })
})
