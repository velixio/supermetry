import '@testing-library/jest-dom/vitest'

import { act, cleanup, fireEvent, screen, waitFor } from '@testing-library/react'
import { renderAuthorized as render } from '@/test/authorization'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'

const { post, asked, csv, json, stats } = vi.hoisted(() => ({ post: vi.fn(), asked: vi.fn(), csv: vi.fn(), json: vi.fn(), stats: { data: undefined as unknown, isError: false, isPending: false } }))
vi.mock('@/lib/api', async (original) => ({ ...await original<typeof import('@/lib/api')>(), api: { POST: post } }))
vi.mock('@/lib/stats', async (original) => ({ ...await original<typeof import('@/lib/stats')>(), useStats: (query: unknown) => { asked(query); return stats } }))
vi.mock('@/lib/csv', async (original) => ({ ...await original<typeof import('@/lib/csv')>(), downloadStatsCSV: csv }))
vi.mock('./fullReportExport', () => ({ downloadStatsJSON: json }))

import type { StatsQuery } from '@/lib/stats'

import { FullReportDialog } from './FullReportDialog'

const page = (rows: [string, number][], next: string | null) => ({ rows: rows.map(([browser, visitors]) => ({ browser, visitors })), next_cursor: next })
const answer = (rows: [string, number][], next: string | null) => ({ data: page(rows, next), response: new Response() })
const query = { siteId: 1, dateRange: { from: '2026-10-01', to: '2026-10-02' }, metrics: ['visitors'], filters: [] } as unknown as StatsQuery
const row = (name: string) => screen.getByText(name).closest('tr')

function open(report = query) {
  render(<FullReportDialog dimension="browser" query={report} title="Browsers" onClose={() => undefined} />)
}
function press() {
  const button = screen.getByRole('button', { name: 'Load more rows' })
  button.focus()
  fireEvent.click(button)
  return button
}

beforeEach(() => {
  post.mockReset()
  stats.data = page([['Firefox', 9], ['Safari', 8]], 'a')
})
afterEach(cleanup)

it('moves the focus to the first new row, also where the sort order puts it above the others', async () => {
  post.mockResolvedValueOnce(answer([['Opera', 7], ['Vivaldi', 6]], 'b')).mockResolvedValueOnce(answer([['Brave', 5]], null))
  open()
  press()
  await waitFor(() => expect(row('Opera')).toHaveFocus())
  fireEvent.click(screen.getByRole('button', { name: /^Browser/ }))
  press()
  await waitFor(() => expect(row('Brave')).toHaveFocus())
  expect(screen.queryByRole('button', { name: 'Load more rows' })).toBeNull()
})

it('keeps the focus on the button, or moves it to the table, when no new row matches the search', async () => {
  post.mockResolvedValueOnce(answer([['Opera', 7]], 'b')).mockResolvedValueOnce(answer([['Brave', 5]], null))
  open()
  fireEvent.change(screen.getByRole('searchbox'), { target: { value: 'safari' } })
  const button = press()
  await screen.findByText('3 rows loaded, more available')
  expect(button).toHaveFocus()
  press()
  await waitFor(() => expect(screen.getByRole('region', { name: 'Browsers full report' })).toHaveFocus())
})

it('keeps the focus on the button while loading and after an error', async () => {
  let answered!: (value: unknown) => void
  post.mockReturnValueOnce(new Promise((resolve) => { answered = resolve }))
  open()
  const button = press()
  expect(button).toHaveAttribute('aria-disabled', 'true')
  expect(button).toHaveTextContent('Loading…')
  fireEvent.click(button)
  expect(post).toHaveBeenCalledTimes(1)
  await act(async () => answered({ error: { title: 'down' }, response: new Response(null, { status: 503 }) }))
  const alert = await screen.findByRole('alert')
  expect(alert).toHaveTextContent('This data could not be loaded.')
  expect(alert.parentElement).toContainElement(button)
  expect(button).toHaveFocus()
})

it('leaves the focus where the person has moved it while the rows load', async () => {
  let answered!: (value: unknown) => void
  post.mockReturnValueOnce(new Promise((resolve) => { answered = resolve }))
  open()
  press()
  screen.getByRole('searchbox').focus()
  await act(async () => answered(answer([['Opera', 7]], null)))
  expect(await screen.findByText('Opera')).toBeInTheDocument()
  expect(screen.getByRole('searchbox')).toHaveFocus()
})

it('says in the full report that names with few visitors are counted under Other', () => {
  stats.data = { ...page([['Firefox', 9]], null), meta: { names_grouped: true } }
  open()
  expect(screen.getAllByText(/counted under “Other”/)).toHaveLength(1)
})

it('exports the comparison of the report, which the list itself does not ask for', async () => {
  asked.mockClear()
  csv.mockResolvedValue(undefined)
  json.mockResolvedValue({ name: 'report.json' })
  open({ ...query, compare: 'previous_period' } as StatsQuery)
  expect(asked).toHaveBeenCalled()
  for (const [report] of asked.mock.calls) expect(report.compare).toBeUndefined()
  fireEvent.click(screen.getByRole('button', { name: /CSV/ }))
  await waitFor(() => expect(csv).toHaveBeenCalledWith(expect.objectContaining({ compare: 'previous_period' })))
  await waitFor(() => expect(screen.getByRole('button', { name: /JSON/ })).toBeEnabled())
  fireEvent.click(screen.getByRole('button', { name: /JSON/ }))
  await waitFor(() => expect(json).toHaveBeenCalledWith(expect.objectContaining({ compare: 'previous_period' }), 'browser', ['browser', 'visitors']))
})
