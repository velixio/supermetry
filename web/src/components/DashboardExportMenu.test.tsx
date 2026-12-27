import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'

import type { StatsQuery } from '@/lib/stats'
import { en } from '@/messages/en'
import { shellDashboard } from '@/messages/shellDashboard'

const { downloadStatsCSV, toast, useDashboards } = vi.hoisted(() => ({
  downloadStatsCSV: vi.fn(),
  useDashboards: vi.fn(),
  toast: { warning: vi.fn(() => 'notice'), error: vi.fn(), dismiss: vi.fn() },
}))
vi.mock('@/features/dashboards/api', () => ({ useDashboards }))
vi.mock('sonner', () => ({ toast }))
vi.mock('@/lib/csv', () => ({ downloadStatsCSV }))
vi.mock('@/lib/authorization', () => ({ useCapability: () => true }))
import { DashboardExportMenu } from './DashboardExportMenu'

const t = shellDashboard.exportMenu
const query: StatsQuery = { siteId: 1, dateRange: { from: '2026-10-01', to: '2026-10-02' }, metrics: ['visitors'], filters: [] }

beforeEach(() => vi.clearAllMocks())
afterEach(cleanup)

async function exportPages(times: number) {
  const button = screen.getByRole<HTMLButtonElement>('button', { name: t.exportCsv })
  fireEvent.keyDown(button, { key: 'ArrowDown' })
  fireEvent.click(await screen.findByRole('menuitem', { name: t.options.page }))
  await waitFor(() => {
    expect(downloadStatsCSV).toHaveBeenCalledTimes(times)
    expect(button.disabled).toBe(false)
  })
}

it('keeps the notice about the row limit until it is closed or the next export starts', async () => {
  downloadStatsCSV.mockResolvedValueOnce(100_000).mockResolvedValueOnce(undefined)
  render(<DashboardExportMenu query={query} />)
  await exportPages(1)
  expect(toast.warning).toHaveBeenCalledExactlyOnceWith(t.limited('100,000'), expect.objectContaining({
    duration: Infinity,
    action: expect.objectContaining({ label: en.common.close }),
  }))
  expect(toast.dismiss).not.toHaveBeenCalled()
  await exportPages(2)
  expect(toast.dismiss).toHaveBeenCalledExactlyOnceWith('notice')
  expect(toast.warning).toHaveBeenCalledTimes(1)
})

it('exports saved and URL filters together without widget filters', async () => {
  const country = { dimension: 'country', operator: 'is', values: ['DE'] }
  const device = { dimension: 'device', operator: 'is' as const, values: ['Desktop'] }
  useDashboards.mockReturnValue({ data: [
    { id: 1, layout: {} },
    { id: 2, layout: { filters: [country], widgets: [{ filters: [device] }] } },
  ] })
  const view = render(<DashboardExportMenu dashboardId={2} query={query} />)
  fireEvent.keyDown(screen.getByRole('button', { name: t.exportCsv }), { key: 'ArrowDown' })
  fireEvent.click(await screen.findByRole('menuitem', { name: t.options.country }))
  await waitFor(() => expect(downloadStatsCSV).toHaveBeenCalledWith({
    ...query, dimensions: ['country'], filters: [country],
  }))
  view.rerender(<DashboardExportMenu dashboardId={2} query={{ ...query, filters: [device] }} />)
  await exportPages(2)
  expect(downloadStatsCSV).toHaveBeenCalledWith(expect.objectContaining({ filters: [country, device] }))
})

it('cannot export without the selected dashboard layout', () => {
  useDashboards.mockReturnValue({ isPending: true })
  const view = render(<DashboardExportMenu dashboardId={2} query={query} />)
  expect(screen.queryByRole('button', { name: t.exportCsv })).toBeNull()
  useDashboards.mockReturnValue({ data: [] })
  view.rerender(<DashboardExportMenu dashboardId={2} query={query} />)
  expect(screen.queryByRole('button', { name: t.exportCsv })).toBeNull()
})

it('keeps the chart interval and metric for a previous-year time series export', async () => {
  render(<DashboardExportMenu query={{ ...query, compare: 'previous_year' }} interval="month" metric="visits" />)
  fireEvent.keyDown(screen.getByRole('button', { name: t.exportCsv }), { key: 'ArrowDown' })
  fireEvent.click(await screen.findByRole('menuitem', { name: t.options.time }))
  await waitFor(() => expect(downloadStatsCSV).toHaveBeenCalledWith(expect.objectContaining({
    dimensions: ['time'], metrics: ['visits'], compare: 'previous_year', interval: 'month',
  })))
})

it('uses the saved comparison for a direct dashboard link', async () => {
  useDashboards.mockReturnValue({ data: [{ id: 2, layout: { compare: 'previous_year' } }] })
  render(<DashboardExportMenu dashboardId={2} query={{ ...query, compare: 'off' }} interval="day" />)
  fireEvent.keyDown(screen.getByRole('button', { name: t.exportCsv }), { key: 'ArrowDown' })
  fireEvent.click(await screen.findByRole('menuitem', { name: t.options.time }))
  await waitFor(() => expect(downloadStatsCSV).toHaveBeenCalledWith(expect.objectContaining({
    dimensions: ['time'], compare: 'previous_year', interval: 'day',
  })))
})
