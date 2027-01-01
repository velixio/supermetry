import '@testing-library/jest-dom/vitest'

import { cloneElement, type ReactElement } from 'react'
import { cleanup, render, screen, within } from '@testing-library/react'
import { afterEach, expect, it, vi } from 'vitest'

vi.mock('recharts', async (original) => ({
  ...await original<typeof import('recharts')>(),
  ResponsiveContainer: ({ children }: { children: ReactElement<{ width: number; height: number }> }) => cloneElement(children, { width: 320, height: 224 }),
}))

import { ReleaseHealth } from './ReleaseHealth'

afterEach(cleanup)

function health(rates: (number | null)[], handled = 3, unhandled = 1) {
  return <ReleaseHealth data={{
    events: 5, crashes: 1, new_issues: 0, regressed_issues: 0, crash_free_users: null, crash_free_sessions: 0.75,
    sessions: 4, users: 2, abnormal_sessions: 0, errored_sessions: 1, handled_errors: handled, unhandled_errors: unhandled, health_source: 'sessions',
    series: rates.map((rate, i) => ({ day: new Date(Date.UTC(2026, 10, 10 + i)).toISOString().slice(0, 10), events: 1, crashes: 0, crash_free_users: null, crash_free_sessions: rate })),
  }} />
}

it('plots isolated daily rates including zero without bridging missing days', () => {
  render(health([null, 0, null, 1, null]))
  const chart = screen.getByRole('img', { name: 'Daily crash-free sessions' })
  expect(chart.querySelectorAll('circle.recharts-dot')).toHaveLength(2)
  expect(chart.querySelector('.recharts-line-curve')?.getAttribute('d')).not.toContain('L')
  expect(within(chart).getByText('50%')).toBeInTheDocument()
  expect(within(chart).getByText('Nov 10').closest('text')).toHaveAttribute('font-size', '12')
})

it('explains missing daily rates while showing the period breakdowns', () => {
  render(health([null, null]))
  expect(screen.getByText('No data in this range.')).toBeInTheDocument()
  expect(screen.queryByRole('img', { name: 'Daily crash-free sessions' })).toBeNull()
  expect(screen.getByText('Healthy').closest('li')).toHaveTextContent('50.0%')
  expect(screen.getByText('Handled').closest('li')).toHaveTextContent('75.0%')
})

it('leaves a visible gap between equal rates separated by a missing day on narrow charts', () => {
  const rates = Array<number | null>(91).fill(null)
  rates[44] = rates[46] = 1
  render(health(rates))
  const dots = screen.getByRole('img', { name: 'Daily crash-free sessions' }).querySelectorAll<SVGCircleElement>('circle.recharts-dot')
  expect(dots).toHaveLength(2)
  const [left, right] = Array.from(dots, (dot) => ({
    x: Number(dot.getAttribute('cx')),
    radius: Number(dot.getAttribute('r')) + Number(dot.getAttribute('stroke-width')) / 2,
  }))
  expect(right.x - right.radius - (left.x + left.radius)).toBeGreaterThanOrEqual(1)
})

it('shows exact counts in titles when both error counts round to 10K', () => {
  render(health([], 10001, 10049))
  expect(screen.getByTitle('10,001')).toHaveTextContent('10K')
  expect(screen.getByTitle('10,049')).toHaveTextContent('10K')
})
