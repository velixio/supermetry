import '@testing-library/jest-dom/vitest'
import { QueryClient, QueryClientProvider } from '@tanstack/react-query'
import { cleanup, render, screen } from '@testing-library/react'
import { afterEach, expect, it, vi } from 'vitest'

const { answer, useDashboards } = vi.hoisted(() => ({ answer: vi.fn(), useDashboards: vi.fn() }))
vi.mock('@/lib/api', async (original) => ({ ...await original<typeof import('@/lib/api')>(), api: { POST: answer, GET: answer } }))
vi.mock('./api', () => ({ useDashboards }))

import { DashboardViewer } from './DashboardViewer'

const widget = (id: string, kind: string, y: number, config = {}) => ({ id, kind, x: 0, y, w: 12, h: 3, config })
const strip = widget('strip', 'kpi_strip', 0)
const chart = widget('chart', 'time_series', 3, { metric: 'visitors' })
const channels = widget('channels', 'breakdown', 6, { dimension: 'channel' })

function open(widgets: object[]) {
  useDashboards.mockReturnValue({ data: [{ id: 9, site_id: 3, name: 'Team', layout: { schema_version: 1, widgets } }], isPending: false, isError: false })
  render(
    <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
      <DashboardViewer
        anonymous={false} base={{ siteId: 3, dateRange: { from: '2026-10-01', to: '2026-10-07' }, metrics: ['visitors'], filters: [] }}
        compare="off" dashboardId={9} timezone="UTC" urlFilters={[{ dimension: 'cohort', operator: 'is', values: ['4'] }]}
        onFilter={vi.fn()} onOpenStandard={vi.fn()} onShorten={vi.fn()}
      />
    </QueryClientProvider>,
  )
}

const reply = (meta: object) => answer.mockImplementation(async () => ({
  data: { rows: [{ channel: 'Email', time: '2026-10-01', visitors: 2 }], totals: { visitors: 2 }, columns: [], meta: { sources_used: [], cached: false, imported_included: false, ...meta } },
  response: new Response(),
}))

afterEach(cleanup)

it('says once for all widgets from when on the cohort in the filter is complete', async () => {
  reply({ cohort_available_from: '2026-10-03' })
  open([strip, chart, channels])
  expect(await screen.findByText(/^Activity for the cohort in the filter is available from Oct 3, 2026\./)).toBeVisible()
  expect(await screen.findByText('Email')).toBeVisible()
  expect(screen.getAllByText(/Oct 3, 2026/)).toHaveLength(1)
})

it('says it also when no widget is a chart', async () => {
  reply({ cohort_available_from: '2026-10-03' })
  open([channels])
  expect(await screen.findByText(/available from Oct 3, 2026/)).toBeVisible()
})

it('says nothing when the cohort is complete', async () => {
  reply({})
  open([strip, channels])
  expect(await screen.findByText('Email')).toBeVisible()
  expect(screen.queryByText(/Activity for the cohort/)).not.toBeInTheDocument()
})
