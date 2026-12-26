import { expect, it } from 'vitest'

const files = import.meta.glob<string>('../**/*.tsx', { query: '?raw', import: 'default', eager: true })

it('every chart grid has the color of the borders, not the bright one of the library', () => {
  const grids = Object.entries(files).flatMap(([file, code]) => [...code.matchAll(/<CartesianGrid[^>]*>/g)].map(([tag]) => ({ file, tag, code })))
  expect(grids.length).toBeGreaterThan(10)
  // ChartContainer has a style of its own for the color of the library.
  const bright = grids.filter(({ tag, code }) => !tag.includes('stroke="var(--border)"') && !code.includes('<ChartContainer'))
  expect(bright.map(({ file }) => file)).toEqual([])
})
