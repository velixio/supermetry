import '@testing-library/jest-dom/vitest'
import { render, screen } from '@testing-library/react'
import { describe, expect, it } from 'vitest'

import { FunnelChart } from './FunnelChart'

describe('FunnelChart', () => {
  it('computes each step conversion from the preceding session count', () => {
    render(
      <FunnelChart
        countLabel="Sessions"
        steps={[
          { label: 'Landing', count: 100 },
          { label: 'Signup', count: 40 },
          { label: 'Purchase', count: 10 },
        ]}
      />,
    )

    expect(screen.getAllByText('40%')).not.toHaveLength(0)
    expect(screen.getAllByText('25%')).not.toHaveLength(0)
    expect(screen.getAllByText('60% drop-off')).not.toHaveLength(0)
    expect(screen.getAllByText('75% drop-off')).not.toHaveLength(0)
    expect(screen.getByRole('columnheader', { name: 'Sessions' })).toBeVisible()
    expect(screen.getByText(/Funnel step sessions and conversion/i)).toBeInTheDocument()
  })
})

it('shares the track and wrapping count columns across all steps', () => {
  const { container } = render(<FunnelChart countLabel="Sessions" steps={[{ label: '/', count: 10 }, { label: '/paid', count: 1 }]} />)
  const grid = container.querySelector('[aria-hidden="true"]')!
  expect(grid).toHaveClass('grid', 'grid-cols-[minmax(0,1fr)_fit-content(55%)]')
  expect(grid.children).toHaveLength(4)
  expect(grid.children[3]).toHaveClass('wrap-anywhere')
})
