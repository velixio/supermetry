import '@testing-library/jest-dom/vitest'

import { act, cleanup, fireEvent, render, screen } from '@testing-library/react'
import { afterEach, beforeAll, beforeEach, describe, expect, it, vi } from 'vitest'

const { useRealtimePage, useTimeseries } = vi.hoisted(() => ({
  useRealtimePage: vi.fn(),
  useTimeseries: vi.fn(),
}))

vi.mock('./useRealtimePage', () => ({ useRealtimePage }))
vi.mock('@/lib/stats', () => ({ useTimeseries }))
vi.mock('@/components/Flag', () => ({
  Flag: ({ code }: { code: string }) => <span data-testid={`flag-${code}`} />,
}))

import { AnalyticsPrivacyBoundary } from '@/components/AnalyticsPrivacyBoundary'
import type { Site } from '@/lib/me'

import { setLiveState } from './liveConnection'
import { RealtimePage } from './RealtimePage'

beforeAll(() => {
  vi.stubGlobal('ResizeObserver', class {
    observe() {}
    unobserve() {}
    disconnect() {}
  })
})

const response = {
  active_visitors: 12,
  visitors_last_30m: 41,
  visitors_per_minute: Array.from({ length: 30 }, (_, index) => ({
    minute: `2026-10-08T12:${String(index).padStart(2, '0')}:00Z`,
    visitors: index + 1,
  })),
  pageviews_last_30m: 91,
  top_pages: [{ page: '/docs', visitors: 7 }],
  top_entry_pages: [{ page: '/pricing', visitors: 4 }],
  top_sources: [{ source: 'Google', visitors: 5 }],
  countries: [{ country_code: 'IN', visitors: 6 }],
  regions: [{ label: 'Maharashtra', country_code: 'IN', visitors: 4 }],
  cities: [{ label: 'Mumbai', country_code: 'IN', visitors: 3 }],
  devices: [{ label: 'Desktop', visitors: 8 }],
  browsers: [{ label: 'Chrome', visitors: 7 }],
  operating_systems: [{ label: 'Linux', visitors: 5 }],
  events: [{ name: 'Signup', count: 2 }],
  recent_activity: [
    {
      kind: 'custom', page: '/pricing', event_name: 'Signup', country_code: 'IN', city: 'Mumbai',
      device: 'Mobile', browser: 'Chrome', source: 'Google', timestamp: '2026-10-08T12:00:20Z',
    },
    {
      kind: 'pageview', page: '/docs', event_name: '', country_code: 'US', city: 'Austin',
      device: 'Desktop', browser: 'Firefox', source: 'Direct', timestamp: '2026-10-08T12:00:10Z',
    },
  ],
}

describe('RealtimePage', () => {
  beforeEach(() => {
    vi.useFakeTimers()
    vi.setSystemTime(new Date('2026-10-08T12:00:30Z'))
    useRealtimePage.mockReturnValue({ data: response, isPending: false, isError: false })
    useTimeseries.mockReturnValue({ data: { rows: [] }, isPending: false, isError: false })
  })

  afterEach(() => {
    cleanup()
    vi.useRealTimers()
    vi.clearAllMocks()
  })

  it('renders equal-weight live and 30-minute headline counts with every ranked breakdown', () => {
    render(<RealtimePage dateRange={{ from: '2026-10-08', to: '2026-10-08' }} siteId={7} timezone="Asia/Kolkata" />)

    expect(screen.getByText('12')).toBeVisible()
    expect(screen.getByText('Live now')).toBeVisible()
    expect(screen.getByRole('region', { name: 'Live now' })).toHaveAccessibleDescription(
      'Visitors with a pageview or event in the last 5 minutes. Bots, privacy signals and exclusions are not counted.',
    )
    expect(screen.getByText('41')).toBeVisible()
    expect(screen.getByText('Last 30 minutes')).toBeVisible()
    expect(screen.getByText('Visitors')).toBeVisible()
    expect(screen.getByText('91 pageviews')).toBeVisible()
    const chart = screen.getByRole('img', { name: 'Visitors per minute during the last 30 minutes' })
    expect(chart).toBeVisible()
    expect(chart.parentElement).toHaveClass('flex', 'flex-col', 'flex-1')
    expect(chart).toHaveClass('min-h-44', 'flex-1')
    expect(screen.getAllByText('/docs').length).toBeGreaterThan(0)
    expect(screen.getAllByText('/pricing').length).toBeGreaterThan(0)
    expect(screen.getAllByText('Signup').length).toBeGreaterThan(0)
    expect(screen.getAllByText('Google').length).toBeGreaterThan(0)
    expect(screen.getByText('India')).toBeVisible()
    expect(screen.getByText('Maharashtra')).toBeVisible()
    expect(screen.getAllByText('Mumbai').length).toBeGreaterThan(0)
    expect(screen.getAllByText('Desktop').length).toBeGreaterThan(0)

    fireEvent.mouseDown(screen.getByRole('tab', { name: 'Browsers' }), { button: 0, ctrlKey: false })
    expect(screen.getAllByText('Chrome').length).toBeGreaterThan(0)

    fireEvent.mouseDown(screen.getByRole('tab', { name: 'Operating systems' }), { button: 0, ctrlKey: false })
    expect(screen.getByText('Linux')).toBeVisible()
    expect(screen.getAllByTestId('flag-IN').length).toBeGreaterThan(0)
  })

  describe('where visitors came from', () => {
    const site = (instance: 'identified' | 'anonymous', profiles: boolean, kind: Site['kind'] = 'web'): Site => ({
      id: 7, name: 'Docs', kind, profiles_enabled: profiles,
      tracking_policy: { instance_mode: instance, effective_mode: instance === 'identified' && profiles ? 'identified' : 'anonymous', configured_profiles_enabled: profiles, restrictions: [] },
    })
    const open = (project: Site) => render(
      <AnalyticsPrivacyBoundary site={project} org="acme" pathname="/app/acme/docs/realtime">
        <RealtimePage dateRange={{ from: '2026-10-08', to: '2026-10-08' }} siteId={7} timezone="UTC" />
      </AnalyticsPrivacyBoundary>,
    )
    // What the server sends for a visit without a source, whatever the reason.
    beforeEach(() => useRealtimePage.mockReturnValue({
      data: { ...response, top_sources: [{ source: '', visitors: 9 }], recent_activity: [{ ...response.recent_activity[1], source: '' }] }, isPending: false, isError: false,
    }))

    it('says Direct with profiles on', () => {
      open(site('identified', true))
      expect(screen.getByRole('listitem', { name: 'Recent activity item' })).toHaveTextContent('Firefox on Desktop · Direct')
      expect(screen.getByText('Sources')).toBeVisible()
      expect(screen.getByText('Direct').closest('li')).toHaveTextContent('Direct9')
    })

    it.each([
      ['with profiles off', site('identified', false)],
      ['in an app project', site('identified', true, 'app')],
    ])('says nothing about it %s', (_, project) => {
      open(project)
      expect(screen.getByRole('listitem', { name: 'Recent activity item' })).toHaveTextContent('Firefox on Desktop')
      expect(screen.queryByText(/Direct/)).toBeNull()
      expect(screen.queryByText('Sources')).toBeNull()
      expect(screen.getByText('Entry pages')).toBeVisible()
    })

    it('is not shown at all in anonymous tracking mode', () => {
      open(site('anonymous', true))
      expect(screen.getByRole('heading', { name: 'Unavailable in anonymous tracking mode' })).toBeVisible()
      expect(screen.queryByText(/Direct/)).toBeNull()
    })
  })

  it('orders recent activity newest first and updates relative seconds', () => {
    render(<RealtimePage dateRange={{ from: '2026-10-08', to: '2026-10-08' }} siteId={7} timezone="UTC" />)

    const items = screen.getAllByRole('listitem', { name: /activity/i })
    expect(items[0]).toHaveTextContent('Signup')
    expect(items[1]).toHaveTextContent('/docs')
    expect(items[0]).toHaveTextContent('10s ago')

    act(() => vi.advanceTimersByTime(5_000))
    expect(items[0]).toHaveTextContent('15s ago')
  })

  it('switches the visitor chart between exact minute, hourly, and daily series', () => {
    useTimeseries.mockReturnValue({
      data: {
        rows: [
          { time: '2026-10-08T10:00:00', visitors: 8 },
          { time: '2026-10-08T11:00:00', visitors: 13 },
        ],
      },
      isPending: false,
      isError: false,
    })
    render(<RealtimePage dateRange={{ from: '2026-10-08', to: '2026-10-08' }} siteId={7} timezone="Asia/Kolkata" />)

    expect(screen.getByRole('radio', { name: 'Minute' })).toHaveAttribute('aria-checked', 'true')
    expect(screen.getByRole('img', { name: 'Visitors per minute during the last 30 minutes' })).toBeVisible()
    expect(useTimeseries).toHaveBeenLastCalledWith(expect.objectContaining({
      siteId: 7,
      dateRange: { from: '2026-10-08', to: '2026-10-08' },
      metrics: ['visitors'],
      filters: [],
      timezone: 'Asia/Kolkata',
      live: true,
      includeImported: false,
    }), 'hour', false)

    fireEvent.click(screen.getByRole('radio', { name: 'Hour' }))
    expect(screen.getByRole('radio', { name: 'Hour' })).toHaveAttribute('aria-checked', 'true')
    expect(screen.getByText('Visitors per hour')).toBeVisible()
    expect(screen.getByRole('img', { name: 'Visitors per hour today' })).toBeVisible()
    expect(useTimeseries).toHaveBeenLastCalledWith(expect.objectContaining({
      dateRange: { from: '2026-10-08', to: '2026-10-08' },
    }), 'hour', true)

    useTimeseries.mockReturnValue({
      data: {
        rows: [
          { time: '2026-10-07', visitors: 21 },
          { time: '2026-10-08', visitors: 34 },
        ],
      },
      isPending: false,
      isError: false,
    })
    fireEvent.click(screen.getByRole('radio', { name: 'Day' }))
    expect(screen.getByRole('radio', { name: 'Day' })).toHaveAttribute('aria-checked', 'true')
    expect(screen.getByText('Visitors per day')).toBeVisible()
    expect(screen.getByRole('img', { name: 'Visitors per day during the last 30 days' })).toBeVisible()
    expect(useTimeseries).toHaveBeenLastCalledWith(expect.objectContaining({
      dateRange: { from: '2026-09-09', to: '2026-10-08' },
    }), 'day', true)
  })

  it('keeps realtime visible while a historical chart loads or fails', () => {
    useTimeseries.mockReturnValue({ data: undefined, isPending: true, isError: false })
    render(<RealtimePage dateRange={{ from: '2026-10-08', to: '2026-10-08' }} siteId={7} timezone="UTC" />)

    fireEvent.click(screen.getByRole('radio', { name: 'Hour' }))
    expect(screen.getByLabelText('Loading visitors per hour')).toBeVisible()
    expect(screen.getByText('Live now')).toBeVisible()

    useTimeseries.mockReturnValue({
      data: undefined,
      isPending: false,
      isError: true,
      error: { detail: 'History is temporarily unavailable.' },
      refetch: vi.fn(),
    })
    fireEvent.click(screen.getByRole('radio', { name: 'Day' }))
    expect(screen.getByText('History is temporarily unavailable.')).toBeVisible()
    expect(screen.getByText('Live now')).toBeVisible()
  })

  it('announces how the data is kept fresh, but not every new number', () => {
    render(<RealtimePage dateRange={{ from: '2026-10-08', to: '2026-10-08' }} siteId={7} timezone="UTC" />)
    const announced = screen.getAllByRole('status').filter((item) => item.getAttribute('aria-live') !== 'off')
    expect(announced).toHaveLength(1)
    expect(announced[0]).toHaveTextContent('Connecting to live updates')
    act(() => setLiveState('polling'))
    expect(announced[0]).toHaveTextContent('Live updates unavailable. Refreshing every 5 seconds.')
    act(() => setLiveState('connecting'))
  })

  it('renders explicit loading and error states', () => {
    useRealtimePage.mockReturnValueOnce({ data: undefined, isPending: true, isError: false })
    const { rerender } = render(<RealtimePage dateRange={{ from: '', to: '' }} siteId={7} timezone="UTC" />)
    expect(screen.getByLabelText('Loading realtime analytics')).toBeVisible()

    useRealtimePage.mockReturnValueOnce({ data: undefined, isPending: false, isError: true, error: { detail: 'offline' }, refetch: vi.fn() })
    rerender(<RealtimePage dateRange={{ from: '', to: '' }} siteId={7} timezone="UTC" />)
    expect(screen.getByText('offline')).toBeVisible()
  })
})
