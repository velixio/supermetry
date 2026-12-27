import '@testing-library/jest-dom/vitest'
import { cleanup, render, screen, within } from '@testing-library/react'
import { afterEach, describe, expect, it } from 'vitest'

import { RetentionHeatmap } from './RetentionHeatmap'

afterEach(cleanup)

describe('RetentionHeatmap', () => {
  it('shows hand-computed counts and percentages as within-day session returns', () => {
    render(
      <RetentionHeatmap
        identityWindow="day"
        interval="day"
        cohorts={[
          { start: '2026-10-06', size: 10, retained: [10, 4, 1] },
          { start: '2026-10-07', size: 8, retained: [8, 2] },
        ]}
      />,
    )

    expect(screen.getByText(/cannot identify the same person across days/i)).toBeVisible()
    expect(screen.getByRole('rowheader', { name: 'Oct 6, 2026' })).toBeVisible()
    const table = screen.getByRole('table', { name: 'Within-day returning sessions' })
    expect(within(table).getByRole('columnheader', { name: 'Session 1' })).toBeVisible()
    expect(within(table).getByRole('columnheader', { name: 'Return 1' })).toBeVisible()
    expect(within(table).getByRole('cell', { name: '4 visitors, 40%' })).toBeVisible()
    expect(within(table).getByRole('cell', { name: '1 visitor, 10%' })).toBeVisible()
    expect(within(table).getByRole('cell', { name: '2 visitors, 25%' })).toBeVisible()
  })

  it('never makes a cell so dark that its number cannot be read', () => {
    render(<RetentionHeatmap identityWindow="day" interval="day" cohorts={[{ start: '2026-10-06', size: 1, retained: [1] }]} />)
    const cell = screen.getByRole('cell', { name: '1 visitor, 100%' })
    expect(cell.getAttribute('style')).toContain('var(--chart-1) 40%')
    expect(within(cell).getByText('1')).not.toHaveClass('text-muted-foreground')
  })

  it('uses five chart steps and leaves zero unfilled', () => {
    render(<RetentionHeatmap identityWindow="profile" interval="week" cohorts={[{ start: '2026-10-06', size: 100, retained: [100, 50, 25, 10, 1, 0] }]} />)
    const cells = screen.getAllByRole('cell').slice(1)
    for (const [i, opacity] of [40, 32, 24, 16, 8].entries()) {
      expect(cells[i].getAttribute('style')).toContain(`var(--chart-1) ${opacity}%`)
    }
    expect(cells[5].style.backgroundColor).toBe('')
  })

  it('describes cross-day identity when the API returns a profile window', () => {
    render(
      <RetentionHeatmap
        identityWindow="profile"
        interval="week"
        cohorts={[{ start: '2026-10-06', size: 10, retained: [10, 4] }]}
      />,
    )

    expect(screen.getByText(/identified users returning across days/i)).toBeVisible()
    expect(screen.queryByText(/cannot identify the same person across days/i)).not.toBeInTheDocument()
    expect(screen.getByRole('columnheader', { name: 'Week 0' })).toBeVisible()
    expect(screen.getByRole('columnheader', { name: 'Week 1' })).toBeVisible()
  })

  it('counts installs across days in an app project', () => {
    render(<RetentionHeatmap identityWindow="install" interval="day" cohorts={[{ start: '2026-10-06', size: 10, retained: [10, 4] }]} />)

    expect(screen.queryByText(/cannot identify the same person across days/i)).not.toBeInTheDocument()
    expect(screen.getByRole('table', { name: 'Returning installs' })).toBeVisible()
    expect(screen.getByRole('columnheader', { name: 'Day 1' })).toBeVisible()
    expect(screen.getByRole('cell', { name: '4 installs, 40%' })).toBeVisible()
  })
})
