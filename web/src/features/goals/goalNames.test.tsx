import '@testing-library/jest-dom/vitest'
import { cleanup, fireEvent, screen, within } from '@testing-library/react'
import { afterEach, describe, expect, it, vi } from 'vitest'

import type { Filter } from '@/lib/search'
import type { StatsQuery } from '@/lib/stats'
import { renderAuthorized as render } from '@/test/authorization'

const { get, useStats } = vi.hoisted(() => ({ get: vi.fn(), useStats: vi.fn() }))
vi.mock('@/lib/api', () => ({ api: { GET: get } }))
vi.mock('@/lib/stats', () => ({ useStats }))

import { BreakdownCard } from '@/components/BreakdownCard'
import { FilterChips } from '@/components/FilterBar'

const query: StatsQuery = { siteId: 7, dateRange: { from: '2026-12-01', to: '2026-12-26' }, metrics: ['conversions'], filters: [], timezone: 'UTC' }
const tabs = [{ key: 'goals', label: 'Goals', dimension: 'goal', metric: 'conversions' as const }]

function answer() {
  get.mockResolvedValue({ data: [{ id: 1, name: 'Pricing seen' }] })
  useStats.mockReturnValue({ data: { rows: [{ goal: '1', conversions: 5 }, { goal: '9', conversions: 2 }], totals: {}, columns: [] }, isError: false, isPending: false, isLoading: false, refetch: vi.fn() })
}

afterEach(() => { cleanup(); vi.clearAllMocks() })

describe('goals in reports', () => {
  it('shows the name of a goal, and filters by its number', async () => {
    answer()
    const onFilter = vi.fn()
    render(<BreakdownCard title="Goals & events" tabs={tabs} query={query} onFilter={onFilter} />)
    fireEvent.click(await screen.findByRole('button', { name: /Pricing seen/ }))
    expect(onFilter).toHaveBeenCalledWith({ dimension: 'goal_id', operator: 'is', values: ['1'] })
    // A goal that no longer exists.
    expect(screen.getByText('#9')).toBeVisible()
  })

  it('shows the names in the full report too', async () => {
    answer()
    render(<BreakdownCard title="Goals & events" tabs={tabs} query={query} onFilter={vi.fn()} />)
    fireEvent.click(screen.getByRole('button', { name: /View all/ }))
    expect(await within(await screen.findByRole('dialog')).findByText('Pricing seen')).toBeVisible()
  })

  it('names the goal on the chip of the filter', async () => {
    answer()
    const filters: Filter[] = [{ dimension: 'goal_id', operator: 'is', values: ['1'] }]
    render(<FilterChips siteId={7} filters={filters} onRemove={vi.fn()} />)
    expect(await screen.findByText('Goal is Pricing seen')).toBeVisible()
  })

  it('asks for no goals while nothing shows one', () => {
    answer()
    render(<BreakdownCard title="Pages" tabs={[{ key: 'page', dimension: 'page', metric: 'visitors' }]} query={query} onFilter={vi.fn()} />)
    expect(get).not.toHaveBeenCalled()
  })
})
