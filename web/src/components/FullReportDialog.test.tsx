import { cleanup, fireEvent, render, screen } from '@testing-library/react'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'

import type { StatsQuery } from '@/lib/stats'
import { fullReport } from '@/messages/fullReport'
import { shellDashboard } from '@/messages/shellDashboard'

const { post } = vi.hoisted(() => ({ post: vi.fn() }))
vi.mock('@/lib/api', () => ({ api: { POST: post } }))
vi.mock('@/lib/authorization', () => ({ useCapability: () => true }))
vi.mock('@/lib/stats', () => ({ useStats: () => ({ data: { rows: [{ page: '/a', visitors: 1, total_revenue: 1.234 }], next_cursor: null } }) }))
import { FullReportDialog } from './FullReportDialog'

const query: StatsQuery = { siteId: 1, dateRange: { from: '2026-10-01', to: '2026-10-02' }, metrics: ['visitors'], filters: [] }

beforeEach(() => {
  vi.spyOn(HTMLAnchorElement.prototype, 'click').mockImplementation(() => undefined)
  Object.defineProperty(URL, 'createObjectURL', { configurable: true, value: vi.fn(() => 'blob:test') })
  Object.defineProperty(URL, 'revokeObjectURL', { configurable: true, value: vi.fn() })
  post.mockReset()
})
afterEach(() => {
  cleanup()
  vi.restoreAllMocks()
})

it('shows the project currency precision in the expanded breakdown', () => {
  render(<QueryClientProvider client={new QueryClient()}>
    <FullReportDialog dimension="page" query={{ ...query, metrics: ['total_revenue'] }} revenueCurrency="KWD" title="Pages" onClose={() => undefined} />
  </QueryClientProvider>)
  expect(screen.getByRole('cell', { name: 'KWD\u00a01.234' })).toBeDefined()
})

async function download(button: string, text: string) {
  render(<QueryClientProvider client={new QueryClient()}><FullReportDialog dimension="page" query={query} title="Pages" onClose={() => undefined} /></QueryClientProvider>)
  const status = screen.getAllByRole('status')
  fireEvent.click(screen.getByRole('button', { name: button }))
  // The element was there before its text.
  expect(status).toContain(await screen.findByText(text))
}

it.each([
  ['at the limit', 100_000, shellDashboard.exportMenu.limited('100,000')],
  ['below the limit', 1, fullReport.exported('CSV')],
])('tells what a CSV file has %s', async (_, rows, text) => {
  post.mockResolvedValue({ data: `page,visitors\r\n${'/a,1\r\n'.repeat(rows)}`, response: new Response(null, { headers: { 'X-Supermetry-Row-Limit': '100000' } }) })
  await download(fullReport.csv, text)
})

it.each([
  ['with rows left after the last page', 'next', shellDashboard.exportMenu.limited('200')],
  ['that ends with the last page', null, fullReport.exported('site-1-page-2026-10-01-2026-10-02.json')],
])('tells what a JSON file has %s', async (_, last, text) => {
  // One row for each of the 200 pages.
  post.mockImplementation(async () => ({ data: { rows: [{ page: '/a', visitors: 1 }], next_cursor: post.mock.calls.length < 200 ? 'next' : last }, response: new Response() }))
  await download(fullReport.json, text)
  expect(post).toHaveBeenCalledTimes(200)
})
