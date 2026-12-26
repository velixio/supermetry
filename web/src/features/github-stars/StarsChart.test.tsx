import { readFileSync } from 'node:fs'
import path from 'node:path'
import { cloneElement, type ReactElement } from 'react'
import { render } from '@testing-library/react'
import { expect, it, vi } from 'vitest'

import { contrastRatio, parseOklch } from '@/lib/contrast'
import { StarsChart } from './StarsChart'

vi.mock('recharts', async (original) => ({
  ...(await original<typeof import('recharts')>()),
  ResponsiveContainer: ({ children }: { children: ReactElement<{ width: number; height: number }> }) => cloneElement(children, { width: 600, height: 256 }),
}))

const css = readFileSync(path.resolve(__dirname, '../../index.css'), 'utf8')
const token = (theme: string, name: string) => {
  const block = css.slice(css.indexOf(`\n${theme} {`))
  return parseOklch(new RegExp(`--${name}:\\s*([^;]+);`).exec(block)![1])
}

it.each([':root', '.dark'])('a marker is clear on the page, the bars and the total line (%s)', (theme) => {
  const points = [{ bucket: '2026-10-01T00:00:00Z', gained: 4, lost: 2, net: 2, cumulative: 2 }]
  const { container } = render(<StarsChart points={points} granularity="day" timeZone="UTC" annotations={[{ id: 1, at: '2026-10-01T10:00:00Z', label: 'Launch', created_by: 1 }]} />)
  const colors = [...container.querySelectorAll('.recharts-reference-line line')].map((line) => token(theme, /^var\(--(.+)\)$/.exec(line.getAttribute('stroke')!)![1]))
  expect(colors).not.toHaveLength(0)
  // The line has to differ from its own edge, and one of both from what is behind them.
  for (let i = 1; i < colors.length; i++) expect(contrastRatio(colors[i], colors[i - 1])).toBeGreaterThanOrEqual(3)
  for (const behind of ['background', 'chart-3', 'destructive', 'chart-1']) {
    expect(Math.max(...colors.map((color) => contrastRatio(color, token(theme, behind)))), behind).toBeGreaterThanOrEqual(3)
  }
})
