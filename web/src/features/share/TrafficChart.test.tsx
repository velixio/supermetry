import { cloneElement, type ReactElement } from 'react'
import { cleanup, render } from '@testing-library/react'
import { afterEach, expect, it, vi } from 'vitest'

// The test browser has no layout, so the chart gets its size here.
vi.mock('recharts', async (original) => ({
  ...await original<typeof import('recharts')>(),
  ResponsiveContainer: ({ children }: { children: ReactElement<{ width: number; height: number }> }) => cloneElement(children, { width: 600, height: 200 }),
}))

import { TrafficChart } from './TrafficChart'

afterEach(() => { cleanup(); vi.useRealTimers() })

it('draws a period that is alone and not over as whole dots', () => {
  vi.useFakeTimers({ now: new Date('2026-10-12T20:00:00Z'), toFake: ['Date'] })
  const { container } = render(<TrafficChart rows={[{ time: '2026-10-12', visitors: 5, pageviews: 9 }]} range={{ date: { mode: 'rolling' }, timezone: 'UTC' }} />)
  const dots = [...container.querySelectorAll('circle.recharts-dot')]
  expect(dots).toHaveLength(2)
  expect(dots.map((dot) => dot.getAttribute('stroke-dasharray'))).toEqual(['none', 'none'])
})
