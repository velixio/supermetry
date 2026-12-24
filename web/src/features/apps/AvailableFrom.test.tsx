import { render, screen } from '@testing-library/react'
import { describe, expect, it } from 'vitest'

import { AvailableFrom } from './AvailableFrom'

describe('AvailableFrom', () => {
  it('fills the region that was there while the report was loading', () => {
    const { rerender } = render(<AvailableFrom />)
    const region = screen.getByRole('status')
    expect(region.textContent).toBe('')
    expect(region.className).toBe('sr-only')
    rerender(<AvailableFrom day="2026-10-02" />)
    expect(screen.getByRole('status')).toBe(region)
    expect(region.textContent).toContain('This period starts before the data that is still stored. The numbers are complete from')
    expect(region.textContent).toContain('Oct 2')
    expect(region.className).not.toContain('sr-only')
  })
})
