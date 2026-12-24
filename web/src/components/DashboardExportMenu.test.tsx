import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react'
import { afterEach, beforeEach, expect, it, vi } from 'vitest'

import type { StatsQuery } from '@/lib/stats'
import { en } from '@/messages/en'
import { shellDashboard } from '@/messages/shellDashboard'

const { downloadStatsCSV, toast } = vi.hoisted(() => ({
  downloadStatsCSV: vi.fn(),
  toast: { warning: vi.fn(() => 'notice'), error: vi.fn(), dismiss: vi.fn() },
}))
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
